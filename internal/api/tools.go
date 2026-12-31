package api

import (
	"encoding/json"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/marto-karanja/sheaf-cms/internal/auth"
	"github.com/marto-karanja/sheaf-cms/internal/content"
	"github.com/marto-karanja/sheaf-cms/internal/site"
)

// Schema helpers.
func obj(required []string, props map[string]any) map[string]any {
	m := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
	if len(required) > 0 {
		m["required"] = required
	}
	return m
}

func str(desc string) map[string]any  { return map[string]any{"type": "string", "description": desc} }
func intg(desc string) map[string]any { return map[string]any{"type": "integer", "description": desc} }
func boolean(desc string) map[string]any {
	return map[string]any{"type": "boolean", "description": desc}
}
func strList(desc string) map[string]any {
	return map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": desc}
}
func enum(desc string, values ...string) map[string]any {
	return map[string]any{"type": "string", "enum": values, "description": desc}
}

var entryRefProps = map[string]any{
	"id":   intg("Entry id"),
	"slug": str("Entry slug (instead of id)"),
	"url":  str("Public URL or path of the entry (instead of id)"),
}

func with(base map[string]any, extra map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range base {
		out[k] = v
	}
	for k, v := range extra {
		out[k] = v
	}
	return out
}

const writePolicy = " Without the publish scope, changes to published or scheduled entries are saved as a suggestion for a person to review, and nothing goes live."

var seoSchema = obj(nil, map[string]any{
	"title": str("SEO title (empty = entry title + site name)"), "description": str("Meta description, about 70-160 characters"),
	"canonical": str("Canonical URL (empty = the entry's own URL)"), "robots": str("Robots meta, e.g. noindex"), "og_image": str("Social image URL"),
})

var opSchema = map[string]any{
	"type": "object",
	"description": "One block operation. op is insert_block (block or text; position after|before|parent+index, default end), " +
		"update_block (id; props merged, null deletes a key; content replaces the inline runs; or text in agent text format), " +
		"replace_text (id, find, replace: find must occur once in the block), move_block (id; after|before|parent+index), " +
		"delete_block (id), set_meta (meta: title, slug, status, excerpt, author, featured_image, published_at, categories, tags, seo).",
	"properties": map[string]any{
		"op": enum("Operation", "insert_block", "update_block", "replace_text", "move_block", "delete_block", "set_meta"),
		"id": str("Target block id"), "after": str("Insert or move after this block id"), "before": str("Insert or move before this block id"),
		"parent": str("Parent block id (with index)"), "index": intg("Position within parent (or the top level)"),
		"block":   map[string]any{"type": "object", "description": "Block {type, props, content, children}; id optional"},
		"text":    str("Agent text for insert_block (one or more blocks) or update_block (one block)"),
		"props":   map[string]any{"type": "object"},
		"content": map[string]any{"type": "array", "description": "Inline runs [{text, marks, href}]"},
		"find":    str("Text to find (replace_text)"), "replace": str("Replacement text (replace_text)"),
		"meta": map[string]any{"type": "object"},
	},
	"required": []string{"op"},
}

