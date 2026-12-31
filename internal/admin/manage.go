package admin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/marto-karanja/sheaf-cms/internal/auth"
	"github.com/marto-karanja/sheaf-cms/internal/site"
	"github.com/marto-karanja/sheaf-cms/internal/tenant"
	"github.com/marto-karanja/sheaf-cms/internal/theme"
	"github.com/marto-karanja/sheaf-cms/internal/wpimport"
)

// ---------- comments ----------

func (a *Admin) comments(q *req) error {
	v := q.r.URL.Query()
	page, _ := strconv.Atoi(v.Get("page"))
	if page < 1 {
		page = 1
	}
	const per = 50
	status := v.Get("status")
	if status == "" {
		status = "pending"
	}
	list, total, err := q.site.Store.ListComments(q.ctx, site.CommentQuery{Status: status, Search: v.Get("q"), Email: v.Get("email"),
		EntryID: q.formIntQ("entry"), Limit: per, Offset: (page - 1) * per})
	if err != nil {
		return err
	}
	return a.render(q, "comments", "Comments", "comments", map[string]any{
		"List": list, "Total": total, "Status": status, "Counts": q.site.Store.CommentCounts(q.ctx), "Query": v,
		"Page": page, "Pages": max(1, (total+per-1)/per),
	})
}

func (q *req) formIntQ(name string) int64 {
	n, _ := strconv.ParseInt(q.r.URL.Query().Get(name), 10, 64)
	return n
}

