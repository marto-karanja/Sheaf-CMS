// Package ops holds the operational tools: backups, restores, the weekly
// restore test and the daily report.
package ops

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"github.com/marto-karanja/sheaf-cms/internal/tenant"
	"github.com/marto-karanja/sheaf-cms/internal/web"
)

// Manifest describes one backup folder.
type Manifest struct {
	Version   int                  `json:"version"`
	CreatedAt time.Time            `json:"created_at"`
	Files     []FileInfo           `json:"files"`
	Sites     map[string]SiteStats `json:"sites"`
	Media     *MediaInfo           `json:"media,omitempty"`
}

// FileInfo is one backed-up file.
type FileInfo struct {
	Path   string `json:"path"` // relative to the backup folder
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
}

// SiteStats are counts taken when the backup ran; the restore test compares
// the restored copy against them.
type SiteStats struct {
	Published int `json:"published"`
	Entries   int `json:"entries"`
	Comments  int `json:"comments"`
}

// MediaInfo describes the media mirror next to the backups.
type MediaInfo struct {
	Files  int   `json:"files"`
	Bytes  int64 `json:"bytes"`
	Copied int   `json:"copied"` // new or changed this run
}

// BackupOptions tunes Backup.
type BackupOptions struct {
	Media       bool // also mirror uploads (incrementally) into <dest>/media/<site>
	KeepDaily   int  // newest backups kept (0 = keep all)
	KeepMonthly int  // plus the first backup of each of this many past months
	Now         time.Time
}

var stampRe = regexp.MustCompile(`^\d{8}T\d{6}Z$`)

// Backup writes a consistent copy of every database (VACUUM INTO, safe while
// the server runs) to a new folder under dest.
func Backup(ctx context.Context, dataDir, dest string, opt BackupOptions) (*Manifest, string, error) {
	now := opt.Now
	if now.IsZero() {
		now = time.Now()
	}
	now = now.UTC()
	stamp := now.Format("20060102T150405Z")
	final := filepath.Join(dest, stamp)
	tmp := final + ".partial"
	if err := os.RemoveAll(tmp); err != nil {
		return nil, "", err
	}
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		return nil, "", err
	}
	m := &Manifest{Version: 1, CreatedAt: now, Sites: map[string]SiteStats{}}

	add := func(rel string) error {
		fi, sum, err := fileInfo(filepath.Join(tmp, rel))
		if err != nil {
			return err
		}
		m.Files = append(m.Files, FileInfo{Path: filepath.ToSlash(rel), Bytes: fi, SHA256: sum})
		return nil
	}
	if err := snapshot(ctx, filepath.Join(dataDir, "control.db"), filepath.Join(tmp, "control.db")); err != nil {
		return nil, "", fmt.Errorf("control.db: %w", err)
	}
	if err := add("control.db"); err != nil {
		return nil, "", err
	}
	siteDirs, err := os.ReadDir(filepath.Join(dataDir, "sites"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, "", err
	}
	for _, d := range siteDirs {
		if !d.IsDir() {
			continue
		}
		name := d.Name()
		src := filepath.Join(dataDir, "sites", name, "site.db")
		if _, err := os.Stat(src); err != nil {
			continue
		}
		rel := filepath.Join("sites", name, "site.db")
		if err := os.MkdirAll(filepath.Join(tmp, "sites", name), 0o755); err != nil {
			return nil, "", err
		}
		if err := snapshot(ctx, src, filepath.Join(tmp, rel)); err != nil {
			return nil, "", fmt.Errorf("site %s: %w", name, err)
		}
		if err := add(rel); err != nil {
			return nil, "", err
		}
		stats, err := siteStats(ctx, filepath.Join(tmp, rel))
		if err != nil {
			return nil, "", fmt.Errorf("site %s: %w", name, err)
		}
		m.Sites[name] = stats
		// Small files that are not in the database: theme overrides, reports.
		for _, extra := range []string{"theme", "import-report.json"} {
			from := filepath.Join(dataDir, "sites", name, extra)
			if _, err := os.Stat(from); err != nil {
				continue
			}
			if err := copyTree(from, filepath.Join(tmp, "sites", name, extra)); err != nil {
				return nil, "", err
			}
		}
		_ = filepath.WalkDir(filepath.Join(tmp, "sites", name), func(p string, e fs.DirEntry, err error) error {
			if err == nil && !e.IsDir() && filepath.Base(p) != "site.db" {
				rel, _ := filepath.Rel(tmp, p)
				_ = add(rel)
			}
			return nil
		})
	}
	if opt.Media {
		info, err := mirrorMedia(dataDir, filepath.Join(dest, "media"))
		if err != nil {
			return nil, "", err
		}
		m.Media = info
	}
	sort.Slice(m.Files, func(i, j int) bool { return m.Files[i].Path < m.Files[j].Path })
	b, _ := json.MarshalIndent(m, "", "  ")
	if err := os.WriteFile(filepath.Join(tmp, "manifest.json"), b, 0o644); err != nil {
		return nil, "", err
	}
	if err := os.RemoveAll(final); err != nil {
		return nil, "", err
	}
	if err := os.Rename(tmp, final); err != nil {
		return nil, "", err
	}
	if opt.KeepDaily > 0 {
		if _, err := Prune(dest, opt.KeepDaily, opt.KeepMonthly); err != nil {
			return m, final, err
		}
	}
	return m, final, nil
}