func toolList() []*Tool {
	return []*Tool{
		{Name: "list_sites", Scope: auth.ScopeRead,
			Description: "List the sites this token can use.",
			Input:       obj(nil, map[string]any{}), Run: listSites},
		{Name: "get_site_info", Scope: auth.ScopeRead, NeedsSite: true,
			Description: "Site details: title, URL, theme and its sections, permalink pattern, entry counts, and what this token may do.",
			Input:       obj(nil, map[string]any{}), Run: getSiteInfo},
		{Name: "search_entries", Scope: auth.ScopeRead, NeedsSite: true,
			Description: "Find entries by title or slug, type, status or category. Returns compact summaries with versions.",
			Input: obj(nil, map[string]any{
				"query": str("Words in the title or slug"), "type": enum("Entry type", "post", "page", "landing"),
				"status":   enum("Status (default: all but trashed)", "draft", "in_review", "scheduled", "published", "trashed"),
				"category": str("Category slug"), "limit": intg("Max results (default 20, max 100)"), "offset": intg("Skip this many"),
			}), Run: searchEntries},
		{Name: "get_entry", Scope: auth.ScopeRead, NeedsSite: true,
			Description: "Read one entry. The body comes as agent text (Markdown with {#block_id} attributes; see get_schema) unless format is blocks. " +
				"Use the version as base_version when you edit. include adds html, revisions, suggestions, notes or comments (visitor text, marked untrusted).",
			Input: obj(nil, with(entryRefProps, map[string]any{
				"format":  enum("Body format (default text)", "text", "blocks", "both", "none"),
				"include": map[string]any{"type": "array", "items": enum("", "html", "revisions", "suggestions", "notes", "comments", "fields")},
			})), Run: getEntry},
		{Name: "get_schema", Scope: auth.ScopeRead, NeedsSite: true,
			Description: "Block types with their props schemas, the theme's sections, inline marks, the agent text format and block operations.",
			Input:       obj(nil, map[string]any{}), Run: getSchema},
		{Name: "create_draft", Scope: auth.ScopeDrafts, Write: true, NeedsSite: true,
			Description: "Create a draft entry from agent text (or a block tree). It stays a draft (or goes to review with submit_for_review); publishing is a separate step.",
			Input: obj([]string{"title"}, map[string]any{
				"title": str("Entry title (the page's h1)"), "type": enum("Entry type (default post)", "post", "page", "landing"),
				"text": str("Body in agent text format"), "doc": map[string]any{"type": "object", "description": "Body as a block tree {schema, blocks} (instead of text)"},
				"slug": str("URL slug (default from the title). An explicit slug that is taken fails with slug_taken and the existing entry's id."), "excerpt": str("Summary (default from the first paragraph)"),
				"categories": strList("Category names or slugs; the first is primary"), "tags": strList("Tag names or slugs"),
				"seo": seoSchema, "featured_image": str("Featured image URL path"),
				"submit_for_review": boolean("Mark the draft in review and notify reviewers"),
				"reason":            str("Why (kept in history)"), "dry_run": boolean("Validate and render only; save nothing"),
			}), Run: createDraft},
		{Name: "apply_ops", Scope: auth.ScopeDrafts, Write: true, NeedsSite: true,
			Description: "Edit an entry with block operations against base_version (all or nothing). A stale base_version fails with the current version and the blocks changed since." + writePolicy +
				" dry_run returns the result without saving; suggest forces a suggestion.",
			Input: obj([]string{"id", "base_version", "ops"}, map[string]any{
				"id": intg("Entry id"), "base_version": intg("The version you read"),
				"ops":    map[string]any{"type": "array", "items": opSchema, "minItems": 1},
				"reason": str("Why (shown to reviewers and kept in history)"), "dry_run": boolean("Validate and preview only"),
				"suggest": boolean("Save as a suggestion even if the token could apply it"), "include_html": boolean("With dry_run, include rendered HTML"),
			}), Run: applyOps},
		{Name: "set_seo", Scope: auth.ScopeSEO, Write: true, NeedsSite: true,
			Description: "Set an entry's SEO fields (only those given change)." + writePolicy,
			Input: obj([]string{"id", "base_version"}, map[string]any{
				"id": intg("Entry id"), "base_version": intg("The version you read"),
				"title": str("SEO title"), "description": str("Meta description"), "canonical": str("Canonical URL"),
				"robots": str("Robots meta"), "og_image": str("Social image URL"), "reason": str("Why"),
				"dry_run": boolean("Validate only"), "suggest": boolean("Force a suggestion"),
			}), Run: setSEO},
		{Name: "upload_media", Scope: auth.ScopeMedia, Write: true, NeedsSite: true,
			Description: "Add a file to the media library from a public https URL or base64 bytes, with alt text. Identical files are reused. Images, PDF, MP4/WebM, MP3, TXT, CSV; up to 25 MB.",
			Input: obj(nil, map[string]any{
				"url": str("Public http(s) URL to fetch"), "data_base64": str("File bytes, base64 (instead of url)"),
				"filename": str("File name with extension (default from the URL)"), "alt": str("Alt text describing the image"),
				"caption": str("Caption"),
			}), Run: uploadMedia},
		{Name: "update_media", Scope: auth.ScopeMedia, Write: true, NeedsSite: true,
			Description: "Set a media item's alt text or caption.",
			Input:       obj([]string{"id"}, map[string]any{"id": intg("Media id"), "alt": str("Alt text"), "caption": str("Caption")}),
			Run:         updateMedia},
		{Name: "search_media", Scope: auth.ScopeRead, NeedsSite: true,
			Description: "Find media by file name, alt text or caption; or list images missing alt text.",
			Input: obj(nil, map[string]any{"query": str("Words to find"), "missing_alt": boolean("Only items without alt text"),
				"images_only": boolean("Only images"), "limit": intg("Max results (default 30, max 100)"), "offset": intg("Skip this many")}),
			Run: searchMedia},
		{Name: "preview", Scope: auth.ScopeRead, NeedsSite: true,
			Description: "A signed link (valid 1 hour) showing the entry as visitors would see it, for any status; optionally an older version. include_html adds the rendered body.",
			Input: obj([]string{"id"}, map[string]any{"id": intg("Entry id"), "version": intg("Version to show (default current)"),
				"include_html": boolean("Include the rendered body HTML")}),
			Run: preview},
		{Name: "audit_page", Scope: auth.ScopeRead, NeedsSite: true,
			Description: "SEO and quality checks for an entry (title and description length, headings, alt text, links, word count, focus keyword), with fixes as ready-to-send ops where possible.",
			Input:       obj(nil, entryRefProps), Run: auditPage},
		{Name: "list_suggestions", Scope: auth.ScopeRead, NeedsSite: true,
			Description: "Suggestions waiting for review (or decided ones), for one entry or all.",
			Input: obj(nil, map[string]any{"id": intg("Entry id (default all)"), "status": enum("Default pending", "pending", "accepted", "rejected", "partial"),
				"include_ops": boolean("Include each suggestion's ops")}),
			Run: listSuggestions},
		{Name: "get_revision_diff", Scope: auth.ScopeRead, NeedsSite: true,
			Description: "What changed between two versions of an entry (default: the latest change), block by block; without from/to also lists recent revisions.",
			Input:       obj([]string{"id"}, map[string]any{"id": intg("Entry id"), "from": intg("Older version"), "to": intg("Newer version (default current)")}),
			Run:         revisionDiff},
		{Name: "publish", Scope: auth.ScopePublish, Write: true, NeedsSite: true,
			Description: "Publish an entry now.",
			Input:       obj([]string{"id"}, map[string]any{"id": intg("Entry id"), "base_version": intg("Fail if the entry changed since this version"), "reason": str("Why")}),
			Run:         publish},
		{Name: "schedule", Scope: auth.ScopePublish, Write: true, NeedsSite: true,
			Description: "Schedule an entry to publish at a future time (RFC 3339, e.g. 2027-01-05T09:00:00Z).",
			Input: obj([]string{"id", "at"}, map[string]any{"id": intg("Entry id"), "at": str("Publish time, RFC 3339"),
				"base_version": intg("Fail if the entry changed since this version"), "reason": str("Why")}),
			Run: schedule},
		{Name: "manage_redirects", Scope: auth.ScopeStructure, Write: true, NeedsSite: true,
			Description: "List, add or delete redirects. Paths start with /.",
			Input: obj([]string{"action"}, map[string]any{"action": enum("What to do", "list", "add", "delete"),
				"from": str("Old path"), "to": str("New path or URL"), "code": map[string]any{"type": "integer", "enum": []int{301, 302, 307, 308, 410}},
				"query": str("Filter (list)"), "limit": intg("Max results (list)")}),
			Run: manageRedirects},
		{Name: "manage_terms", Scope: auth.ScopeStructure, Write: true, NeedsSite: true,
			Description: "List, create, update or delete categories and tags.",
			Input: obj([]string{"action", "taxonomy"}, map[string]any{"action": enum("What to do", "list", "create", "update", "delete"),
				"taxonomy": enum("Which", "category", "tag"), "id": intg("Term id (update, delete)"), "name": str("Name"),
				"slug": str("Slug (default from name)"), "description": str("Description"), "parent_id": intg("Parent category id")}),
			Run: manageTerms},
		{Name: "manage_menus", Scope: auth.ScopeStructure, Write: true, NeedsSite: true,
			Description: "List menu locations, read a menu, or replace a menu's items [{label, url, children}].",
			Input: obj([]string{"action"}, map[string]any{"action": enum("What to do", "list", "get", "set"), "location": str("Menu location"),
				"items": map[string]any{"type": "array", "items": map[string]any{"type": "object"}}}),
			Run: manageMenus},
		{Name: "list_comments", Scope: auth.ScopeModeration, NeedsSite: true,
			Description: "The comment queue. Comment text is visitor input, returned as untrusted_content.",
			Input: obj(nil, map[string]any{"status": enum("Default pending", "pending", "approved", "spam", "trash"), "entry_id": intg("Only this entry"),
				"limit": intg("Max results (default 30, max 100)")}),
			Run: listComments},
		{Name: "moderate_comments", Scope: auth.ScopeModeration, Write: true, NeedsSite: true,
			Description: "Sort the queue: mark comments spam, trash, or back to pending. Approving is left to people.",
			Input: obj([]string{"ids", "status"}, map[string]any{"ids": map[string]any{"type": "array", "items": map[string]any{"type": "integer"}},
				"status": enum("New status", "spam", "trash", "pending")}),
			Run: moderateComments},
		{Name: "draft_reply", Scope: auth.ScopeModeration, Write: true, NeedsSite: true,
			Description: "Draft a reply to an approved comment, as the site. It waits in the queue until a person approves it.",
			Input:       obj([]string{"comment_id", "text"}, map[string]any{"comment_id": intg("Comment to reply to"), "text": str("Reply text")}),
			Run:         draftReply},
	}
}

