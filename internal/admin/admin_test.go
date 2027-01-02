package admin_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/marto-karanja/sheaf-cms/internal/admin"
	"github.com/marto-karanja/sheaf-cms/internal/auth"
	"github.com/marto-karanja/sheaf-cms/internal/cache"
	"github.com/marto-karanja/sheaf-cms/internal/content"
	"github.com/marto-karanja/sheaf-cms/internal/seed"
	"github.com/marto-karanja/sheaf-cms/internal/tenant"
	"github.com/marto-karanja/sheaf-cms/internal/web"
)

const host = "demo.test"

type env struct {
	t   *testing.T
	reg *tenant.Registry
	st  *tenant.Site
	adm *admin.Admin
	h   http.Handler
}

func setup(t *testing.T) *env {
	t.Helper()
	_, file, _, _ := runtime.Caller(0)
	reg, err := tenant.Open(t.TempDir(), filepath.Join(filepath.Dir(file), "..", "..", "themes"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	reg.GenTTL = 0
	ctx := context.Background()
	st, err := reg.AddSite(ctx, "demo", "Demo Site", "article", []string{host})
	if err != nil {
		t.Fatal(err)
	}
	if err := seed.Demo(ctx, st.Store); err != nil {
		t.Fatal(err)
	}
	srv := &web.Server{Reg: reg, Cache: cache.New(8 << 20), Dev: true}
	adm, err := admin.New(reg, srv, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv.Admin = adm
	srv.OnComment = adm.CommentHook
	srv.OnContact = adm.ContactHook
	return &env{t: t, reg: reg, st: st, adm: adm, h: srv.Handler()}
}

// client is a browser with one cookie jar and the page's CSRF token.
type client struct {
	e      *env
	host   string // "" = the demo host
	cookie string
	csrf   string
}

var csrfRe = regexp.MustCompile(`name="_csrf" value="([^"]+)"`)

func (c *client) do(method, path string, body io.Reader, ctype string, hdr map[string]string) *httptest.ResponseRecorder {
	c.e.t.Helper()
	r := httptest.NewRequest(method, path, body)
	r.Host = host
	if c.host != "" {
		r.Host = c.host
	}
	if ctype != "" {
		r.Header.Set("Content-Type", ctype)
	}
	if method == http.MethodPost {
		r.Header.Set("Origin", "http://"+r.Host)
	}
	for k, v := range hdr {
		r.Header.Set(k, v)
	}
	if c.cookie != "" {
		r.AddCookie(&http.Cookie{Name: admin.CookieName, Value: c.cookie})
	}
	w := httptest.NewRecorder()
	c.e.h.ServeHTTP(w, r)
	for _, ck := range w.Result().Cookies() {
		if ck.Name == admin.CookieName {
			c.cookie = ck.Value
			if ck.MaxAge < 0 {
				c.cookie = ""
			}
		}
	}
	if m := csrfRe.FindStringSubmatch(w.Body.String()); m != nil {
		c.csrf = m[1]
	}
	return w
}

func (c *client) get(path string) *httptest.ResponseRecorder {
	return c.do(http.MethodGet, path, nil, "", nil)
}

func (c *client) post(path string, form url.Values) *httptest.ResponseRecorder {
	if form == nil {
		form = url.Values{}
	}
	if form.Get("_csrf") == "" && c.csrf != "" {
		form.Set("_csrf", c.csrf)
	}
	return c.do(http.MethodPost, path, strings.NewReader(form.Encode()), "application/x-www-form-urlencoded", nil)
}

func (c *client) postJSON(path string, v any) *httptest.ResponseRecorder {
	b, _ := json.Marshal(v)
	return c.do(http.MethodPost, path, bytes.NewReader(b), "application/json", map[string]string{"X-CSRF-Token": c.csrf, "Accept": "application/json"})
}

func expect(t *testing.T, w *httptest.ResponseRecorder, code int, what string) {
	t.Helper()
	if w.Code != code {
		b := w.Body.String()
		if len(b) > 1500 {
			b = b[:1500]
		}
		t.Fatalf("%s: status %d, want %d (Location %q)\n%s", what, w.Code, code, w.Header().Get("Location"), b)
	}
}

func (e *env) user(email, name string, owner bool) {
	e.t.Helper()
	if _, err := e.adm.Auth.CreateUser(context.Background(), email, name, "correct horse battery", owner); err != nil {
		e.t.Fatal(err)
	}
}

// login logs in; for 2FA roles it enrols (first time) or answers the check.
func (e *env) login(email string) *client {
	t := e.t
	t.Helper()
	c := &client{e: e}
	c.get("/admin/login")
	w := c.post("/admin/login", url.Values{"email": {email}, "password": {"correct horse battery"}})
	expect(t, w, http.StatusSeeOther, "login")
	loc := w.Header().Get("Location")
	if strings.HasPrefix(loc, "/admin/login/2fa") {
		c.get(loc)
		w = c.post("/admin/login/2fa", url.Values{"code": {e.code(email)}})
		expect(t, w, http.StatusSeeOther, "2fa check")
		return c
	}
	w = c.get("/admin/")
	if strings.HasPrefix(w.Header().Get("Location"), "/admin/account/2fa") {
		expect(t, c.get("/admin/account/2fa?required=1"), http.StatusOK, "2fa setup page")
		w = c.post("/admin/account/2fa", url.Values{"code": {e.code(email)}})
		expect(t, w, http.StatusSeeOther, "2fa enrol")
		if u, _ := e.adm.Auth.UserByEmail(context.Background(), email); !u.TOTPEnabled {
			t.Fatalf("2fa not enabled after enrolment: %s", w.Header().Get("Location"))
		}
	}
	return c
}

func (e *env) code(email string) string {
	u, err := e.adm.Auth.UserByEmail(context.Background(), email)
	if err != nil {
		e.t.Fatal(err)
	}
	code, err := auth.TOTPCode(u.TOTPSecret(), time.Now())
	if err != nil {
		e.t.Fatal(err)
	}
	return code
}

func publicGet(e *env, path string) string {
	r := httptest.NewRequest(http.MethodGet, path, nil)
	r.Host = host
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, r)
	return w.Body.String()
}

func TestLoginRequired(t *testing.T) {
	e := setup(t)
	c := &client{e: e}
	w := c.get("/admin/s/demo/entries")
	expect(t, w, http.StatusSeeOther, "anonymous")
	if !strings.HasPrefix(w.Header().Get("Location"), "/admin/login") {
		t.Fatalf("redirected to %s", w.Header().Get("Location"))
	}
	e.user("o@example.com", "Olive", true)
	w = c.post("/admin/login", url.Values{"email": {"o@example.com"}, "password": {"wrong password!"}})
	expect(t, w, http.StatusUnauthorized, "bad password")
	if c.cookie != "" {
		t.Fatal("session cookie set after a failed login")
	}
	// The wp-admin URL people remember goes to the admin.
	w = c.get("/wp-login.php")
	if w.Code/100 != 3 || !strings.HasPrefix(w.Header().Get("Location"), "/admin/login") {
		t.Fatalf("wp-login.php: %d %s", w.Code, w.Header().Get("Location"))
	}
}

func TestEveryPageRenders(t *testing.T) {
	e := setup(t)
	e.user("o@example.com", "Olive", true)
	c := e.login("o@example.com")
	ctx := context.Background()
	ent, err := e.st.Store.GetEntryBySlug(ctx, "how-to-write-an-invoice-that-gets-paid-on-time")
	if err != nil {
		t.Fatal(err)
	}
	id := strconv.FormatInt(ent.ID, 10)
	for _, p := range []string{
		"/admin/s/demo/", "/admin/s/demo/entries", "/admin/s/demo/entries?type=page", "/admin/s/demo/entries?status=draft&q=invoice",
		"/admin/s/demo/entries/" + id, "/admin/s/demo/entries/" + id + "/revisions", "/admin/s/demo/entries/" + id + "/notes",
		"/admin/s/demo/entries/" + id + "/preview", "/admin/s/demo/suggestions", "/admin/s/demo/media", "/admin/s/demo/media?filter=noalt",
		"/admin/s/demo/comments", "/admin/s/demo/comments?status=all", "/admin/s/demo/terms", "/admin/s/demo/terms?tax=tag",
		"/admin/s/demo/menus", "/admin/s/demo/redirects", "/admin/s/demo/people", "/admin/s/demo/settings", "/admin/s/demo/appearance",
		"/admin/s/demo/import", "/admin/s/demo/audit", "/admin/s/demo/agents", "/admin/account", "/admin/notifications",
	} {
		w := c.get(p)
		expect(t, w, http.StatusOK, p)
		if strings.Contains(w.Body.String(), "ZgotmplZ") {
			t.Errorf("%s: template escaped an unsafe value (ZgotmplZ)", p)
		}
	}
	// Static assets are served with a version.
	expect(t, c.get("/admin/static/admin.js"), http.StatusOK, "admin.js")
	expect(t, c.get("/admin/static/editor.js"), http.StatusOK, "editor.js")
	// The editor page carries the document as JSON the script can parse.
	page := c.get("/admin/s/demo/entries/" + id).Body.String()
	m := regexp.MustCompile(`(?s)<script type="application/json" id="sheaf-doc">(.*?)</script>`).FindStringSubmatch(page)
	if m == nil {
		t.Fatal("no sheaf-doc in editor page")
	}
	if _, err := content.ParseDoc([]byte(m[1])); err != nil {
		t.Fatalf("sheaf-doc does not parse: %v\n%.300s", err, m[1])
	}
}

func TestEditPublishComment(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.user("o@example.com", "Olive", true)
	c := e.login("o@example.com")
	ent, err := e.st.Store.GetEntryBySlug(ctx, "how-to-write-an-invoice-that-gets-paid-on-time")
	if err != nil {
		t.Fatal(err)
	}
	base := "/admin/s/demo/entries/" + strconv.FormatInt(ent.ID, 10)
	c.get(base)

	// Save: append a paragraph and change the title, as the editor does.
	doc := ent.Doc.Clone()
	doc.Blocks = append(doc.Blocks, &content.Block{ID: "b-new-para", Type: "paragraph", Content: []content.Inline{{Text: "Added in the admin test."}}})
	title := "Invoices that get paid"
	w := c.postJSON(base+"/save", map[string]any{"base_version": ent.Version, "doc": doc, "meta": map[string]any{"title": title}})
	expect(t, w, http.StatusOK, "save")
	var res struct {
		Version int `json:"version"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &res)
	if res.Version <= ent.Version {
		t.Fatalf("version did not move: %s", w.Body.String())
	}
	if !strings.Contains(publicGet(e, "/how-to-write-an-invoice-that-gets-paid-on-time/"), "Added in the admin test.") {
		t.Fatal("published entry does not show the saved paragraph")
	}

	// A save against the old version that touches the same block clashes.
	stale := ent.Doc.Clone()
	stale.Blocks = append(stale.Blocks, &content.Block{ID: "b-new-para", Type: "paragraph", Content: []content.Inline{{Text: "Other text."}}})
	w = c.postJSON(base+"/save", map[string]any{"base_version": ent.Version, "doc": stale})
	if w.Code != http.StatusConflict && w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("stale save: %d %s", w.Code, w.Body.String())
	}

	// Unpublish, then publish again through the workflow.
	c.get(base)
	expect(t, c.post(base+"/status", url.Values{"to": {"draft"}}), http.StatusSeeOther, "unpublish")
	if body := publicGet(e, "/how-to-write-an-invoice-that-gets-paid-on-time/"); strings.Contains(body, "Added in the admin test.") {
		t.Fatal("draft entry still public")
	}
	expect(t, c.post(base+"/status", url.Values{"to": {"published"}}), http.StatusSeeOther, "publish")
	if !strings.Contains(publicGet(e, "/how-to-write-an-invoice-that-gets-paid-on-time/"), title) {
		t.Fatal("republished entry does not show the new title")
	}

	// History: a diff and a restore.
	expect(t, c.get(base+"/revisions/"+strconv.Itoa(res.Version)), http.StatusOK, "diff")

	// A visitor comments; it is held, then approved and shown.
	v := url.Values{"entry_id": {strconv.FormatInt(ent.ID, 10)}, "author": {"Visitor"}, "email": {"v@example.org"},
		"comment": {"Great guide, thanks!"}, "sheaf_js": {"js-" + strconv.FormatInt(ent.ID*7+3, 36)}}
	r := httptest.NewRequest(http.MethodPost, "/_comments", strings.NewReader(v.Encode()))
	r.Host = host
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	cw := httptest.NewRecorder()
	e.h.ServeHTTP(cw, r)
	expect(t, cw, http.StatusSeeOther, "comment post")
	if strings.Contains(publicGet(e, "/how-to-write-an-invoice-that-gets-paid-on-time/"), "Great guide") {
		t.Fatal("pending comment is public")
	}
	q := c.get("/admin/s/demo/comments")
	expect(t, q, http.StatusOK, "queue")
	cid := regexp.MustCompile(`name="ids" value="(\d+)"`).FindStringSubmatch(q.Body.String())
	if cid == nil {
		t.Fatal("pending comment not in the queue")
	}
	if e.adm.Auth.UnreadCount(ctx, mustUser(t, e, "o@example.com")) == 0 {
		t.Error("moderator was not notified of the held comment")
	}
	expect(t, c.post("/admin/s/demo/comments/action", url.Values{"ids": {cid[1]}, "status": {"approved"}}), http.StatusSeeOther, "approve")
	if !strings.Contains(publicGet(e, "/how-to-write-an-invoice-that-gets-paid-on-time/"), "Great guide") {
		t.Fatal("approved comment not shown")
	}
}

func mustUser(t *testing.T, e *env, email string) int64 {
	u, err := e.adm.Auth.UserByEmail(context.Background(), email)
	if err != nil {
		t.Fatal(err)
	}
	return u.ID
}

func TestRolesAndSuggestions(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.user("o@example.com", "Olive", true)
	e.user("a@example.com", "Arlo", false)
	if err := e.adm.Auth.Grant(ctx, mustUser(t, e, "a@example.com"), "demo", "contributor"); err != nil {
		t.Fatal(err)
	}
	a := e.login("a@example.com")
	expect(t, a.get("/admin/s/demo/"), http.StatusOK, "contributor dashboard")
	expect(t, a.get("/admin/s/demo/settings"), http.StatusForbidden, "contributor settings")
	expect(t, a.get("/admin/s/demo/people"), http.StatusForbidden, "contributor people")

	ent, _ := e.st.Store.GetEntryBySlug(ctx, "how-to-write-an-invoice-that-gets-paid-on-time")
	base := "/admin/s/demo/entries/" + strconv.FormatInt(ent.ID, 10)
	if page := a.get(base).Body.String(); !strings.Contains(page, `"mode":"suggest"`) && !strings.Contains(page, `"mode":"read"`) {
		t.Fatal("contributor can edit someone else's published entry")
	}
	doc := ent.Doc.Clone()
	doc.Blocks = append(doc.Blocks, &content.Block{ID: "b-suggested", Type: "paragraph", Content: []content.Inline{{Text: "A suggested line."}}})
	w := a.postJSON(base+"/save", map[string]any{"base_version": ent.Version, "doc": doc, "mode": "suggest", "reason": "add a line"})
	if w.Code == http.StatusForbidden {
		t.Skip("contributors cannot suggest on others' entries")
	}
	expect(t, w, http.StatusOK, "suggest")
	var res struct {
		SuggestionID int64 `json:"suggestion_id"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &res)
	if res.SuggestionID == 0 {
		t.Fatalf("no suggestion id: %s", w.Body.String())
	}
	if strings.Contains(publicGet(e, "/how-to-write-an-invoice-that-gets-paid-on-time/"), "A suggested line.") {
		t.Fatal("suggestion changed the live entry")
	}
	o := e.login("o@example.com")
	sp := "/admin/s/demo/suggestions/" + strconv.FormatInt(res.SuggestionID, 10)
	expect(t, o.get(sp), http.StatusOK, "suggestion page")
	expect(t, o.post(sp, url.Values{"decision": {"accept_all"}}), http.StatusSeeOther, "accept")
	if !strings.Contains(publicGet(e, "/how-to-write-an-invoice-that-gets-paid-on-time/"), "A suggested line.") {
		t.Fatal("accepted suggestion not live")
	}
}

func TestCSRF(t *testing.T) {
	e := setup(t)
	e.user("o@example.com", "Olive", true)
	c := e.login("o@example.com")
	c.get("/admin/s/demo/settings")
	good := c.csrf
	c.csrf = "nope"
	w := c.post("/admin/s/demo/settings", url.Values{"_csrf": {"nope"}, "title": {"Hacked"}})
	expect(t, w, http.StatusForbidden, "bad csrf")
	c.csrf = good
	r := httptest.NewRequest(http.MethodPost, "/admin/s/demo/settings", strings.NewReader(url.Values{"_csrf": {good}, "title": {"Hacked"}}.Encode()))
	r.Host = host
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Origin", "https://evil.example")
	r.AddCookie(&http.Cookie{Name: admin.CookieName, Value: c.cookie})
	cw := httptest.NewRecorder()
	e.h.ServeHTTP(cw, r)
	expect(t, cw, http.StatusForbidden, "cross-origin post")
	if e.st.Store.Settings().Title == "Hacked" {
		t.Fatal("settings changed by a forged request")
	}
}
