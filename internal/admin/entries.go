package admin

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/marto-karanja/sheaf-cms/internal/auth"
	"github.com/marto-karanja/sheaf-cms/internal/content"
	"github.com/marto-karanja/sheaf-cms/internal/site"
	"github.com/marto-karanja/sheaf-cms/internal/web"
)

var webClientIP = web.ClientIP

// ---------- permissions on entries ----------

func (q *req) owns(e *site.Entry) bool {
	return e.CreatedBy != 0 && q.user != nil && e.CreatedBy == q.user.ID
}

// canEdit: editors edit anything; authors their own entries; contributors
// their own unpublished drafts.
func (q *req) canEdit(e *site.Entry) bool {
	if q.can(auth.CapEditAny) {
		return true
	}
	if q.can(auth.CapEditOwn) && q.owns(e) {
		return q.can(auth.CapPublishOwn) || e.Status == "draft" || e.Status == "in_review"
	}
	return false
}

func (q *req) canPublish(e *site.Entry) bool {
	return q.can(auth.CapPublish) || (q.can(auth.CapPublishOwn) && q.owns(e))
}

func (q *req) canSuggest() bool { return q.can(auth.CapNote) }

func (q *req) entry() (*site.Entry, error) {
	e, err := q.site.Store.GetEntry(q.ctx, q.pathInt("id"))
	if err != nil {
		return nil, err
	}
	return e, nil
}

func (q *req) entryLink(e *site.Entry) string {
	return q.base() + "/entries/" + strconv.FormatInt(e.ID, 10)
}

// ---------- dashboard ----------

func (a *Admin) dashboard(q *req) error {
	st := q.site.Store
	d := map[string]any{}
	mine, _, err := st.AdminEntries(q.ctx, site.AdminQuery{Assignee: q.user.ID, Limit: 10})
	if err != nil {
		return err
	}
	d["Assigned"] = mine
	if q.can(auth.CapEditOwn) {
		drafts, _, _ := st.AdminEntries(q.ctx, site.AdminQuery{CreatedBy: q.user.ID, Status: "draft", Limit: 10})
		d["Drafts"] = drafts
	}
	if q.can(auth.CapPublish) || q.can(auth.CapReview) {
		review, _, _ := st.AdminEntries(q.ctx, site.AdminQuery{Status: "in_review", Limit: 20})
		d["Review"] = review
		d["Suggestions"] = st.CountSuggestions(q.ctx)
	}
	sched, _, _ := st.AdminEntries(q.ctx, site.AdminQuery{Status: "scheduled", Sort: "published", Limit: 10})
	d["Scheduled"] = sched
	if q.can(auth.CapModerate) {
		d["Comments"] = st.CommentCounts(q.ctx)["pending"]
	}
	if q.can(auth.CapStructure) {
		nf, _ := st.TopNotFound(q.ctx, 8)
		d["NotFound"] = nf
	}
	d["Counts"] = st.StatusCounts(q.ctx)
	if q.can(auth.CapSettings) {
		d["Activity"], _ = st.Audit(q.ctx, 12)
		d["Jobs"] = a.jobCounts(q)
	}
	return a.render(q, "dashboard", "Dashboard", "dashboard", d)
}

func (a *Admin) jobCounts(q *req) map[string]int {
	out := map[string]int{}
	rows, err := a.Reg.Control().QueryContext(q.ctx, `SELECT status, COUNT(*) FROM jobs WHERE site = ? GROUP BY status`, q.site.Name)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var s string
		var n int
		if rows.Scan(&s, &n) == nil {
			out[s] = n
		}
	}
	return out
}

// ---------- entry list ----------

const perPage = 50

func (a *Admin) entries(q *req) error {
	v := q.r.URL.Query()
	page, _ := strconv.Atoi(v.Get("page"))
	if page < 1 {
		page = 1
	}
	aq := site.AdminQuery{Status: v.Get("status"), Search: strings.TrimSpace(v.Get("q")), Sort: v.Get("sort"), Limit: perPage, Offset: (page - 1) * perPage}
	if t := v.Get("type"); t != "" {
		aq.Types = []string{t}
	}
	if v.Get("mine") == "1" {
		aq.CreatedBy = q.user.ID
	}
	if v.Get("assigned") == "1" {
		aq.Assignee = q.user.ID
	}
	if t, _ := strconv.ParseInt(v.Get("term"), 10, 64); t != 0 {
		aq.TermID = t
	}
	list, total, err := q.site.Store.AdminEntries(q.ctx, aq)
	if err != nil {
		return err
	}
	cats, _ := q.site.Store.ListTerms(q.ctx, "category")
	return a.render(q, "entries", "Entries", "entries", map[string]any{
		"List": list, "Total": total, "Page": page, "Pages": max(1, (total+perPage-1)/perPage), "Query": v,
		"Counts": q.site.Store.StatusCounts(q.ctx), "Categories": cats, "Statuses": site.Statuses,
	})
}

