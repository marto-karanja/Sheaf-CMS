package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/marto-karanja/sheaf-cms/internal/cutover"
	"github.com/marto-karanja/sheaf-cms/internal/ops"
	"github.com/marto-karanja/sheaf-cms/internal/site"
	"github.com/marto-karanja/sheaf-cms/internal/tenant"
)

// cmdBackup runs before the registry opens: a backup only reads the files.
func cmdBackup(ctx context.Context, dataDir, themesDir string, args []string) error {
	if len(args) > 0 && args[0] == "verify" {
		return cmdBackupVerify(ctx, themesDir, args[1:])
	}
	if len(args) > 0 && args[0] == "list" {
		if len(args) < 2 {
			return fmt.Errorf("usage: sheaf backup list DIR")
		}
		list, err := ops.List(args[1])
		if err != nil {
			return err
		}
		for _, s := range list {
			fmt.Println(s)
		}
		return nil
	}
	fs := flag.NewFlagSet("backup", flag.ContinueOnError)
	to := fs.String("to", "", "folder that holds the backups (a new dated folder is added)")
	media := fs.Bool("media", false, "also mirror uploads into <to>/media (incremental)")
	keep := fs.Int("keep", 30, "daily backups to keep (0 = keep all)")
	keepMonthly := fs.Int("keep-monthly", 12, "first backup of this many past months kept as well")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *to == "" {
		return fmt.Errorf("usage: sheaf backup --to DIR [--media] [--keep 30] [--keep-monthly 12]\n       sheaf backup verify DIR [STAMP]\n       sheaf backup list DIR")
	}
	m, dir, err := ops.Backup(ctx, dataDir, *to, ops.BackupOptions{Media: *media, KeepDaily: *keep, KeepMonthly: *keepMonthly})
	if err != nil {
		return err
	}
	var total int64
	for _, f := range m.Files {
		total += f.Bytes
	}
	fmt.Printf("backup written to %s (%d files, %.1f MB, %d sites)\n", dir, len(m.Files), float64(total)/(1<<20), len(m.Sites))
	if m.Media != nil {
		fmt.Printf("media mirror: %d files, %.1f MB, %d copied this run\n", m.Media.Files, float64(m.Media.Bytes)/(1<<20), m.Media.Copied)
	}
	return nil
}

func cmdBackupVerify(ctx context.Context, themesDir string, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: sheaf backup verify DIR [STAMP]")
	}
	dir := args[0]
	stamp := ""
	if len(args) > 1 {
		stamp = args[1]
	} else {
		list, err := ops.List(dir)
		if err != nil || len(list) == 0 {
			return fmt.Errorf("no backups in %s", dir)
		}
		stamp = list[len(list)-1]
	}
	rep, err := ops.Verify(ctx, filepath.Join(dir, stamp), themesDir)
	if err != nil {
		return err
	}
	fmt.Printf("restore test of %s\n", stamp)
	if rep.Error != "" {
		fmt.Println("  problem:", rep.Error)
	}
	for _, s := range rep.Sites {
		state := "ok"
		if !s.OK {
			state = "FAILED"
		}
		fmt.Printf("  %-16s %s  %d published, %d comments, home page %d bytes\n", s.Site, state, s.Restored.Published, s.Restored.Comments, s.HomeBytes)
		for _, p := range s.Problems {
			fmt.Println("      -", p)
		}
	}
	if !rep.OK {
		return fmt.Errorf("the restore test failed")
	}
	fmt.Println("restore test passed")
	return nil
}

func cmdRestore(dataDir string, args []string) error {
	fs := flag.NewFlagSet("restore", flag.ContinueOnError)
	from := fs.String("from", "", "a backup folder (DIR/STAMP)")
	media := fs.String("media-from", "", "media mirror folder to copy back (DIR/media)")
	force := fs.Bool("force", false, "move the current data aside and restore over it")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *from == "" {
		return fmt.Errorf("usage: sheaf restore --from DIR/STAMP [--media-from DIR/media] [--force]")
	}
	if err := ops.Restore(*from, dataDir, *force, *media); err != nil {
		return err
	}
	fmt.Println("restored", *from, "into", dataDir)
	return nil
}

func cmdReport(ctx context.Context, reg *tenant.Registry, args []string) error {
	fs := flag.NewFlagSet("report", flag.ContinueOnError)
	backups := fs.String("backups", "", "backup folder, to check the last backup's age")
	asJSON := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	rep, err := ops.BuildReport(ctx, reg, *backups, time.Now())
	if err != nil {
		return err
	}
	if *asJSON {
		return printJSON(rep)
	}
	fmt.Print(rep.Text())
	return nil
}

