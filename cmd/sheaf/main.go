// Command sheaf runs and manages the multi-site CMS.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/marto-karanja/sheaf-cms/internal/admin"
	"github.com/marto-karanja/sheaf-cms/internal/api"
	"github.com/marto-karanja/sheaf-cms/internal/cache"
	"github.com/marto-karanja/sheaf-cms/internal/caddy"
	"github.com/marto-karanja/sheaf-cms/internal/content"
	"github.com/marto-karanja/sheaf-cms/internal/seed"
	"github.com/marto-karanja/sheaf-cms/internal/site"
	"github.com/marto-karanja/sheaf-cms/internal/tenant"
	"github.com/marto-karanja/sheaf-cms/internal/web"
)

const usage = `sheaf: multi-site CMS

Usage:
  sheaf serve [--addr 127.0.0.1:8080] [--dev] [--no-cache] [--cache-mb 64]
  sheaf site add NAME --domain example.com [--domain alias.com] [--theme article] [--title "Site title"]
  sheaf site list
  sheaf site theme NAME THEME
  sheaf site settings NAME [--json '{"tagline":"..."}']
  sheaf seed NAME
  sheaf entry list NAME [--type post] [--status published]
  sheaf entry get NAME SLUG [--format json|md|html]
  sheaf entry create NAME --file entry.json
  sheaf entry apply NAME ID --base VERSION --ops ops.json [--actor NAME] [--reason TEXT]
  sheaf entry revisions NAME ID
  sheaf schema
  sheaf caddy sync [--upstream 127.0.0.1:8080] [--email you@example.com] [--out Caddyfile]
  sheaf import exporter | wp NAME --bundle FILE | check NAME   (run sheaf import for details)
  sheaf user add EMAIL --name NAME [--owner]   (password from SHEAF_PASSWORD or a prompt)
  sheaf user grant EMAIL SITE ROLE | revoke EMAIL SITE | list | passwd EMAIL | reset-2fa EMAIL | owner EMAIL on|off
  sheaf token create NAME --site SITE[,SITE|*] [--scopes read,drafts:write,seo:write] [--rate 60] [--days 90]
  sheaf token list | revoke NAME | scopes
  sheaf backup --to DIR [--media] [--keep 30] [--keep-monthly 12]  |  backup verify DIR [STAMP]  |  backup list DIR
  sheaf restore --from DIR/STAMP [--media-from DIR/media] [--force]
  sheaf shop ...   orders and payment providers (sheaf shop for help)
  sheaf report [--backups DIR] [--json]
  sheaf cutover vhost SITE [--upstream 127.0.0.1:8740]  |  check SITE --old URL --new URL [--new-host HOST] [--sample 60|--all]
  sheaf rollback SITE --actor agent:NAME --since 2026-12-11T10:00:00Z [--until TIME] [--apply]

Global flags (before the command): --data DIR (default ./data, env SHEAF_DATA)
                                   --themes DIR (default ./themes, env SHEAF_THEMES)
`

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	global := flag.NewFlagSet("sheaf", flag.ContinueOnError)
	global.Usage = func() { fmt.Fprint(os.Stderr, usage) }
	dataDir := global.String("data", envOr("SHEAF_DATA", "./data"), "data directory")
	themesDir := global.String("themes", envOr("SHEAF_THEMES", "./themes"), "themes directory")
	if err := global.Parse(args); err != nil {
		return err
	}
	rest := global.Args()
	if len(rest) == 0 {
		fmt.Fprint(os.Stderr, usage)
		return nil
	}
	if rest[0] == "schema" {
		return printJSON(content.Types())
	}

	// Backups and restores work on the files; they must not run migrations
	// on, or create, the data they are about to copy.
	switch rest[0] {
	case "backup":
		return cmdBackup(context.Background(), *dataDir, *themesDir, rest[1:])
	case "restore":
		return cmdRestore(*dataDir, rest[1:])
	}

	reg, err := tenant.Open(*dataDir, *themesDir)
	if err != nil {
		return err
	}
	defer reg.Close()
	ctx := context.Background()

	switch rest[0] {
	case "serve":
		return cmdServe(reg, rest[1:])
	case "site":
		return cmdSite(ctx, reg, rest[1:])
	case "seed":
		st, err := siteArg(reg, rest[1:])
		if err != nil {
			return err
		}
		if err := seed.Demo(ctx, st.Store); err != nil {
			return err
		}
		fmt.Println("seeded", st.Name)
		return nil
	case "entry":
		return cmdEntry(ctx, reg, rest[1:])
	case "caddy":
		return cmdCaddy(reg, rest[1:])
	case "import":
		return cmdImport(ctx, reg, rest[1:])
	case "user":
		return cmdUser(ctx, reg, rest[1:])
	case "token":
		return cmdToken(ctx, reg, rest[1:])
	case "rollback":
		return cmdRollback(ctx, reg, rest[1:])
	case "report":
		return cmdReport(ctx, reg, rest[1:])
	case "shop":
		return cmdShop(ctx, reg, rest[1:])
	case "cutover":
		return cmdCutover(ctx, reg, rest[1:])
	case "help", "-h", "--help":
		fmt.Print(usage)
		return nil
	}
	return fmt.Errorf("unknown command %q (run sheaf help)", rest[0])
}