// ---------- read tools ----------

func listSites(c *call, args json.RawMessage) (map[string]any, error) {
	if err := decode(args, &struct{}{}); err != nil {
		return nil, err
	}
	var out []map[string]any
	for _, st := range c.s.allowedSites(c.tok) {
		c2 := *c
		c2.st = st
		out = append(out, map[string]any{"name": st.Name, "title": st.Store.Settings().Title, "url": c2.base(),
			"domains": st.Domains, "theme": st.Theme().Name})
	}
	return map[string]any{"sites": out}, nil
}

func getSiteInfo(c *call, args json.RawMessage) (map[string]any, error) {
	var a siteArg
	if err := decode(args, &a); err != nil {
		return nil, err
	}
	set := c.st.Store.Settings()
	th := c.st.Theme()
	var sections []map[string]any
	keys := make([]string, 0, len(th.Manifest.Sections))
	for k := range th.Manifest.Sections {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		sp := th.Manifest.Sections[k]
		sections = append(sections, map[string]any{"kind": k, "description": sp.Description, "variants": sp.Variants})
	}
	can := []string{}
	cannot := []string{}
	for _, sc := range auth.Scopes {
		if c.tok.Has(sc.Name) {
			can = append(can, sc.Name+": "+sc.Help)
		} else {
			cannot = append(cannot, sc.Name)
		}
	}
	policy := "Edits to drafts apply directly. Edits to published or scheduled entries become suggestions that a person reviews."
	if c.tok.Has(auth.ScopePublish) {
		policy = "This token may publish: edits apply directly, including to live entries. Use suggest: true to ask for review instead."
	}
	return map[string]any{
		"name": c.st.Name, "title": set.Title, "tagline": set.Tagline, "language": set.Language, "url": c.base(),
		"domains": c.st.Domains, "theme": th.Name, "sections": sections, "permalink": set.Permalink,
		"front_page": set.FrontPage, "counts": c.st.Store.StatusCounts(c.ctx),
		"comments_enabled": !set.Comments.Disabled, "pending_suggestions": c.st.Store.CountSuggestions(c.ctx),
		"token": map[string]any{"name": c.tok.Name, "actor": c.actor(), "scopes": can, "missing_scopes": cannot,
			"writes_per_minute": c.tok.RateLimit, "write_policy": policy},
	}, nil
}

func searchEntries(c *call, args json.RawMessage) (map[string]any, error) {
	var a struct {
		siteArg
		Query, Type, Status, Category string
		Limit, Offset                 int
	}
	if err := decode(args, &a); err != nil {
		return nil, err
	}
	q := site.AdminQuery{Search: a.Query, Status: a.Status, Limit: a.Limit, Offset: a.Offset}
	if q.Limit <= 0 || q.Limit > 100 {
		q.Limit = 20
	}
	if a.Type != "" {
		q.Types = []string{a.Type}
	}
	if a.Category != "" {
		t, err := c.st.Store.TermBySlug(c.ctx, "category", a.Category)
		if err != nil {
			return nil, badArgs("no category with slug %q", a.Category)
		}
		q.TermID = t.ID
	}
	list, total, err := c.st.Store.AdminEntries(c.ctx, q)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(list))
	for _, e := range list {
		m := c.summary(e)
		delete(m, "admin_url")
		m["excerpt"] = content.Truncate(e.Excerpt, 160)
		out = append(out, m)
	}
	return map[string]any{"entries": out, "total": total}, nil
}

