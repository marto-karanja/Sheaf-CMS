package ops

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/marto-karanja/sheaf-cms/internal/site"
	"github.com/marto-karanja/sheaf-cms/internal/tenant"
)

// SiteReport is one site's line in the daily summary.
type SiteReport struct {
	Site               string             `json:"site"`
	Domain             string             `json:"domain"`
	Published          int                `json:"published"`
	Drafts             int                `json:"drafts"`
	InReview           int                `json:"in_review"`
	Scheduled          int                `json:"scheduled"`
	CommentsPending    int                `json:"comments_pending"`
	SuggestionsPending int                `json:"suggestions_pending"`
	Missing404         []site.NotFoundHit `json:"missing_404"`
	Spike404           []site.NotFoundHit `json:"spike_404,omitempty"`
	DatabaseBytes      int64              `json:"database_bytes"`
	UploadsBytes       int64              `json:"uploads_bytes"`
}

// Report is the daily summary across sites.
type Report struct {
	At         time.Time    `json:"at"`
	Sites      []SiteReport `json:"sites"`
	LastBackup string       `json:"last_backup,omitempty"`
	BackupAge  string       `json:"backup_age,omitempty"`
	Warnings   []string     `json:"warnings,omitempty"`
}

// BuildReport gathers the summary. backupDir (optional) is checked for a
// recent backup. A 404 counts as a spike when it was seen in the last day
// and has at least spikeHits hits.
func BuildReport(ctx context.Context, reg *tenant.Registry, backupDir string, now time.Time) (*Report, error) {
	const spikeHits = 20
	rep := &Report{At: now.UTC()}
	for _, st := range reg.Sites() {
		_ = st.Store.FlushNotFound(ctx)
		counts := st.Store.StatusCounts(ctx)
		sr := SiteReport{Site: st.Name, Domain: st.PrimaryDomain, Published: counts["published"], Drafts: counts["draft"],
			InReview: counts["in_review"], Scheduled: counts["scheduled"], SuggestionsPending: st.Store.CountSuggestions(ctx)}
		sr.CommentsPending = st.Store.CommentCounts(ctx)["pending"]
		top, err := st.Store.TopNotFound(ctx, 10)
		if err != nil {
			return nil, err
		}
		sr.Missing404 = top
		for _, h := range top {
			if h.Hits >= spikeHits && now.Sub(h.LastSeen) < 24*time.Hour {
				sr.Spike404 = append(sr.Spike404, h)
			}
		}
		if fi, err := os.Stat(filepath.Join(st.Dir, "site.db")); err == nil {
			sr.DatabaseBytes = fi.Size()
		}
		sr.UploadsBytes = dirSize(filepath.Join(st.Dir, "uploads"))
		if sr.CommentsPending > 0 {
			rep.Warnings = append(rep.Warnings, fmt.Sprintf("%s: %d comments are waiting for moderation", st.Name, sr.CommentsPending))
		}
		if len(sr.Spike404) > 0 {
			rep.Warnings = append(rep.Warnings, fmt.Sprintf("%s: %d missing URLs are being hit often (top: %s, %d hits)", st.Name, len(sr.Spike404), sr.Spike404[0].Path, sr.Spike404[0].Hits))
		}
		rep.Sites = append(rep.Sites, sr)
	}
	if backupDir != "" {
		list, err := List(backupDir)
		switch {
		case err != nil || len(list) == 0:
			rep.Warnings = append(rep.Warnings, "no backup found in "+backupDir)
		default:
			last := list[len(list)-1]
			rep.LastBackup = last
			if t, err := time.Parse("20060102T150405Z", last); err == nil {
				age := now.Sub(t)
				rep.BackupAge = age.Round(time.Minute).String()
				if age > 30*time.Hour {
					rep.Warnings = append(rep.Warnings, fmt.Sprintf("the last backup is %s old", age.Round(time.Hour)))
				}
			}
		}
	}
	return rep, nil
}

func dirSize(root string) int64 {
	var n int64
	_ = filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if fi, err := d.Info(); err == nil {
				n += fi.Size()
			}
		}
		return nil
	})
	return n
}

// Text renders the report for a terminal or an email body.
func (r *Report) Text() string {
	var b strings.Builder
	fmt.Fprintf(&b, "Sheaf daily summary, %s\n\n", r.At.Format("2006-01-02 15:04 UTC"))
	if len(r.Warnings) == 0 {
		b.WriteString("Nothing needs attention.\n\n")
	} else {
		b.WriteString("Needs attention:\n")
		for _, w := range r.Warnings {
			fmt.Fprintf(&b, "  - %s\n", w)
		}
		b.WriteString("\n")
	}
	for _, s := range r.Sites {
		fmt.Fprintf(&b, "%s (%s)\n", s.Site, s.Domain)
		fmt.Fprintf(&b, "  entries: %d published, %d drafts, %d in review, %d scheduled\n", s.Published, s.Drafts, s.InReview, s.Scheduled)
		fmt.Fprintf(&b, "  waiting: %d comments, %d suggestions\n", s.CommentsPending, s.SuggestionsPending)
		fmt.Fprintf(&b, "  size: database %s, uploads %s\n", human(s.DatabaseBytes), human(s.UploadsBytes))
		if len(s.Missing404) > 0 {
			sort.SliceStable(s.Missing404, func(i, j int) bool { return s.Missing404[i].Hits > s.Missing404[j].Hits })
			b.WriteString("  most requested missing URLs (no redirect yet):\n")
			for i, h := range s.Missing404 {
				if i == 5 {
					break
				}
				fmt.Fprintf(&b, "    %5d  %s\n", h.Hits, h.Path)
			}
		}
		b.WriteString("\n")
	}
	if r.LastBackup != "" {
		fmt.Fprintf(&b, "Last backup: %s (%s ago)\n", r.LastBackup, r.BackupAge)
	}
	return b.String()
}

func human(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.0f KB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}
