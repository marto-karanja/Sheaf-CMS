package admin_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/marto-karanja/sheaf-cms/internal/admin"
	"github.com/marto-karanja/sheaf-cms/internal/cache"
	"github.com/marto-karanja/sheaf-cms/internal/content"
	"github.com/marto-karanja/sheaf-cms/internal/site"
	"github.com/marto-karanja/sheaf-cms/internal/tenant"
	"github.com/marto-karanja/sheaf-cms/internal/web"
)

// TestGateImportedSite is the milestone 3 gate: on a copy of real imported
// data (SHEAF_GATE_DATA), edit an imported post in the admin, publish it, see
// it live, moderate a comment, and roll back. It changes the data it is
// given, so point it at a copy.
func TestGateImportedSite(t *testing.T) {
	dir := os.Getenv("SHEAF_GATE_DATA")
	if dir == "" {
		t.Skip("set SHEAF_GATE_DATA to a copy of an imported data directory")
	}
	_, file, _, _ := runtime.Caller(0)
	reg, err := tenant.Open(dir, filepath.Join(filepath.Dir(file), "..", "..", "themes"))
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	reg.GenTTL = 0
	srv := &web.Server{Reg: reg, Cache: cache.New(32 << 20), Dev: true}
	adm, err := admin.New(reg, srv, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv.Admin = adm
	srv.OnComment = adm.CommentHook
	ctx := context.Background()

	for _, st := range reg.Sites() {
		t.Run(st.Name, func(t *testing.T) {
			host := st.Domains[0]
			e := &env{t: t, reg: reg, st: st, adm: adm, h: srv.Handler()}
			email := "gate-owner@" + st.Name + ".test"
			if _, err := adm.Auth.UserByEmail(ctx, email); err != nil {
				e.user(email, "Gate Owner", true)
			}
			c := loginAt(e, host, email)

			// Every admin page renders on real data.
			base := "/admin/s/" + st.Name
			for _, p := range []string{"/", "/entries?type=post", "/entries?type=page", "/media", "/comments?status=all", "/terms",
				"/terms?tax=tag", "/menus", "/redirects", "/people", "/settings", "/appearance", "/import", "/audit", "/suggestions"} {
				w := c.getAt(host, base+p)
				expect(t, w, http.StatusOK, st.Name+p)
				if strings.Contains(w.Body.String(), "ZgotmplZ") {
					t.Errorf("%s: unsafe value in template output", p)
				}
			}

			// Pick the newest published post.
			list, _, err := st.Store.AdminEntries(ctx, site.AdminQuery{Types: []string{"post"}, Status: "published", Limit: 1})
			if err != nil || len(list) == 0 {
				t.Fatalf("no published post: %v", err)
			}
			ent, err := st.Store.GetEntry(ctx, list[0].ID)
			if err != nil {
				t.Fatal(err)
			}
			publicPath := "/" + ent.Slug + "/"
			if !strings.Contains(publicAt(e, host, publicPath), "<h1") {
				t.Fatalf("public page %s does not render", publicPath)
			}

			// Open the editor and read what the browser would.
			edPath := base + "/entries/" + strconv.FormatInt(ent.ID, 10)
			page := c.getAt(host, edPath)
			expect(t, page, http.StatusOK, "editor")
			docJSON := scriptJSON(t, page.Body.String(), "sheaf-doc")
			var cfg struct {
				Version int    `json:"version"`
				Mode    string `json:"mode"`
			}
			if err := json.Unmarshal([]byte(scriptJSON(t, page.Body.String(), "sheaf-entry")), &cfg); err != nil || cfg.Mode != "edit" {
				t.Fatalf("editor cfg: %v mode %q", err, cfg.Mode)
			}
			doc, err := content.ParseDoc([]byte(docJSON))
			if err != nil {
				t.Fatal(err)
			}
			marker := "Edited end to end in the new admin."
			doc.Blocks = append(doc.Blocks, &content.Block{ID: "gate-para", Type: "paragraph", Content: []content.Inline{{Text: marker}}})
			w := c.postJSONAt(host, edPath+"/save", map[string]any{"base_version": cfg.Version, "doc": doc,
				"meta": map[string]any{"excerpt": "Gate excerpt"}, "reason": "milestone 3 gate"})
			expect(t, w, http.StatusOK, "save")
			var res struct {
				Version int  `json:"version"`
				Rebased bool `json:"rebased"`
			}
			_ = json.Unmarshal(w.Body.Bytes(), &res)
			if !strings.Contains(publicAt(e, host, publicPath), marker) {
				t.Fatal("saved edit is not live")
			}
			// Everything else in the body survived the round trip.
			after, _ := st.Store.GetEntry(ctx, ent.ID)
			trimmed := after.Doc.Clone()
			trimmed.Blocks = trimmed.Blocks[:len(trimmed.Blocks)-1]
			if !content.SameBlocks(trimmed, ent.Doc) {
				t.Fatal("saving through the editor changed other blocks")
			}

			// The revision diff shows the added paragraph.
			d := c.getAt(host, edPath+"/revisions/"+strconv.Itoa(res.Version))
			expect(t, d, http.StatusOK, "diff")
			if !strings.Contains(d.Body.String(), "Edited end to end") {
				t.Error("diff does not show the edit")
			}

			// Unpublish and publish through the workflow.
			c.getAt(host, edPath)
			expect(t, c.postAt(host, edPath+"/status", url.Values{"to": {"draft"}}), http.StatusSeeOther, "unpublish")
			if strings.Contains(publicAt(e, host, publicPath), marker) {
				t.Fatal("draft still public")
			}
			expect(t, c.postAt(host, edPath+"/status", url.Values{"to": {"published"}}), http.StatusSeeOther, "publish")
			if !strings.Contains(publicAt(e, host, publicPath), marker) {
				t.Fatal("republished post not live")
			}

			// A visitor comments; the owner approves it from the queue.
			v := url.Values{"entry_id": {strconv.FormatInt(ent.ID, 10)}, "author": {"Gate Visitor"}, "email": {"visitor@gate.test"},
				"comment": {"Gate comment, please approve."}, "sheaf_js": {"js-" + strconv.FormatInt(ent.ID*7+3, 36)}}
			r := httptest.NewRequest(http.MethodPost, "/_comments", strings.NewReader(v.Encode()))
			r.Host = host
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			cw := httptest.NewRecorder()
			e.h.ServeHTTP(cw, r)
			expect(t, cw, http.StatusSeeOther, "comment")
			q := c.getAt(host, base+"/comments?status=pending&email=visitor@gate.test")
			cid := regexp.MustCompile(`name="ids" value="(\d+)"`).FindStringSubmatch(q.Body.String())
			if cid == nil {
				t.Fatal("comment not in the queue")
			}
			expect(t, c.postAt(host, base+"/comments/action", url.Values{"ids": {cid[1]}, "status": {"approved"}}), http.StatusSeeOther, "approve")
			if !strings.Contains(publicAt(e, host, publicPath), "Gate comment, please approve.") {
				t.Fatal("approved comment not shown")
			}

			// Roll back: restore the original version and erase the test comment.
			c.getAt(host, edPath)
			expect(t, c.postAt(host, edPath+"/revisions/"+strconv.Itoa(ent.Version)+"/restore", nil), http.StatusSeeOther, "restore")
			if strings.Contains(publicAt(e, host, publicPath), marker) {
				t.Fatal("restore did not remove the edit")
			}
			expect(t, c.postAt(host, base+"/comments/erase", url.Values{"email": {"visitor@gate.test"}}), http.StatusSeeOther, "erase")
			t.Logf("%s: edited, published, commented and restored %s (v%d -> v%d)", st.Name, publicPath, ent.Version, res.Version)
		})
	}
}

func scriptJSON(t *testing.T, page, id string) string {
	t.Helper()
	m := regexp.MustCompile(`(?s)<script type="application/json" id="` + id + `">(.*?)</script>`).FindStringSubmatch(page)
	if m == nil {
		t.Fatalf("no #%s in page", id)
	}
	return m[1]
}

func publicAt(e *env, host, path string) string {
	r := httptest.NewRequest(http.MethodGet, path, nil)
	r.Host = host
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, r)
	return w.Body.String()
}