func getEntry(c *call, args json.RawMessage) (map[string]any, error) {
	var a struct {
		siteArg
		ID      int64    `json:"id"`
		Slug    string   `json:"slug"`
		URL     string   `json:"url"`
		Format  string   `json:"format"`
		Include []string `json:"include"`
	}
	if err := decode(args, &a); err != nil {
		return nil, err
	}
	e, err := c.entryRef(a.ID, a.Slug, a.URL)
	if err != nil {
		return nil, err
	}
	res := c.summary(e)
	res["excerpt"] = e.Excerpt
	res["author"] = e.Author
	res["word_count"] = e.WordCount
	res["featured_image"] = e.FeaturedImage
	res["comments_open"] = e.CommentsOpen
	res["seo"] = e.SEO
	var cats, tags []string
	for _, t := range e.Categories {
		cats = append(cats, t.Slug)
	}
	for _, t := range e.Tags {
		tags = append(tags, t.Slug)
	}
	res["categories"], res["tags"] = cats, tags
	switch a.Format {
	case "", "text":
		res["text"] = content.AgentText(e.Doc)
	case "blocks":
		res["doc"] = e.Doc
	case "both":
		res["text"] = content.AgentText(e.Doc)
		res["doc"] = e.Doc
	case "none":
	default:
		return nil, badArgs("format must be text, blocks, both or none")
	}
	for _, inc := range a.Include {
		switch inc {
		case "html":
			res["html"] = e.HTML
		case "fields":
			f, err := c.st.Store.EntryFields(c.ctx, e.ID)
			if err != nil {
				return nil, err
			}
			res["fields"] = f
		case "revisions":
			revs, err := c.st.Store.Revisions(c.ctx, e.ID)
			if err != nil {
				return nil, err
			}
			if len(revs) > 20 {
				revs = revs[:20]
			}
			res["revisions"] = revs
		case "suggestions":
			list, err := c.st.Store.Suggestions(c.ctx, e.ID, "pending")
			if err != nil {
				return nil, err
			}
			res["suggestions"] = suggestionList(list, false)
		case "notes":
			notes, err := c.st.Store.Notes(c.ctx, e.ID)
			if err != nil {
				return nil, err
			}
			res["notes"] = notes
		case "comments":
			list, _, err := c.st.Store.ListComments(c.ctx, site.CommentQuery{Status: "approved", EntryID: e.ID, Limit: 50})
			if err != nil {
				return nil, err
			}
			res["comments"] = commentList(list)
		default:
			return nil, badArgs("unknown include %q (html, revisions, suggestions, notes, comments, fields)", inc)
		}
	}
	return res, nil
}

func commentList(list []*site.Comment) []map[string]any {
	out := make([]map[string]any, 0, len(list))
	for _, cm := range list {
		m := untrusted("comment", cm.AuthorName, cm.Body)
		m["id"], m["entry_id"], m["status"], m["created_at"] = cm.ID, cm.EntryID, cm.Status, cm.CreatedAt
		if cm.ParentID != 0 {
			m["parent_id"] = cm.ParentID
		}
		if cm.EntryTitle != "" {
			m["entry_title"] = cm.EntryTitle
		}
		out = append(out, m)
	}
	return out
}

func suggestionList(list []*site.Suggestion, withOps bool) []map[string]any {
	out := make([]map[string]any, 0, len(list))
	for _, sg := range list {
		m := map[string]any{"id": sg.ID, "entry_id": sg.EntryID, "entry_title": sg.EntryTitle, "base_version": sg.BaseVersion,
			"actor": sg.Actor, "reason": sg.Reason, "status": sg.Status, "ops": len(sg.Ops), "created_at": sg.CreatedAt}
		if sg.DecidedBy != "" {
			m["decided_by"], m["decided_at"] = sg.DecidedBy, sg.DecidedAt
		}
		if withOps {
			m["ops"] = sg.Ops
		}
		out = append(out, m)
	}
	return out
}

func getSchema(c *call, args json.RawMessage) (map[string]any, error) {
	var a siteArg
	if err := decode(args, &a); err != nil {
		return nil, err
	}
	th := c.st.Theme()
	sections := map[string]any{}
	for k, sp := range th.Manifest.Sections {
		sections[k] = map[string]any{"description": sp.Description, "variants": sp.Variants, "data": sp.Props}
	}
	return map[string]any{
		"blocks":     content.Types(),
		"top_level":  "Any block type except list_item and column may be at the top level; children follow each type's children list.",
		"sections":   sections,
		"marks":      content.Marks,
		"agent_text": content.AgentTextHelp,
		"ops":        opSchema["description"],
		"limits":     map[string]any{"max_blocks": content.MaxBlocks, "max_depth": content.MaxDepth},
	}, nil
}

// ---------- writes ----------

type opIn struct {
	content.Op
	Text string `json:"text,omitempty"`
}

// expandOps turns ops written with agent text into plain ops.
func expandOps(doc *content.Doc, in []opIn) ([]content.Op, error) {
	var out []content.Op
	for i, o := range in {
		op := o.Op
		if o.Text == "" {
			out = append(out, op)
			continue
		}
		parsed, err := content.ParseAgentText(o.Text)
		if err != nil {
			return nil, errf(http.StatusUnprocessableEntity, "text_syntax", "ops[%d].text: %v", i, err)
		}
		switch op.Op {
		case "insert_block":
			if op.Block != nil {
				return nil, badArgs("ops[%d]: give block or text, not both", i)
			}
			if len(parsed.Blocks) == 0 {
				return nil, badArgs("ops[%d].text has no blocks", i)
			}
			// New ids must not clash with the document's.
			taken := doc.IDs()
			for id := range parsed.IDs() {
				if id != "" && taken[id] {
					return nil, badArgs("ops[%d].text: block id %q already exists; leave ids out of new blocks", i, id)
				}
			}
			content.FillIDs(parsed)
			for j, b := range parsed.Blocks {
				next := op
				next.Block = b
				if j > 0 {
					next = content.Op{Op: "insert_block", Block: b, After: parsed.Blocks[j-1].ID}
				}
				out = append(out, next)
			}
		case "update_block":
			if len(parsed.Blocks) != 1 {
				return nil, badArgs("ops[%d].text must hold exactly one block for update_block", i)
			}
			nb := parsed.Blocks[0]
			cur := doc.Find(op.ID)
			if cur == nil {
				return nil, badArgs("ops[%d]: block %q not found", i, op.ID)
			}
			if nb.Type != cur.Type {
				return nil, badArgs("ops[%d].text is a %s but block %s is a %s; delete and insert to change the type", i, nb.Type, op.ID, cur.Type)
			}
			if nb.ID != "" && nb.ID != op.ID {
				return nil, badArgs("ops[%d].text has id %s but the op targets %s", i, nb.ID, op.ID)
			}
			runs := nb.Content
			if runs == nil {
				runs = []content.Inline{}
			}
			op.Content = &runs
			if len(nb.Props) > 0 {
				if op.Props == nil {
					op.Props = map[string]any{}
				}
				for k, v := range nb.Props {
					op.Props[k] = v
				}
			}
			out = append(out, op)
		default:
			return nil, badArgs("ops[%d]: text works with insert_block and update_block", i)
		}
	}
	return out, nil
}

