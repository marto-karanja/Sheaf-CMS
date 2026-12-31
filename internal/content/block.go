// Package content is the content core: the block tree, its schemas,
// validation, block operations and HTML/Markdown rendering. Every write, from
// the editor, an agent, the importer or the Python sidecar, goes through here.
package content

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"fmt"
)

// SchemaVersion is the current document schema. Older documents are upgraded
// on read when it changes.
const SchemaVersion = 1

// Limits that keep a single document reasonable.
const (
	MaxBlocks = 5000
	MaxDepth  = 6
)

// Inline is a run of text with formatting marks. A non-empty Href makes the
// run a link.
type Inline struct {
	Text  string   `json:"text"`
	Marks []string `json:"marks,omitempty"`
	Href  string   `json:"href,omitempty"`
}

// Block is one node of the document tree. IDs are stable for the block's
// lifetime; agents and suggestions address blocks by ID.
type Block struct {
	ID       string         `json:"id"`
	Type     string         `json:"type"`
	Props    map[string]any `json:"props,omitempty"`
	Content  []Inline       `json:"content,omitempty"`
	Children []*Block       `json:"children,omitempty"`
}

// Doc is a whole entry body.
type Doc struct {
	Schema int      `json:"schema"`
	Blocks []*Block `json:"blocks"`
}

// NewDoc returns a document at the current schema version.
func NewDoc(blocks ...*Block) *Doc {
	if blocks == nil {
		blocks = []*Block{}
	}
	return &Doc{Schema: SchemaVersion, Blocks: blocks}
}

// ParseDoc decodes a document strictly: unknown fields are an error, so
// typos from agents surface instead of being silently dropped.
func ParseDoc(data []byte) (*Doc, error) {
	var d Doc
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&d); err != nil {
		return nil, fmt.Errorf("invalid document JSON: %w", err)
	}
	if d.Schema == 0 {
		d.Schema = SchemaVersion
	}
	if d.Blocks == nil {
		d.Blocks = []*Block{}
	}
	return &d, nil
}

// JSON encodes the document.
func (d *Doc) JSON() ([]byte, error) { return json.Marshal(d) }

// Clone returns a deep copy.
func (d *Doc) Clone() *Doc {
	b, _ := json.Marshal(d)
	var out Doc
	_ = json.Unmarshal(b, &out)
	if out.Blocks == nil {
		out.Blocks = []*Block{}
	}
	return &out
}

// Clone returns a deep copy of the block and its subtree.
func (b *Block) Clone() *Block {
	data, _ := json.Marshal(b)
	var out Block
	_ = json.Unmarshal(data, &out)
	return &out
}

// Walk visits every block depth-first. Returning false skips the children.
func (d *Doc) Walk(fn func(b *Block, depth int) bool) {
	var walk func(list []*Block, depth int)
	walk = func(list []*Block, depth int) {
		for _, b := range list {
			if b == nil {
				continue
			}
			if fn(b, depth) {
				walk(b.Children, depth+1)
			}
		}
	}
	walk(d.Blocks, 0)
}

// Find returns the block with the given ID, or nil.
func (d *Doc) Find(id string) *Block {
	_, _, b := d.locate(id)
	return b
}

// IDs returns the set of block IDs in the document.
func (d *Doc) IDs() map[string]bool {
	ids := map[string]bool{}
	d.Walk(func(b *Block, _ int) bool { ids[b.ID] = true; return true })
	return ids
}

// locate finds a block and the slice that holds it.
func (d *Doc) locate(id string) (*[]*Block, int, *Block) {
	return locateIn(&d.Blocks, id)
}

func locateIn(list *[]*Block, id string) (*[]*Block, int, *Block) {
	for i, b := range *list {
		if b == nil {
			continue
		}
		if b.ID == id {
			return list, i, b
		}
		if l, j, f := locateIn(&b.Children, id); f != nil {
			return l, j, f
		}
	}
	return nil, -1, nil
}

const idAlphabet = "abcdefghijkmnopqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789"

// NewID returns a short random block ID such as "b_7Kq2xA".
func NewID() string {
	var raw [6]byte
	if _, err := rand.Read(raw[:]); err != nil {
		panic(err)
	}
	out := make([]byte, 0, 8)
	out = append(out, 'b', '_')
	for _, c := range raw {
		out = append(out, idAlphabet[int(c)%len(idAlphabet)])
	}
	return string(out)
}

// InlineText joins the text of inline runs.
func InlineText(runs []Inline) string {
	var buf bytes.Buffer
	for _, r := range runs {
		buf.WriteString(r.Text)
	}
	return buf.String()
}
