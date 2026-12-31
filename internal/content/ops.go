package content

import (
	"fmt"
	"strings"
	"time"
)

// Op is one block operation. The editor and agents send the same ops.
//
//	insert_block  block, and one of after | before | parent(+index); default: append at the end
//	update_block  id, props (merged; a null value deletes the key) and/or content (replaced)
//	replace_text  id, find, replace — find must occur exactly once in the block
//	move_block    id, and one of after | before | parent(+index)
//	delete_block  id
//	set_meta      meta (title, slug, status, terms, seo, ...)
type Op struct {
	Op      string         `json:"op"`
	ID      string         `json:"id,omitempty"`
	After   string         `json:"after,omitempty"`
	Before  string         `json:"before,omitempty"`
	Parent  string         `json:"parent,omitempty"`
	Index   *int           `json:"index,omitempty"`
	Block   *Block         `json:"block,omitempty"`
	Props   map[string]any `json:"props,omitempty"`
	Content *[]Inline      `json:"content,omitempty"`
	Find    string         `json:"find,omitempty"`
	Replace string         `json:"replace,omitempty"`
	Meta    *MetaPatch     `json:"meta,omitempty"`
}

// MetaPatch changes entry-level fields. Nil fields are left unchanged.
type MetaPatch struct {
	Title         *string    `json:"title,omitempty"`
	Slug          *string    `json:"slug,omitempty"`
	Status        *string    `json:"status,omitempty"`
	Excerpt       *string    `json:"excerpt,omitempty"`
	Author        *string    `json:"author,omitempty"`
	FeaturedImage *string    `json:"featured_image,omitempty"`
	PublishedAt   *time.Time `json:"published_at,omitempty"`
	Categories    *[]string  `json:"categories,omitempty"` // names or slugs; first is primary
	Tags          *[]string  `json:"tags,omitempty"`
	SEO           *SEOPatch  `json:"seo,omitempty"`
}

// SEOPatch changes SEO fields. Nil fields are left unchanged.
type SEOPatch struct {
	Title       *string `json:"title,omitempty"`
	Description *string `json:"description,omitempty"`
	Canonical   *string `json:"canonical,omitempty"`
	Robots      *string `json:"robots,omitempty"`
	OGImage     *string `json:"og_image,omitempty"`
}

func (m *MetaPatch) merge(o *MetaPatch) {
	if o == nil {
		return
	}
	set := func(dst **string, src *string) {
		if src != nil {
			*dst = src
		}
	}
	set(&m.Title, o.Title)
	set(&m.Slug, o.Slug)
	set(&m.Status, o.Status)
	set(&m.Excerpt, o.Excerpt)
	set(&m.Author, o.Author)
	set(&m.FeaturedImage, o.FeaturedImage)
	if o.PublishedAt != nil {
		m.PublishedAt = o.PublishedAt
	}
	if o.Categories != nil {
		m.Categories = o.Categories
	}
	if o.Tags != nil {
		m.Tags = o.Tags
	}
	if o.SEO != nil {
		if m.SEO == nil {
			m.SEO = &SEOPatch{}
		}
		set(&m.SEO.Title, o.SEO.Title)
		set(&m.SEO.Description, o.SEO.Description)
		set(&m.SEO.Canonical, o.SEO.Canonical)
		set(&m.SEO.Robots, o.SEO.Robots)
		set(&m.SEO.OGImage, o.SEO.OGImage)
	}
}

// OpError reports which op failed.
type OpError struct {
	Index int
	Op    string
	Err   error
}

func (e *OpError) Error() string { return fmt.Sprintf("ops[%d] (%s): %v", e.Index, e.Op, e.Err) }
func (e *OpError) Unwrap() error { return e.Err }

// Apply runs ops against a copy of doc, all or nothing. It returns the new
// document and the merged meta changes (nil when no set_meta op was given).
// The caller validates the result.
func Apply(doc *Doc, ops []Op) (*Doc, *MetaPatch, error) {
	out := doc.Clone()
	ids := out.IDs()
	var meta *MetaPatch
	for i := range ops {
		op := &ops[i]
		if op.Op == "set_meta" {
			if op.Meta == nil {
				return nil, nil, &OpError{i, op.Op, fmt.Errorf("meta is required")}
			}
			if meta == nil {
				meta = &MetaPatch{}
			}
			meta.merge(op.Meta)
			continue
		}
		if err := applyOne(out, op, ids); err != nil {
			return nil, nil, &OpError{i, op.Op, err}
		}
	}
	return out, meta, nil
}