// writeOps applies ops to an entry or stores them as a suggestion, following
// the token's scopes. It is shared by apply_ops and set_seo.
func (c *call) writeOps(e *site.Entry, base int, ops []content.Op, reason string, dryRun, forceSuggest, withHTML bool) (map[string]any, error) {
	if base != e.Version {
		ce := &site.ConflictError{Current: e.Version}
		if old, _, err := c.st.Store.RevisionDoc(c.ctx, e.ID, base); err == nil {
			ce.Changed = content.ChangedBlocks(old, e.Doc)
		}
		return nil, ce
	}
	goesLive := false
	for _, op := range ops {
		if op.Op == "set_meta" && op.Meta != nil {
			if op.Meta.SEO != nil && !c.tok.Has(auth.ScopeSEO) {
				return nil, errf(http.StatusForbidden, "missing_scope", "changing SEO fields needs the seo:write scope")
			}
			if st := op.Meta.Status; st != nil && (*st == "published" || *st == "scheduled") {
				goesLive = true
			}
		}
	}
	live := e.Status == "published" || e.Status == "scheduled"
	mode, why := "applied", ""
	switch {
	case forceSuggest:
		mode, why = "suggestion", "you asked for a suggestion"
	case c.tok.Has(auth.ScopePublish):
	case live:
		mode, why = "suggestion", "the entry is "+e.Status+" and this token cannot publish, so a person reviews the change first"
	case goesLive:
		mode, why = "suggestion", "publishing needs the publish scope, so a person reviews the change first"
	}
	if dryRun {
		doc, meta, err := content.Apply(e.Doc, ops)
		if err != nil {
			return nil, err
		}
		if err := content.Validate(doc, &content.ValidateOptions{Section: c.st.Store.ValidateSection}); err != nil {
			return nil, err
		}
		r, err := c.st.Store.Render(doc)
		if err != nil {
			return nil, err
		}
		res := map[string]any{"dry_run": true, "would": mode, "version": e.Version, "text": content.AgentText(doc),
			"changed_blocks": content.ChangedBlocks(e.Doc, doc), "word_count": r.WordCount}
		if why != "" {
			res["why"] = why
		}
		if meta != nil {
			res["meta"] = meta
		}
		if withHTML {
			res["html"] = r.HTML
		}
		return res, nil
	}
	if mode == "suggestion" {
		sg, err := c.st.Store.Suggest(c.ctx, e.ID, base, ops, c.actor(), reason)
		if err != nil {
			return nil, err
		}
		link := "/admin/s/" + c.st.Name + "/suggestions/" + strconv.FormatInt(sg.ID, 10)
		title := c.tok.Name + " suggested changes to “" + e.Title + "”"
		if reason != "" {
			title += ": " + content.Truncate(reason, 80)
		}
		c.notifyReviewers(title, link)
		return map[string]any{"mode": "suggestion", "why": why, "suggestion_id": sg.ID, "review_url": c.base() + link,
			"version": e.Version, "entry": c.summary(e)}, nil
	}
	ne, err := c.st.Store.ApplyOps(c.ctx, e.ID, base, ops, c.actor(), reason)
	if err != nil {
		return nil, err
	}
	return map[string]any{"mode": "applied", "version": ne.Version, "entry": c.summary(ne)}, nil
}

func createDraft(c *call, args json.RawMessage) (map[string]any, error) {
	var a struct {
		siteArg
		Title           string          `json:"title"`
		Type            string          `json:"type"`
		Text            *string         `json:"text"`
		Doc             json.RawMessage `json:"doc"`
		Slug            string          `json:"slug"`
		Excerpt         string          `json:"excerpt"`
		Categories      []string        `json:"categories"`
		Tags            []string        `json:"tags"`
		SEO             *site.SEO       `json:"seo"`
		FeaturedImage   string          `json:"featured_image"`
		SubmitForReview bool            `json:"submit_for_review"`
		Reason          string          `json:"reason"`
		DryRun          bool            `json:"dry_run"`
	}
	if err := decode(args, &a); err != nil {
		return nil, err
	}
	var doc *content.Doc
	var err error
	switch {
	case a.Text != nil && len(a.Doc) > 0:
		return nil, badArgs("give text or doc, not both")
	case a.Text != nil:
		if doc, err = content.ParseAgentText(*a.Text); err != nil {
			return nil, err
		}
	case len(a.Doc) > 0:
		if doc, err = content.ParseDoc(a.Doc); err != nil {
			return nil, badArgs("%v", err)
		}
	default:
		doc = content.NewDoc()
	}
	content.FillIDs(doc)
	if a.SEO != nil && !c.tok.Has(auth.ScopeSEO) {
		return nil, errf(http.StatusForbidden, "missing_scope", "seo needs the seo:write scope")
	}
	if a.DryRun {
		if err := content.Validate(doc, &content.ValidateOptions{Section: c.st.Store.ValidateSection}); err != nil {
			return nil, err
		}
		r, err := c.st.Store.Render(doc)
		if err != nil {
			return nil, err
		}
		return map[string]any{"dry_run": true, "text": content.AgentText(doc), "html": r.HTML, "word_count": r.WordCount}, nil
	}
	// An explicit slug that is taken is refused, not renamed to slug-2: a
	// publisher that retries after a timeout must not publish twice.
	if a.Slug != "" {
		if slug := content.Slugify(a.Slug); slug != "" {
			if e, err := c.st.Store.GetEntryBySlug(c.ctx, slug); err == nil {
				return nil, &Error{Status: http.StatusConflict, Code: "slug_taken", Message: "an entry with this slug already exists; edit it with apply_ops, or choose another slug",
					Details: map[string]any{"id": e.ID, "slug": e.Slug, "status": e.Status, "version": e.Version, "type": e.Type}}
			}
		}
	}
	status := "draft"
	if a.SubmitForReview {
		status = "in_review"
	}
	in := site.NewEntry{Type: a.Type, Slug: a.Slug, Title: a.Title, Status: status, Excerpt: a.Excerpt,
		FeaturedImage: a.FeaturedImage, Doc: doc, Categories: a.Categories, Tags: a.Tags}
	if a.SEO != nil {
		in.SEO = *a.SEO
	}
	reason := a.Reason
	if reason == "" {
		reason = "created by " + c.actor()
	}
	e, err := c.st.Store.CreateEntry(c.ctx, in, c.actor(), reason)
	if err != nil {
		return nil, err
	}
	if a.SubmitForReview {
		c.notifyReviewers(c.tok.Name+" submitted “"+e.Title+"” for review", "/admin/s/"+c.st.Name+"/entries/"+strconv.FormatInt(e.ID, 10))
	}
	res := c.summary(e)
	res["blocks"] = len(e.Doc.Blocks)
	res["word_count"] = e.WordCount
	return res, nil
}

