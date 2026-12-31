package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"html"
	"html/template"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/marto-karanja/sheaf-cms/internal/site"
	"github.com/marto-karanja/sheaf-cms/internal/tenant"
)

// CommentPath is where comment forms post (on every site host).
const CommentPath = "/_comments"

// Discussion is the comment section of an entry page.
type Discussion struct {
	Open    bool
	Count   int
	Threads []*CommentView
	Page    int
	Pages   int
	PrevURL string
	NextURL string
	Action  string
	EntryID int64
	// JSValue is what the form's script writes into the sheaf_js field; a
	// missing value holds the comment for moderation (likely a bot).
	JSValue string
}

// CommentView is one comment prepared for templates.
type CommentView struct {
	ID       int64
	Author   string
	URL      string
	Body     template.HTML
	Date     time.Time
	Depth    int
	ByMember bool
	Replies  []*CommentView
}

func (s *Server) discussion(ctx context.Context, st *tenant.Site, base string, e *site.Entry, entryURL string, cpage int) (*Discussion, error) {
	if cpage < 1 {
		cpage = 1
	}
	per := st.Store.Settings().Comments.PerPage
	threads, total, pages, err := st.Store.CommentThreads(ctx, e.ID, cpage, per)
	if err != nil {
		return nil, err
	}
	if cpage > pages {
		return nil, nil
	}
	d := &Discussion{Open: st.Store.CommentsOpen(e), Count: total, Page: cpage, Pages: pages, Action: CommentPath, EntryID: e.ID, JSValue: jsValue(e.ID)}
	for _, c := range threads {
		d.Threads = append(d.Threads, commentView(c))
	}
	if cpage > 1 {
		d.PrevURL = commentPageURL(entryURL, cpage-1)
	}
	if cpage < pages {
		d.NextURL = commentPageURL(entryURL, cpage+1)
	}
	return d, nil
}

func commentPageURL(entryURL string, n int) string {
	if n <= 1 {
		return entryURL + "#comments"
	}
	return entryURL + "comment-page-" + strconv.Itoa(n) + "/#comments"
}

func jsValue(entryID int64) string { return "js-" + strconv.FormatInt(entryID*7+3, 36) }

func commentView(c *site.Comment) *CommentView {
	v := &CommentView{ID: c.ID, Author: c.AuthorName, URL: c.URL, Body: commentHTML(c.Body), Date: c.CreatedAt, Depth: c.Depth, ByMember: c.UserID != 0}
	for _, r := range c.Replies {
		v.Replies = append(v.Replies, commentView(r))
	}
	return v
}

var urlInText = regexp.MustCompile(`https?://[^\s<>"]+[^\s<>".,;:!?)\]]`)

// commentHTML turns plain comment text into safe HTML: escaped, paragraphs
// on blank lines, line breaks, and auto-linked URLs marked nofollow ugc.
func commentHTML(body string) template.HTML {
	var sb strings.Builder
	for _, para := range strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n\n") {
		para = strings.TrimSpace(para)
		if para == "" {
			continue
		}
		esc := html.EscapeString(para)
		esc = urlInText.ReplaceAllStringFunc(esc, func(u string) string {
			return `<a href="` + u + `" rel="nofollow ugc noopener">` + u + `</a>`
		})
		sb.WriteString("<p>" + strings.ReplaceAll(esc, "\n", "<br>") + "</p>")
	}
	return template.HTML(sb.String())
}

// commentLimiter allows 5 comments per IP per 10 minutes, per site.
var commentLimiter = struct {
	sync.Mutex
	hits map[string][]time.Time
}{hits: map[string][]time.Time{}}

func allowComment(key string) bool {
	commentLimiter.Lock()
	defer commentLimiter.Unlock()
	cut := time.Now().Add(-10 * time.Minute)
	list := commentLimiter.hits[key]
	n := 0
	for _, t := range list {
		if t.After(cut) {
			list[n] = t
			n++
		}
	}
	list = list[:n]
	if len(list) >= 5 {
		commentLimiter.hits[key] = list
		return false
	}
	commentLimiter.hits[key] = append(list, time.Now())
	if len(commentLimiter.hits) > 20000 {
		commentLimiter.hits = map[string][]time.Time{}
	}
	return true
}

