package content

// Helpers for building documents in Go (seed data, tests, importers).

// T is a plain text run.
func T(s string) Inline { return Inline{Text: s} }

// Bold is a bold text run.
func Bold(s string) Inline { return Inline{Text: s, Marks: []string{"bold"}} }

// Italic is an italic text run.
func Italic(s string) Inline { return Inline{Text: s, Marks: []string{"italic"}} }

// Link is a link run.
func Link(s, href string) Inline { return Inline{Text: s, Href: href} }

func newBlock(typ string, props map[string]any) *Block {
	return &Block{ID: NewID(), Type: typ, Props: props}
}

// P is a paragraph from runs.
func P(runs ...Inline) *Block {
	b := newBlock("paragraph", nil)
	b.Content = runs
	return b
}

// Para is a paragraph of plain text.
func Para(s string) *Block { return P(T(s)) }

// H is a heading.
func H(level int, s string) *Block {
	b := newBlock("heading", map[string]any{"level": level})
	b.Content = []Inline{T(s)}
	return b
}

// List is a bulleted (or numbered) list of plain-text items.
func List(ordered bool, items ...string) *Block {
	b := newBlock("list", nil)
	if ordered {
		b.Props = map[string]any{"ordered": true}
	}
	for _, it := range items {
		li := newBlock("list_item", nil)
		li.Content = []Inline{T(it)}
		b.Children = append(b.Children, li)
	}
	return b
}

// Quote is a block quote of plain paragraphs.
func Quote(cite string, paras ...string) *Block {
	b := newBlock("quote", nil)
	if cite != "" {
		b.Props = map[string]any{"cite": cite}
	}
	for _, p := range paras {
		b.Children = append(b.Children, Para(p))
	}
	return b
}

// Callout is a highlighted note.
func Callout(tone, title string, children ...*Block) *Block {
	props := map[string]any{"tone": tone}
	if title != "" {
		props["title"] = title
	}
	b := newBlock("callout", props)
	b.Children = children
	return b
}

// Button is a call-to-action button.
func Button(label, href string) *Block {
	return newBlock("button", map[string]any{"label": label, "href": href})
}

// Divider is a thematic break.
func Divider() *Block { return newBlock("divider", nil) }

// Image is an image block.
func Image(src, alt, caption string, width, height int) *Block {
	props := map[string]any{"src": src, "alt": alt}
	if caption != "" {
		props["caption"] = caption
	}
	if width > 0 && height > 0 {
		props["width"], props["height"] = width, height
	}
	return newBlock("image", props)
}

// Code is a code block.
func Code(lang, src string) *Block {
	b := newBlock("code", nil)
	if lang != "" {
		b.Props = map[string]any{"language": lang}
	}
	b.Content = []Inline{T(src)}
	return b
}

// Table is a table of plain-text cells.
func Table(header bool, rows ...[]string) *Block {
	var out [][][]Inline
	for _, row := range rows {
		var cells [][]Inline
		for _, c := range row {
			cells = append(cells, []Inline{T(c)})
		}
		out = append(out, cells)
	}
	props := map[string]any{"rows": out}
	if header {
		props["header_row"] = true
	}
	return newBlock("table", props)
}

// Columns lays out each argument as one column.
func Columns(layout string, cols ...[]*Block) *Block {
	var props map[string]any
	if layout != "" {
		props = map[string]any{"layout": layout}
	}
	b := newBlock("columns", props)
	for _, c := range cols {
		col := newBlock("column", nil)
		col.Children = c
		b.Children = append(b.Children, col)
	}
	return b
}

// Section is a theme section.
func Section(kind, variant string, data map[string]any, children ...*Block) *Block {
	props := map[string]any{"kind": kind}
	if variant != "" {
		props["variant"] = variant
	}
	if data != nil {
		props["data"] = data
	}
	b := newBlock("section", props)
	b.Children = children
	return b
}

// FAQ builds an faq section from question/answer pairs.
func FAQ(pairs ...[2]string) *Block {
	var children []*Block
	for _, qa := range pairs {
		children = append(children, H(3, qa[0]), Para(qa[1]))
	}
	return Section("faq", "accordion", nil, children...)
}

// Embed is an embedded video or link card.
func Embed(url, title string) *Block {
	props := map[string]any{"url": url}
	if title != "" {
		props["title"] = title
	}
	return newBlock("embed", props)
}

// HTML is a raw HTML block.
func HTML(src string) *Block { return newBlock("html", map[string]any{"html": src}) }