func (a *Admin) commentsAction(q *req) error {
	if err := q.r.ParseForm(); err != nil {
		return err
	}
	var ids []int64
	for _, raw := range q.r.Form["ids"] {
		if id, err := strconv.ParseInt(raw, 10, 64); err == nil {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return q.back(q.base()+"/comments?"+q.r.FormValue("return"), "Select comments first")
	}
	status := q.r.FormValue("status")
	if err := q.site.Store.SetCommentStatus(q.ctx, ids, status, q.actor()); err != nil {
		return errStatus(http.StatusBadRequest, "%s", err.Error())
	}
	return q.back(q.base()+"/comments?"+q.r.FormValue("return"), fmt.Sprintf("%d comments marked %s", len(ids), status))
}

func (a *Admin) commentReply(q *req) error {
	parent, err := q.site.Store.GetComment(q.ctx, q.pathInt("cid"))
	if err != nil {
		return err
	}
	if parent.Status == "pending" {
		if err := q.site.Store.SetCommentStatus(q.ctx, []int64{parent.ID}, "approved", q.actor()); err != nil {
			return err
		}
	}
	_, err = q.site.Store.AddComment(q.ctx, site.NewComment{EntryID: parent.EntryID, ParentID: parent.ID, UserID: q.user.ID,
		AuthorName: q.user.Name, Email: q.user.Email, Body: q.r.FormValue("body"), Status: "approved"})
	var ce *site.CommentError
	if errors.As(err, &ce) {
		return errStatus(http.StatusBadRequest, "%s", ce.Msg)
	}
	if err != nil {
		return err
	}
	return q.back(q.base()+"/comments?"+q.r.FormValue("return"), "Reply posted")
}

// commentsExport downloads every comment from one email (a data request).
func (a *Admin) commentsExport(q *req) error {
	email := strings.TrimSpace(q.r.URL.Query().Get("email"))
	if email == "" {
		return errStatus(http.StatusBadRequest, "Give an email address.")
	}
	list, _, err := q.site.Store.ListComments(q.ctx, site.CommentQuery{Status: "all", Email: email, Limit: 10000})
	if err != nil {
		return err
	}
	q.w.Header().Set("Content-Type", "application/json")
	q.w.Header().Set("Content-Disposition", `attachment; filename="comments-export.json"`)
	enc := json.NewEncoder(q.w)
	enc.SetIndent("", "  ")
	return enc.Encode(map[string]any{"site": q.site.Name, "email": email, "exported_at": time.Now().UTC(), "comments": list})
}

func (a *Admin) commentsErase(q *req) error {
	n, err := q.site.Store.DeleteCommentsByEmail(q.ctx, q.r.FormValue("email"), q.actor())
	if err != nil {
		return errStatus(http.StatusBadRequest, "%s", err.Error())
	}
	return q.back(q.base()+"/comments?status=all", fmt.Sprintf("Deleted %d comments from that email", n))
}

// ---------- terms ----------

type termRow struct {
	site.Term
	Parent int64
}

func (a *Admin) terms(q *req) error {
	tax := q.r.URL.Query().Get("tax")
	if tax != "tag" {
		tax = "category"
	}
	list, err := q.site.Store.ListTerms(q.ctx, tax)
	if err != nil {
		return err
	}
	rows := make([]termRow, len(list))
	for i, t := range list {
		rows[i] = termRow{Term: t, Parent: q.site.Store.TermParent(q.ctx, t.ID)}
	}
	var edit *termRow
	if id := q.formIntQ("edit"); id != 0 {
		for i := range rows {
			if rows[i].ID == id {
				edit = &rows[i]
			}
		}
	}
	return a.render(q, "terms", map[string]string{"category": "Categories", "tag": "Tags"}[tax], "terms", map[string]any{"Tax": tax, "List": rows, "Edit": edit})
}

func (a *Admin) termSave(q *req) error {
	tax := q.r.FormValue("tax")
	t, err := q.site.Store.SaveTerm(q.ctx, q.formInt("id"), tax, q.r.FormValue("name"), q.r.FormValue("slug"), q.r.FormValue("description"), q.formInt("parent"), q.actor())
	if err != nil {
		return errStatus(http.StatusBadRequest, "%s", err.Error())
	}
	return q.back(q.base()+"/terms?tax="+tax, "Saved "+t.Name)
}

func (a *Admin) termMerge(q *req) error {
	tax := q.r.FormValue("tax")
	if err := q.site.Store.MergeTerms(q.ctx, q.formInt("from"), q.formInt("into"), q.actor()); err != nil {
		return errStatus(http.StatusBadRequest, "%s", err.Error())
	}
	return q.back(q.base()+"/terms?tax="+tax, "Merged; the old archive URL now redirects")
}

func (a *Admin) termDelete(q *req) error {
	t, err := q.site.Store.TermByID(q.ctx, q.pathInt("tid"))
	if err != nil {
		return err
	}
	if err := q.site.Store.DeleteTerm(q.ctx, t.ID, q.actor()); err != nil {
		return err
	}
	return q.back(q.base()+"/terms?tax="+t.Taxonomy, "Deleted "+t.Name)
}

// ---------- menus ----------

var menuLocations = []string{"primary", "footer", "mobile"}

// menuText renders items as "Label | /url/" lines; children indented.
func menuText(items []site.MenuItem) string {
	var sb strings.Builder
	var walk func(list []site.MenuItem, depth int)
	walk = func(list []site.MenuItem, depth int) {
		for _, it := range list {
			sb.WriteString(strings.Repeat("  ", depth) + it.Label + " | " + it.URL + "\n")
			walk(it.Children, depth+1)
		}
	}
	walk(items, 0)
	return sb.String()
}

// parseMenu reads the text format back (two spaces per nesting level).
func parseMenu(text string) ([]site.MenuItem, error) {
	type frame struct {
		depth int
		list  *[]site.MenuItem
	}
	var root []site.MenuItem
	stack := []frame{{-1, &root}}
	for n, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		depth := (len(line) - len(strings.TrimLeft(line, " "))) / 2
		label, link, ok := strings.Cut(strings.TrimSpace(line), "|")
		label, link = strings.TrimSpace(label), strings.TrimSpace(link)
		if !ok || label == "" || link == "" {
			return nil, fmt.Errorf("line %d: write it as Label | /path/", n+1)
		}
		if !strings.HasPrefix(link, "/") && !strings.HasPrefix(link, "https://") && !strings.HasPrefix(link, "http://") && !strings.HasPrefix(link, "#") {
			return nil, fmt.Errorf("line %d: links start with /, # or http(s)://", n+1)
		}
		for len(stack) > 1 && stack[len(stack)-1].depth >= depth {
			stack = stack[:len(stack)-1]
		}
		parent := stack[len(stack)-1].list
		*parent = append(*parent, site.MenuItem{Label: label, URL: link})
		item := &(*parent)[len(*parent)-1]
		stack = append(stack, frame{depth, &item.Children})
	}
	return root, nil
}

