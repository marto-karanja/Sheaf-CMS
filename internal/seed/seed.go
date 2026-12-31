// Package seed fills a site with demo content for development, staging and
// tests. It exercises every block type and the core sections.
package seed

import (
	"context"
	"fmt"
	"time"

	. "github.com/marto-karanja/sheaf-cms/internal/content"
	"github.com/marto-karanja/sheaf-cms/internal/site"
)

// Demo creates demo posts, pages, a landing page and menus.
func Demo(ctx context.Context, st *site.Store) error {
	const actor = "seed"
	base := time.Now().UTC().Add(-30 * 24 * time.Hour).Truncate(time.Hour)
	at := func(days int) *time.Time { t := base.Add(time.Duration(days) * 24 * time.Hour); return &t }

	posts := []site.NewEntry{
		{
			Title: "How to Write an Invoice That Gets Paid on Time", Author: "Demo Author",
			Categories: []string{"Guides", "Invoicing"}, Tags: []string{"invoices", "freelancing"},
			Doc: NewDoc(
				P(T("A clear invoice is the fastest way to get paid. This guide covers what to include, how to word payment terms, and the mistakes that delay payment.")),
				H(2, "What every invoice needs"),
				List(false,
					"Your business name, address and contact details",
					"The client's name and billing address",
					"A unique invoice number and the issue date",
					"Itemized services with quantities and rates",
					"Payment terms, due date and accepted payment methods"),
				Callout("tip", "Number invoices in sequence", Para("Sequential numbers (INV-0001, INV-0002) make records easy to audit and look professional.")),
				H(2, "Choosing payment terms"),
				P(T("Net 30 is common, but "), Bold("shorter terms"), T(" such as Net 7 or Net 14 improve cash flow for small businesses.")),
				Table(true,
					[]string{"Term", "Meaning", "Best for"},
					[]string{"Due on receipt", "Pay immediately", "One-off jobs"},
					[]string{"Net 7", "Pay within 7 days", "Freelancers"},
					[]string{"Net 30", "Pay within 30 days", "Larger clients"}),
				H(3, "Late fees"),
				P(T("State late fees on the invoice itself, and check the limits that apply where you work.")),
				H(2, "Common mistakes"),
				List(true, "Missing due dates", "Vague line items", "Sending to the wrong contact"),
				Quote("A finance lead", "The invoices we pay first are the ones we never have to ask questions about."),
				FAQ(
					[2]string{"Do I need an invoice number?", "Yes. A unique number makes every invoice traceable and is required for tax records in most countries."},
					[2]string{"Can I send an invoice by email?", "Yes. A PDF attached to an email is the most common way to send invoices today."},
				),
			),
		},
		{
			Title: "Premier League Trivia: 10 Questions to Test Your Knowledge", Author: "Demo Author",
			Categories: []string{"Trivia"}, Tags: []string{"football", "premier league"},
			Doc: NewDoc(
				P(T("Think you know the Premier League? Try these ten questions, then open each answer.")),
				H(2, "The questions"),
				Section("faq", "accordion", map[string]any{"title": "Premier League quiz"},
					H(3, "Which club won the first Premier League title in 1992-93?"), Para("Manchester United."),
					H(3, "Who holds the record for most Premier League goals?"), Para("Alan Shearer, with 260 goals."),
					H(3, "Which team went unbeaten through the 2003-04 season?"), Para("Arsenal, nicknamed The Invincibles."),
				),
				P(T("Want more? Browse the "), Link("trivia category", "/category/trivia/"), T(".")),
			),
		},
		{
			Title: "Five Budget Tools for Freelancers", Author: "Demo Author",
			Categories: []string{"Guides"}, Tags: []string{"tools", "freelancing"},
			Doc: NewDoc(
				P(T("Good tools save hours every month. Here are five worth a look.")),
				Columns("1:1",
					[]*Block{H(3, "Invoicing"), Para("Create and send invoices in minutes.")},
					[]*Block{H(3, "Time tracking"), Para("Know exactly where your hours go.")},
				),
				Embed("https://www.youtube.com/watch?v=dQw4w9WgXcQ", "Demo video"),
				Button("Try the invoice generator", "/invoice-generator/"),
				Divider(),
				Code("text", "Tip: keep receipts in one folder per month."),
			),
		},
	}
	for i := range 9 {
		posts = append(posts, site.NewEntry{
			Title:      fmt.Sprintf("Weekly Notes #%d", i+1),
			Author:     "Demo Author",
			Categories: []string{"News"},
			Doc: NewDoc(
				Para(fmt.Sprintf("Short update number %d, used to show pagination on listing pages.", i+1)),
				H(2, "Highlights"),
				List(false, "One thing that happened", "Another thing worth noting"),
			),
		})
	}
	for i, p := range posts {
		p.Type, p.Status = "post", "published"
		p.PublishedAt = at(i * 2)
		if _, err := st.CreateEntry(ctx, p, actor, "demo content"); err != nil {
			return fmt.Errorf("post %q: %w", p.Title, err)
		}
	}

	pages := []site.NewEntry{
		{Type: "page", Title: "About", Slug: "about", Doc: NewDoc(
			Para("This is a demo site running on Sheaf."),
			H(2, "Contact"),
			P(T("Write to "), Link("hello@example.com", "mailto:hello@example.com"), T(".")),
		)},
		{Type: "landing", Title: "Start Here", Slug: "start-here", Doc: NewDoc(
			Section("hero", "centered", map[string]any{
				"title": "Get paid faster", "subtitle": "Free tools and plain-English guides for invoicing.",
				"cta_label": "Read the guide", "cta_href": "/how-to-write-an-invoice-that-gets-paid-on-time/",
			}),
			Section("feature-grid", "three", map[string]any{
				"title": "Why readers come back",
				"items": []map[string]any{
					{"title": "Free tools", "text": "No sign-up needed."},
					{"title": "Clear guides", "text": "Written for small businesses."},
					{"title": "Private", "text": "Nothing you type leaves your browser."},
				},
			}),
			Section("cta", "band", map[string]any{"title": "Ready to send your first invoice?", "label": "Open the generator", "href": "/invoice-generator/"}),
		)},
	}
	for _, p := range pages {
		p.Status = "published"
		if _, err := st.CreateEntry(ctx, p, actor, "demo content"); err != nil {
			return fmt.Errorf("page %q: %w", p.Title, err)
		}
	}

	if err := st.SetMenu(ctx, "primary", []site.MenuItem{
		{Label: "Home", URL: "/"},
		{Label: "Guides", URL: "/category/guides/"},
		{Label: "Trivia", URL: "/category/trivia/"},
		{Label: "Start here", URL: "/start-here/"},
		{Label: "About", URL: "/about/"},
	}, actor); err != nil {
		return err
	}
	return st.SetMenu(ctx, "footer", []site.MenuItem{{Label: "About", URL: "/about/"}, {Label: "Sitemap", URL: "/sitemap.xml"}}, actor)
}
