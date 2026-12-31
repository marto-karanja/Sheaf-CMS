package content

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
)

// Diff returns block operations that turn document a into document b,
// matching blocks by ID. The editor saves whole documents; the server turns
// them into the same ops agents send, so every write takes one path.
//
// Applying the result to a with Apply gives a document equal to b (Diff
// checks this and returns an error otherwise).
func Diff(a, b *Doc) ([]Op, error) {
	if err := uniqueIDs(b); err != nil {
		return nil, err
	}
	work := a.Clone()
	var ops []Op
	emit := func(op Op) error {
		if err := applyOne(work, &op, work.IDs()); err != nil {
			return fmt.Errorf("diff: %s: %w", op.Op, err)
		}
		ops = append(ops, op)
		return nil
	}

	inB := map[string]*Block{}
	b.Walk(func(x *Block, _ int) bool { inB[x.ID] = x; return true })

	// keep reports whether a block of a survives in b as the same type.
	keep := func(x *Block) bool {
		y := inB[x.ID]
		return y != nil && y.Type == x.Type
	}

	// 1. Removed blocks (and blocks whose type changed): park any surviving
	// descendants at the end of the root, then delete the block.
	var removed []*Block
	a.Walk(func(x *Block, _ int) bool {
		if !keep(x) {
			removed = append(removed, x)
		}
		return true
	})
	for _, x := range removed {
		if work.Find(x.ID) == nil {
			continue // went with an ancestor
		}
		x = work.Find(x.ID)
		var park []string
		var collect func(list []*Block)
		collect = func(list []*Block) {
			for _, c := range list {
				if c == nil {
					continue
				}
				if keep(c) {
					park = append(park, c.ID)
				} else {
					collect(c.Children)
				}
			}
		}
		collect(x.Children)
		for _, id := range park {
			if err := emit(Op{Op: "move_block", ID: id}); err != nil {
				return nil, err
			}
		}
		if err := emit(Op{Op: "delete_block", ID: x.ID}); err != nil {
			return nil, err
		}
	}

	// 2. Place every block of b, top-down and in order: move existing ones
	// that are out of place, insert new ones (without descendants that
	// already exist; those are moved in when their turn comes).
	var place func(parent string, list []*Block) error
	place = func(parent string, list []*Block) error {
		for i, x := range list {
			if x == nil {
				continue
			}
			op := Op{}
			if i == 0 {
				idx := 0
				op.Parent, op.Index = parent, &idx
			} else {
				op.After = list[i-1].ID
			}
			if cur := work.Find(x.ID); cur != nil {
				if !inPlace(work, x.ID, parent, list, i) {
					op.Op, op.ID = "move_block", x.ID
					if err := emit(op); err != nil {
						return err
					}
				}
			} else {
				op.Op, op.Block = "insert_block", onlyNew(x, work.IDs())
				if err := emit(op); err != nil {
					return err
				}
			}
			if err := place(x.ID, x.Children); err != nil {
				return err
			}
		}
		return nil
	}
	if err := place("", b.Blocks); err != nil {
		return nil, err
	}

	// 3. Props and content of blocks that exist in both.
	var update func(list []*Block) error
	update = func(list []*Block) error {
		for _, x := range list {
			if x == nil {
				continue
			}
			cur := work.Find(x.ID)
			op := Op{Op: "update_block", ID: x.ID}
			if p := propsPatch(cur.Props, x.Props); p != nil {
				op.Props = p
			}
			if !reflect.DeepEqual(normInline(cur.Content), normInline(x.Content)) {
				c := append([]Inline{}, x.Content...)
				op.Content = &c
			}
			if op.Props != nil || op.Content != nil {
				if err := emit(op); err != nil {
					return err
				}
			}
			if err := update(x.Children); err != nil {
				return err
			}
		}
		return nil
	}
	if err := update(b.Blocks); err != nil {
		return nil, err
	}

	if !SameBlocks(work, b) {
		return nil, fmt.Errorf("diff: internal error: ops do not reproduce the document")
	}
	return ops, nil
}

// SameBlocks reports whether two documents have identical block trees.
func SameBlocks(a, b *Doc) bool {
	ja, _ := json.Marshal(a.Blocks)
	jb, _ := json.Marshal(b.Blocks)
	return bytes.Equal(normJSON(ja), normJSON(jb))
}

func normJSON(raw []byte) []byte {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return raw
	}
	out, _ := json.Marshal(v)
	return out
}

func uniqueIDs(d *Doc) error {
	seen := map[string]bool{}
	var err error
	d.Walk(func(x *Block, _ int) bool {
		if err != nil {
			return false
		}
		if x.ID == "" {
			err = fmt.Errorf("block of type %s has no id", x.Type)
		} else if seen[x.ID] {
			err = fmt.Errorf("block id %q is used twice", x.ID)
		}
		seen[x.ID] = true
		return true
	})
	return err
}

// inPlace reports whether block id sits in parent at position i, after
// list[i-1].
func inPlace(d *Doc, id, parent string, list []*Block, i int) bool {
	l, idx, _ := d.locate(id)
	if l == nil {
		return false
	}
	want := &d.Blocks
	if parent != "" {
		p := d.Find(parent)
		if p == nil {
			return false
		}
		want = &p.Children
	}
	if l != want {
		return false
	}
	if i == 0 {
		return idx == 0
	}
	return idx > 0 && (*l)[idx-1] != nil && (*l)[idx-1].ID == list[i-1].ID
}

// onlyNew copies x, dropping descendants whose IDs already exist.
func onlyNew(x *Block, existing map[string]bool) *Block {
	out := *x
	out.Children = nil
	for _, c := range x.Children {
		if c == nil || existing[c.ID] {
			continue
		}
		out.Children = append(out.Children, onlyNew(c, existing))
	}
	if out.Props != nil {
		out.Props = cloneMap(out.Props)
	}
	out.Content = append([]Inline(nil), x.Content...)
	return &out
}

func cloneMap(m map[string]any) map[string]any {
	data, _ := json.Marshal(m)
	var out map[string]any
	_ = json.Unmarshal(data, &out)
	return out
}

// propsPatch returns the update_block props that turn a into b (nil values
// delete keys), or nil when they are equal.
func propsPatch(a, b map[string]any) map[string]any {
	patch := map[string]any{}
	for k, v := range b {
		if av, ok := a[k]; !ok || !jsonEqual(av, v) {
			patch[k] = v
		}
	}
	for k := range a {
		if _, ok := b[k]; !ok {
			patch[k] = nil
		}
	}
	if len(patch) == 0 {
		return nil
	}
	return patch
}

func jsonEqual(a, b any) bool {
	ja, _ := json.Marshal(a)
	jb, _ := json.Marshal(b)
	return bytes.Equal(normJSON(ja), normJSON(jb))
}

func normInline(runs []Inline) []Inline {
	if len(runs) == 0 {
		return nil
	}
	out := make([]Inline, len(runs))
	for i, r := range runs {
		out[i] = r
		if len(r.Marks) == 0 {
			out[i].Marks = nil
		}
	}
	return out
}

// OpTargets returns the block IDs an op reads or writes (its subject and
// any position reference). Used to detect clashes when rebasing.
func OpTargets(op Op) []string {
	var out []string
	add := func(id string) {
		if id != "" {
			out = append(out, id)
		}
	}
	add(op.ID)
	add(op.After)
	add(op.Before)
	add(op.Parent)
	if op.Block != nil {
		forEach(op.Block, func(x *Block) { add(x.ID) })
	}
	return out
}