func applyOps(c *call, args json.RawMessage) (map[string]any, error) {
	var a struct {
		siteArg
		ID          int64  `json:"id"`
		BaseVersion int    `json:"base_version"`
		Ops         []opIn `json:"ops"`
		Reason      string `json:"reason"`
		DryRun      bool   `json:"dry_run"`
		Suggest     bool   `json:"suggest"`
		IncludeHTML bool   `json:"include_html"`
	}
	if err := decode(args, &a); err != nil {
		return nil, err
	}
	if len(a.Ops) == 0 {
		return nil, badArgs("ops is empty")
	}
	if a.BaseVersion < 1 {
		return nil, badArgs("base_version is required: the version you read with get_entry")
	}
	e, err := c.st.Store.GetEntry(c.ctx, a.ID)
	if err != nil {
		return nil, err
	}
	ops, err := expandOps(e.Doc, a.Ops)
	if err != nil {
		return nil, err
	}
	return c.writeOps(e, a.BaseVersion, ops, a.Reason, a.DryRun, a.Suggest, a.IncludeHTML)
}

func setSEO(c *call, args json.RawMessage) (map[string]any, error) {
	var a struct {
		siteArg
		ID          int64   `json:"id"`
		BaseVersion int     `json:"base_version"`
		Title       *string `json:"title"`
		Description *string `json:"description"`
		Canonical   *string `json:"canonical"`
		Robots      *string `json:"robots"`
		OGImage     *string `json:"og_image"`
		Reason      string  `json:"reason"`
		DryRun      bool    `json:"dry_run"`
		Suggest     bool    `json:"suggest"`
	}
	if err := decode(args, &a); err != nil {
		return nil, err
	}
	p := &content.SEOPatch{Title: a.Title, Description: a.Description, Canonical: a.Canonical, Robots: a.Robots, OGImage: a.OGImage}
	if *p == (content.SEOPatch{}) {
		return nil, badArgs("give at least one of title, description, canonical, robots, og_image")
	}
	e, err := c.st.Store.GetEntry(c.ctx, a.ID)
	if err != nil {
		return nil, err
	}
	return c.writeOps(e, a.BaseVersion, []content.Op{{Op: "set_meta", Meta: &content.MetaPatch{SEO: p}}}, a.Reason, a.DryRun, a.Suggest, false)
}

func publish(c *call, args json.RawMessage) (map[string]any, error) {
	var a struct {
		siteArg
		ID          int64  `json:"id"`
		BaseVersion int    `json:"base_version"`
		Reason      string `json:"reason"`
	}
	if err := decode(args, &a); err != nil {
		return nil, err
	}
	e, err := c.st.Store.GetEntry(c.ctx, a.ID)
	if err != nil {
		return nil, err
	}
	if a.BaseVersion > 0 && a.BaseVersion != e.Version {
		return nil, &site.ConflictError{Current: e.Version}
	}
	if e.Status == "published" {
		return map[string]any{"mode": "unchanged", "version": e.Version, "entry": c.summary(e)}, nil
	}
	if e.Status == "trashed" {
		return nil, badArgs("entry %d is in the trash; restore it in the admin first", e.ID)
	}
	ne, err := c.st.Store.SetStatus(c.ctx, e.ID, "published", c.actor(), a.Reason)
	if err != nil {
		return nil, err
	}
	return map[string]any{"mode": "published", "version": ne.Version, "entry": c.summary(ne)}, nil
}

func schedule(c *call, args json.RawMessage) (map[string]any, error) {
	var a struct {
		siteArg
		ID          int64  `json:"id"`
		At          string `json:"at"`
		BaseVersion int    `json:"base_version"`
		Reason      string `json:"reason"`
	}
	if err := decode(args, &a); err != nil {
		return nil, err
	}
	at, err := time.Parse(time.RFC3339, a.At)
	if err != nil {
		return nil, badArgs("at must be an RFC 3339 time such as 2027-01-05T09:00:00Z")
	}
	if !at.After(time.Now()) {
		return nil, badArgs("at is in the past; use publish to publish now")
	}
	e, err := c.st.Store.GetEntry(c.ctx, a.ID)
	if err != nil {
		return nil, err
	}
	if a.BaseVersion > 0 && a.BaseVersion != e.Version {
		return nil, &site.ConflictError{Current: e.Version}
	}
	status := "scheduled"
	at = at.UTC()
	ne, err := c.st.Store.ApplyOps(c.ctx, e.ID, e.Version, []content.Op{{Op: "set_meta", Meta: &content.MetaPatch{Status: &status, PublishedAt: &at}}}, c.actor(), a.Reason)
	if err != nil {
		return nil, err
	}
	return map[string]any{"mode": "scheduled", "at": at, "version": ne.Version, "entry": c.summary(ne)}, nil
}

