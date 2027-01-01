package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/marto-karanja/sheaf-cms/internal/auth"
	"github.com/marto-karanja/sheaf-cms/internal/tenant"
	"github.com/marto-karanja/sheaf-cms/internal/web"
)

// scheduler publishes scheduled entries, flushes 404 counters, sends shop emails
// and, every five minutes, sweeps each shop (checks payments, cancels unpaid
// orders whose hold is over).
func scheduler(ctx context.Context, reg *tenant.Registry, _ *web.Server, log *slog.Logger) {
	lastSweep := map[string]time.Time{}
	tick := time.NewTicker(30 * time.Second)
	defer tick.Stop()
	for {
		for _, s := range reg.Sites() {
			if n, err := s.Store.PublishDue(ctx, time.Now()); err != nil {
				log.Warn("publish scheduled failed", "site", s.Name, "err", err)
			} else if n > 0 {
				log.Info("published scheduled entries", "site", s.Name, "count", n)
			}
			if err := s.Store.FlushNotFound(ctx); err != nil {
				log.Warn("404 flush failed", "site", s.Name, "err", err)
			}
			if time.Since(lastSweep[s.Name]) >= 5*time.Minute {
				lastSweep[s.Name] = time.Now()
				if r, err := s.Shop.Sweep(ctx); err != nil {
					log.Warn("shop sweep failed", "site", s.Name, "err", err)
				} else if r.Expired+r.Abandoned+r.Checked > 0 {
					log.Info("shop sweep", "site", s.Name, "payments_checked", r.Checked, "unpaid_cancelled", r.Expired, "abandoned_cancelled", r.Abandoned)
				}
			}
			if sent, failed, err := s.Shop.FlushEmails(ctx, 50); err != nil {
				log.Warn("shop email flush failed", "site", s.Name, "err", err)
			} else if sent+failed > 0 {
				log.Info("shop emails", "site", s.Name, "sent", sent, "failed", failed)
			}
		}
		select {
		case <-ctx.Done():
			for _, s := range reg.Sites() {
				_ = s.Store.FlushNotFound(context.Background())
			}
			return
		case <-tick.C:
		}
	}
}

// readPassword takes the password from SHEAF_PASSWORD or one line of stdin.
// Input is not hidden: prefer the environment variable on shared terminals.
func readPassword(prompt string) (string, error) {
	if pw := os.Getenv("SHEAF_PASSWORD"); pw != "" {
		return pw, nil
	}
	fmt.Fprint(os.Stderr, prompt)
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && line == "" {
		return "", fmt.Errorf("no password given (set SHEAF_PASSWORD or type it)")
	}
	return strings.TrimRight(line, "\r\n"), nil
}

func cmdUser(ctx context.Context, reg *tenant.Registry, args []string) error {
	st := auth.New(reg.ControlDB())
	if len(args) == 0 {
		return fmt.Errorf("usage: sheaf user add|grant|revoke|list|passwd|reset-2fa|owner")
	}
	user := func(email string) (*auth.User, error) {
		u, err := st.UserByEmail(ctx, email)
		if err != nil {
			return nil, fmt.Errorf("no user %s", email)
		}
		return u, nil
	}
	switch args[0] {
	case "add":
		if len(args) < 2 {
			return fmt.Errorf("usage: sheaf user add EMAIL --name NAME [--owner]")
		}
		fs := flag.NewFlagSet("user add", flag.ContinueOnError)
		name := fs.String("name", "", "display name")
		owner := fs.Bool("owner", false, "owner of every site (can manage people and settings everywhere)")
		if err := fs.Parse(args[2:]); err != nil {
			return err
		}
		if *name == "" {
			*name = strings.Split(args[1], "@")[0]
		}
		pw, err := readPassword("Password: ")
		if err != nil {
			return err
		}
		u, err := st.CreateUser(ctx, args[1], *name, pw, *owner)
		if err != nil {
			return err
		}
		fmt.Printf("created user %d %s%s\n", u.ID, u.Email, map[bool]string{true: " (owner)"}[u.Owner])
		if u.Owner {
			fmt.Println("owners must set up two-factor authentication at their first login")
		}
		return nil
	case "grant":
		if len(args) != 4 {
			return fmt.Errorf("usage: sheaf user grant EMAIL SITE ROLE (roles: %s)", strings.Join(auth.Roles, ", "))
		}
		u, err := user(args[1])
		if err != nil {
			return err
		}
		if reg.Site(args[2]) == nil {
			return fmt.Errorf("no site %q", args[2])
		}
		if err := st.Grant(ctx, u.ID, args[2], args[3]); err != nil {
			return err
		}
		fmt.Printf("%s is %s on %s\n", u.Email, args[3], args[2])
		return nil
	case "revoke":
		if len(args) != 3 {
			return fmt.Errorf("usage: sheaf user revoke EMAIL SITE")
		}
		u, err := user(args[1])
		if err != nil {
			return err
		}
		return st.Revoke(ctx, u.ID, args[2])
	case "list":
		users, err := st.Users(ctx)
		if err != nil {
			return err
		}
		tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "ID\tEMAIL\tNAME\t2FA\tSTATUS\tSITES")
		for _, u := range users {
			var sites []string
			if u.Owner {
				sites = append(sites, "owner (all)")
			}
			ms, _ := st.Memberships(ctx, u.ID)
			for site, role := range ms {
				sites = append(sites, site+":"+role)
			}
			sort.Strings(sites)
			fmt.Fprintf(tw, "%d\t%s\t%s\t%v\t%s\t%s\n", u.ID, u.Email, u.Name, u.TOTPEnabled, u.Status, strings.Join(sites, " "))
		}
		return tw.Flush()
	case "passwd":
		if len(args) != 2 {
			return fmt.Errorf("usage: sheaf user passwd EMAIL")
		}
		u, err := user(args[1])
		if err != nil {
			return err
		}
		pw, err := readPassword("New password: ")
		if err != nil {
			return err
		}
		if err := st.SetPassword(ctx, u.ID, pw); err != nil {
			return err
		}
		fmt.Println("password changed; existing sessions were ended")
		return nil
	case "reset-2fa":
		if len(args) != 2 {
			return fmt.Errorf("usage: sheaf user reset-2fa EMAIL")
		}
		u, err := user(args[1])
		if err != nil {
			return err
		}
		if err := st.SetTOTP(ctx, u.ID, "", false); err != nil {
			return err
		}
		fmt.Println("two-factor authentication removed; they set it up again at their next login")
		return nil
	case "owner":
		if len(args) != 3 || (args[2] != "on" && args[2] != "off") {
			return fmt.Errorf("usage: sheaf user owner EMAIL on|off")
		}
		u, err := user(args[1])
		if err != nil {
			return err
		}
		return st.SetOwner(ctx, u.ID, args[2] == "on")
	}
	return fmt.Errorf("unknown user command %q", args[0])
}
