package admin_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
)

// contactPost sends a contact form the way a browser would.
func contactPost(e *env, form url.Values, origin string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/_contact", strings.NewReader(form.Encode()))
	req.Host = host
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if origin != "" {
		req.Header.Set("Origin", origin)
		req.Header.Set("Referer", origin+"/contact/")
	}
	req.RemoteAddr = "203.0.113.9:4000"
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, req)
	return w
}

func TestContactFormAndMessagesScreen(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.user("o@example.com", "Olive", true)
	o := e.login("o@example.com")
	own := "http://" + host

	good := url.Values{"name": {"Reader"}, "email": {"reader@example.com"}, "subject": {"Advertising Enquiry"}, "message": {"Do you take sponsors?"}}
	w := contactPost(e, good, own)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/contact/#sent" {
		t.Fatalf("good post: %d -> %q", w.Code, w.Header().Get("Location"))
	}
	if w := contactPost(e, good, ""); w.Code != http.StatusForbidden {
		t.Errorf("post without an Origin: %d", w.Code)
	}
	if w := contactPost(e, good, "http://evil.test"); w.Code != http.StatusForbidden {
		t.Errorf("post from another site: %d", w.Code)
	}
	if w := contactPost(e, url.Values{"name": {"R"}, "email": {"nope"}, "message": {"hi"}}, own); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "valid email") {
		t.Errorf("bad email: %d %.200s", w.Code, w.Body.String())
	}
	bot := url.Values{"name": {"Bot"}, "email": {"bot@example.com"}, "message": {"buy now"}, "website2": {"http://spam"}}
	if w := contactPost(e, bot, own); w.Code != http.StatusSeeOther {
		t.Errorf("honeypot post: %d (bots are told it worked)", w.Code)
	}

	counts := e.st.Store.ContactCounts(ctx)
	if counts["new"] != 1 || counts["spam"] != 1 {
		t.Fatalf("counts = %v", counts)
	}
	list, _, _ := e.st.Store.ListContactMessages(ctx, "new", 10, 0)
	if len(list) != 1 || list[0].Page != "/contact/" || list[0].Subject != "Advertising Enquiry" {
		t.Fatalf("stored = %+v", list)
	}

	page := o.get("/admin/s/demo/messages")
	expect(t, page, http.StatusOK, "messages screen")
	if b := page.Body.String(); !strings.Contains(b, "Reader") || !strings.Contains(b, "Do you take sponsors?") || strings.Contains(b, "buy now") {
		t.Errorf("screen shows the wrong messages:\n%.1500s", b)
	}
	id := strconv.FormatInt(list[0].ID, 10)
	expect(t, o.post("/admin/s/demo/messages/action", url.Values{"ids": {id}, "action": {"read"}}), http.StatusSeeOther, "mark read")
	if got, _ := e.st.Store.GetContactMessage(ctx, list[0].ID); got.Status != "read" {
		t.Errorf("status = %s", got.Status)
	}
	expect(t, o.post("/admin/s/demo/messages/action", url.Values{"action": {"read"}}), http.StatusSeeOther, "no selection")
	expect(t, o.post("/admin/s/demo/messages/action", url.Values{"ids": {id}, "action": {"bogus"}}), http.StatusBadRequest, "bad action")
	expect(t, o.post("/admin/s/demo/messages/action", url.Values{"ids": {id}, "action": {"delete"}}), http.StatusSeeOther, "delete")
	if c := e.st.Store.ContactCounts(ctx); c["read"] != 0 {
		t.Errorf("counts after delete = %v", c)
	}
}
