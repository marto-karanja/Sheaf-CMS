// Package web serves the public sites: routing, page rendering, caching and
// SEO endpoints (sitemap, robots.txt, feeds, llms.txt, Markdown copies).
package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/marto-karanja/sheaf-cms/internal/cache"
	"github.com/marto-karanja/sheaf-cms/internal/shop"
	"github.com/marto-karanja/sheaf-cms/internal/site"
	"github.com/marto-karanja/sheaf-cms/internal/tenant"
)

// Server serves every site in the registry.
type Server struct {
	Reg   *tenant.Registry
	Cache *cache.Cache // nil disables the page cache
	// Dev uses the request's scheme and host for absolute URLs instead of
	// https://<primary domain>, so sites work on localhost.
	Dev bool
	Log *slog.Logger
	// Admin serves /admin/ on every site host (nil: no admin).
	Admin http.Handler
	// OnComment is called after a visitor comment is stored (notifications).
	OnComment func(st *tenant.Site, c *site.Comment)
	// OnContact is called after a contact form message is stored.
	OnContact func(st *tenant.Site, m *site.ContactMessage)
	// API serves /api/ and /mcp on every site host (nil: no agent API).
	API http.Handler
	// PreviewKey signs preview links (empty: previews are refused).
	PreviewKey []byte

	metOnce sync.Once
	metrics *metrics
}

// Handler returns the HTTP handler.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		fmt.Fprintln(w, "ok")
	})
	mux.HandleFunc("GET /readyz", s.serveReady)
	mux.HandleFunc("GET /metrics", s.serveMetrics)
	if s.Admin != nil {
		mux.Handle("/admin/", s.Admin)
		mux.Handle("/admin", http.RedirectHandler("/admin/", http.StatusMovedPermanently))
		// Old WordPress admin URLs lead to the new admin.
		mux.Handle("/wp-admin/", http.RedirectHandler("/admin/", http.StatusFound))
		mux.Handle("/wp-login.php", http.RedirectHandler("/admin/login", http.StatusFound))
	}
	if s.API != nil {
		mux.Handle("/api/", s.API)
		mux.Handle("/mcp", s.API)
	}
	mux.HandleFunc("POST "+CommentPath, s.postComment)
	mux.HandleFunc("POST "+ContactPath, s.postContact)
	mux.HandleFunc(shop.NotifyPath+"{provider}", s.shopNotify)
	mux.HandleFunc("POST /_shop/cart/add", s.cartAdd)
	mux.HandleFunc("POST /_shop/cart/update", s.cartUpdate)
	mux.HandleFunc("/cart/", s.shopCart)
	mux.HandleFunc("/checkout/", s.shopCheckout)
	mux.HandleFunc("GET /order/{token}/", s.shopOrder)
	mux.HandleFunc("GET "+shop.StatusPath+"{token}/", s.shopStatus)
	mux.HandleFunc("/", s.serveSite)
	return s.instrument(s.recoverer(mux))
}

func (s *Server) recoverer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if v := recover(); v != nil {
				s.log().Error("panic", "path", r.URL.Path, "host", r.Host, "err", v)
				http.Error(w, "Internal Server Error", http.StatusInternalServerError)
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func (s *Server) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}

// response is a rendered result before it is written.
type response struct {
	status      int
	body        []byte
	contentType string
	location    string
	cacheable   bool
}

func (s *Server) serveSite(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	st, err := s.Reg.ForHost(r.Host)
	if err != nil {
		http.Error(w, "Unknown site", http.StatusNotFound)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/_assets/") {
		s.serveAsset(w, r, st)
		return
	}
	if strings.HasPrefix(r.URL.Path, UploadsPrefix) {
		s.serveUpload(w, r, st)
		return
	}
	if strings.HasPrefix(r.URL.Path, PreviewPath) {
		s.servePreview(w, r, st)
		return
	}
	// Bare-domain canonical host: www.example.com -> example.com when only
	// the bare domain is registered.
	if !s.Dev && st.PrimaryDomain != "" && tenant.NormalizeHost(r.Host) != st.PrimaryDomain && !hasDomain(st, tenant.NormalizeHost(r.Host)) {
		http.Redirect(w, r, "https://"+st.PrimaryDomain+r.URL.RequestURI(), http.StatusMovedPermanently)
		return
	}

	ctx := r.Context()
	base := s.baseURL(r, st)
	if strings.HasPrefix(r.URL.Path, "/shop/") && st.Store.Settings().ShopEnabled {
		if q := r.URL.Query(); strings.TrimSpace(q.Get("q")) != "" || (q.Get("sort") != "" && shop.ValidSort(q.Get("sort"))) {
			s.serveShopQuery(w, r, st, base)
			return
		}
	}
	gen := st.Generation(ctx)
	key := st.Name + "|" + base + "|" + r.URL.Path
	if s.Cache != nil {
		if it, ok := s.Cache.Get(key, gen); ok {
			s.met().hits.Add(1)
			if it.Status == http.StatusNotFound {
				st.Store.NoteNotFound(r.URL.Path)
			}
			s.write(w, r, it, "HIT")
			return
		}
	}

	start := time.Now()
	s.met().misses.Add(1)
	res, err := s.route(ctx, st, base, r.URL.Path)
	if err != nil {
		s.log().Error("render failed", "site", st.Name, "path", r.URL.Path, "err", err)
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		return
	}
	if res.status == http.StatusNotFound {
		st.Store.NoteNotFound(r.URL.Path)
	}
	it := &cache.Item{Status: res.status, Body: res.body, ContentType: res.contentType, Location: res.location, Gen: gen}
	if len(res.body) > 0 {
		sum := sha256.Sum256(res.body)
		it.ETag = `"` + hex.EncodeToString(sum[:8]) + `"`
	}
	if s.Cache != nil && res.cacheable {
		s.Cache.Put(key, it)
	}
	s.met().render(time.Since(start))
	w.Header().Set("Server-Timing", "render;dur="+strconv.FormatFloat(float64(time.Since(start).Microseconds())/1000, 'f', 2, 64))
	s.write(w, r, it, "MISS")
}

