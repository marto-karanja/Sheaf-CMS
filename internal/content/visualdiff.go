package content

import (
	"encoding/json"
	"fmt"
	"html"
	"sort"
	"strings"
	"unicode"
)

// DiffRow is one block in a visual diff between two documents.
type DiffRow struct {
	Kind  string // same, added, removed, changed, moved
	ID    string
	Type  string
	Depth int
	HTML  string // escaped text with <ins>/<del> marks
	Props []string
}

type flatBlock struct {
	b     *Block
	depth int
	text  string
}

func flatten(d *Doc) []flatBlock {
	var out []flatBlock
	d.Walk(func(b *Block, depth int) bool {
		out = append(out, flatBlock{b, depth, BlockText(b)})
		return true
	})
	return out
}

// BlockText is a plain-text rendering of one block (no children), used for
// diffs and agent summaries.
func BlockText(b *Block) string {
	switch b.Type {
	case "image":
		return fmt.Sprintf("[image %v — alt: %v]", b.Props["src"], b.Props["alt"])
	case "button":
		return fmt.Sprintf("[button %v → %v]", b.Props["label"], b.Props["href"])
	case "embed":
		return fmt.Sprintf("[embed %v]", b.Props["url"])
	case "divider":
		return "[divider]"
	case "html":
		h, _ := b.Props["html"].(string)
		if len(h) > 400 {
			h = h[:400] + "…"
		}
		return "[html] " + h
	case "table":
		var rows []string
		if rs, ok := b.Props["rows"].([]any); ok {
			for _, r := range rs {
				var cells []string
				if cs, ok := r.([]any); ok {
					for _, c := range cs {
						data, _ := json.Marshal(c)
						var runs []Inline
						_ = json.Unmarshal(data, &runs)
						cells = append(cells, InlineText(runs))
					}
				}
				rows = append(rows, strings.Join(cells, " | "))
			}
		}
		return strings.Join(rows, "\n")
	case "section":
		return fmt.Sprintf("[section %v]", b.Props["kind"])
	case "columns", "column", "list", "quote", "callout":
		if t, ok := b.Props["title"].(string); ok && t != "" {
			return t
		}
		return ""
	}
	return InlineText(b.Content)
}

func propsSummary(b *Block) map[string]string {
	out := map[string]string{}
	for k, v := range b.Props {
		if k == "rows" || k == "html" {
			continue
		}
		data, _ := json.Marshal(v)
		out[k] = string(data)
	}
	marks := map[string]bool{}
	for _, r := range b.Content {
		for _, m := range r.Marks {
			marks[m] = true
		}
		if r.Href != "" {
			out["link:"+r.Text] = r.Href
		}
	}
	return out
}

