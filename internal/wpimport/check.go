package wpimport

import (
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// URLResult is the outcome of requesting one old URL on the new site.
type URLResult struct {
	Path   string   `json:"path"`
	Status int      `json:"status"`          // first response
	Chain  []string `json:"chain,omitempty"` // redirect targets followed
	Final  int      `json:"final"`           // status after following redirects
	OK     bool     `json:"ok"`
}

// CheckURLs requests each path from h as host and follows redirects that
// stay on the site. A path passes when it answers 200 directly or after
// 301/308 redirects.
func CheckURLs(h http.Handler, host string, paths []string) []URLResult {
	out := make([]URLResult, 0, len(paths))
	for _, p := range paths {
		r := URLResult{Path: p}
		cur := p
		for hop := 0; hop < 6; hop++ {
			req := httptest.NewRequest(http.MethodGet, "http://"+host+cur, nil)
			req.Host = host
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if hop == 0 {
				r.Status = rec.Code
			}
			r.Final = rec.Code
			if rec.Code < 300 || rec.Code >= 400 {
				break
			}
			loc := rec.Header().Get("Location")
			u, err := url.Parse(loc)
			if err != nil || (u.Host != "" && !strings.EqualFold(strings.TrimPrefix(u.Host, "www."), strings.TrimPrefix(host, "www."))) {
				r.Chain = append(r.Chain, loc) // leaves the site: stop here
				break
			}
			next := u.EscapedPath()
			if u.RawQuery != "" {
				next += "?" + u.RawQuery
			}
			r.Chain = append(r.Chain, next)
			if next == cur {
				break
			}
			cur = next
		}
		permanentOnly := r.Status == http.StatusOK || r.Status == http.StatusMovedPermanently || r.Status == http.StatusPermanentRedirect
		r.OK = permanentOnly && r.Final == http.StatusOK
		out = append(out, r)
	}
	return out
}

// skipUpload lists files never copied from a WordPress uploads folder.
func skipUpload(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".php", ".phtml", ".phar", ".sh", ".py", ".pl", ".cgi", ".ini", ".log", ".htaccess":
		return true
	}
	base := strings.ToLower(filepath.Base(name))
	return base == ".htaccess" || base == "index.php" || strings.HasPrefix(base, ".")
}

// CopyUploads copies a WordPress uploads folder into dst, skipping scripts
// and files that are already there with the same size and time.
func CopyUploads(src, dst string) (copied, skipped int, err error) {
	err = filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		if d.IsDir() {
			// Caches and plugin working folders are not content.
			if rel != "." && (strings.HasPrefix(d.Name(), ".") || d.Name() == "cache" || d.Name() == "rank-math" ||
				d.Name() == "wc-logs" || d.Name() == "woocommerce_uploads" || d.Name() == "elementor") {
				return filepath.SkipDir
			}
			return os.MkdirAll(filepath.Join(dst, rel), 0o755)
		}
		if skipUpload(d.Name()) || !d.Type().IsRegular() {
			skipped++
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if ti, err := os.Stat(target); err == nil && ti.Size() == info.Size() && ti.ModTime().Equal(info.ModTime()) {
			return nil
		}
		if err := copyFile(p, target, info); err != nil {
			return fmt.Errorf("copy %s: %w", rel, err)
		}
		copied++
		return nil
	})
	return copied, skipped, err
}

func copyFile(src, dst string, info fs.FileInfo) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dst + ".tmp"
	out, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		return err
	}
	return os.Chtimes(dst, info.ModTime(), info.ModTime())
}