func (a *Admin) entryNew(q *req) error {
	typ := q.r.FormValue("type")
	if typ == "" {
		typ = "post"
	}
	if typ != "post" && !q.can(auth.CapEditAny) && !q.can(auth.CapPublishOwn) {
		return errStatus(http.StatusForbidden, "Only authors and editors can create pages.")
	}
	title := strings.TrimSpace(q.r.FormValue("title"))
	if title == "" {
		title = "Untitled"
	}
	slug := ""
	if title == "Untitled" {
		slug = "untitled-" + strconv.FormatInt(time.Now().Unix(), 36)
	}
	e, err := q.site.Store.CreateEntry(q.ctx, site.NewEntry{
		Type: typ, Title: title, Slug: slug, Status: "draft", Author: q.user.Name, CreatedBy: q.user.ID,
		Doc: content.NewDoc(&content.Block{Type: "paragraph"}),
	}, q.actor(), "new entry")
	if err != nil {
		return errStatus(http.StatusBadRequest, "%s", err.Error())
	}
	return q.redirect(q.entryLink(e))
}

func (a *Admin) entriesBulk(q *req) error {
	if err := q.r.ParseForm(); err != nil {
		return err
	}
	action := q.r.FormValue("action")
	var done, skipped int
	for _, raw := range q.r.Form["ids"] {
		id, _ := strconv.ParseInt(raw, 10, 64)
		e, err := q.site.Store.GetEntry(q.ctx, id)
		if err != nil {
			skipped++
			continue
		}
		var to string
		switch action {
		case "publish":
			if !q.canPublish(e) {
				skipped++
				continue
			}
			to = "published"
		case "draft":
			if (e.Status == "published" && !q.canPublish(e)) || !q.canEdit(e) {
				skipped++
				continue
			}
			to = "draft"
		case "trash":
			if !q.canEdit(e) || (e.Status == "published" && !q.canPublish(e)) {
				skipped++
				continue
			}
			to = "trashed"
		case "restore":
			if !q.canEdit(e) {
				skipped++
				continue
			}
			to = "draft"
		case "delete":
			if !q.can(auth.CapEditAny) || e.Status != "trashed" {
				skipped++
				continue
			}
			if err := q.site.Store.DeleteEntry(q.ctx, id, q.actor()); err != nil {
				return err
			}
			done++
			continue
		default:
			return errStatus(http.StatusBadRequest, "Pick an action.")
		}
		if _, err := q.site.Store.SetStatus(q.ctx, id, to, q.actor(), "bulk "+action); err != nil {
			return errStatus(http.StatusBadRequest, "Entry %d: %s", id, err.Error())
		}
		done++
	}
	msg := fmt.Sprintf("%d updated", done)
	if skipped > 0 {
		msg += fmt.Sprintf(", %d skipped (not allowed)", skipped)
	}
	return q.back(q.base()+"/entries?"+q.r.FormValue("return"), msg)
}

