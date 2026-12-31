package content

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"testing"
)

func para(id, text string) *Block {
	return &Block{ID: id, Type: "paragraph", Content: []Inline{{Text: text}}}
}

func checkDiff(t *testing.T, a, b *Doc) []Op {
	t.Helper()
	ops, err := Diff(a, b)
	if err != nil {
		ja, _ := json.Marshal(a.Blocks)
		jb, _ := json.Marshal(b.Blocks)
		t.Fatalf("diff: %v\n a: %s\n b: %s", err, ja, jb)
	}
	// Ops must survive JSON (they are stored as suggestions).
	raw, _ := json.Marshal(ops)
	var back []Op
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	got, _, err := Apply(a, back)
	if err != nil {
		t.Fatalf("apply: %v\nops: %s", err, raw)
	}
	if !SameBlocks(got, b) {
		ga, _ := json.Marshal(got.Blocks)
		gb, _ := json.Marshal(b.Blocks)
		t.Fatalf("mismatch\n got: %s\nwant: %s\n ops: %s", ga, gb, raw)
	}
	return back
}

func TestDiffBasics(t *testing.T) {
	a := NewDoc(para("p1", "one"), para("p2", "two"), para("p3", "three"))
	if ops := checkDiff(t, a, a.Clone()); len(ops) != 0 {
		t.Fatalf("identical docs gave %d ops", len(ops))
	}
	b := NewDoc(para("p3", "three!"), para("p1", "one"), para("p4", "four"))
	ops := checkDiff(t, a, b)
	if len(ops) > 4 {
		t.Fatalf("too many ops (%d): %+v", len(ops), ops)
	}

	// Type change keeps the id: paragraph -> heading.
	c := NewDoc(&Block{ID: "p1", Type: "heading", Props: map[string]any{"level": float64(2)}, Content: []Inline{{Text: "one"}}}, para("p2", "two"), para("p3", "three"))
	checkDiff(t, a, c)

	// Children moving out of a deleted container.
	q := NewDoc(&Block{ID: "q", Type: "quote", Children: []*Block{para("x", "x"), para("y", "y")}}, para("z", "z"))
	r := NewDoc(para("y", "y"), para("z", "z"))
	checkDiff(t, q, r)

	// Props removed and added.
	i1 := NewDoc(&Block{ID: "i", Type: "image", Props: map[string]any{"src": "/a.png", "alt": "a", "caption": "c"}})
	i2 := NewDoc(&Block{ID: "i", Type: "image", Props: map[string]any{"src": "/a.png", "alt": "b", "width": float64(10)}})
	ops = checkDiff(t, i1, i2)
	if len(ops) != 1 || ops[0].Op != "update_block" {
		t.Fatalf("want one update, got %+v", ops)
	}
}

func TestDiffRejectsDuplicateIDs(t *testing.T) {
	a := NewDoc(para("p1", "one"))
	b := NewDoc(para("p1", "one"), para("p1", "two"))
	if _, err := Diff(a, b); err == nil {
		t.Fatal("want error for duplicate ids")
	}
}

// TestDiffRandom mutates random trees and checks that Diff reproduces them.
func TestDiffRandom(t *testing.T) {
	rng := rand.New(rand.NewSource(42))
	next := 0
	newID := func() string { next++; return fmt.Sprintf("n%d", next) }
	var gen func(depth int) *Block
	gen = func(depth int) *Block {
		switch k := rng.Intn(5); {
		case k < 3 || depth >= 3:
			return para(newID(), fmt.Sprintf("t%d", rng.Intn(5)))
		default:
			b := &Block{ID: newID(), Type: []string{"quote", "callout"}[rng.Intn(2)]}
			for n := rng.Intn(4); n > 0; n-- {
				b.Children = append(b.Children, gen(depth+1))
			}
			return b
		}
	}
	all := func(d *Doc) []*Block {
		var out []*Block
		d.Walk(func(x *Block, _ int) bool { out = append(out, x); return true })
		return out
	}
	for iter := 0; iter < 2000; iter++ {
		a := NewDoc()
		for n := rng.Intn(8); n > 0; n-- {
			a.Blocks = append(a.Blocks, gen(0))
		}
		b := a.Clone()
		for m := rng.Intn(6); m > 0; m-- {
			blocks := all(b)
			switch rng.Intn(6) {
			case 0: // insert
				x := gen(1)
				if len(blocks) == 0 || rng.Intn(3) == 0 {
					b.Blocks = append(b.Blocks, x)
				} else if p := blocks[rng.Intn(len(blocks))]; p.Type != "paragraph" {
					p.Children = append([]*Block{x}, p.Children...)
				} else {
					b.Blocks = append([]*Block{x}, b.Blocks...)
				}
			case 1: // delete
				if len(blocks) > 0 {
					x := blocks[rng.Intn(len(blocks))]
					l, i, _ := b.locate(x.ID)
					*l = append((*l)[:i], (*l)[i+1:]...)
				}
			case 2: // move to root start
				if len(blocks) > 0 {
					x := blocks[rng.Intn(len(blocks))]
					l, i, _ := b.locate(x.ID)
					*l = append((*l)[:i], (*l)[i+1:]...)
					b.Blocks = append([]*Block{x}, b.Blocks...)
				}
			case 3: // edit text
				for _, x := range blocks {
					if x.Type == "paragraph" && rng.Intn(2) == 0 {
						x.Content = []Inline{{Text: "edited", Marks: []string{"bold"}}}
						break
					}
				}
			case 4: // change type
				for _, x := range blocks {
					if x.Type == "quote" {
						x.Type = "callout"
						break
					}
				}
			case 5: // props
				for _, x := range blocks {
					if x.Type == "callout" {
						x.Props = map[string]any{"tone": "tip"}
						break
					}
				}
			}
		}
		checkDiff(t, a, b)
	}
}