// The helpers below are the client methods with an explicit host.

func loginAt(e *env, host, email string) *client {
	c := &client{e: e, host: host}
	c.get("/admin/login")
	w := c.post("/admin/login", url.Values{"email": {email}, "password": {"correct horse battery"}})
	expect(e.t, w, http.StatusSeeOther, "login")
	if loc := w.Header().Get("Location"); strings.HasPrefix(loc, "/admin/login/2fa") {
		c.get(loc)
		expect(e.t, c.post("/admin/login/2fa", url.Values{"code": {e.code(email)}}), http.StatusSeeOther, "2fa")
		return c
	}
	if strings.HasPrefix(c.get("/admin/").Header().Get("Location"), "/admin/account/2fa") {
		c.get("/admin/account/2fa?required=1")
		expect(e.t, c.post("/admin/account/2fa", url.Values{"code": {e.code(email)}}), http.StatusSeeOther, "2fa enrol")
	}
	return c
}

func (c *client) getAt(host, path string) *httptest.ResponseRecorder {
	c.host = host
	return c.get(path)
}

func (c *client) postAt(host, path string, form url.Values) *httptest.ResponseRecorder {
	c.host = host
	return c.post(path, form)
}

func (c *client) postJSONAt(host, path string, v any) *httptest.ResponseRecorder {
	c.host = host
	return c.postJSON(path, v)
}