// entryQuick changes slug, status and categories from the list.
func (a *Admin) entryQuick(q *req) error {
	e, err := q.entry()
	if err != nil {
		return err
	}
	if !q.canEdit(e) {
		return errForbidden
	}
	meta := &content.MetaPatch{}
	if s := strings.TrimSpace(q.r.FormValue("slug")); s != "" && s != e.Slug {
		meta.Slug = &s
	}
	if t := strings.TrimSpace(q.r.FormValue("title")); t != "" && t != e.Title {
		meta.Title = &t
	}
	if c := q.r.FormValue("categories"); c != "" {
		list := splitList(c)
		meta.Categories = &list
	}
	if to := q.r.FormValue("status"); to != "" && to != e.Status {
		if err := q.checkTransition(e, to); err != nil {
			return err
		}
		meta.Status = &to
	}
	if _, err := q.site.Store.ApplyOps(q.ctx, e.ID, e.Version, []content.Op{{Op: "set_meta", Meta: meta}}, q.actor(), "quick edit"); err != nil {
		return errStatus(http.StatusBadRequest, "%s", err.Error())
	}
	return q.back(q.base()+"/entries?"+q.r.FormValue("return"), "Saved "+e.Title)
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// ---------- editor ----------

// SectionInfo describes a theme section for the editor's insert menu.
type SectionInfo struct {
	Kind        string   `json:"kind"`
	Description string   `json:"description,omitempty"`
	Variants    []string `json:"variants,omitempty"`
}

func (a *Admin) editor(q *req) error {
	e, err := q.entry()
	if err != nil {
		return err
	}
	st := q.site.Store
	key := q.site.Name + "|" + strconv.FormatInt(e.ID, 10)

	mode := "read"
	switch {
	case q.canEdit(e) && e.Status != "trashed":
		mode = "edit"
	case q.canSuggest() && e.Status != "trashed":
		mode = "suggest"
	}
	want := q.r.URL.Query().Get("mode")
	if (want == "suggest" && mode == "edit") || want == "read" {
		mode = want
	}
	var other *presenceInfo
	if mode == "edit" && q.r.URL.Query().Get("take") != "1" {
		if other = a.presence.editing(key, q.user.ID); other != nil && want == "" {
			mode = "read" // until they choose: take over, suggest or read
		}
	}
	if mode == "edit" && q.r.URL.Query().Get("take") == "1" {
		a.presence.ping(key, q.user, "edit", true)
	}

	notes, _ := st.Notes(q.ctx, e.ID)
	var noteBlocks []string
	for _, n := range notes {
		if !n.Resolved && n.BlockID != "" {
			noteBlocks = append(noteBlocks, n.BlockID)
		}
	}
	var focus string
	_ = st.EntryField(q.ctx, e.ID, "focus_keyword", &focus)
	fields, _ := st.EntryFields(q.ctx, e.ID)
	delete(fields, "focus_keyword")

	var sections []SectionInfo
	for kind, spec := range q.site.Theme().Manifest.Sections {
		sections = append(sections, SectionInfo{Kind: kind, Description: spec.Description, Variants: spec.Variants})
	}
	sort.Slice(sections, func(i, j int) bool { return sections[i].Kind < sections[j].Kind })

	origin := a.siteOrigin(q)
	permalink := origin + st.Permalink(e)
	robots := e.SEO.Robots
	robotsOther := ""
	if r := strings.ReplaceAll(strings.ReplaceAll(strings.ReplaceAll(robots, "noindex", ""), "nofollow", ""), ",", ""); strings.TrimSpace(r) != "" {
		robotsOther = robots // something we do not model with checkboxes: keep it
	}
	cfg := map[string]any{
		"site": q.site.Name, "site_title": st.Settings().Title, "id": e.ID, "version": e.Version, "type": e.Type,
		"base": q.base(), "csrf": q.sess.CSRF, "mode": mode, "permalink": permalink, "origin": origin,
		"can_upload": q.can(auth.CapUpload), "sections": sections, "note_blocks": noteBlocks,
		"presence": true, "robots_other": robotsOther,
	}
	assignees, _ := st.Assignees(q.ctx, e.ID)
	members, _ := a.Auth.Members(q.ctx, q.site.Name)
	pending, _ := st.Suggestions(q.ctx, e.ID, "pending")
	cats, _ := st.ListTerms(q.ctx, "category")
	var catNames, tagNames []string
	for _, t := range e.Categories {
		catNames = append(catNames, t.Name)
	}
	for _, t := range e.Tags {
		tagNames = append(tagNames, t.Name)
	}
	return a.render(q, "editor", e.Title, "entries", map[string]any{
		"E": e, "Cfg": cfg, "Doc": e.Doc, "Mode": mode, "Other": other, "Permalink": permalink,
		"Focus": focus, "Fields": fields, "Notes": notes, "Assignees": assignees, "Members": members,
		"Pending": pending, "Categories": cats, "CatNames": strings.Join(catNames, ", "), "TagNames": strings.Join(tagNames, ", "),
		"CanEdit": q.canEdit(e), "CanPublish": q.canPublish(e), "CanSuggest": q.canSuggest(),
		"NoIndex": strings.Contains(robots, "noindex"), "NoFollow": strings.Contains(robots, "nofollow"),
		"TokensCSS": q.site.Theme().TokensCSS(st.Settings().Tokens),
		"Open":      st.CommentsOpen(e),
	})
}

func (a *Admin) siteOrigin(q *req) string {
	if !a.Dev && q.site.PrimaryDomain != "" {
		return "https://" + q.site.PrimaryDomain
	}
	scheme := "http"
	if q.r.TLS != nil || q.r.Header.Get("X-Forwarded-Proto") == "https" {
		scheme = "https"
	}
	return scheme + "://" + q.r.Host
}

// saveRequest is what the editor posts.
type saveRequest struct {
	BaseVersion int             `json:"base_version"`
	Doc         json.RawMessage `json:"doc"`
	Meta        struct {
		Title         *string           `json:"title"`
		Slug          *string           `json:"slug"`
		Excerpt       *string           `json:"excerpt"`
		Author        *string           `json:"author"`
		FeaturedImage *string           `json:"featured_image"`
		PublishedAt   *time.Time        `json:"published_at"`
		Categories    *[]string         `json:"categories"`
		Tags          *[]string         `json:"tags"`
		SEO           *content.SEOPatch `json:"seo"`
	} `json:"meta"`
	Fields struct {
		FocusKeyword *string `json:"focus_keyword"`
		CommentsOpen *bool   `json:"comments_open"`
	} `json:"fields"`
	Mode   string `json:"mode"`
	Reason string `json:"reason"`
}

func (a *Admin) entrySave(q *req) error {
	e, err := q.entry()
	if err != nil {
		return err
	}
	var in saveRequest
	dec := json.NewDecoder(q.r.Body)
	if err := dec.Decode(&in); err != nil {
		return q.json(http.StatusBadRequest, map[string]any{"error": "Bad request: " + err.Error()})
	}
	suggest := in.Mode == "suggest" || !q.canEdit(e)
	if suggest && !q.canSuggest() {
		return q.json(http.StatusForbidden, map[string]any{"error": "You cannot change this entry."})
	}
	if e.Status == "trashed" {
		return q.json(http.StatusBadRequest, map[string]any{"error": "Restore the entry from the trash before editing."})
	}
	var doc *content.Doc
	if len(in.Doc) > 0 && string(in.Doc) != "null" {
		if doc, err = content.ParseDoc(in.Doc); err != nil {
			return q.json(http.StatusBadRequest, map[string]any{"error": err.Error()})
		}
	}
	meta := &content.MetaPatch{
		Title: in.Meta.Title, Slug: in.Meta.Slug, Excerpt: in.Meta.Excerpt, Author: in.Meta.Author,
		FeaturedImage: in.Meta.FeaturedImage, PublishedAt: in.Meta.PublishedAt, Categories: in.Meta.Categories, Tags: in.Meta.Tags, SEO: in.Meta.SEO,
	}
	st := q.site.Store
	saveIn := site.SaveInput{BaseVersion: in.BaseVersion, Doc: doc, Meta: meta, Actor: q.actor(), Reason: in.Reason}

	if suggest {
		ops, _, err := st.SaveOps(q.ctx, e.ID, saveIn)
		if err != nil {
			return a.saveError(q, err)
		}
		sg, err := st.Suggest(q.ctx, e.ID, in.BaseVersion, ops, q.actor(), in.Reason)
		if err != nil {
			return a.saveError(q, err)
		}
		link := q.base() + "/suggestions/" + strconv.FormatInt(sg.ID, 10)
		a.notifyCap(q, auth.CapReview, "suggestion", q.user.Name+" suggested changes to “"+e.Title+"”", link)
		if e.CreatedBy != 0 {
			a.notify(q, []int64{e.CreatedBy}, "suggestion", q.user.Name+" suggested changes to your entry “"+e.Title+"”", link)
		}
		cur, err := st.GetEntry(q.ctx, e.ID)
		if err != nil {
			return err
		}
		return q.json(http.StatusOK, map[string]any{"ok": true, "suggestion_id": sg.ID, "version": cur.Version, "doc": cur.Doc})
	}

	res, err := st.SaveDoc(q.ctx, e.ID, saveIn)
	if err != nil {
		return a.saveError(q, err)
	}
	if in.Fields.FocusKeyword != nil {
		v := strings.TrimSpace(*in.Fields.FocusKeyword)
		raw := ""
		if v != "" {
			b, _ := json.Marshal(v)
			raw = string(b)
		}
		if err := st.SetEntryField(q.ctx, e.ID, "focus_keyword", raw, q.actor()); err != nil {
			return err
		}
	}
	if in.Fields.CommentsOpen != nil {
		if err := st.SetCommentsOpen(q.ctx, e.ID, *in.Fields.CommentsOpen, q.actor()); err != nil {
			return err
		}
	}
	cur := res.Entry
	return q.json(http.StatusOK, map[string]any{
		"ok": true, "version": cur.Version, "rebased": res.Rebased, "unchanged": res.Unchanged, "doc": cur.Doc,
		"slug": cur.Slug, "permalink": a.siteOrigin(q) + st.Permalink(cur), "ops": len(res.Ops),
	})
}

func (a *Admin) saveError(q *req, err error) error {
	var clash *site.ClashError
	var ve *content.ValidationError
	var oe *content.OpError
	switch {
	case errors.As(err, &clash):
		return q.json(http.StatusConflict, map[string]any{"error": clash.Error(), "clash": clash.Blocks, "current_version": clash.Current})
	case errors.As(err, &ve):
		var details []string
		for _, fe := range ve.Errors {
			details = append(details, fe.String())
		}
		return q.json(http.StatusUnprocessableEntity, map[string]any{"error": "The document has problems; nothing was saved.", "details": details})
	case errors.As(err, &oe), errors.Is(err, site.ErrNotFound):
		return q.json(http.StatusUnprocessableEntity, map[string]any{"error": err.Error()})
	}
	if msg := err.Error(); strings.Contains(msg, "slug") || strings.Contains(msg, "title") || strings.Contains(msg, "base version") || strings.Contains(msg, "block id") {
		return q.json(http.StatusUnprocessableEntity, map[string]any{"error": msg})
	}
	return err
}

// checkTransition enforces who may move an entry between statuses.
func (q *req) checkTransition(e *site.Entry, to string) error {
	switch to {
	case "in_review":
		if !q.canEdit(e) {
			return errForbidden
		}
	case "published", "scheduled":
		if !q.canPublish(e) {
			return errStatus(http.StatusForbidden, "You can submit this entry for review, but not publish it.")
		}
	case "draft":
		if e.Status == "published" || e.Status == "scheduled" {
			if !q.canPublish(e) {
				return errForbidden
			}
		} else if !q.canEdit(e) && !(e.Status == "in_review" && q.can(auth.CapReview)) {
			return errForbidden
		}
	case "trashed":
		if !q.canEdit(e) || (e.Status == "published" && !q.canPublish(e)) {
			return errForbidden
		}
	default:
		return errStatus(http.StatusBadRequest, "Unknown status %q.", to)
	}
	return nil
}

func (a *Admin) entryStatus(q *req) error {
	e, err := q.entry()
	if err != nil {
		return err
	}
	to := q.r.FormValue("to")
	if err := q.checkTransition(e, to); err != nil {
		return err
	}
	st := q.site.Store
	note := strings.TrimSpace(q.r.FormValue("note"))
	meta := &content.MetaPatch{Status: &to}
	reason := q.r.FormValue("reason")
	switch to {
	case "scheduled":
		when, err := time.ParseInLocation("2006-01-02T15:04", q.r.FormValue("published_at"), time.Local)
		if err != nil || when.Before(time.Now()) {
			return errStatus(http.StatusBadRequest, "Pick a future date and time to schedule.")
		}
		meta.PublishedAt = &when
		reason = "scheduled for " + when.Format("2006-01-02 15:04")
	case "published":
		if e.Status == "scheduled" {
			now := time.Now().UTC()
			meta.PublishedAt = &now
		}
	}
	updated, err := st.ApplyOps(q.ctx, e.ID, e.Version, []content.Op{{Op: "set_meta", Meta: meta}}, q.actor(), firstNonEmpty(reason, "status: "+to))
	if err != nil {
		var ce *site.ConflictError
		if errors.As(err, &ce) {
			return q.back(q.entryLink(e), "The entry changed meanwhile; check it and try again")
		}
		return errStatus(http.StatusBadRequest, "%s", err.Error())
	}
	link := q.entryLink(e)
	switch {
	case to == "in_review":
		a.notifyCap(q, auth.CapPublish, "review", q.user.Name+" submitted “"+e.Title+"” for review", link)
	case to == "published" && e.Status == "in_review":
		a.notify(q, a.watchers(q, e), "published", q.user.Name+" approved and published “"+e.Title+"”", link)
	case to == "draft" && e.Status == "in_review":
		a.notify(q, a.watchers(q, e), "changes", q.user.Name+" asked for changes to “"+e.Title+"”", link)
	case to == "scheduled":
		a.notify(q, a.watchers(q, e), "scheduled", "“"+e.Title+"” is scheduled for "+updated.Date().Local().Format("Jan 2 15:04"), link)
	}
	if note != "" {
		if _, err := st.AddNote(q.ctx, site.Note{EntryID: e.ID, Author: q.actor(), Body: note}); err != nil {
			return err
		}
	}
	return q.back(link, statusLabel(to))
}

// watchers are the entry's creator and assignees.
func (a *Admin) watchers(q *req, e *site.Entry) []int64 {
	ids, _ := q.site.Store.Assignees(q.ctx, e.ID)
	if e.CreatedBy != 0 {
		ids = append(ids, e.CreatedBy)
	}
	return ids
}

func (a *Admin) entryDelete(q *req) error {
	e, err := q.entry()
	if err != nil {
		return err
	}
	if err := q.site.Store.DeleteEntry(q.ctx, e.ID, q.actor()); err != nil {
		return errStatus(http.StatusBadRequest, "%s", err.Error())
	}
	return q.back(q.base()+"/entries?status=trashed", "Deleted “"+e.Title+"”")
}

func (a *Admin) entryPreview(q *req) error {
	e, err := q.entry()
	if err != nil {
		return err
	}
	if v := q.r.URL.Query().Get("v"); v != "" {
		n, _ := strconv.Atoi(v)
		doc, title, err := q.site.Store.RevisionDoc(q.ctx, e.ID, n)
		if err != nil {
			return err
		}
		r, err := q.site.Store.Render(doc)
		if err != nil {
			return err
		}
		e.Doc, e.HTML, e.TOC, e.Title = doc, r.HTML, r.TOC, title
	}
	body, err := a.Web.RenderPreview(q.ctx, q.site, a.siteOrigin(q), e)
	if err != nil {
		return err
	}
	banner := fmt.Sprintf(`<div style="position:sticky;top:0;z-index:1000;background:#111827;color:#fff;font:14px/1.4 system-ui,sans-serif;padding:.5rem 1rem">Preview · %s · version %d — <a style="color:#93c5fd" href="%s">back to the editor</a></div>`,
		statusLabel(e.Status), e.Version, q.entryLink(e))
	body = bytes.Replace(body, []byte("<body"), []byte("<body data-preview"), 1)
	if i := bytes.Index(body, []byte(">")); i >= 0 {
		if j := bytes.Index(body, []byte("<body")); j >= 0 {
			if k := bytes.IndexByte(body[j:], '>'); k >= 0 {
				at := j + k + 1
				body = append(body[:at], append([]byte(banner), body[at:]...)...)
			}
		}
	}
	q.w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, err = q.w.Write(body)
	return err
}

// ---------- revisions ----------

func (a *Admin) revisions(q *req) error {
	e, err := q.entry()
	if err != nil {
		return err
	}
	list, err := q.site.Store.Revisions(q.ctx, e.ID)
	if err != nil {
		return err
	}
	return a.fragment(q, "editor", "revisions", map[string]any{"E": e, "List": list})
}

func (a *Admin) revisionDiff(q *req) error {
	e, err := q.entry()
	if err != nil {
		return err
	}
	v, _ := strconv.Atoi(q.r.PathValue("v"))
	st := q.site.Store
	newDoc, newTitle, err := st.RevisionDoc(q.ctx, e.ID, v)
	if err != nil {
		return err
	}
	against := q.r.URL.Query().Get("against")
	var oldDoc *content.Doc
	var oldTitle, label string
	if against == "current" {
		oldDoc, oldTitle, label = e.Doc, e.Title, fmt.Sprintf("current version (%d)", e.Version)
		// Show what restoring would change: current -> revision.
	} else {
		prev := v - 1
		oldDoc, oldTitle, err = st.RevisionDoc(q.ctx, e.ID, prev)
		if err != nil {
			oldDoc, oldTitle = content.NewDoc(), ""
		}
		label = fmt.Sprintf("version %d", prev)
	}
	rows := content.VisualDiff(oldDoc, newDoc)
	revs, _ := st.Revisions(q.ctx, e.ID)
	var info site.Revision
	for _, r := range revs {
		if r.Version == v {
			info = r
		}
	}
	return a.render(q, "diff", fmt.Sprintf("Version %d of %s", v, e.Title), "entries", map[string]any{
		"E": e, "V": v, "Rows": rows, "Stats": content.DiffStats(rows), "Against": against, "Label": label,
		"OldTitle": oldTitle, "NewTitle": newTitle, "Info": info, "CanEdit": q.canEdit(e), "OnlyChanges": q.r.URL.Query().Get("all") != "1",
	})
}

func (a *Admin) revisionRestore(q *req) error {
	e, err := q.entry()
	if err != nil {
		return err
	}
	if !q.canEdit(e) {
		return errForbidden
	}
	v, _ := strconv.Atoi(q.r.PathValue("v"))
	if _, err := q.site.Store.RestoreRevision(q.ctx, e.ID, v, q.actor()); err != nil {
		return errStatus(http.StatusBadRequest, "%s", err.Error())
	}
	return q.back(q.entryLink(e), fmt.Sprintf("Restored version %d as a new version", v))
}

// ---------- notes, assignment, presence ----------

func (a *Admin) notes(q *req) error {
	e, err := q.entry()
	if err != nil {
		return err
	}
	notes, err := q.site.Store.Notes(q.ctx, e.ID)
	if err != nil {
		return err
	}
	var blocks []string
	for _, n := range notes {
		if !n.Resolved && n.BlockID != "" {
			blocks = append(blocks, n.BlockID)
		}
	}
	trig, _ := json.Marshal(map[string]any{"notesChanged": map[string]any{"blocks": blocks}})
	q.w.Header().Set("HX-Trigger", string(trig))
	return a.fragment(q, "editor", "notes", map[string]any{"E": e, "Notes": notes})
}

func (a *Admin) noteAdd(q *req) error {
	e, err := q.entry()
	if err != nil {
		return err
	}
	if _, err := q.site.Store.AddNote(q.ctx, site.Note{EntryID: e.ID, BlockID: q.r.FormValue("block_id"), Author: q.actor(), Body: q.r.FormValue("body")}); err != nil {
		return errStatus(http.StatusBadRequest, "%s", err.Error())
	}
	a.notify(q, a.watchers(q, e), "note", q.user.Name+" left a note on “"+e.Title+"”", q.entryLink(e)+"#notes")
	return a.notes(q)
}

func (a *Admin) noteResolve(q *req) error {
	e, err := q.entry()
	if err != nil {
		return err
	}
	if err := q.site.Store.ResolveNote(q.ctx, e.ID, q.pathInt("nid"), q.r.FormValue("resolved") != "0", q.actor()); err != nil {
		return err
	}
	return a.notes(q)
}

func (a *Admin) entryAssign(q *req) error {
	e, err := q.entry()
	if err != nil {
		return err
	}
	if !q.can(auth.CapEditAny) && !q.owns(e) {
		return errForbidden
	}
	if err := q.r.ParseForm(); err != nil {
		return err
	}
	members, _ := a.Auth.Members(q.ctx, q.site.Name)
	valid := map[int64]bool{}
	for _, m := range members {
		valid[m.User.ID] = true
	}
	before, _ := q.site.Store.Assignees(q.ctx, e.ID)
	had := map[int64]bool{}
	for _, id := range before {
		had[id] = true
	}
	var ids, added []int64
	for _, raw := range q.r.Form["users"] {
		id, _ := strconv.ParseInt(raw, 10, 64)
		if valid[id] {
			ids = append(ids, id)
			if !had[id] {
				added = append(added, id)
			}
		}
	}
	if err := q.site.Store.SetAssignees(q.ctx, e.ID, ids, q.actor()); err != nil {
		return err
	}
	a.notify(q, added, "assigned", q.user.Name+" assigned you to “"+e.Title+"”", q.entryLink(e))
	return q.back(q.entryLink(e), "Assignees saved")
}

func (a *Admin) presencePing(q *req) error {
	var in struct {
		Mode     string `json:"mode"`
		TakeOver bool   `json:"take_over"`
	}
	_ = json.NewDecoder(q.r.Body).Decode(&in)
	if in.Mode != "edit" && in.Mode != "suggest" {
		in.Mode = "read"
	}
	key := q.site.Name + "|" + q.r.PathValue("id")
	others, takenBy := a.presence.ping(key, q.user, in.Mode, in.TakeOver)
	list := make([]map[string]any, 0, len(others))
	for _, o := range others {
		list = append(list, map[string]any{"name": o.Name, "mode": o.Mode})
	}
	return q.json(http.StatusOK, map[string]any{"others": list, "taken_over_by": takenBy})
}

// ---------- suggestions ----------

func (a *Admin) suggestions(q *req) error {
	status := q.r.URL.Query().Get("status")
	list, err := q.site.Store.Suggestions(q.ctx, 0, status)
	if err != nil {
		return err
	}
	return a.render(q, "suggestions", "Suggestions", "suggestions", map[string]any{"List": list, "Status": firstNonEmpty(status, "pending")})
}

// SuggestionGroup is the ops of one suggestion about one block.
type SuggestionGroup struct {
	Subject string
	Ops     []content.Op
	Summary []string
}

func (a *Admin) suggestion(q *req) error {
	sg, err := q.site.Store.GetSuggestion(q.ctx, q.pathInt("sid"))
	if err != nil {
		return err
	}
	e, err := q.site.Store.GetEntry(q.ctx, sg.EntryID)
	if err != nil {
		return err
	}
	base := e.Doc
	if sg.BaseVersion != e.Version {
		if d, _, err := q.site.Store.RevisionDoc(q.ctx, e.ID, sg.BaseVersion); err == nil {
			base = d
		}
	}
	after, _, applyErr := content.Apply(base, sg.Ops)
	var rows []content.DiffRow
	if applyErr == nil {
		rows = content.VisualDiff(base, after)
	}
	var groups []SuggestionGroup
	idx := map[string]int{}
	for _, op := range sg.Ops {
		s := site.OpSubject(op)
		i, ok := idx[s]
		if !ok {
			i = len(groups)
			idx[s] = i
			groups = append(groups, SuggestionGroup{Subject: s})
		}
		groups[i].Ops = append(groups[i].Ops, op)
		groups[i].Summary = append(groups[i].Summary, opSummary(op))
	}
	return a.render(q, "suggestion", fmt.Sprintf("Suggestion %d", sg.ID), "suggestions", map[string]any{
		"S": sg, "E": e, "Rows": rows, "Groups": groups, "ApplyErr": applyErr, "Stale": sg.BaseVersion != e.Version,
		"CanDecide": q.can(auth.CapReview) && sg.Status == "pending",
	})
}

func opSummary(op content.Op) string {
	switch op.Op {
	case "insert_block":
		return "add " + op.Block.Type + ": " + trimText(content.BlockText(op.Block))
	case "delete_block":
		return "delete block"
	case "move_block":
		return "move block"
	case "update_block":
		parts := []string{}
		if op.Content != nil {
			parts = append(parts, "text: "+trimText(content.InlineText(*op.Content)))
		}
		for k := range op.Props {
			parts = append(parts, k)
		}
		return "change " + strings.Join(parts, ", ")
	case "replace_text":
		return fmt.Sprintf("replace %q with %q", op.Find, op.Replace)
	case "set_meta":
		b, _ := json.Marshal(op.Meta)
		return "entry fields: " + trimText(string(b))
	}
	return op.Op
}

func trimText(s string) string {
	r := []rune(s)
	if len(r) > 120 {
		return string(r[:120]) + "…"
	}
	return s
}

func (a *Admin) suggestionDecide(q *req) error {
	sid := q.pathInt("sid")
	sg, err := q.site.Store.GetSuggestion(q.ctx, sid)
	if err != nil {
		return err
	}
	if err := q.r.ParseForm(); err != nil {
		return err
	}
	accept := q.r.FormValue("decision") == "accept"
	only := q.r.Form["blocks"]
	if q.r.FormValue("decision") == "accept_all" {
		accept, only = true, nil
	}
	if _, err := q.site.Store.DecideSuggestion(q.ctx, sid, accept, only, q.actor()); err != nil {
		return errStatus(http.StatusBadRequest, "%s", err.Error())
	}
	verb := "rejected"
	if accept {
		verb = "accepted"
	}
	if id, ok := strings.CutPrefix(sg.Actor, "user:"); ok {
		uid, _ := strconv.ParseInt(id, 10, 64)
		a.notify(q, []int64{uid}, "suggestion", q.user.Name+" "+verb+" your suggestion on “"+sg.EntryTitle+"”", q.base()+"/entries/"+strconv.FormatInt(sg.EntryID, 10))
	}
	return q.back(q.base()+"/entries/"+strconv.FormatInt(sg.EntryID, 10), "Suggestion "+verb)
}

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}
