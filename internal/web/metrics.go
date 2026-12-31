package web

import (
	"fmt"
	"net"
	"net/http"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// metrics are cheap in-process counters, exposed in Prometheus text format at
// /metrics for requests that come straight from the same machine.
type metrics struct {
	mu       sync.Mutex
	requests map[reqKey]*atomic.Int64
	buckets  [len(latencyBuckets) + 1]atomic.Int64 // page renders, cumulative on output
	sumMicro atomic.Int64
	count    atomic.Int64
	hits     atomic.Int64
	misses   atomic.Int64
	started  time.Time
}

type reqKey struct{ site, kind, class string }

// Upper bounds in milliseconds for the render-time histogram.
var latencyBuckets = [...]float64{1, 2.5, 5, 10, 25, 50, 100, 250, 1000}

func newMetrics() *metrics {
	return &metrics{requests: map[reqKey]*atomic.Int64{}, started: time.Now()}
}

func (m *metrics) request(site, kind string, status int) {
	k := reqKey{site, kind, fmt.Sprintf("%dxx", status/100)}
	m.mu.Lock()
	c := m.requests[k]
	if c == nil {
		c = new(atomic.Int64)
		m.requests[k] = c
	}
	m.mu.Unlock()
	c.Add(1)
}

func (m *metrics) render(d time.Duration) {
	ms := float64(d.Microseconds()) / 1000
	i := 0
	for i < len(latencyBuckets) && ms > latencyBuckets[i] {
		i++
	}
	m.buckets[i].Add(1)
	m.sumMicro.Add(d.Microseconds())
	m.count.Add(1)
}

// statusWriter records the status code a handler wrote.
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func requestKind(path string) string {
	switch {
	case strings.HasPrefix(path, "/admin"):
		return "admin"
	case strings.HasPrefix(path, "/api/"), path == "/mcp":
		return "api"
	case strings.HasPrefix(path, "/_assets/"), strings.HasPrefix(path, UploadsPrefix):
		return "static"
	case path == "/healthz" || path == "/readyz" || path == "/metrics":
		return "ops"
	}
	return "page"
}

// instrument counts every request by site, kind and status class.
func (s *Server) instrument(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sw := &statusWriter{ResponseWriter: w}
		next.ServeHTTP(sw, r)
		if sw.status == 0 {
			sw.status = http.StatusOK
		}
		site := "-"
		if st, err := s.Reg.ForHost(r.Host); err == nil {
			site = st.Name
		}
		s.met().request(site, requestKind(r.URL.Path), sw.status)
	})
}

func (s *Server) met() *metrics {
	s.metOnce.Do(func() { s.metrics = newMetrics() })
	return s.metrics
}

// localOnly accepts a request that reached this process without passing a
// proxy: a loopback peer and none of the headers proxies add.
func localOnly(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return false
	}
	for _, h := range []string{"X-Forwarded-For", "X-Real-IP", "CF-Connecting-IP", "Forwarded", "X-Forwarded-Host"} {
		if r.Header.Get(h) != "" {
			return false
		}
	}
	return true
}

func (s *Server) serveMetrics(w http.ResponseWriter, r *http.Request) {
	if !localOnly(r) {
		http.NotFound(w, r)
		return
	}
	m := s.met()
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	var b strings.Builder
	b.WriteString("# HELP sheaf_requests_total Requests by site, kind and status class.\n# TYPE sheaf_requests_total counter\n")
	m.mu.Lock()
	keys := make([]reqKey, 0, len(m.requests))
	for k := range m.requests {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := keys[i], keys[j]
		return a.site+a.kind+a.class < b.site+b.kind+b.class
	})
	for _, k := range keys {
		fmt.Fprintf(&b, "sheaf_requests_total{site=%q,kind=%q,status=%q} %d\n", k.site, k.kind, k.class, m.requests[k].Load())
	}
	m.mu.Unlock()
	b.WriteString("# HELP sheaf_render_seconds Time to render a page that was not in the cache.\n# TYPE sheaf_render_seconds histogram\n")
	var cum int64
	for i, le := range latencyBuckets {
		cum += m.buckets[i].Load()
		fmt.Fprintf(&b, "sheaf_render_seconds_bucket{le=\"%g\"} %d\n", le/1000, cum)
	}
	cum += m.buckets[len(latencyBuckets)].Load()
	fmt.Fprintf(&b, "sheaf_render_seconds_bucket{le=\"+Inf\"} %d\nsheaf_render_seconds_sum %g\nsheaf_render_seconds_count %d\n",
		cum, float64(m.sumMicro.Load())/1e6, m.count.Load())
	b.WriteString("# HELP sheaf_cache_requests_total Page cache lookups.\n# TYPE sheaf_cache_requests_total counter\n")
	fmt.Fprintf(&b, "sheaf_cache_requests_total{result=\"hit\"} %d\nsheaf_cache_requests_total{result=\"miss\"} %d\n", m.hits.Load(), m.misses.Load())
	if s.Cache != nil {
		n, bytes, _, _ := s.Cache.Stats()
		fmt.Fprintf(&b, "# HELP sheaf_cache_bytes Bytes held by the page cache.\n# TYPE sheaf_cache_bytes gauge\nsheaf_cache_bytes %d\nsheaf_cache_entries %d\n", bytes, n)
	}
	fmt.Fprintf(&b, "# HELP sheaf_sites Sites served.\n# TYPE sheaf_sites gauge\nsheaf_sites %d\n", len(s.Reg.Sites()))
	fmt.Fprintf(&b, "# HELP sheaf_uptime_seconds Seconds since start.\n# TYPE sheaf_uptime_seconds counter\nsheaf_uptime_seconds %d\n", int(time.Since(m.started).Seconds()))
	fmt.Fprint(w, b.String())
}

// serveReady checks that every site's database answers; /healthz stays a
// cheap liveness probe.
func (s *Server) serveReady(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	var bad []string
	for _, st := range s.Reg.Sites() {
		if _, err := st.Store.Rev(r.Context()); err != nil {
			bad = append(bad, st.Name)
		}
	}
	if len(bad) > 0 {
		w.WriteHeader(http.StatusServiceUnavailable)
		fmt.Fprintf(w, "unavailable: %s\n", strings.Join(bad, ", "))
		return
	}
	fmt.Fprintf(w, "ok %d sites\n", len(s.Reg.Sites()))
}