// ClientIP returns the visitor's IP: Cloudflare's header first (the
// launch sites sit behind a Cloudflare tunnel), then X-Forwarded-For, then
// the connection. Proxies set these; direct visitors cannot reach the
// loopback-bound server to forge them.
func ClientIP(r *http.Request) string {
	if ip := strings.TrimSpace(r.Header.Get("CF-Connecting-IP")); ip != "" && net.ParseIP(ip) != nil {
		return ip
	}
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		first := strings.TrimSpace(strings.Split(xff, ",")[0])
		if net.ParseIP(first) != nil {
			return first
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func ipHash(siteName, ip string) string {
	sum := sha256.Sum256([]byte("sheaf-ip:" + siteName + ":" + ip))
	return hex.EncodeToString(sum[:16])
}

func (s *Server) postComment(w http.ResponseWriter, r *http.Request) {
	st, err := s.Reg.ForHost(r.Host)
	if err != nil {
		http.Error(w, "Unknown site", http.StatusNotFound)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 32<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}
	ctx := r.Context()
	entryID, _ := strconv.ParseInt(r.PostFormValue("entry_id"), 10, 64)
	parentID, _ := strconv.ParseInt(r.PostFormValue("parent_id"), 10, 64)
	e, err := st.Store.GetEntry(ctx, entryID)
	if err != nil || e.Status != "published" {
		http.Error(w, "Not found", http.StatusNotFound)
		return
	}
	back := st.Store.Permalink(e)
	ip := ClientIP(r)
	in := site.NewComment{
		EntryID: entryID, ParentID: parentID,
		AuthorName: r.PostFormValue("author"), Email: r.PostFormValue("email"), URL: r.PostFormValue("url"),
		Body: r.PostFormValue("comment"), IPHash: ipHash(st.Name, ip), UserAgent: r.UserAgent(),
	}
	switch {
	case r.PostFormValue("website2") != "": // honeypot: hidden from people
		in.Status = "spam"
	case r.PostFormValue("sheaf_js") != jsValue(entryID):
		in.Status = "pending"
	}
	if !allowComment(st.Name + "|" + in.IPHash) {
		s.commentError(w, st, back, in, "You are commenting too fast. Wait a few minutes and try again.", http.StatusTooManyRequests)
		return
	}
	c, err := st.Store.AddComment(ctx, in)
	var ce *site.CommentError
	if errors.As(err, &ce) {
		s.commentError(w, st, back, in, ce.Msg, http.StatusBadRequest)
		return
	}
	if err != nil {
		s.log().Error("comment failed", "site", st.Name, "err", err)
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		return
	}
	if s.OnComment != nil {
		s.OnComment(st, c)
	}
	if c.Status == "approved" {
		http.Redirect(w, r, back+"#comment-"+strconv.FormatInt(c.ID, 10), http.StatusSeeOther)
		return
	}
	// The page is cached, so the "held for moderation" note is shown with
	// a :target rule rather than a query string.
	http.Redirect(w, r, back+"#comment-held", http.StatusSeeOther)
}

func (s *Server) commentError(w http.ResponseWriter, st *tenant.Site, back string, in site.NewComment, msg string, status int) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Robots-Tag", "noindex")
	w.WriteHeader(status)
	fmt.Fprintf(w, `<!doctype html><html lang="en"><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>Comment not posted</title><body style="font:1rem/1.6 system-ui,sans-serif;max-width:40rem;margin:3rem auto;padding:0 1rem">
<h1>Comment not posted</h1><p>%s</p><p>Your comment, so you can copy it:</p>
<textarea rows="8" style="width:100%%" readonly>%s</textarea><p><a href="%s#respond">Back to the page</a></p></body></html>`,
		html.EscapeString(msg), html.EscapeString(in.Body), html.EscapeString(back))
}

// commentFeed is the RSS feed of recent approved comments, site-wide or
// for one entry (WordPress URLs: /comments/feed/ and /<slug>/feed/).
func (s *Server) commentFeed(ctx context.Context, st *tenant.Site, base string, e *site.Entry) (*response, error) {
	var id int64
	title := "Comments on " + st.Store.Settings().Title
	link := base + "/"
	if e != nil {
		id, title, link = e.ID, "Comments on: "+e.Title, base+st.Store.Permalink(e)
	}
	list, err := st.Store.RecentComments(ctx, id, 30)
	if err != nil {
		return nil, err
	}
	type item struct {
		Title   string `xml:"title"`
		Link    string `xml:"link"`
		GUID    string `xml:"guid"`
		PubDate string `xml:"pubDate"`
		Desc    string `xml:"description"`
	}
	type channel struct {
		Title string `xml:"title"`
		Link  string `xml:"link"`
		Desc  string `xml:"description"`
		Items []item `xml:"item"`
	}
	type rss struct {
		XMLName xml.Name `xml:"rss"`
		Version string   `xml:"version,attr"`
		Channel channel  `xml:"channel"`
	}
	ch := channel{Title: title, Link: link, Desc: title}
	for _, c := range list {
		u := base + "/" + c.EntrySlug + "/#comment-" + strconv.FormatInt(c.ID, 10)
		ch.Items = append(ch.Items, item{Title: "By " + c.AuthorName + " on " + c.EntryTitle, Link: u, GUID: u,
			PubDate: c.CreatedAt.Format(time.RFC1123Z), Desc: c.Body})
	}
	out, err := xml.MarshalIndent(rss{Version: "2.0", Channel: ch}, "", " ")
	if err != nil {
		return nil, err
	}
	return &response{status: http.StatusOK, body: append([]byte(xml.Header), out...), contentType: "application/rss+xml; charset=utf-8", cacheable: true}, nil
}
