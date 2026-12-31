package main

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/marto-karanja/sheaf-cms/internal/tenant"
	"github.com/marto-karanja/sheaf-cms/internal/web"
	"github.com/marto-karanja/sheaf-cms/internal/wpimport"
)

const importUsage = `Usage:
  sheaf import exporter > exporter.php
      Print the read-only exporter. Run it on the WordPress host:
        wp eval-file exporter.php > bundle.json     (or: wp eval-file - < exporter.php)
  sheaf import wp NAME --bundle bundle.json [--uploads DIR] [--redirect-page SLUG=/path/] [--dry-run] [--report FILE]
      Import a bundle into site NAME. --uploads copies a local copy of
      wp-content/uploads into the site. Safe to re-run: unchanged posts are skipped.
  sheaf import check NAME [--report FILE | --urls FILE] [--no-media] [--out FILE]
      Request every old URL from the new site and list any that do not end in 200.
`

func cmdImport(ctx context.Context, reg *tenant.Registry, args []string) error {
	if len(args) == 0 {
		fmt.Print(importUsage)
		return nil
	}
	switch args[0] {
	case "exporter":
		fmt.Print(wpimport.ExporterPHP)
		return nil
	case "wp":
		return cmdImportWP(ctx, reg, args[1:])
	case "check":
		return cmdImportCheck(reg, args[1:])
	}
	return fmt.Errorf("unknown import command %q\n%s", args[0], importUsage)
}

func cmdImportWP(ctx context.Context, reg *tenant.Registry, args []string) error {
	st, err := siteArg(reg, args)
	if err != nil {
		return err
	}
	fs := flag.NewFlagSet("import wp", flag.ContinueOnError)
	bundlePath := fs.String("bundle", "", "exporter output")
	uploads := fs.String("uploads", "", "local copy of wp-content/uploads to copy into the site")
	dry := fs.Bool("dry-run", false, "convert and report without storing anything")
	reportPath := fs.String("report", "", "write the JSON report here (default <site>/import-report.json)")
	var pageRedirects stringList
	fs.Var(&pageRedirects, "redirect-page", "skip a page and redirect it: SLUG=/path/ (repeatable)")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if *bundlePath == "" {
		return fmt.Errorf("--bundle is required")
	}
	b, err := wpimport.Load(*bundlePath)
	if err != nil {
		return err
	}
	opt := wpimport.Options{DryRun: *dry, Shop: st.Shop, PageRedirects: map[string]string{},
		Log: func(f string, a ...any) { fmt.Fprintf(os.Stderr, f+"\n", a...) }}
	for _, pr := range pageRedirects {
		slug, to, ok := strings.Cut(pr, "=")
		if !ok || !strings.HasPrefix(to, "/") {
			return fmt.Errorf("--redirect-page wants SLUG=/path/, got %q", pr)
		}
		opt.PageRedirects[slug] = to
	}
	dst := filepath.Join(st.Dir, "uploads")
	if *uploads != "" {
		if *dry {
			fmt.Fprintln(os.Stderr, "dry run: uploads not copied")
		} else {
			copied, skipped, err := wpimport.CopyUploads(*uploads, dst)
			if err != nil {
				return err
			}
			fmt.Fprintf(os.Stderr, "uploads: %d copied, %d skipped (scripts and hidden files)\n", copied, skipped)
		}
	}
	if _, err := os.Stat(dst); err == nil {
		opt.UploadsDir = dst
	}
	rep, runErr := wpimport.Run(ctx, b, st.Store, opt)
	if rep != nil {
		if *reportPath == "" {
			*reportPath = filepath.Join(st.Dir, "import-report.json")
		}
		data, _ := json.MarshalIndent(rep, "", "  ")
		if err := os.WriteFile(*reportPath, data, 0o644); err != nil {
			return err
		}
		printImportSummary(rep, *reportPath)
	}
	return runErr
}