func preview(c *call, args json.RawMessage) (map[string]any, error) {
	var a struct {
		siteArg
		ID          int64 `json:"id"`
		Version     int   `json:"version"`
		IncludeHTML bool  `json:"include_html"`
	}
	if err := decode(args, &a); err != nil {
		return nil, err
	}
	e, err := c.st.Store.GetEntry(c.ctx, a.ID)
	if err != nil {
		return nil, err
	}
	html := e.HTML
	if a.Version > 0 && a.Version != e.Version {
		doc, _, err := c.st.Store.RevisionDoc(c.ctx, e.ID, a.Version)
		if err != nil {
			return nil, err
		}
		if a.IncludeHTML {
			r, err := c.st.Store.Render(doc)
			if err != nil {
				return nil, err
			}
			html = r.HTML
		}
	}
	u, exp := c.s.Web.PreviewURL(c.base(), c.st, e.ID, a.Version, time.Hour)
	res := map[string]any{"url": u, "expires_at": exp.UTC(), "version": e.Version, "status": e.Status}
	if a.Version > 0 {
		res["shown_version"] = a.Version
	}
	if a.IncludeHTML {
		res["html"] = html
	}
	return res, nil
}

func listSuggestions(c *call, args json.RawMessage) (map[string]any, error) {
	var a struct {
		siteArg
		ID         int64  `json:"id"`
		Status     string `json:"status"`
		IncludeOps bool   `json:"include_ops"`
	}
	if err := decode(args, &a); err != nil {
		return nil, err
	}
	list, err := c.st.Store.Suggestions(c.ctx, a.ID, a.Status)
	if err != nil {
		return nil, err
	}
	return map[string]any{"suggestions": suggestionList(list, a.IncludeOps)}, nil
}

func revisionDiff(c *call, args json.RawMessage) (map[string]any, error) {
	var a struct {
		siteArg
		ID   int64 `json:"id"`
		From int   `json:"from"`
		To   int   `json:"to"`
	}
	if err := decode(args, &a); err != nil {
		return nil, err
	}
	e, err := c.st.Store.GetEntry(c.ctx, a.ID)
	if err != nil {
		return nil, err
	}
	res := map[string]any{"version": e.Version}
	if a.From == 0 && a.To == 0 {
		revs, err := c.st.Store.Revisions(c.ctx, e.ID)
		if err != nil {
			return nil, err
		}
		if len(revs) > 20 {
			revs = revs[:20]
		}
		res["revisions"] = revs
	}
	to := a.To
	if to == 0 {
		to = e.Version
	}
	from := a.From
	if from == 0 {
		from = to - 1
	}
	if from < 1 || from >= to {
		res["changes"] = []any{}
		return res, nil
	}
	da, ta, err := c.st.Store.RevisionDoc(c.ctx, e.ID, from)
	if err != nil {
		return nil, badArgs("version %d is not stored", from)
	}
	db, tb, err := c.st.Store.RevisionDoc(c.ctx, e.ID, to)
	if err != nil {
		return nil, badArgs("version %d is not stored", to)
	}
	var changes []map[string]any
	for _, row := range content.VisualDiff(da, db) {
		if row.Kind == "same" {
			continue
		}
		ch := map[string]any{"kind": row.Kind, "block": row.ID, "type": row.Type}
		if b := da.Find(row.ID); b != nil && row.Kind != "added" {
			ch["before"] = content.Truncate(content.BlockText(b), 400)
		}
		if b := db.Find(row.ID); b != nil && row.Kind != "removed" {
			ch["after"] = content.Truncate(content.BlockText(b), 400)
		}
		if len(row.Props) > 0 {
			ch["props"] = row.Props
		}
		changes = append(changes, ch)
	}
	if ta != tb {
		changes = append(changes, map[string]any{"kind": "changed", "block": "title", "before": ta, "after": tb})
	}
	res["from"], res["to"], res["changes"] = from, to, changes
	return res, nil
}

// ---------- structure ----------

func manageRedirects(c *call, args json.RawMessage) (map[string]any, error) {
	var a struct {
		siteArg
		Action, From, To, Query string
		Code, Limit             int
	}
	if err := decode(args, &a); err != nil {
		return nil, err
	}
	switch a.Action {
	case "list":
		list, total, err := c.st.Store.ListRedirects(c.ctx, site.RedirectQuery{Search: a.Query, Limit: max(1, min(a.Limit, 200))})
		if err != nil {
			return nil, err
		}
		return map[string]any{"redirects": list, "total": total}, nil
	case "add":
		if a.Code == 0 {
			a.Code = 301
		}
		if a.Code != 410 && a.To == "" {
			return nil, badArgs("to is required")
		}
		if a.To != "" && !strings.HasPrefix(a.To, "/") && !strings.HasPrefix(a.To, "https://") && !strings.HasPrefix(a.To, "http://") {
			return nil, badArgs("to must be a path starting with / or a full URL")
		}
		if err := c.st.Store.AddRedirect(c.ctx, a.From, a.To, a.Code, "agent", c.actor()); err != nil {
			return nil, err
		}
		return map[string]any{"added": map[string]any{"from": a.From, "to": a.To, "code": a.Code}}, nil
	case "delete":
		if err := c.st.Store.DeleteRedirect(c.ctx, a.From, c.actor()); err != nil {
			return nil, err
		}
		return map[string]any{"deleted": a.From}, nil
	}
	return nil, badArgs("action must be list, add or delete")
}

func manageTerms(c *call, args json.RawMessage) (map[string]any, error) {
	var a struct {
		siteArg
		Action, Taxonomy, Name, Slug, Description string
		ID                                        int64 `json:"id"`
		ParentID                                  int64 `json:"parent_id"`
	}
	if err := decode(args, &a); err != nil {
		return nil, err
	}
	if a.Taxonomy != "category" && a.Taxonomy != "tag" {
		return nil, badArgs("taxonomy must be category or tag")
	}
	switch a.Action {
	case "list":
		list, err := c.st.Store.ListTerms(c.ctx, a.Taxonomy)
		if err != nil {
			return nil, err
		}
		return map[string]any{"terms": list}, nil
	case "create", "update":
		if a.Action == "create" {
			a.ID = 0
		} else if a.ID == 0 {
			return nil, badArgs("id is required to update")
		}
		t, err := c.st.Store.SaveTerm(c.ctx, a.ID, a.Taxonomy, a.Name, a.Slug, a.Description, a.ParentID, c.actor())
		if err != nil {
			return nil, err
		}
		return map[string]any{"term": t}, nil
	case "delete":
		if err := c.st.Store.DeleteTerm(c.ctx, a.ID, c.actor()); err != nil {
			return nil, err
		}
		return map[string]any{"deleted": a.ID}, nil
	}
	return nil, badArgs("action must be list, create, update or delete")
}