func cmdServe(reg *tenant.Registry, args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	addr := fs.String("addr", envOr("SHEAF_ADDR", "127.0.0.1:8080"), "listen address")
	dev := fs.Bool("dev", false, "development mode: URLs use the request host")
	noCache := fs.Bool("no-cache", false, "disable the page cache")
	cacheMB := fs.Int("cache-mb", 64, "page cache size in MB (all sites)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	srv := &web.Server{Reg: reg, Dev: *dev, Log: logger}
	if !*noCache {
		srv.Cache = cache.New(int64(*cacheMB) << 20)
	}
	adm, err := admin.New(reg, srv, *dev, logger)
	if err != nil {
		return err
	}
	srv.Admin = adm
	srv.OnComment = adm.CommentHook
	srv.OnContact = adm.ContactHook
	if srv.PreviewKey, err = adm.Auth.ServerKey(context.Background(), "preview"); err != nil {
		return err
	}
	srv.API = api.New(reg, adm.Auth, srv, *dev, logger)
	hs := &http.Server{
		Addr:              *addr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    64 << 10,
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go scheduler(ctx, reg, srv, logger)
	errc := make(chan error, 1)
	go func() { errc <- hs.ListenAndServe() }()
	var names []string
	for _, s := range reg.Sites() {
		names = append(names, s.Name+"="+strings.Join(s.Domains, ","))
	}
	logger.Info("listening", "addr", *addr, "dev", *dev, "sites", names)
	select {
	case err := <-errc:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
	}
	logger.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return hs.Shutdown(shutdownCtx)
}

func cmdSite(ctx context.Context, reg *tenant.Registry, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: sheaf site add|list|theme|settings")
	}
	switch args[0] {
	case "add":
		if len(args) < 2 {
			return fmt.Errorf("usage: sheaf site add NAME --domain example.com")
		}
		fs := flag.NewFlagSet("site add", flag.ContinueOnError)
		var domains stringList
		fs.Var(&domains, "domain", "domain (repeatable; first is primary)")
		themeName := fs.String("theme", "article", "theme")
		title := fs.String("title", "", "site title")
		if err := fs.Parse(args[2:]); err != nil {
			return err
		}
		s, err := reg.AddSite(ctx, args[1], *title, *themeName, domains)
		if err != nil {
			return err
		}
		fmt.Printf("added %s (%s), theme %s\n", s.Name, strings.Join(s.Domains, ", "), s.Theme().Name)
		return nil
	case "list":
		tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "NAME\tTHEME\tTITLE\tDOMAINS")
		for _, s := range reg.Sites() {
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", s.Name, s.Theme().Name, s.Store.Settings().Title, strings.Join(s.Domains, ", "))
		}
		return tw.Flush()
	case "theme":
		if len(args) != 3 {
			return fmt.Errorf("usage: sheaf site theme NAME THEME")
		}
		if err := reg.SetTheme(ctx, args[1], args[2]); err != nil {
			return err
		}
		fmt.Printf("%s now uses theme %s\n", args[1], args[2])
		return nil
	case "settings":
		st, err := siteArg(reg, args[1:])
		if err != nil {
			return err
		}
		fs := flag.NewFlagSet("site settings", flag.ContinueOnError)
		patch := fs.String("json", "", "JSON object merged into the settings")
		if err := fs.Parse(args[2:]); err != nil {
			return err
		}
		set := st.Store.Settings()
		if *patch != "" {
			dec := json.NewDecoder(strings.NewReader(*patch))
			dec.DisallowUnknownFields()
			if err := dec.Decode(&set); err != nil {
				return fmt.Errorf("settings JSON: %w", err)
			}
			if err := st.Store.SaveSettings(ctx, set, "cli"); err != nil {
				return err
			}
		}
		return printJSON(st.Store.Settings())
	}
	return fmt.Errorf("unknown site command %q", args[0])
}