func (a *Admin) menus(q *req) error {
	locs, _ := q.site.Store.MenuLocations(q.ctx)
	all := append([]string{}, menuLocations...)
	for _, l := range locs {
		if !contains(all, l) {
			all = append(all, l)
		}
	}
	type menu struct {
		Location, Text string
	}
	var list []menu
	for _, l := range all {
		items, err := q.site.Store.Menu(q.ctx, l)
		if err != nil {
			return err
		}
		list = append(list, menu{l, menuText(items)})
	}
	return a.render(q, "menus", "Menus", "menus", map[string]any{"List": list})
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func (a *Admin) menuSave(q *req) error {
	loc := q.r.FormValue("location")
	if loc == "" {
		return errStatus(http.StatusBadRequest, "Missing location.")
	}
	items, err := parseMenu(q.r.FormValue("items"))
	if err != nil {
		return errStatus(http.StatusBadRequest, "%s", err.Error())
	}
	if err := q.site.Store.SetMenu(q.ctx, loc, items, q.actor()); err != nil {
		return err
	}
	return q.back(q.base()+"/menus", "Saved the "+loc+" menu")
}

// ---------- redirects and 404s ----------

func (a *Admin) redirects(q *req) error {
	v := q.r.URL.Query()
	page, _ := strconv.Atoi(v.Get("page"))
	if page < 1 {
		page = 1
	}
	const per = 100
	list, total, err := q.site.Store.ListRedirects(q.ctx, site.RedirectQuery{Search: v.Get("q"), Source: v.Get("source"), Limit: per, Offset: (page - 1) * per})
	if err != nil {
		return err
	}
	nf, _ := q.site.Store.TopNotFound(q.ctx, 50)
	return a.render(q, "redirects", "Redirects", "redirects", map[string]any{"List": list, "Total": total, "Page": page,
		"Pages": max(1, (total+per-1)/per), "Query": v, "NotFound": nf, "From": v.Get("from")})
}

func (a *Admin) redirectAdd(q *req) error {
	from := strings.TrimSpace(q.r.FormValue("from"))
	to := strings.TrimSpace(q.r.FormValue("to"))
	code, _ := strconv.Atoi(q.r.FormValue("code"))
	if code == 0 {
		code = 301
	}
	if code != 410 && to == "" {
		return errStatus(http.StatusBadRequest, "Give a target path or URL.")
	}
	if err := q.site.Store.AddRedirect(q.ctx, from, to, code, "manual", q.actor()); err != nil {
		return errStatus(http.StatusBadRequest, "%s", err.Error())
	}
	_ = q.site.Store.ClearNotFound(q.ctx, from)
	return q.back(q.base()+"/redirects", "Redirect added: "+from)
}

func (a *Admin) redirectDelete(q *req) error {
	from := q.r.FormValue("from")
	if err := q.site.Store.DeleteRedirect(q.ctx, from, q.actor()); err != nil {
		return err
	}
	return q.back(q.base()+"/redirects?"+q.r.FormValue("return"), "Removed "+from)
}

func (a *Admin) notFoundClear(q *req) error {
	if err := q.site.Store.ClearNotFound(q.ctx, q.r.FormValue("path")); err != nil {
		return err
	}
	return q.back(q.base()+"/redirects", "Cleared")
}

// ---------- people ----------

func (a *Admin) people(q *req) error {
	members, err := a.Auth.Members(q.ctx, q.site.Name)
	if err != nil {
		return err
	}
	invites, err := a.Auth.Invitations(q.ctx, q.site.Name)
	if err != nil {
		return err
	}
	var owners []*auth.User
	users, _ := a.Auth.Users(q.ctx)
	for _, u := range users {
		if u.Owner {
			owners = append(owners, u)
		}
	}
	link := q.r.URL.Query().Get("invite")
	return a.render(q, "people", "People", "people", map[string]any{"Members": members, "Invites": invites, "Owners": owners, "InviteLink": link})
}

func (a *Admin) peopleInvite(q *req) error {
	role := q.r.FormValue("role")
	if role == "admin" && q.role != "owner" && q.role != "admin" {
		return errForbidden
	}
	email := q.r.FormValue("email")
	// Someone who already has an account is added directly.
	if u, err := a.Auth.UserByEmail(q.ctx, strings.TrimSpace(email)); err == nil {
		if err := a.Auth.Grant(q.ctx, u.ID, q.site.Name, role); err != nil {
			return errStatus(http.StatusBadRequest, "%s", err.Error())
		}
		a.notify(q, []int64{u.ID}, "member", q.user.Name+" added you to "+q.site.Store.Settings().Title+" as "+auth.RoleLabels[role], q.base()+"/")
		return q.back(q.base()+"/people", u.Name+" was added as "+auth.RoleLabels[role])
	}
	tok, err := a.Auth.Invite(q.ctx, email, q.site.Name, role, q.user.ID)
	if err != nil {
		return errStatus(http.StatusBadRequest, "%s", err.Error())
	}
	link := a.siteOrigin(q) + "/admin/invite/" + tok
	// No mail provider is configured yet: show the link to pass on.
	return q.back(q.base()+"/people?invite="+urlQuery(link), "Invitation created; send the link below to "+email)
}

func (a *Admin) peopleInviteCancel(q *req) error {
	if err := a.Auth.CancelInvitation(q.ctx, q.site.Name, q.r.FormValue("email")); err != nil {
		return err
	}
	return q.back(q.base()+"/people", "Invitation cancelled")
}

func (a *Admin) peopleUpdate(q *req) error {
	uid := q.pathInt("uid")
	if uid == q.user.ID {
		return errStatus(http.StatusBadRequest, "You cannot change your own membership.")
	}
	u, err := a.Auth.UserByID(q.ctx, uid)
	if err != nil {
		return err
	}
	cur, _ := a.Auth.RoleOn(q.ctx, u, q.site.Name)
	if (cur == "admin" || q.r.FormValue("role") == "admin") && q.role != "owner" && q.role != "admin" {
		return errForbidden
	}
	if cur == "owner" {
		return errStatus(http.StatusBadRequest, "Owners are managed with the sheaf user command.")
	}
	switch q.r.FormValue("action") {
	case "role":
		if err := a.Auth.Grant(q.ctx, uid, q.site.Name, q.r.FormValue("role")); err != nil {
			return errStatus(http.StatusBadRequest, "%s", err.Error())
		}
		return q.back(q.base()+"/people", u.Name+" is now "+auth.RoleLabels[q.r.FormValue("role")])
	case "suspend", "activate":
		st := map[string]string{"suspend": "suspended", "activate": "active"}[q.r.FormValue("action")]
		if err := a.Auth.SetMemberStatus(q.ctx, uid, q.site.Name, st); err != nil {
			return err
		}
		return q.back(q.base()+"/people", u.Name+" is "+st+" on this site")
	case "remove":
		if err := a.Auth.Revoke(q.ctx, uid, q.site.Name); err != nil {
			return err
		}
		return q.back(q.base()+"/people", u.Name+" was removed; their content stays")
	}
	return errStatus(http.StatusBadRequest, "Unknown action.")
}

// ---------- settings ----------

func (a *Admin) settings(q *req) error {
	pages, _, _ := q.site.Store.AdminEntries(q.ctx, site.AdminQuery{Types: []string{"page", "landing"}, Status: "published", Sort: "title", Limit: 500})
	return a.render(q, "settings", "Settings", "settings", map[string]any{"S": q.site.Store.Settings(), "Pages": pages, "Domains": q.site.Domains})
}

func (a *Admin) settingsPost(q *req) error {
	s := q.site.Store.Settings()
	f := q.r.FormValue
	s.Title, s.Tagline, s.Description = strings.TrimSpace(f("title")), strings.TrimSpace(f("tagline")), strings.TrimSpace(f("description"))
	s.Language, s.Organization = strings.TrimSpace(f("language")), strings.TrimSpace(f("organization"))
	s.Permalink = strings.TrimSpace(f("permalink"))
	s.PostsPerPage, _ = strconv.Atoi(f("posts_per_page"))
	s.FrontPage, s.PostsPage = f("front_page"), f("posts_page")
	s.Robots = f("robots_txt")
	s.Comments.Disabled = f("comments_disabled") == "1"
	s.Comments.HoldAll = f("comments_hold_all") == "1"
	s.Comments.CloseAfterDays, _ = strconv.Atoi(f("comments_close_days"))
	s.Comments.PerPage, _ = strconv.Atoi(f("comments_per_page"))
	if s.Title == "" {
		return errStatus(http.StatusBadRequest, "The site title is required.")
	}
	if err := q.site.Store.SaveSettings(q.ctx, s, q.actor()); err != nil {
		return errStatus(http.StatusBadRequest, "%s", err.Error())
	}
	return q.back(q.base()+"/settings", "Settings saved")
}

// ---------- appearance ----------

type tokenField struct {
	Key, Value, Default string
	Color               bool
}

func flattenTokens(prefix string, m map[string]any, out *[]tokenField) {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		name := k
		if prefix != "" {
			name = prefix + "." + k
		}
		switch v := m[k].(type) {
		case map[string]any:
			flattenTokens(name, v, out)
		case string:
			*out = append(*out, tokenField{Key: name, Default: v, Color: strings.HasPrefix(v, "#") && (len(v) == 7 || len(v) == 4)})
		case float64:
			*out = append(*out, tokenField{Key: name, Default: strconv.FormatFloat(v, 'f', -1, 64)})
		}
	}
}

