package wpimport

import (
	"context"
	"sort"
	"strconv"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"

	"github.com/marto-karanja/sheaf-cms/internal/site"
)

// importComments brings over approved and pending comments, keeping their
// threads. Comments carry no email or IP (the exporter leaves them out), so
// returning commenters are not recognised until they comment again.
func (im *importer) importComments(ctx context.Context) error {
	list := append([]Comment{}, im.b.Comments...)
	// Parents first: WordPress IDs grow, so a reply has a larger ID.
	sort.Slice(list, func(i, j int) bool { return list[i].ID < list[j].ID })
	for _, c := range list {
		eid, ok := im.entryIDs[c.Post]
		if !ok && !im.opt.DryRun {
			continue // the post was skipped or not imported
		}
		body := commentText(c.Content)
		if body == "" {
			continue
		}
		im.rep.Comments++
		if im.opt.DryRun {
			continue
		}
		status := "pending"
		if c.Approved {
			status = "approved"
		}
		name := strings.TrimSpace(decodeEntities(c.Author))
		if name == "" {
			name = "Anonymous"
		}
		u := c.AuthorURL
		if !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") {
			u = ""
		}
		in := site.NewComment{EntryID: eid, AuthorName: name, URL: u, Body: body, Status: status}
		if err := im.st.ImportComment(ctx, strconv.FormatInt(c.ID, 10), strconv.FormatInt(c.Parent, 10), in, parseGMT(c.DateGMT)); err != nil {
			return err
		}
	}
	return nil
}

// commentText turns WordPress comment HTML into the plain text comments are
// stored as: paragraphs become blank lines, <br> a newline, tags dropped.
func commentText(s string) string {
	z := html.NewTokenizer(strings.NewReader(s))
	var sb strings.Builder
	for {
		switch z.Next() {
		case html.ErrorToken:
			out := strings.TrimSpace(sb.String())
			for strings.Contains(out, "\n\n\n") {
				out = strings.ReplaceAll(out, "\n\n\n", "\n\n")
			}
			return out
		case html.TextToken:
			sb.Write(z.Text())
		case html.StartTagToken, html.EndTagToken, html.SelfClosingTagToken:
			name, _ := z.TagName()
			switch atom.Lookup(name) {
			case atom.Br:
				sb.WriteString("\n")
			case atom.P, atom.Div, atom.Blockquote, atom.Li:
				sb.WriteString("\n\n")
			}
		}
	}
}