func applyOne(d *Doc, op *Op, ids map[string]bool) error {
	switch op.Op {
	case "insert_block":
		if op.Block == nil {
			return fmt.Errorf("block is required")
		}
		b := op.Block.Clone()
		if err := assignIDs(b, ids); err != nil {
			return err
		}
		return insertAt(d, b, op, nil)

	case "update_block":
		b, err := mustFind(d, op.ID)
		if err != nil {
			return err
		}
		if op.Props == nil && op.Content == nil {
			return fmt.Errorf("give props and/or content to update")
		}
		if op.Props != nil {
			if b.Props == nil {
				b.Props = map[string]any{}
			}
			for k, v := range op.Props {
				if v == nil {
					delete(b.Props, k)
				} else {
					b.Props[k] = v
				}
			}
		}
		if op.Content != nil {
			b.Content = append([]Inline(nil), (*op.Content)...)
		}
		return nil

	case "replace_text":
		b, err := mustFind(d, op.ID)
		if err != nil {
			return err
		}
		return replaceText(b, op.Find, op.Replace)

	case "move_block":
		list, idx, b := d.locate(op.ID)
		if b == nil {
			return fmt.Errorf("block %q not found", op.ID)
		}
		for _, target := range []string{op.After, op.Before, op.Parent} {
			if target != "" && (target == b.ID || subtreeHas(b, target)) {
				return fmt.Errorf("cannot move a block into or next to its own subtree")
			}
		}
		*list = append((*list)[:idx], (*list)[idx+1:]...)
		return insertAt(d, b, op, b)

	case "delete_block":
		list, idx, b := d.locate(op.ID)
		if b == nil {
			return fmt.Errorf("block %q not found", op.ID)
		}
		*list = append((*list)[:idx], (*list)[idx+1:]...)
		forEach(b, func(x *Block) { delete(ids, x.ID) })
		return nil

	case "":
		return fmt.Errorf("op is required")
	default:
		return fmt.Errorf("unknown op %q (use insert_block, update_block, replace_text, move_block, delete_block, set_meta)", op.Op)
	}
}

func mustFind(d *Doc, id string) (*Block, error) {
	if id == "" {
		return nil, fmt.Errorf("id is required")
	}
	b := d.Find(id)
	if b == nil {
		return nil, fmt.Errorf("block %q not found", id)
	}
	return b, nil
}

func insertAt(d *Doc, b *Block, op *Op, moving *Block) error {
	ins := func(list *[]*Block, at int) {
		*list = append(*list, nil)
		copy((*list)[at+1:], (*list)[at:])
		(*list)[at] = b
	}
	switch {
	case op.After != "" || op.Before != "":
		ref := op.After
		if ref == "" {
			ref = op.Before
		}
		list, idx, found := d.locate(ref)
		if found == nil {
			return fmt.Errorf("block %q not found", ref)
		}
		if op.After != "" {
			idx++
		}
		ins(list, idx)
	case op.Parent != "" || op.Index != nil:
		list := &d.Blocks
		if op.Parent != "" {
			p := d.Find(op.Parent)
			if p == nil {
				return fmt.Errorf("parent %q not found", op.Parent)
			}
			list = &p.Children
		}
		at := len(*list)
		if op.Index != nil {
			at = *op.Index
			if at < 0 || at > len(*list) {
				return fmt.Errorf("index %d is out of range 0-%d", at, len(*list))
			}
		}
		ins(list, at)
	default:
		d.Blocks = append(d.Blocks, b)
	}
	return nil
}

func assignIDs(b *Block, ids map[string]bool) error {
	var err error
	forEach(b, func(x *Block) {
		if err != nil {
			return
		}
		if x.ID == "" {
			for {
				x.ID = NewID()
				if !ids[x.ID] {
					break
				}
			}
		} else if ids[x.ID] {
			err = fmt.Errorf("id %q already exists; omit id to get a new one", x.ID)
			return
		}
		ids[x.ID] = true
	})
	return err
}

func replaceText(b *Block, find, repl string) error {
	if find == "" {
		return fmt.Errorf("find is required")
	}
	total, at := 0, -1
	for i, r := range b.Content {
		if n := strings.Count(r.Text, find); n > 0 {
			total += n
			at = i
		}
	}
	switch {
	case total == 1:
		b.Content[at].Text = strings.Replace(b.Content[at].Text, find, repl, 1)
		return nil
	case total > 1:
		return fmt.Errorf("%q occurs %d times in block %s; quote more words", find, total, b.ID)
	case strings.Contains(InlineText(b.Content), find):
		return fmt.Errorf("%q spans formatting in block %s; use update_block with new content", find, b.ID)
	default:
		return fmt.Errorf("%q not found in block %s", find, b.ID)
	}
}

func forEach(b *Block, fn func(*Block)) {
	fn(b)
	for _, c := range b.Children {
		if c != nil {
			forEach(c, fn)
		}
	}
}

func subtreeHas(b *Block, id string) bool {
	found := false
	forEach(b, func(x *Block) {
		if x != b && x.ID == id {
			found = true
		}
	})
	return found
}

// ChangedBlocks lists IDs of blocks that differ between two documents
// (added, removed or edited). Used to explain version conflicts.
func ChangedBlocks(a, b *Doc) []string {
	index := func(d *Doc) map[string]string {
		m := map[string]string{}
		d.Walk(func(x *Block, _ int) bool {
			shallow := *x
			shallow.Children = nil
			data, _ := jsonMarshal(&shallow)
			var kids []string
			for _, c := range x.Children {
				if c != nil {
					kids = append(kids, c.ID)
				}
			}
			m[x.ID] = string(data) + strings.Join(kids, ",")
			return true
		})
		return m
	}
	ia, ib := index(a), index(b)
	var out []string
	for id, v := range ib {
		if ia[id] != v {
			out = append(out, id)
		}
	}
	for id := range ia {
		if _, ok := ib[id]; !ok {
			out = append(out, id)
		}
	}
	sortStrings(out)
	return out
}