func lookupToken(m map[string]any, key string) (string, bool) {
	parts := strings.Split(key, ".")
	cur := any(m)
	for _, p := range parts {
		mm, ok := cur.(map[string]any)
		if !ok {
			return "", false
		}
		cur, ok = mm[p]
		if !ok {
			return "", false
		}
	}
	switch v := cur.(type) {
	case string:
		return v, true
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64), true
	}
	return "", false
}

func setToken(m map[string]any, key, value string) {
	parts := strings.Split(key, ".")
	for _, p := range parts[:len(parts)-1] {
		next, ok := m[p].(map[string]any)
		if !ok {
			next = map[string]any{}
			m[p] = next
		}
		m = next
	}
	m[parts[len(parts)-1]] = value
}

func (a *Admin) themeNames() []string {
	entries, err := os.ReadDir(a.Reg.ThemesDir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if _, err := os.Stat(filepath.Join(a.Reg.ThemesDir, e.Name(), "theme.json")); e.IsDir() && err == nil {
			out = append(out, e.Name())
		}
	}
	return out
}

func (a *Admin) appearance(q *req) error {
	th := q.site.Theme()
	set := q.site.Store.Settings()
	var fields []tokenField
	flattenTokens("", th.Manifest.Tokens, &fields)
	for i := range fields {
		if v, ok := lookupToken(set.Tokens, fields[i].Key); ok {
			fields[i].Value = v
		}
	}
	var overrides []string
	_ = filepath.WalkDir(filepath.Join(q.site.Dir, "theme"), func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(filepath.Join(q.site.Dir, "theme"), p)
			overrides = append(overrides, filepath.ToSlash(rel))
		}
		return nil
	})
	var opts []tokenField
	keys := make([]string, 0, len(th.Manifest.Options))
	for k := range th.Manifest.Options {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		cur := th.Manifest.Options[k]
		if v, ok := set.Options[k]; ok {
			cur = v
		}
		opts = append(opts, tokenField{Key: k, Value: fmt.Sprint(cur), Default: fmt.Sprint(th.Manifest.Options[k])})
	}
	return a.render(q, "appearance", "Appearance", "appearance", map[string]any{
		"Theme": th, "Themes": a.themeNames(), "Tokens": fields, "Options": opts, "Overrides": overrides, "Origin": a.siteOrigin(q),
	})
}

