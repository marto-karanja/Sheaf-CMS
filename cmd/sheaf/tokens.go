package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/marto-karanja/sheaf-cms/internal/auth"
	"github.com/marto-karanja/sheaf-cms/internal/tenant"
)

func cmdToken(ctx context.Context, reg *tenant.Registry, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: sheaf token create|list|revoke|scopes")
	}
	a := auth.New(reg.ControlDB())
	switch args[0] {
	case "scopes":
		for _, s := range auth.Scopes {
			fmt.Printf("%-18s %s\n", s.Name, s.Help)
		}
		return nil
	case "create":
		if len(args) < 2 {
			return fmt.Errorf("usage: sheaf token create NAME --site SITE [--scopes ...]")
		}
		fs := flag.NewFlagSet("token create", flag.ContinueOnError)
		sites := fs.String("site", "", "comma-separated sites, or * for all")
		scopes := fs.String("scopes", strings.Join(auth.DefaultScopes, ","), "comma-separated scopes (sheaf token scopes)")
		rate := fs.Int("rate", 60, "writes per minute")
		days := fs.Int("days", 90, "days until it expires (0 = never)")
		// The name may come before or after the flags.
		name, rest := args[1], args[2:]
		if strings.HasPrefix(name, "-") {
			name, rest = "", args[1:]
		}
		if err := fs.Parse(rest); err != nil {
			return err
		}
		if name == "" {
			name = fs.Arg(0)
		}
		if name == "" {
			return fmt.Errorf("usage: sheaf token create NAME --site SITE [--scopes ...]")
		}
		var siteList []string
		for _, s := range strings.Split(*sites, ",") {
			s = strings.TrimSpace(s)
			if s == "" {
				continue
			}
			if s != "*" && reg.Site(s) == nil {
				return fmt.Errorf("unknown site %q", s)
			}
			siteList = append(siteList, s)
		}
		in := auth.NewToken{Name: name, Sites: siteList, Scopes: strings.Split(*scopes, ","), RateLimit: *rate}
		if *days > 0 {
			in.TTL = time.Duration(*days) * 24 * time.Hour
		}
		plain, t, err := a.CreateToken(ctx, in)
		if err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "Created token %s (actor %s) for %s with scopes %s.\nIt is shown once; store it now:\n",
			t.Name, t.Actor(), strings.Join(t.Sites, ", "), strings.Join(t.Scopes, ", "))
		fmt.Println(plain)
		return nil
	case "list":
		list, err := a.Tokens(ctx, "")
		if err != nil {
			return err
		}
		tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "NAME\tSITES\tSCOPES\tRATE\tEXPIRES\tLAST USED\tSTATE")
		for _, t := range list {
			state := "active"
			switch {
			case !t.RevokedAt.IsZero():
				state = "revoked"
			case !t.Active():
				state = "expired"
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%d/min\t%s\t%s\t%s\n", t.Name, strings.Join(t.Sites, ","), strings.Join(t.Scopes, ","),
				t.RateLimit, dateOr(t.ExpiresAt, "never"), dateOr(t.LastUsedAt, "never"), state)
		}
		return tw.Flush()
	case "revoke":
		if len(args) != 2 {
			return fmt.Errorf("usage: sheaf token revoke NAME")
		}
		t, err := a.TokenByName(ctx, args[1])
		if err != nil {
			return fmt.Errorf("no token named %q", args[1])
		}
		if err := a.RevokeToken(ctx, t.ID); err != nil {
			return fmt.Errorf("token %s is already revoked", t.Name)
		}
		fmt.Println("revoked", t.Name)
		return nil
	}
	return fmt.Errorf("unknown token command %q", args[0])
}

func dateOr(t time.Time, def string) string {
	if t.IsZero() {
		return def
	}
	return t.Local().Format("2006-01-02 15:04")
}

func cmdRollback(ctx context.Context, reg *tenant.Registry, args []string) error {
	if len(args) < 1 {
		return fmt.Errorf("usage: sheaf rollback SITE --actor agent:NAME --since TIME [--until TIME] [--apply]")
	}
	st := reg.Site(args[0])
	if st == nil {
		return fmt.Errorf("unknown site %q", args[0])
	}
	fs := flag.NewFlagSet("rollback", flag.ContinueOnError)
	actor := fs.String("actor", "", "actor whose changes to undo, e.g. agent:writer")
	since := fs.String("since", "", "start time (RFC 3339)")
	until := fs.String("until", "", "end time (RFC 3339, default now)")
	apply := fs.Bool("apply", false, "make the changes (default: show what would happen)")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	from, err := time.Parse(time.RFC3339, *since)
	if err != nil {
		return fmt.Errorf("--since must be RFC 3339, e.g. 2026-12-11T10:00:00Z")
	}
	var to time.Time
	if *until != "" {
		if to, err = time.Parse(time.RFC3339, *until); err != nil {
			return fmt.Errorf("--until must be RFC 3339")
		}
	}
	rep, err := st.Store.Rollback(ctx, *actor, from, to, "cli", !*apply)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(rep); err != nil {
		return err
	}
	if !*apply {
		fmt.Fprintln(os.Stderr, "Nothing changed. Run again with --apply to roll back.")
	}
	return nil
}