// VisualDiff aligns two documents block by block and word-diffs the text of
// blocks that changed.
func VisualDiff(a, b *Doc) []DiffRow {
	fa, fb := flatten(a), flatten(b)
	// Longest common subsequence of block IDs gives the alignment.
	n, m := len(fa), len(fb)
	lcs := make([][]int32, n+1)
	for i := range lcs {
		lcs[i] = make([]int32, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if fa[i].b.ID == fb[j].b.ID {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else {
				lcs[i][j] = max(lcs[i+1][j], lcs[i][j+1])
			}
		}
	}
	inA, inB := map[string]bool{}, map[string]bool{}
	for _, x := range fa {
		inA[x.b.ID] = true
	}
	for _, x := range fb {
		inB[x.b.ID] = true
	}
	var rows []DiffRow
	i, j := 0, 0
	for i < n || j < m {
		switch {
		case i < n && j < m && fa[i].b.ID == fb[j].b.ID:
			rows = append(rows, compareBlock(fa[i], fb[j], "same"))
			i++
			j++
		case j < m && (i == n || lcs[i][j+1] >= lcs[i+1][j]):
			x := fb[j]
			if inA[x.b.ID] { // moved here; show its change, if any
				var old flatBlock
				for _, y := range fa {
					if y.b.ID == x.b.ID {
						old = y
					}
				}
				rows = append(rows, compareBlock(old, x, "moved"))
			} else {
				rows = append(rows, DiffRow{Kind: "added", ID: x.b.ID, Type: x.b.Type, Depth: x.depth, HTML: "<ins>" + escText(x.text) + "</ins>"})
			}
			j++
		default:
			x := fa[i]
			if !inB[x.b.ID] {
				rows = append(rows, DiffRow{Kind: "removed", ID: x.b.ID, Type: x.b.Type, Depth: x.depth, HTML: "<del>" + escText(x.text) + "</del>"})
			}
			i++
		}
	}
	return rows
}

func compareBlock(a, b flatBlock, kind string) DiffRow {
	row := DiffRow{Kind: kind, ID: b.b.ID, Type: b.b.Type, Depth: b.depth}
	if a.b.Type != b.b.Type {
		row.Props = append(row.Props, fmt.Sprintf("type: %s → %s", a.b.Type, b.b.Type))
	}
	pa, pb := propsSummary(a.b), propsSummary(b.b)
	var keys []string
	for k := range pa {
		keys = append(keys, k)
	}
	for k := range pb {
		if _, ok := pa[k]; !ok {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		if pa[k] != pb[k] {
			switch {
			case pa[k] == "":
				row.Props = append(row.Props, fmt.Sprintf("%s: + %s", k, pb[k]))
			case pb[k] == "":
				row.Props = append(row.Props, fmt.Sprintf("%s: − %s", k, pa[k]))
			default:
				row.Props = append(row.Props, fmt.Sprintf("%s: %s → %s", k, pa[k], pb[k]))
			}
		}
	}
	if a.text == b.text {
		row.HTML = escText(b.text)
		if kind == "same" && len(row.Props) > 0 {
			row.Kind = "changed"
		}
		return row
	}
	if kind == "same" {
		row.Kind = "changed"
	}
	row.HTML = WordDiff(a.text, b.text)
	return row
}

func escText(s string) string {
	return strings.ReplaceAll(html.EscapeString(s), "\n", "<br>")
}

func tokens(s string) []string {
	var out []string
	start := 0
	prevSpace := false
	for i, r := range s {
		sp := unicode.IsSpace(r)
		if i > 0 && sp != prevSpace {
			out = append(out, s[start:i])
			start = i
		}
		prevSpace = sp
	}
	if start < len(s) {
		out = append(out, s[start:])
	}
	return out
}

// WordDiff returns escaped HTML of b with <del> for words removed from a and
// <ins> for words added.
func WordDiff(a, b string) string {
	ta, tb := tokens(a), tokens(b)
	n, m := len(ta), len(tb)
	if n*m > 4_000_000 { // too big to align: show as replaced
		return "<del>" + escText(a) + "</del><ins>" + escText(b) + "</ins>"
	}
	lcs := make([][]int32, n+1)
	for i := range lcs {
		lcs[i] = make([]int32, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if ta[i] == tb[j] {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else {
				lcs[i][j] = max(lcs[i+1][j], lcs[i][j+1])
			}
		}
	}
	var sb strings.Builder
	var del, ins strings.Builder
	flush := func() {
		if del.Len() > 0 {
			sb.WriteString("<del>" + escText(del.String()) + "</del>")
			del.Reset()
		}
		if ins.Len() > 0 {
			sb.WriteString("<ins>" + escText(ins.String()) + "</ins>")
			ins.Reset()
		}
	}
	i, j := 0, 0
	for i < n || j < m {
		switch {
		case i < n && j < m && ta[i] == tb[j]:
			flush()
			sb.WriteString(escText(ta[i]))
			i++
			j++
		case j < m && (i == n || lcs[i][j+1] >= lcs[i+1][j]):
			ins.WriteString(tb[j])
			j++
		default:
			del.WriteString(ta[i])
			i++
		}
	}
	flush()
	return sb.String()
}

// DiffStats counts rows by kind.
func DiffStats(rows []DiffRow) map[string]int {
	out := map[string]int{}
	for _, r := range rows {
		out[r.Kind]++
	}
	return out
}