func (a *Admin) appearancePost(q *req) error {
	if err := q.r.ParseForm(); err != nil {
		return err
	}
	if name := q.r.FormValue("theme"); name != "" && name != q.site.Theme().Name {
		if err := a.Reg.SetTheme(q.ctx, q.site.Name, name); err != nil {
			return errStatus(http.StatusBadRequest, "%s", err.Error())
		}
		return q.back(q.base()+"/appearance", "Theme switched to "+name+"; every entry was re-rendered")
	}
	set := q.site.Store.Settings()
	tokens := map[string]any{}
	var fields []tokenField
	flattenTokens("", q.site.Theme().Manifest.Tokens, &fields)
	for _, f := range fields {
		v := strings.TrimSpace(q.r.FormValue("token." + f.Key))
		if v != "" && v != f.Default {
			if strings.ContainsAny(v, ";{}<>\\") || len(v) > 200 {
				return errStatus(http.StatusBadRequest, "Token %s has characters that are not allowed.", f.Key)
			}
			setToken(tokens, f.Key, v)
		}
	}
	set.Tokens = tokens
	opts := map[string]any{}
	for k, def := range q.site.Theme().Manifest.Options {
		raw, ok := q.r.Form["option."+k]
		if !ok {
			continue
		}
		v := raw[len(raw)-1]
		switch def.(type) {
		case bool:
			opts[k] = v == "true"
		case float64:
			n, _ := strconv.ParseFloat(v, 64)
			opts[k] = n
		default:
			opts[k] = v
		}
	}
	set.Options = opts
	if err := q.site.Store.SaveSettings(q.ctx, set, q.actor()); err != nil {
		return err
	}
	if _, err := q.site.Store.RegenerateHTML(q.ctx); err != nil {
		return err
	}
	return q.back(q.base()+"/appearance", "Design saved")
}

