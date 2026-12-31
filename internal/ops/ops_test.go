package ops_test

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/marto-karanja/sheaf-cms/internal/ops"
	"github.com/marto-karanja/sheaf-cms/internal/seed"
	"github.com/marto-karanja/sheaf-cms/internal/tenant"
)

func themes() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(file), "..", "..", "themes")
}

// liveData builds a data directory with two sites, left open (as a running
// server would have it) so backups prove they work on live databases.
func liveData(t *testing.T) (string, *tenant.Registry) {
	t.Helper()
	dir := t.TempDir()
	reg, err := tenant.Open(dir, themes())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	ctx := context.Background()
	for i, name := range []string{"alpha", "beta"} {
		st, err := reg.AddSite(ctx, name, strings.ToUpper(name), []string{"article", "magazine"}[i], []string{name + ".test"})
		if err != nil {
			t.Fatal(err)
		}
		if err := seed.Demo(ctx, st.Store); err != nil {
			t.Fatal(err)
		}
		up := filepath.Join(st.Dir, "uploads", "2026", "01")
		_ = os.MkdirAll(up, 0o755)
		_ = os.WriteFile(filepath.Join(up, "pic.jpg"), []byte("jpeg-bytes-"+name), 0o644)
	}
	return dir, reg
}

func TestBackupRestoreVerify(t *testing.T) {
	data, reg := liveData(t)
	dest := t.TempDir()
	ctx := context.Background()
	m, dir, err := ops.Backup(ctx, data, dest, ops.BackupOptions{Media: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Sites) != 2 || m.Sites["alpha"].Published == 0 {
		t.Fatalf("manifest: %+v", m.Sites)
	}
	if m.Media == nil || m.Media.Files != 2 || m.Media.Copied != 2 {
		t.Fatalf("media: %+v", m.Media)
	}
	// A second run copies nothing new.
	m2, _, err := ops.Backup(ctx, data, dest, ops.BackupOptions{Media: true, Now: time.Now().Add(2 * time.Second)})
	if err != nil || m2.Media.Copied != 0 {
		t.Fatalf("incremental: %v %+v", err, m2.Media)
	}

	// The server keeps writing after the backup; the backup does not change.
	alpha := reg.Site("alpha")
	before := alpha.Store.StatusCounts(ctx)["published"]

	rep, err := ops.Verify(ctx, dir, themes())
	if err != nil || !rep.OK {
		t.Fatalf("verify: %v %+v", err, rep)
	}
	if len(rep.Sites) != 2 || rep.Sites[0].HomeBytes < 500 || rep.Sites[0].Restored.Published != before {
		t.Fatalf("verify report: %+v", rep.Sites)
	}

	// Restore into a fresh directory, with media.
	fresh := t.TempDir()
	if err := ops.Restore(dir, fresh, false, filepath.Join(dest, "media")); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(fresh, "sites", "beta", "uploads", "2026", "01", "pic.jpg")); err != nil || string(b) != "jpeg-bytes-beta" {
		t.Fatalf("media not restored: %v %q", err, b)
	}
	r2, err := tenant.Open(fresh, themes())
	if err != nil {
		t.Fatal(err)
	}
	if got := r2.Site("alpha").Store.StatusCounts(ctx)["published"]; got != before {
		t.Errorf("restored %d published, want %d", got, before)
	}
	r2.Close()
	// Restoring over existing data needs --force and keeps the old files.
	if err := ops.Restore(dir, fresh, false, ""); err == nil {
		t.Error("restore over existing data without force")
	}
	if err := ops.Restore(dir, fresh, true, ""); err != nil {
		t.Fatal(err)
	}
	if m, _ := filepath.Glob(filepath.Join(fresh, "pre-restore-*", "control.db")); len(m) != 1 {
		t.Errorf("old data not moved aside: %v", m)
	}
}

func TestDamagedBackupIsRefused(t *testing.T) {
	data, _ := liveData(t)
	dest := t.TempDir()
	ctx := context.Background()
	_, dir, err := ops.Backup(ctx, data, dest, ops.BackupOptions{})
	if err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(dir, "sites", "alpha", "site.db")
	b, _ := os.ReadFile(f)
	b[len(b)/2] ^= 0xff
	_ = os.WriteFile(f, b, 0o644)
	if _, err := ops.ReadManifest(dir); err == nil || !strings.Contains(err.Error(), "damaged") {
		t.Fatalf("damage not detected: %v", err)
	}
	rep, _ := ops.Verify(ctx, dir, themes())
	if rep.OK || rep.Error == "" {
		t.Fatalf("verify passed a damaged backup: %+v", rep)
	}
	if err := ops.Restore(dir, t.TempDir(), false, ""); err == nil {
		t.Fatal("restored a damaged backup")
	}
}

func TestPrune(t *testing.T) {
	dest := t.TempDir()
	// Daily backups for 70 days from 2026-01-01.
	start := time.Date(2026, 1, 1, 3, 0, 0, 0, time.UTC)
	for i := 0; i < 70; i++ {
		d := filepath.Join(dest, start.AddDate(0, 0, i).Format("20060102T150405Z"))
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.MkdirAll(filepath.Join(dest, "media"), 0o755) // not a backup: left alone
	removed, err := ops.Prune(dest, 30, 12)
	if err != nil {
		t.Fatal(err)
	}
	left, _ := ops.List(dest)
	// 30 newest (days 40..69) + first of Jan (day 0) + first of Feb (day 31)
	// + first of Mar (day 59 is in the newest 30 already).
	if len(left) != 32 {
		t.Fatalf("kept %d: %v", len(left), left)
	}
	if len(removed) != 38 {
		t.Errorf("removed %d", len(removed))
	}
	if left[0] != "20260101T030000Z" || left[1] != "20260201T030000Z" {
		t.Errorf("monthly firsts missing: %v", left[:3])
	}
	if _, err := os.Stat(filepath.Join(dest, "media")); err != nil {
		t.Error("media folder was removed")
	}
}

func TestReport(t *testing.T) {
	data, reg := liveData(t)
	ctx := context.Background()
	st := reg.Site("alpha")
	for i := 0; i < 30; i++ {
		st.Store.NoteNotFound("/old-wp-path/")
	}
	st.Store.NoteNotFound("/rare/")
	dest := t.TempDir()
	if _, _, err := ops.Backup(ctx, data, dest, ops.BackupOptions{}); err != nil {
		t.Fatal(err)
	}
	rep, err := ops.BuildReport(ctx, reg, dest, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	txt := rep.Text()
	for _, want := range []string{"alpha (alpha.test)", "beta (beta.test)", "/old-wp-path/", "Last backup:", "missing URLs are being hit often"} {
		if !strings.Contains(txt, want) {
			t.Errorf("report lacks %q:\n%s", want, txt)
		}
	}
	// A stale backup is flagged.
	rep, _ = ops.BuildReport(ctx, reg, dest, time.Now().Add(72*time.Hour))
	if !strings.Contains(rep.Text(), "old") {
		t.Errorf("stale backup not flagged:\n%s", rep.Text())
	}
	empty := t.TempDir()
	rep, _ = ops.BuildReport(ctx, reg, empty, time.Now())
	if !strings.Contains(rep.Text(), "no backup found") {
		t.Errorf("missing backup not flagged:\n%s", rep.Text())
	}
}