func printImportSummary(rep *wpimport.Report, path string) {
	keys := make([]string, 0, len(rep.Entries))
	for k := range rep.Entries {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s %d", k, rep.Entries[k]))
	}
	fmt.Printf("entries:    %s\n", strings.Join(parts, ", "))
	fmt.Printf("terms:      %d\nmedia:      %d (%d files missing locally)\nredirects:  %d\n", rep.Terms, rep.Media, len(rep.MediaMissing), rep.Redirects)
	fmt.Printf("menus:      %s\n", strings.Join(rep.Menus, "; "))
	if len(rep.JSONLDDropped) > 0 {
		fmt.Printf("JSON-LD:    removed %v (the renderer emits these)\n", rep.JSONLDDropped)
	}
	if len(rep.Unsupported) > 0 {
		fmt.Printf("unsupported blocks: %v\n", rep.Unsupported)
	}
	if rep.Comments > 0 {
		fmt.Printf("comments:   %d\n", rep.Comments)
	}
	for _, s := range rep.Skipped {
		fmt.Printf("skipped:    %s\n", s)
	}
	fmt.Printf("posts with notes: %d\n", len(rep.Posts))
	for _, e := range rep.Errors {
		fmt.Printf("problem:    %s\n", e)
	}
	fmt.Printf("old URLs:   %d\nreport:     %s\n", len(rep.OldURLs), path)
}

func cmdImportCheck(reg *tenant.Registry, args []string) error {
	st, err := siteArg(reg, args)
	if err != nil {
		return err
	}
	fs := flag.NewFlagSet("import check", flag.ContinueOnError)
	reportPath := fs.String("report", "", "import report with the old URLs (default <site>/import-report.json)")
	urlsPath := fs.String("urls", "", "file with one URL or path per line, instead of the report")
	noMedia := fs.Bool("no-media", false, "skip /wp-content/uploads/ URLs")
	outPath := fs.String("out", "", "write every result as JSON here")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	var paths []string
	if *urlsPath != "" {
		f, err := os.Open(*urlsPath)
		if err != nil {
			return err
		}
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			if i := strings.Index(line, "://"); i >= 0 {
				line = line[i+3:]
				if j := strings.IndexByte(line, '/'); j >= 0 {
					line = line[j:]
				} else {
					line = "/"
				}
			}
			paths = append(paths, line)
		}
		f.Close()
	} else {
		if *reportPath == "" {
			*reportPath = filepath.Join(st.Dir, "import-report.json")
		}
		data, err := os.ReadFile(*reportPath)
		if err != nil {
			return err
		}
		var rep wpimport.Report
		if err := json.Unmarshal(data, &rep); err != nil {
			return err
		}
		paths = rep.OldURLs
	}
	if *noMedia {
		var keep []string
		for _, p := range paths {
			if !strings.HasPrefix(p, web.UploadsPrefix) {
				keep = append(keep, p)
			}
		}
		paths = keep
	}
	if st.PrimaryDomain == "" {
		return fmt.Errorf("site %s has no domain", st.Name)
	}
	srv := &web.Server{Reg: reg}
	results := wpimport.CheckURLs(srv.Handler(), st.PrimaryDomain, paths)
	counts := map[string]int{}
	var bad []wpimport.URLResult
	for _, r := range results {
		switch {
		case !r.OK:
			counts["failed"]++
			bad = append(bad, r)
		case r.Status == 200:
			counts["200"]++
		default:
			counts["301 -> 200"]++
		}
	}
	if *outPath != "" {
		data, _ := json.MarshalIndent(results, "", "  ")
		if err := os.WriteFile(*outPath, data, 0o644); err != nil {
			return err
		}
	}
	fmt.Printf("checked %d old URLs on %s: %d answer 200, %d redirect to a 200, %d fail\n",
		len(results), st.PrimaryDomain, counts["200"], counts["301 -> 200"], counts["failed"])
	for i, r := range bad {
		if i == 40 {
			fmt.Printf("  ... and %d more\n", len(bad)-40)
			break
		}
		fmt.Printf("  %d -> %d  %s  %s\n", r.Status, r.Final, r.Path, strings.Join(r.Chain, " -> "))
	}
	if len(bad) > 0 {
		return fmt.Errorf("%d old URLs do not answer 200 or 301 to a 200", len(bad))
	}
	return nil
}