func cmdCutover(ctx context.Context, reg *tenant.Registry, args []string) error {
	if len(args) < 2 {
		return fmt.Errorf("usage: sheaf cutover vhost SITE --upstream 127.0.0.1:8740\n       sheaf cutover check SITE --old https://example.com --new http://127.0.0.1:8740 [--new-host example.com] [--sample 60|--all] [--delay 300ms]")
	}
	st := reg.Site(args[1])
	if st == nil {
		return fmt.Errorf("unknown site %q", args[1])
	}
	switch args[0] {
	case "vhost":
		fs := flag.NewFlagSet("cutover vhost", flag.ContinueOnError)
		upstream := fs.String("upstream", "127.0.0.1:8740", "where sheaf listens")
		if err := fs.Parse(args[2:]); err != nil {
			return err
		}
		plan, err := cutover.NginxVhost(st.Name, st.Domains, *upstream)
		if err != nil {
			return err
		}
		fmt.Printf("# New nginx vhost for %s: /etc/nginx/sites-available/%s\n%s\n%s", st.Name, st.PrimaryDomain, plan.Vhost, plan.Steps)
		return nil
	case "check":
		return cmdCutoverCheck(ctx, st, args[2:])
	}
	return fmt.Errorf("unknown cutover command %q", args[0])
}

func cmdCutoverCheck(ctx context.Context, st *tenant.Site, args []string) error {
	fs := flag.NewFlagSet("cutover check", flag.ContinueOnError)
	old := fs.String("old", "", "the WordPress site, e.g. https://futboltrivia.site")
	newBase := fs.String("new", "", "Sheaf, e.g. http://127.0.0.1:8740")
	newHost := fs.String("new-host", "", "Host header to send to Sheaf (the site's domain)")
	sample := fs.Int("sample", 60, "pages to compare (spread over the whole site)")
	all := fs.Bool("all", false, "compare every published page")
	delay := fs.Duration("delay", 300*time.Millisecond, "pause between requests, to go easy on the live site")
	conc := fs.Int("concurrency", 3, "parallel pages")
	asJSON := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *old == "" || *newBase == "" {
		return fmt.Errorf("--old and --new are required")
	}
	paths, err := samplePaths(ctx, st, *sample, *all)
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "comparing %d pages (%s vs %s)\n", len(paths), *old, *newBase)
	results := cutover.Compare(ctx, cutover.Options{
		Old: cutover.Target{Base: *old}, New: cutover.Target{Base: *newBase, Host: *newHost},
		Paths: paths, Concurrency: *conc, Delay: *delay,
	})
	sum := cutover.Summarize(results)
	if *asJSON {
		if err := printJSON(map[string]any{"summary": sum, "results": results}); err != nil {
			return err
		}
	} else {
		tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		for _, r := range results {
			for _, d := range r.Diffs {
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s -> %s\n", strings.ToUpper(string(d.Severity)), r.Path, d.Field, clip(d.Old), clip(d.New))
			}
		}
		tw.Flush()
		fmt.Printf("\n%d pages: %d identical on every checked field, %d with warnings, %d with hard differences\n",
			sum.Pages, sum.Identical, sum.WithWarnings, sum.WithHard)
		for k, n := range sum.ByField {
			fmt.Printf("  %-28s %d\n", k, n)
		}
	}
	if sum.WithHard > 0 {
		return fmt.Errorf("%d pages differ in ways that can change rankings", sum.WithHard)
	}
	return nil
}

func clip(s string) string {
	if len(s) > 70 {
		return s[:67] + "..."
	}
	if s == "" {
		return "(none)"
	}
	return s
}

// samplePaths picks the home page, every static page, the busiest category
// archives and posts spread evenly over the site's history.
func samplePaths(ctx context.Context, st *tenant.Site, n int, all bool) ([]string, error) {
	seen := map[string]bool{}
	var out []string
	add := func(p string) {
		if p != "" && !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	add("/")
	pages, _, err := st.Store.ListEntries(ctx, site.ListQuery{Types: []string{"page", "landing"}, Limit: 200})
	if err != nil {
		return nil, err
	}
	for _, e := range pages {
		add(st.Store.Permalink(e))
	}
	terms, err := st.Store.ListTerms(ctx, "category")
	if err != nil {
		return nil, err
	}
	for i, t := range terms {
		if i >= 8 {
			break
		}
		add("/category/" + t.Slug + "/")
	}
	posts, _, err := st.Store.ListEntries(ctx, site.ListQuery{Limit: 100000})
	if err != nil {
		return nil, err
	}
	if all || n >= len(posts) {
		for _, e := range posts {
			add(st.Store.Permalink(e))
		}
		return out, nil
	}
	for i := 0; i < n; i++ {
		add(st.Store.Permalink(posts[i*len(posts)/n]))
	}
	return out, nil
}