func cmdEntry(ctx context.Context, reg *tenant.Registry, args []string) error {
	if len(args) < 2 {
		return fmt.Errorf("usage: sheaf entry list|get|create|apply|revisions NAME ...")
	}
	st, err := siteArg(reg, args[1:])
	if err != nil {
		return err
	}
	store := st.Store
	switch args[0] {
	case "list":
		fs := flag.NewFlagSet("entry list", flag.ContinueOnError)
		typ := fs.String("type", "post", "post, page or landing (comma-separated)")
		status := fs.String("status", "published", "status")
		if err := fs.Parse(args[2:]); err != nil {
			return err
		}
		entries, total, err := store.ListEntries(ctx, site.ListQuery{Types: strings.Split(*typ, ","), Status: *status, Limit: 1000})
		if err != nil {
			return err
		}
		tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "ID\tVER\tTYPE\tSTATUS\tPATH\tTITLE")
		for _, e := range entries {
			fmt.Fprintf(tw, "%d\t%d\t%s\t%s\t%s\t%s\n", e.ID, e.Version, e.Type, e.Status, store.Permalink(e), e.Title)
		}
		tw.Flush()
		fmt.Printf("%d total\n", total)
		return nil
	case "get":
		if len(args) < 3 {
			return fmt.Errorf("usage: sheaf entry get NAME SLUG")
		}
		fs := flag.NewFlagSet("entry get", flag.ContinueOnError)
		format := fs.String("format", "json", "json, md or html")
		if err := fs.Parse(args[3:]); err != nil {
			return err
		}
		e, err := store.GetEntryBySlug(ctx, args[2])
		if err != nil {
			return err
		}
		switch *format {
		case "md":
			fmt.Print(content.Markdown(e.Doc))
		case "html":
			fmt.Print(e.HTML)
		default:
			return printJSON(e)
		}
		return nil
	case "create":
		fs := flag.NewFlagSet("entry create", flag.ContinueOnError)
		file := fs.String("file", "", "JSON file: {type, title, slug, status, categories, tags, doc}")
		actor := fs.String("actor", "cli", "actor recorded in the audit log")
		if err := fs.Parse(args[2:]); err != nil {
			return err
		}
		var in struct {
			Type, Title, Slug, Status, Excerpt, Author string
			Categories, Tags                           []string
			Doc                                        json.RawMessage
			SEO                                        site.SEO
		}
		if err := readJSON(*file, &in); err != nil {
			return err
		}
		ne := site.NewEntry{Type: in.Type, Title: in.Title, Slug: in.Slug, Status: in.Status, Excerpt: in.Excerpt,
			Author: in.Author, Categories: in.Categories, Tags: in.Tags, SEO: in.SEO}
		if len(in.Doc) > 0 {
			d, err := content.ParseDoc(in.Doc)
			if err != nil {
				return err
			}
			ne.Doc = d
		}
		e, err := store.CreateEntry(ctx, ne, *actor, "")
		if err != nil {
			return explain(err)
		}
		fmt.Printf("created entry %d at %s (version %d)\n", e.ID, store.Permalink(e), e.Version)
		return nil
	case "apply":
		if len(args) < 3 {
			return fmt.Errorf("usage: sheaf entry apply NAME ID --base VERSION --ops ops.json")
		}
		id, err := strconv.ParseInt(args[2], 10, 64)
		if err != nil {
			return fmt.Errorf("ID must be a number")
		}
		fs := flag.NewFlagSet("entry apply", flag.ContinueOnError)
		base := fs.Int("base", 0, "base version")
		opsFile := fs.String("ops", "", "JSON file with an array of ops")
		actor := fs.String("actor", "cli", "actor recorded in the audit log")
		reason := fs.String("reason", "", "why the change was made")
		if err := fs.Parse(args[3:]); err != nil {
			return err
		}
		var ops []content.Op
		if err := readJSON(*opsFile, &ops); err != nil {
			return err
		}
		e, err := store.ApplyOps(ctx, id, *base, ops, *actor, *reason)
		if err != nil {
			return explain(err)
		}
		fmt.Printf("entry %d is now at version %d (%s)\n", e.ID, e.Version, store.Permalink(e))
		return nil
	case "revisions":
		if len(args) < 3 {
			return fmt.Errorf("usage: sheaf entry revisions NAME ID")
		}
		id, err := strconv.ParseInt(args[2], 10, 64)
		if err != nil {
			return fmt.Errorf("ID must be a number")
		}
		revs, err := store.Revisions(ctx, id)
		if err != nil {
			return err
		}
		return printJSON(revs)
	}
	return fmt.Errorf("unknown entry command %q", args[0])
}