// snapshot copies a live SQLite database with VACUUM INTO and checks it.
func snapshot(ctx context.Context, src, dst string) error {
	db, err := sql.Open("sqlite", filepath.ToSlash(src)+"?_pragma=busy_timeout(15000)")
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	_ = os.Remove(dst)
	if _, err := db.ExecContext(ctx, "VACUUM INTO '"+strings.ReplaceAll(filepath.ToSlash(dst), "'", "''")+"'"); err != nil {
		return err
	}
	return integrity(ctx, dst)
}

func integrity(ctx context.Context, path string) error {
	db, err := sql.Open("sqlite", filepath.ToSlash(path)+"?_pragma=busy_timeout(5000)")
	if err != nil {
		return err
	}
	defer db.Close()
	var res string
	if err := db.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&res); err != nil {
		return err
	}
	if res != "ok" {
		return fmt.Errorf("integrity check failed: %s", res)
	}
	return nil
}

func siteStats(ctx context.Context, path string) (SiteStats, error) {
	db, err := sql.Open("sqlite", filepath.ToSlash(path)+"?_pragma=busy_timeout(5000)")
	if err != nil {
		return SiteStats{}, err
	}
	defer db.Close()
	var s SiteStats
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(status = 'published'), 0) FROM entries`).Scan(&s.Entries, &s.Published); err != nil {
		return s, err
	}
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM comments`).Scan(&s.Comments); err != nil {
		return s, err
	}
	return s, nil
}

func fileInfo(path string) (int64, string, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, "", err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	return n, hex.EncodeToString(h.Sum(nil)), err
}

func copyTree(from, to string) error {
	return filepath.WalkDir(from, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(from, p)
		target := filepath.Join(to, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if !d.Type().IsRegular() {
			return nil
		}
		return copyFile(p, target)
	})
}

func copyFile(from, to string) error {
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		return err
	}
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(to)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	if st, err := os.Stat(from); err == nil {
		_ = os.Chtimes(to, st.ModTime(), st.ModTime())
	}
	return nil
}

// mirrorMedia copies new and changed upload files into dest/<site>/ (files
// match when size and modification time match). Nothing is deleted: a media
// file removed by mistake can still be recovered from the mirror.
func mirrorMedia(dataDir, dest string) (*MediaInfo, error) {
	info := &MediaInfo{}
	sites, err := os.ReadDir(filepath.Join(dataDir, "sites"))
	if err != nil {
		return info, nil
	}
	for _, s := range sites {
		root := filepath.Join(dataDir, "sites", s.Name(), "uploads")
		if _, err := os.Stat(root); err != nil {
			continue
		}
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !d.Type().IsRegular() {
				return err
			}
			rel, _ := filepath.Rel(root, p)
			to := filepath.Join(dest, s.Name(), rel)
			st, err := d.Info()
			if err != nil {
				return err
			}
			info.Files++
			info.Bytes += st.Size()
			if ts, err := os.Stat(to); err == nil && ts.Size() == st.Size() && ts.ModTime().Equal(st.ModTime()) {
				return nil
			}
			info.Copied++
			return copyFile(p, to)
		})
		if err != nil {
			return nil, err
		}
	}
	return info, nil
}

// List returns the backup folders under dest, oldest first.
func List(dest string) ([]string, error) {
	entries, err := os.ReadDir(dest)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() && stampRe.MatchString(e.Name()) {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out, nil
}

// Prune keeps the newest daily backups plus the first backup of each of the
// last monthly months, and removes the rest. It returns what it removed.
func Prune(dest string, daily, monthly int) ([]string, error) {
	all, err := List(dest)
	if err != nil {
		return nil, err
	}
	keep := map[string]bool{}
	for i := len(all) - 1; i >= 0 && len(all)-i <= daily; i-- {
		keep[all[i]] = true
	}
	months := map[string]string{} // yyyymm -> first backup of that month
	for _, s := range all {
		if _, ok := months[s[:6]]; !ok {
			months[s[:6]] = s
		}
	}
	keys := make([]string, 0, len(months))
	for k := range months {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for i := len(keys) - 1; i >= 0 && len(keys)-i <= monthly; i-- {
		keep[months[keys[i]]] = true
	}
	var removed []string
	for _, s := range all {
		if !keep[s] {
			if err := os.RemoveAll(filepath.Join(dest, s)); err != nil {
				return removed, err
			}
			removed = append(removed, s)
		}
	}
	return removed, nil
}

// ReadManifest loads and checks a backup folder: every file must match its
// recorded checksum.
func ReadManifest(dir string) (*Manifest, error) {
	b, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		return nil, fmt.Errorf("not a backup folder: %w", err)
	}
	var m Manifest
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("manifest.json: %w", err)
	}
	for _, f := range m.Files {
		n, sum, err := fileInfo(filepath.Join(dir, filepath.FromSlash(f.Path)))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", f.Path, err)
		}
		if n != f.Bytes || sum != f.SHA256 {
			return nil, fmt.Errorf("%s does not match its checksum; the backup is damaged", f.Path)
		}
	}
	return &m, nil
}