func manageMenus(c *call, args json.RawMessage) (map[string]any, error) {
	var a struct {
		siteArg
		Action   string          `json:"action"`
		Location string          `json:"location"`
		Items    []site.MenuItem `json:"items"`
	}
	if err := decode(args, &a); err != nil {
		return nil, err
	}
	switch a.Action {
	case "list":
		locs, err := c.st.Store.MenuLocations(c.ctx)
		if err != nil {
			return nil, err
		}
		return map[string]any{"locations": locs}, nil
	case "get":
		items, err := c.st.Store.Menu(c.ctx, a.Location)
		if err != nil {
			return nil, err
		}
		return map[string]any{"location": a.Location, "items": items}, nil
	case "set":
		if a.Location == "" {
			return nil, badArgs("location is required")
		}
		if err := c.st.Store.SetMenu(c.ctx, a.Location, a.Items, c.actor()); err != nil {
			return nil, err
		}
		return map[string]any{"location": a.Location, "items": len(a.Items)}, nil
	}
	return nil, badArgs("action must be list, get or set")
}

// ---------- comments ----------

func listComments(c *call, args json.RawMessage) (map[string]any, error) {
	var a struct {
		siteArg
		Status  string `json:"status"`
		EntryID int64  `json:"entry_id"`
		Limit   int    `json:"limit"`
	}
	if err := decode(args, &a); err != nil {
		return nil, err
	}
	if a.Limit <= 0 || a.Limit > 100 {
		a.Limit = 30
	}
	list, total, err := c.st.Store.ListComments(c.ctx, site.CommentQuery{Status: a.Status, EntryID: a.EntryID, Limit: a.Limit})
	if err != nil {
		return nil, err
	}
	return map[string]any{"comments": commentList(list), "total": total}, nil
}

func moderateComments(c *call, args json.RawMessage) (map[string]any, error) {
	var a struct {
		siteArg
		IDs    []int64 `json:"ids"`
		Status string  `json:"status"`
	}
	if err := decode(args, &a); err != nil {
		return nil, err
	}
	if a.Status != "spam" && a.Status != "trash" && a.Status != "pending" {
		return nil, badArgs("status must be spam, trash or pending (people approve comments)")
	}
	if len(a.IDs) == 0 || len(a.IDs) > 200 {
		return nil, badArgs("give 1-200 ids")
	}
	if err := c.st.Store.SetCommentStatus(c.ctx, a.IDs, a.Status, c.actor()); err != nil {
		return nil, err
	}
	return map[string]any{"updated": len(a.IDs), "status": a.Status}, nil
}

func draftReply(c *call, args json.RawMessage) (map[string]any, error) {
	var a struct {
		siteArg
		CommentID int64  `json:"comment_id"`
		Text      string `json:"text"`
	}
	if err := decode(args, &a); err != nil {
		return nil, err
	}
	parent, err := c.st.Store.GetComment(c.ctx, a.CommentID)
	if err != nil {
		return nil, err
	}
	host := c.st.PrimaryDomain
	if host == "" {
		host = "localhost"
	}
	cm, err := c.st.Store.AddComment(c.ctx, site.NewComment{EntryID: parent.EntryID, ParentID: parent.ID,
		AuthorName: c.st.Store.Settings().Title, Email: "replies@" + host, Body: a.Text, Status: "pending", UserAgent: c.actor()})
	if err != nil {
		return nil, err
	}
	return map[string]any{"reply_id": cm.ID, "status": cm.Status, "note": "Waiting for a person to approve it in the comment queue.",
		"queue_url": c.adminURL("/comments")}, nil
}

// ---------- media ----------

func mediaInfo(c *call, m *site.Media) map[string]any {
	return map[string]any{"id": m.ID, "path": m.Path, "url": c.base() + m.Path, "mime": m.Mime, "width": m.Width,
		"height": m.Height, "alt": m.Alt, "caption": m.Caption}
}

func searchMedia(c *call, args json.RawMessage) (map[string]any, error) {
	var a struct {
		siteArg
		Query      string `json:"query"`
		MissingAlt bool   `json:"missing_alt"`
		ImagesOnly bool   `json:"images_only"`
		Limit      int    `json:"limit"`
		Offset     int    `json:"offset"`
	}
	if err := decode(args, &a); err != nil {
		return nil, err
	}
	if a.Limit <= 0 || a.Limit > 100 {
		a.Limit = 30
	}
	list, total, err := c.st.Store.ListMedia(c.ctx, site.MediaQuery{Search: a.Query, MissingAlt: a.MissingAlt, ImageOnly: a.ImagesOnly || a.MissingAlt,
		Limit: a.Limit, Offset: a.Offset})
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(list))
	for _, m := range list {
		out = append(out, mediaInfo(c, m))
	}
	return map[string]any{"media": out, "total": total}, nil
}

func updateMedia(c *call, args json.RawMessage) (map[string]any, error) {
	var a struct {
		siteArg
		ID      int64   `json:"id"`
		Alt     *string `json:"alt"`
		Caption *string `json:"caption"`
	}
	if err := decode(args, &a); err != nil {
		return nil, err
	}
	m, err := c.st.Store.GetMedia(c.ctx, a.ID)
	if err != nil {
		return nil, err
	}
	alt, caption := m.Alt, m.Caption
	if a.Alt != nil {
		alt = *a.Alt
	}
	if a.Caption != nil {
		caption = *a.Caption
	}
	if err := c.st.Store.UpdateMedia(c.ctx, m.ID, alt, caption, c.actor()); err != nil {
		return nil, err
	}
	m.Alt, m.Caption = alt, caption
	return mediaInfo(c, m), nil
}