func cmdCaddy(reg *tenant.Registry, args []string) error {
	if len(args) == 0 || args[0] != "sync" {
		return fmt.Errorf("usage: sheaf caddy sync")
	}
	fs := flag.NewFlagSet("caddy sync", flag.ContinueOnError)
	upstream := fs.String("upstream", "127.0.0.1:8080", "address of the sheaf process")
	email := fs.String("email", "", "ACME account email")
	out := fs.String("out", "", "write to this file instead of stdout")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	var sites []caddy.Site
	for _, s := range reg.Sites() {
		sites = append(sites, caddy.Site{Name: s.Name, Domains: s.Domains})
	}
	cf := caddy.Generate(sites, *upstream, *email)
	if *out == "" {
		fmt.Print(cf)
		return nil
	}
	return os.WriteFile(*out, []byte(cf), 0o644)
}

func siteArg(reg *tenant.Registry, args []string) (*tenant.Site, error) {
	if len(args) == 0 {
		return nil, fmt.Errorf("site NAME is required")
	}
	s := reg.Site(args[0])
	if s == nil {
		return nil, fmt.Errorf("unknown site %q (see sheaf site list)", args[0])
	}
	return s, nil
}

// explain prints validation and conflict details in full.
func explain(err error) error {
	var ve *content.ValidationError
	var ce *site.ConflictError
	switch {
	case errors.As(err, &ve):
		for _, fe := range ve.Errors {
			fmt.Fprintln(os.Stderr, "  "+fe.String())
		}
		return fmt.Errorf("validation failed (%d problems)", len(ve.Errors))
	case errors.As(err, &ce):
		return fmt.Errorf("%w; re-read the entry and retry with --base %d", err, ce.Current)
	}
	return err
}

func readJSON(path string, v any) error {
	if path == "" {
		return fmt.Errorf("a JSON file is required")
	}
	var data []byte
	var err error
	if path == "-" {
		data, err = io.ReadAll(os.Stdin)
	} else {
		data, err = os.ReadFile(path)
	}
	if err != nil {
		return err
	}
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

func printJSON(v any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

type stringList []string

func (s *stringList) String() string     { return strings.Join(*s, ",") }
func (s *stringList) Set(v string) error { *s = append(*s, v); return nil }