// Restore copies a backup into dataDir. It refuses to touch a data directory
// that already has databases unless force is set, in which case the current
// files are moved to <dataDir>/pre-restore-<time>/ first. mediaDir (optional)
// is the media mirror to copy back.
func Restore(backupDir, dataDir string, force bool, mediaDir string) error {
	m, err := ReadManifest(backupDir)
	if err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(dataDir, "control.db")); err == nil {
		if !force {
			return fmt.Errorf("%s already holds a Sheaf database; use --force to move it aside and restore", dataDir)
		}
		aside := filepath.Join(dataDir, "pre-restore-"+time.Now().UTC().Format("20060102T150405Z"))
		if err := os.MkdirAll(aside, 0o755); err != nil {
			return err
		}
		for _, name := range []string{"control.db", "control.db-wal", "control.db-shm", "sites"} {
			if err := os.Rename(filepath.Join(dataDir, name), filepath.Join(aside, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
	}
	for _, f := range m.Files {
		if err := copyFile(filepath.Join(backupDir, filepath.FromSlash(f.Path)), filepath.Join(dataDir, filepath.FromSlash(f.Path))); err != nil {
			return err
		}
	}
	if mediaDir != "" {
		for name := range m.Sites {
			from := filepath.Join(mediaDir, name)
			if _, err := os.Stat(from); err == nil {
				if err := copyTree(from, filepath.Join(dataDir, "sites", name, "uploads")); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// SiteCheck is one site's result in a restore test.
type SiteCheck struct {
	Site      string    `json:"site"`
	OK        bool      `json:"ok"`
	Problems  []string  `json:"problems,omitempty"`
	Expected  SiteStats `json:"expected"`
	Restored  SiteStats `json:"restored"`
	HomeBytes int       `json:"home_bytes"`
}

// VerifyReport is the result of a restore test.
type VerifyReport struct {
	Backup string      `json:"backup"`
	OK     bool        `json:"ok"`
	Sites  []SiteCheck `json:"sites"`
	Error  string      `json:"error,omitempty"`
}

// Verify restores a backup into a scratch folder, opens it the way the
// server does (migrations included), compares counts with the manifest and
// renders each site's home page.
func Verify(ctx context.Context, backupDir, themesDir string) (*VerifyReport, error) {
	rep := &VerifyReport{Backup: backupDir}
	scratch, err := os.MkdirTemp("", "sheaf-restore-test-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(scratch)
	fail := func(err error) (*VerifyReport, error) {
		rep.Error = err.Error()
		return rep, nil
	}
	m, err := ReadManifest(backupDir)
	if err != nil {
		return fail(err)
	}
	if err := Restore(backupDir, scratch, false, ""); err != nil {
		return fail(err)
	}
	reg, err := tenant.Open(scratch, themesDir)
	if err != nil {
		return fail(fmt.Errorf("the restored data does not open: %w", err))
	}
	defer reg.Close()
	h := (&web.Server{Reg: reg, Dev: true}).Handler()
	rep.OK = true
	for _, st := range reg.Sites() {
		c := SiteCheck{Site: st.Name, OK: true, Expected: m.Sites[st.Name]}
		counts := st.Store.StatusCounts(ctx)
		c.Restored.Published = counts["published"]
		for _, n := range counts {
			c.Restored.Entries += n
		}
		for _, n := range st.Store.CommentCounts(ctx) {
			c.Restored.Comments += n
		}
		if c.Restored.Published != c.Expected.Published {
			c.Problems = append(c.Problems, fmt.Sprintf("published entries: backup says %d, restored %d", c.Expected.Published, c.Restored.Published))
		}
		if c.Restored.Comments != c.Expected.Comments {
			c.Problems = append(c.Problems, fmt.Sprintf("comments: backup says %d, restored %d", c.Expected.Comments, c.Restored.Comments))
		}
		host := st.PrimaryDomain
		if host == "" {
			host = "localhost"
		}
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Host = host
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		c.HomeBytes = rec.Body.Len()
		if rec.Code != http.StatusOK || c.HomeBytes < 200 {
			c.Problems = append(c.Problems, fmt.Sprintf("home page answered %d with %d bytes", rec.Code, c.HomeBytes))
		}
		c.OK = len(c.Problems) == 0
		rep.OK = rep.OK && c.OK
		rep.Sites = append(rep.Sites, c)
	}
	if len(rep.Sites) != len(m.Sites) {
		rep.OK = false
		rep.Error = fmt.Sprintf("backup has %d sites, restored data has %d", len(m.Sites), len(rep.Sites))
	}
	return rep, nil
}