// ---------- import ----------

func (a *Admin) importPage(q *req) error {
	var last *wpimport.Report
	if data, err := os.ReadFile(filepath.Join(q.site.Dir, "import-report.json")); err == nil {
		var r wpimport.Report
		if json.Unmarshal(data, &r) == nil {
			last = &r
		}
	}
	return a.render(q, "import", "Import", "import", map[string]any{"Last": last, "Owner": q.role == "owner"})
}

func (a *Admin) importPost(q *req) error {
	q.r.Body = http.MaxBytesReader(q.w, q.r.Body, 64<<20)
	f, _, err := q.r.FormFile("bundle")
	if err != nil {
		return errStatus(http.StatusBadRequest, "Choose the bundle file written by the exporter (sheaf import exporter).")
	}
	defer f.Close()
	data := make([]byte, 0, 1<<20)
	buf := make([]byte, 32<<10)
	for {
		n, err := f.Read(buf)
		data = append(data, buf[:n]...)
		if err != nil {
			break
		}
	}
	b, err := wpimport.Parse(data)
	if err != nil {
		return errStatus(http.StatusBadRequest, "That file is not an export bundle: %s", err.Error())
	}
	opt := wpimport.Options{Actor: q.actor(), DryRun: q.r.FormValue("dry_run") == "1"}
	// Reading a folder on the server is for owners only.
	if dir := strings.TrimSpace(q.r.FormValue("uploads_dir")); dir != "" {
		if q.role != "owner" {
			return errForbidden
		}
		opt.UploadsDir = dir
	}
	rep, err := wpimport.Run(q.ctx, b, q.site.Store, opt)
	if err != nil {
		return errStatus(http.StatusBadRequest, "Import failed: %s", err.Error())
	}
	if !opt.DryRun {
		out, _ := json.MarshalIndent(rep, "", "  ")
		if err := os.WriteFile(filepath.Join(q.site.Dir, "import-report.json"), out, 0o644); err != nil {
			return err
		}
	}
	return a.render(q, "import", "Import", "import", map[string]any{"Last": rep, "Ran": true, "DryRun": opt.DryRun, "Owner": q.role == "owner"})
}

var _ = theme.Theme{}

// CommentHook notifies moderators about visitor comments waiting for review.
// Set it as web.Server.OnComment.
func (a *Admin) CommentHook(st *tenant.Site, c *site.Comment) {
	if c.Status != "pending" {
		return
	}
	ctx := context.Background()
	ids, err := a.Auth.UsersWithCap(ctx, st.Name, auth.CapModerate)
	if err != nil || len(ids) == 0 {
		return
	}
	if c.EntryTitle == "" {
		if full, err := st.Store.GetComment(ctx, c.ID); err == nil {
			c = full
		}
	}
	title := c.AuthorName + " commented on " + c.EntryTitle + " (waiting for approval)"
	if err := a.Auth.Notify(ctx, ids, 0, st.Name, "comment", title, "/admin/s/"+st.Name+"/comments"); err != nil {
		a.Log.Warn("notify failed", "err", err)
	}
}
