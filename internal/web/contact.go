package web

import (
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"strings"

	"github.com/marto-karanja/sheaf-cms/internal/site"
)

// ContactPath is where contact forms post (on every site host).
const ContactPath = "/_contact"

// postContact stores a message from a contact form section. The page is
// cached, so success is shown with a :target rule (#sent), not a query string.
func (s *Server) postContact(w http.ResponseWriter, r *http.Request) {
	st, err := s.Reg.ForHost(r.Host)
	if err != nil {
		http.Error(w, "Unknown site", http.StatusNotFound)
		return
	}
	if !sameOrigin(r) {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 32<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}
	back := contactBack(r)
	in := site.NewContact{
		Name: r.PostFormValue("name"), Email: r.PostFormValue("email"), Body: r.PostFormValue("message"),
		Subject: contactSubject(r), Page: back, IPHash: ipHash(st.Name, ClientIP(r)), UserAgent: r.UserAgent(),
		Spam: r.PostFormValue("website2") != "", // honeypot: hidden from people
	}
	if !allowComment(st.Name + "|contact|" + in.IPHash) {
		s.contactError(w, back, "You are sending messages too fast. Wait a few minutes and try again.", in.Body, http.StatusTooManyRequests)
		return
	}
	m, err := st.Store.AddContactMessage(r.Context(), in)
	var ce *site.ContactError
	if errors.As(err, &ce) {
		s.contactError(w, back, ce.Msg, in.Body, http.StatusBadRequest)
		return
	}
	if err != nil {
		s.log().Error("contact message failed", "site", st.Name, "err", err)
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		return
	}
	if s.OnContact != nil && m.Status == "new" {
		s.OnContact(st, m)
	}
	http.Redirect(w, r, back+"#sent", http.StatusSeeOther)
}

// contactSubject is the chosen topic's label (the form sends it as "subject").
func contactSubject(r *http.Request) string {
	return strings.TrimSpace(r.PostFormValue("subject"))
}

// contactBack is the path of the page the form was on, taken from Referer
// (already checked to be this site), or "/".
func contactBack(r *http.Request) string {
	u, err := url.Parse(r.Header.Get("Referer"))
	if err != nil || !strings.HasPrefix(u.Path, "/") || strings.HasPrefix(u.Path, "//") || strings.HasPrefix(u.Path, ContactPath) {
		return "/"
	}
	return u.Path
}

func (s *Server) contactError(w http.ResponseWriter, back, msg, body string, status int) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Robots-Tag", "noindex")
	w.WriteHeader(status)
	fmt.Fprintf(w, `<!doctype html><html lang="en"><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>Message not sent</title><body style="font:1rem/1.6 system-ui,sans-serif;max-width:40rem;margin:3rem auto;padding:0 1rem">
<h1>Message not sent</h1><p>%s</p><p>Your message, so you can copy it:</p>
<textarea rows="8" style="width:100%%" readonly>%s</textarea><p><a href="%s">Back to the page</a></p></body></html>`,
		html.EscapeString(msg), html.EscapeString(body), html.EscapeString(back))
}