func hasDomain(st *tenant.Site, host string) bool {
	for _, d := range st.Domains {
		if d == host {
			return true
		}
	}
	return false
}

func (s *Server) baseURL(r *http.Request, st *tenant.Site) string {
	if !s.Dev && st.PrimaryDomain != "" {
		return "https://" + st.PrimaryDomain
	}
	scheme := "http"
	if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

func (s *Server) write(w http.ResponseWriter, r *http.Request, it *cache.Item, cacheState string) {
	h := w.Header()
	h.Set("X-Cache", cacheState)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
	h.Set("X-Frame-Options", "SAMEORIGIN")
	if it.Location != "" {
		h.Set("Location", it.Location)
		h.Set("Cache-Control", "public, max-age=3600")
		w.WriteHeader(it.Status)
		return
	}
	if it.ContentType != "" {
		h.Set("Content-Type", it.ContentType)
	}
	if it.Status == http.StatusOK {
		h.Set("Cache-Control", "public, max-age=60, stale-while-revalidate=600")
		if it.ETag != "" {
			h.Set("ETag", it.ETag)
			if match := r.Header.Get("If-None-Match"); match != "" && match == it.ETag {
				w.WriteHeader(http.StatusNotModified)
				return
			}
		}
	} else {
		h.Set("Cache-Control", "no-store")
	}
	h.Set("Content-Length", strconv.Itoa(len(it.Body)))
	w.WriteHeader(it.Status)
	if r.Method != http.MethodHead {
		w.Write(it.Body)
	}
}

// UploadsPrefix is the URL path of a site's uploads folder. It matches
// WordPress, so imported image URLs and files keep working unchanged.
const UploadsPrefix = "/wp-content/uploads/"

// blockedUploadExt are file types never served from uploads, even if an
// import copied them (WordPress sites sometimes have PHP dropped in uploads).
var blockedUploadExt = map[string]bool{".php": true, ".phtml": true, ".phar": true, ".htaccess": true,
	".sh": true, ".py": true, ".pl": true, ".cgi": true, ".ini": true, "": true}

func (s *Server) serveUpload(w http.ResponseWriter, r *http.Request, st *tenant.Site) {
	rel := strings.TrimPrefix(r.URL.Path, UploadsPrefix)
	if rel == "" || strings.HasSuffix(rel, "/") || strings.Contains(rel, "..") || strings.ContainsAny(rel, "\\\x00") ||
		blockedUploadExt[strings.ToLower(filepath.Ext(rel))] {
		http.NotFound(w, r)
		return
	}
	p := filepath.Join(st.Dir, "uploads", filepath.FromSlash(rel))
	fi, err := os.Stat(p)
	if err != nil || fi.IsDir() {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "public, max-age=2592000")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	http.ServeFile(w, r, p)
}

func (s *Server) serveAsset(w http.ResponseWriter, r *http.Request, st *tenant.Site) {
	// /_assets/<hash>/<path>: the hash only busts caches; any hash is served.
	rest := strings.TrimPrefix(r.URL.Path, "/_assets/")
	_, rel, ok := strings.Cut(rest, "/")
	if !ok {
		http.NotFound(w, r)
		return
	}
	p := st.Theme().AssetPath(rel)
	if p == "" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	http.ServeFile(w, r, p)
}

// route maps a path to a page.
func (s *Server) route(ctx context.Context, st *tenant.Site, base, path string) (*response, error) {
	switch path {
	case "/robots.txt":
		return s.robots(st, base), nil
	case "/sitemap.xml":
		return s.sitemap(ctx, st, base)
	case "/llms.txt":
		return s.llms(ctx, st, base)
	case "/feed/", "/feed":
		return s.feed(ctx, st, base)
	case "/comments/feed/":
		return s.commentFeed(ctx, st, base, nil)
	}

	if rd, err := st.Store.LookupRedirect(ctx, path); err == nil {
		if rd.Code == http.StatusGone {
			return s.notFound(ctx, st, base, http.StatusGone)
		}
		return redirect(rd.To, rd.Code), nil
	} else if !errors.Is(err, site.ErrNotFound) {
		return nil, err
	}

	set := st.Store.Settings()
	if set.ShopEnabled && strings.HasPrefix(path, "/shop/") {
		if res, err := s.shopListing(ctx, st, base, path, nil); res != nil || err != nil {
			return res, err
		}
	}
	if path == "/" {
		if set.FrontPage != "" {
			return s.single(ctx, st, base, "/", set.FrontPage, 1)
		}
		return s.home(ctx, st, base, "/", 1)
	}
	if strings.HasSuffix(path, ".md") {
		return s.markdown(ctx, st, base, path)
	}
	if !strings.HasSuffix(path, "/") {
		last := path[strings.LastIndexByte(path, '/')+1:]
		if !strings.Contains(last, ".") {
			return redirect(path+"/", http.StatusMovedPermanently), nil
		}
		return s.notFound(ctx, st, base, http.StatusNotFound)
	}

	segs := strings.Split(strings.Trim(path, "/"), "/")
	page := 1
	cpage := 1
	if n := len(segs); n >= 2 && strings.HasPrefix(segs[n-1], "comment-page-") {
		p, err := strconv.Atoi(strings.TrimPrefix(segs[n-1], "comment-page-"))
		if err != nil || p < 1 {
			return s.notFound(ctx, st, base, http.StatusNotFound)
		}
		if p == 1 {
			return redirect("/"+strings.Join(segs[:n-1], "/")+"/", http.StatusMovedPermanently), nil
		}
		cpage, segs = p, segs[:n-1]
	}
	if n := len(segs); n >= 2 && segs[n-1] == "feed" && segs[0] != "category" && segs[0] != "tag" {
		e, err := st.Store.GetEntryBySlug(ctx, segs[n-2])
		if err != nil || e.Status != "published" {
			return s.notFound(ctx, st, base, http.StatusNotFound)
		}
		return s.commentFeed(ctx, st, base, e)
	}
	if n := len(segs); n >= 2 && segs[n-2] == "page" {
		p, err := strconv.Atoi(segs[n-1])
		if err != nil || p < 1 {
			return s.notFound(ctx, st, base, http.StatusNotFound)
		}
		if p == 1 {
			return redirect("/"+strings.Join(segs[:n-2], "/")+trailing(n-2), http.StatusMovedPermanently), nil
		}
		page, segs = p, segs[:n-2]
	}
	switch {
	case len(segs) == 0 || (len(segs) == 1 && segs[0] == ""):
		if set.FrontPage != "" {
			return s.notFound(ctx, st, base, http.StatusNotFound)
		}
		return s.home(ctx, st, base, "/", page)
	case set.FrontPage != "" && set.PostsPage != "" && len(segs) == 1 && segs[0] == set.PostsPage:
		return s.home(ctx, st, base, "/"+set.PostsPage+"/", page)
	case segs[0] == "category" && len(segs) >= 2:
		return s.archive(ctx, st, base, "category", segs[len(segs)-1], page)
	case segs[0] == "tag" && len(segs) == 2:
		return s.archive(ctx, st, base, "tag", segs[1], page)
	}
	if page != 1 {
		return s.notFound(ctx, st, base, http.StatusNotFound)
	}
	if cpage != 1 {
		path = "/" + strings.Join(segs, "/") + "/"
	}
	return s.single(ctx, st, base, path, segs[len(segs)-1], cpage)
}

func trailing(n int) string {
	if n == 0 {
		return ""
	}
	return "/"
}

func redirect(to string, code int) *response {
	return &response{status: code, location: to, cacheable: true}
}

// shopNotify receives a payment provider's callback for the site the request
// is addressed to. The provider proves who it is; the shop checks the rest.
func (s *Server) shopNotify(w http.ResponseWriter, r *http.Request) {
	st, err := s.Reg.ForHost(r.Host)
	if err != nil {
		http.Error(w, "Unknown site", http.StatusNotFound)
		return
	}
	st.Shop.ServeNotify(w, r, r.PathValue("provider"))
}

// shopStatus serves a customer's order status as JSON.
func (s *Server) shopStatus(w http.ResponseWriter, r *http.Request) {
	st, err := s.Reg.ForHost(r.Host)
	if err != nil {
		http.Error(w, "Unknown site", http.StatusNotFound)
		return
	}
	st.Shop.ServeOrderStatus(w, r)
}
