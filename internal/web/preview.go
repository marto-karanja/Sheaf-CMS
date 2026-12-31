package web

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/marto-karanja/sheaf-cms/internal/tenant"
)

// PreviewPath is where signed preview links are served on each site host.
const PreviewPath = "/_preview/"

func previewSig(key []byte, site string, id int64, version int, exp int64) string {
	m := hmac.New(sha256.New, key)
	fmt.Fprintf(m, "%s|%d|%d|%d", site, id, version, exp)
	return hex.EncodeToString(m.Sum(nil)[:16])
}

// PreviewURL returns a link that shows an entry (any status; version 0 =
// the current one) to anyone holding it until ttl passes.
func (s *Server) PreviewURL(base string, st *tenant.Site, id int64, version int, ttl time.Duration) (string, time.Time) {
	exp := time.Now().Add(ttl).Unix()
	q := fmt.Sprintf("?exp=%d&sig=%s", exp, previewSig(s.PreviewKey, st.Name, id, version, exp))
	if version > 0 {
		q += "&v=" + strconv.Itoa(version)
	}
	return base + PreviewPath + strconv.FormatInt(id, 10) + q, time.Unix(exp, 0)
}

func (s *Server) servePreview(w http.ResponseWriter, r *http.Request, st *tenant.Site) {
	q := r.URL.Query()
	id, _ := strconv.ParseInt(strings.TrimPrefix(r.URL.Path, PreviewPath), 10, 64)
	exp, _ := strconv.ParseInt(q.Get("exp"), 10, 64)
	version, _ := strconv.Atoi(q.Get("v"))
	sig := q.Get("sig")
	if len(s.PreviewKey) == 0 || id <= 0 || time.Now().Unix() > exp ||
		!hmac.Equal([]byte(sig), []byte(previewSig(s.PreviewKey, st.Name, id, version, exp))) {
		http.Error(w, "This preview link is invalid or has expired.", http.StatusForbidden)
		return
	}
	ctx := r.Context()
	e, err := st.Store.GetEntry(ctx, id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if version > 0 && version != e.Version {
		doc, title, err := st.Store.RevisionDoc(ctx, id, version)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		res, err := st.Store.Render(doc)
		if err != nil {
			http.Error(w, "Internal Server Error", http.StatusInternalServerError)
			return
		}
		e.Doc, e.HTML, e.TOC, e.Title, e.Version = doc, res.HTML, res.TOC, title, version
	}
	body, err := s.RenderPreview(ctx, st, s.baseURL(r, st), e)
	if err != nil {
		s.log().Error("preview failed", "site", st.Name, "id", id, "err", err)
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		return
	}
	banner := fmt.Sprintf(`<div style="position:sticky;top:0;z-index:1000;background:#111827;color:#fff;font:14px/1.4 system-ui,sans-serif;padding:.5rem 1rem">Preview · %s · version %d · not public</div>`,
		strings.ReplaceAll(e.Status, "_", " "), e.Version)
	if j := bytes.Index(body, []byte("<body")); j >= 0 {
		if k := bytes.IndexByte(body[j:], '>'); k >= 0 {
			at := j + k + 1
			body = append(body[:at:at], append([]byte(banner), body[at:]...)...)
		}
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Robots-Tag", "noindex, nofollow")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	w.Write(body)
}
