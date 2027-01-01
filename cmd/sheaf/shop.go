package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/marto-karanja/sheaf-cms/internal/shop"
	"github.com/marto-karanja/sheaf-cms/internal/site"
	"github.com/marto-karanja/sheaf-cms/internal/tenant"
)

const shopUsage = `Usage:
  sheaf shop enable|disable SITE                     turn the storefront (/shop/, cart, checkout) on or off
  sheaf shop config SITE [--json '{"currency":"KES","tax_bp":1600,"shipping":[{"name":"Courier","countries":["KE"],"price":30000}]}']
  sheaf shop product list SITE
  sheaf shop product set SITE SLUG --price N [--compare N] [--sku S] [--track --stock N] [--unavailable]
        [--supplier-url URL] [--supplier-cost N] [--image PATH]... [--variant "Name[:price[:stock]]"]...
        [--category NAME]...
      Makes the page with that slug a product (or updates it). A variant with a stock number is tracked.
      Categories are replaced by the --category names given (none given: unchanged); new names create categories.
  sheaf shop category list SITE
  sheaf shop category set SITE SLUG [--name TEXT] [--parent SLUG] [--description TEXT]
      Creates the category (a name is needed) or changes it. --parent "" makes it top-level.
  sheaf shop category delete SITE SLUG
  sheaf shop product show SITE SLUG
  sheaf shop product remove SITE SLUG
  sheaf shop kinds                                   payment provider kinds and their settings
  sheaf shop provider list SITE
  sheaf shop provider add SITE --id ID --kind KIND --label TEXT [--set key=value ...] [--position N] [--disabled]
      Adding an existing ID updates it; a secret left out keeps its stored value.
  sheaf shop provider remove SITE ID
  sheaf shop order list SITE [--status pending|paid|...] [--search TEXT]
  sheaf shop order show SITE NUMBER
  sheaf shop order create SITE --email A --currency KES --item "Name:QTY:UNIT_PRICE_MINOR" [--item ...] [--shipping N] [--country KE]
  sheaf shop order paid|ordered|deliver SITE NUMBER [--note TEXT]
  sheaf shop order ship SITE NUMBER --tracking REF
  sheaf shop order cancel|refund SITE NUMBER [--note TEXT]
  sheaf shop reconcile SITE [--expire 168h | --config]
      Ask providers about open payments and cancel orders unpaid for too long. --config uses the
      shop's own hold times (online orders 2 hours, pay-by-hand orders 7 days). The server does this
      by itself every 5 minutes.
  sheaf shop mail SITE [status|send|test ADDRESS|retry ID]
      Order emails: list recent ones, send what is due now, send a test message, or retry a failed one.
      Mail goes out through SHEAF_SMTP_HOST, SHEAF_SMTP_PORT, SHEAF_SMTP_USER, SHEAF_SMTP_PASS,
      SHEAF_SMTP_FROM and SHEAF_SMTP_SECURITY (starttls, tls or none).

Amounts are in the currency's smallest unit (1500 = KES 15.00).
Payment secrets are stored encrypted with SHEAF_SECRET_KEY (openssl rand -hex 32).
`

func cmdShop(ctx context.Context, reg *tenant.Registry, args []string) error {
	if len(args) == 0 {
		fmt.Print(shopUsage)
		return nil
	}
	switch args[0] {
	case "kinds":
		for _, k := range shop.Kinds() {
			dev := ""
			if k.DevOnly {
				dev = " (development only)"
			}
			fmt.Printf("%s: %s%s\n", k.Name, k.Title, dev)
			for _, f := range k.Fields {
				flags := ""
				if f.Required {
					flags += " required"
				}
				if f.Secret {
					flags += " secret"
				}
				fmt.Printf("    %-14s %s%s\n", f.Key, f.Label, flags)
			}
		}
		return nil
	case "enable", "disable":
		st, err := siteArg(reg, args[1:])
		if err != nil {
			return err
		}
		set := st.Store.Settings()
		set.ShopEnabled = args[0] == "enable"
		if err := st.Store.SaveSettings(ctx, set, "cli"); err != nil {
			return err
		}
		fmt.Printf("shop %sd for %s\n", args[0], st.Name)
		return nil
	case "config":
		st, err := siteArg(reg, args[1:])
		if err != nil {
			return err
		}
		fs := flag.NewFlagSet("shop config", flag.ContinueOnError)
		patch := fs.String("json", "", "the whole configuration as JSON")
		if err := fs.Parse(args[2:]); err != nil {
			return err
		}
		cfg, err := st.Shop.Config(ctx)
		if err != nil {
			return err
		}
		if *patch != "" {
			dec := json.NewDecoder(strings.NewReader(*patch))
			dec.DisallowUnknownFields()
			cfg = shop.Config{}
			if err := dec.Decode(&cfg); err != nil {
				return fmt.Errorf("shop config JSON: %w", err)
			}
			if err := st.Shop.SaveConfig(ctx, cfg); err != nil {
				return err
			}
			if cfg, err = st.Shop.Config(ctx); err != nil {
				return err
			}
		}
		return printJSON(cfg)
	case "product":
		return cmdShopProduct(ctx, reg, args[1:])
	case "category":
		return cmdShopCategory(ctx, reg, args[1:])
	case "provider":
		return cmdShopProvider(ctx, reg, args[1:])
	case "order":
		return cmdShopOrder(ctx, reg, args[1:])
	case "reconcile":
		st, err := siteArg(reg, args[1:])
		if err != nil {
			return err
		}
		fs := flag.NewFlagSet("shop reconcile", flag.ContinueOnError)
		expire := fs.Duration("expire", 7*24*time.Hour, "cancel pending orders older than this (0 = never)")
		useConfig := fs.Bool("config", false, "use the shop's hold times (what the scheduler does) instead of --expire")
		if err := fs.Parse(args[2:]); err != nil {
			return err
		}
		var r shop.ReconcileResult
		var err2 error
		if *useConfig {
			r, err2 = st.Shop.Sweep(ctx)
		} else {
			r, err2 = st.Shop.Reconcile(ctx, *expire)
		}
		if err2 != nil {
			return err2
		}
		fmt.Printf("checked %d open payments, %d errors, %d unpaid orders cancelled, %d abandoned online orders cancelled\n", r.Checked, r.Errors, r.Expired, r.Abandoned)
		return nil
	case "mail":
		return cmdShopMail(ctx, reg, args[1:])
	}
	return fmt.Errorf("unknown shop command %q\n%s", args[0], shopUsage)
}

func cmdShopProvider(ctx context.Context, reg *tenant.Registry, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: sheaf shop provider list|add|remove SITE")
	}
	st, err := siteArg(reg, args[1:])
	if err != nil {
		return err
	}
	switch args[0] {
	case "list":
		list, err := st.Shop.Providers(ctx)
		if err != nil {
			return err
		}
		tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "ID\tKIND\tLABEL\tFLOW\tENABLED\tNOTE")
		for _, p := range list {
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%v\t%s\n", p.ID, p.Kind, p.Label, p.Flow, p.Enabled, p.Error)
		}
		return tw.Flush()
	case "add":
		fs := flag.NewFlagSet("shop provider add", flag.ContinueOnError)
		id := fs.String("id", "", "provider id (lowercase letters, digits, hyphens)")
		kind := fs.String("kind", "", "provider kind (sheaf shop kinds)")
		label := fs.String("label", "", "name shown at checkout")
		pos := fs.Int("position", 0, "order at checkout (lower first)")
		disabled := fs.Bool("disabled", false, "save it switched off")
		var sets stringList
		fs.Var(&sets, "set", "setting as key=value (repeatable)")
		if err := fs.Parse(args[2:]); err != nil {
			return err
		}
		cfg := map[string]string{}
		for _, kv := range sets {
			k, v, ok := strings.Cut(kv, "=")
			if !ok {
				return fmt.Errorf("--set wants key=value, got %q", kv)
			}
			cfg[k] = v
		}
		if err := st.Shop.SaveProvider(ctx, shop.ProviderConfig{ID: *id, Kind: *kind, Label: *label, Enabled: !*disabled, Position: *pos, Config: cfg}); err != nil {
			return err
		}
		fmt.Printf("saved provider %s (%s)\n", *id, *kind)
		return nil
	case "remove":
		if len(args) != 3 {
			return fmt.Errorf("usage: sheaf shop provider remove SITE ID")
		}
		if err := st.Shop.RemoveProvider(ctx, args[2]); err != nil {
			return err
		}
		fmt.Println("removed", args[2])
		return nil
	}
	return fmt.Errorf("unknown provider command %q", args[0])
}

func orderArg(ctx context.Context, st *tenant.Site, args []string) (*shop.Order, error) {
	if len(args) < 2 {
		return nil, fmt.Errorf("usage: ... SITE NUMBER")
	}
	n, err := strconv.ParseInt(strings.TrimPrefix(args[1], "#"), 10, 64)
	if err != nil {
		return nil, fmt.Errorf("order number %q is not a number", args[1])
	}
	return st.Shop.OrderByNumber(ctx, n)
}

func cmdShopOrder(ctx context.Context, reg *tenant.Registry, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: sheaf shop order list|show|create|paid|ordered|ship|deliver|cancel|refund SITE ...")
	}
	st, err := siteArg(reg, args[1:])
	if err != nil {
		return err
	}
	action := args[0]
	switch action {
	case "list":
		fs := flag.NewFlagSet("shop order list", flag.ContinueOnError)
		status := fs.String("status", "", "only this status")
		search := fs.String("search", "", "email contains, or order number")
		if err := fs.Parse(args[2:]); err != nil {
			return err
		}
		orders, total, err := st.Shop.ListOrders(ctx, shop.ListQuery{Status: shop.Status(*status), Search: *search, Limit: 100})
		if err != nil {
			return err
		}
		tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "NUMBER\tSTATUS\tTOTAL\tEMAIL\tCREATED\tFLAG")
		for _, o := range orders {
			fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\t%s\n", o.Number, o.Status, shop.FormatMoney(o.Total, o.Currency), o.Email, o.CreatedAt.Format("2006-01-02 15:04"), o.Flag)
		}
		tw.Flush()
		fmt.Printf("%d orders\n", total)
		return nil
	case "create":
		fs := flag.NewFlagSet("shop order create", flag.ContinueOnError)
		email := fs.String("email", "", "customer email")
		currency := fs.String("currency", "", "currency code")
		shipping := fs.Int64("shipping", 0, "shipping, in minor units")
		country := fs.String("country", "", "customer country (ISO alpha-2)")
		var items stringList
		fs.Var(&items, "item", "NAME:QTY:UNIT_PRICE_MINOR (repeatable)")
		if err := fs.Parse(args[2:]); err != nil {
			return err
		}
		in := shop.NewOrder{Currency: *currency, Email: *email, Shipping: *shipping, Address: shop.Address{Country: *country}}
		for _, it := range items {
			parts := strings.Split(it, ":")
			if len(parts) != 3 {
				return fmt.Errorf("--item wants NAME:QTY:UNIT_PRICE, got %q", it)
			}
			qty, err1 := strconv.Atoi(parts[1])
			price, err2 := strconv.ParseInt(parts[2], 10, 64)
			if err1 != nil || err2 != nil {
				return fmt.Errorf("--item %q: quantity and price must be whole numbers", it)
			}
			in.Items = append(in.Items, shop.NewItem{Name: parts[0], Qty: qty, UnitPrice: price})
		}
		o, err := st.Shop.CreateOrder(ctx, in)
		if err != nil {
			return err
		}
		fmt.Printf("order %d created, total %s\nstatus link token: %s\n", o.Number, shop.FormatMoney(o.Total, o.Currency), o.Token)
		return nil
	}
	o, err := orderArg(ctx, st, args[1:])
	if err != nil {
		return err
	}
	fs := flag.NewFlagSet("shop order "+action, flag.ContinueOnError)
	note := fs.String("note", "", "a note for the order history")
	tracking := fs.String("tracking", "", "tracking reference")
	if err := fs.Parse(args[3:]); err != nil {
		return err
	}
	const actor = "cli"
	switch action {
	case "show":
		return printJSON(map[string]any{"order": o, "history": mustHistory(ctx, st, o.ID)})
	case "paid":
		err = st.Shop.MarkPaid(ctx, o.ID, actor, *note)
	case "ordered":
		err = st.Shop.MarkOrdered(ctx, o.ID, actor, *note)
	case "ship":
		if *tracking == "" {
			return fmt.Errorf("--tracking is required")
		}
		err = st.Shop.Ship(ctx, o.ID, *tracking, actor)
	case "deliver":
		err = st.Shop.Deliver(ctx, o.ID, actor)
	case "cancel":
		err = st.Shop.Cancel(ctx, o.ID, actor, *note)
	case "refund":
		var manual bool
		if manual, err = st.Shop.Refund(ctx, o.ID, actor, *note); err == nil && manual {
			fmt.Println("refunded in the system; pay the money back by hand: the provider has no refund support")
		}
	default:
		return fmt.Errorf("unknown order command %q", action)
	}
	if err != nil {
		return err
	}
	fmt.Printf("order %d: %s done\n", o.Number, action)
	return nil
}

func mustHistory(ctx context.Context, st *tenant.Site, id int64) []shop.LogEntry {
	h, _ := st.Shop.History(ctx, id)
	return h
}

func cmdShopProduct(ctx context.Context, reg *tenant.Registry, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: sheaf shop product list|set|show|remove SITE ...")
	}
	st, err := siteArg(reg, args[1:])
	if err != nil {
		return err
	}
	if args[0] == "list" {
		cfg, _ := st.Shop.Config(ctx)
		items, total, err := st.Shop.ListProducts(ctx, 500, 0)
		if err != nil {
			return err
		}
		tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "SLUG\tTITLE\tPRICE\tVARIANTS\tIN STOCK")
		for _, it := range items {
			fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%v\n", it.Slug, it.Title, shop.FormatMoney(it.FromPrice(), cfg.Currency), len(it.Variants), it.InStock())
		}
		tw.Flush()
		fmt.Printf("%d published products\n", total)
		return nil
	}
	if len(args) < 3 {
		return fmt.Errorf("usage: sheaf shop product %s SITE SLUG", args[0])
	}
	e, err := st.Store.GetEntryBySlug(ctx, args[2])
	if err != nil {
		if errors.Is(err, site.ErrNotFound) {
			return fmt.Errorf("no page with slug %q: create the page first (sheaf entry create)", args[2])
		}
		return err
	}
	switch args[0] {
	case "show":
		p, err := st.Shop.GetProduct(ctx, e.ID)
		if err != nil {
			return err
		}
		cats, err := st.Shop.ProductCategories(ctx, e.ID)
		if err != nil {
			return err
		}
		return printJSON(struct {
			*shop.Product
			Categories []shop.Category `json:"categories,omitempty"`
		}{p, cats})
	case "remove":
		if err := st.Shop.RemoveProduct(ctx, e.ID); err != nil {
			return err
		}
		fmt.Println("no longer a product:", e.Slug)
		return nil
	case "set":
		fs := flag.NewFlagSet("shop product set", flag.ContinueOnError)
		price := fs.Int64("price", 0, "price in minor units (0 only if every variant has one)")
		compare := fs.Int64("compare", 0, "struck-through earlier price")
		sku := fs.String("sku", "", "SKU")
		track := fs.Bool("track", false, "track stock for the product itself (use with --stock)")
		stock := fs.Int("stock", 0, "units in stock")
		unavailable := fs.Bool("unavailable", false, "show as sold out")
		surl := fs.String("supplier-url", "", "where you order it from")
		scost := fs.Int64("supplier-cost", 0, "what the supplier charges, in minor units")
		var images, variants, categories stringList
		fs.Var(&images, "image", "extra picture path or https link (repeatable)")
		fs.Var(&variants, "variant", "Name[:price[:stock]] (repeatable)")
		fs.Var(&categories, "category", "category name or slug (repeatable; replaces the product's categories)")
		if err := fs.Parse(args[3:]); err != nil {
			return err
		}
		p := shop.Product{EntryID: e.ID, SKU: *sku, Price: *price, ComparePrice: *compare, Available: !*unavailable, TrackStock: *track, Stock: *stock,
			SupplierURL: *surl, SupplierCost: *scost, Gallery: images}
		for _, v := range variants {
			parts := strings.Split(v, ":")
			vr := shop.Variant{Name: parts[0], Available: true}
			var perr error
			if len(parts) > 1 && parts[1] != "" {
				vr.Price, perr = strconv.ParseInt(parts[1], 10, 64)
			}
			if len(parts) > 2 && perr == nil {
				vr.TrackStock = true
				vr.Stock, perr = strconv.Atoi(parts[2])
			}
			if perr != nil || len(parts) > 3 {
				return fmt.Errorf("--variant %q: want Name[:price[:stock]] with whole numbers", v)
			}
			p.Variants = append(p.Variants, vr)
		}
		if err := st.Shop.SetProduct(ctx, p); err != nil {
			return err
		}
		if len(categories) > 0 {
			if err := st.Shop.SetProductCategories(ctx, e.ID, categories); err != nil {
				return err
			}
		}
		fmt.Printf("%s is now a product (%d variants)\n", e.Slug, len(p.Variants))
		return nil
	}
	return fmt.Errorf("unknown product command %q", args[0])
}

func cmdShopMail(ctx context.Context, reg *tenant.Registry, args []string) error {
	st, err := siteArg(reg, args)
	if err != nil {
		return err
	}
	sub := "status"
	if len(args) > 1 {
		sub = args[1]
	}
	if sub != "status" && reg.Mailer == nil {
		return fmt.Errorf("no mail server configured: set SHEAF_SMTP_HOST and SHEAF_SMTP_FROM")
	}
	switch sub {
	case "status":
		if reg.Mailer == nil {
			fmt.Println("mail server: not configured (set SHEAF_SMTP_HOST and SHEAF_SMTP_FROM); emails stay queued")
		}
		list, err := st.Shop.RecentEmails(ctx, 30)
		if err != nil {
			return err
		}
		tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "ID\tORDER\tKIND\tTO\tSTATE\tTRIES\tERROR")
		for _, e := range list {
			fmt.Fprintf(tw, "%d\t%d\t%s\t%s\t%s\t%d\t%s\n", e.ID, e.OrderID, e.Kind, e.To, e.State, e.Attempts, e.LastError)
		}
		return tw.Flush()
	case "send":
		sent, failed, err := st.Shop.FlushEmails(ctx, 200)
		if err != nil {
			return err
		}
		fmt.Printf("sent %d, failed for good %d\n", sent, failed)
		return nil
	case "test":
		if len(args) < 3 {
			return fmt.Errorf("usage: sheaf shop mail SITE test ADDRESS")
		}
		if err := st.Shop.SendTest(ctx, args[2]); err != nil {
			return err
		}
		fmt.Println("test email sent to", args[2])
		return nil
	case "retry":
		if len(args) < 3 {
			return fmt.Errorf("usage: sheaf shop mail SITE retry ID")
		}
		id, err := strconv.ParseInt(args[2], 10, 64)
		if err != nil {
			return fmt.Errorf("bad id %q", args[2])
		}
		return st.Shop.RetryEmail(ctx, id)
	}
	return fmt.Errorf("unknown mail command %q", sub)
}

func cmdShopCategory(ctx context.Context, reg *tenant.Registry, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: sheaf shop category list|set|delete SITE ...")
	}
	st, err := siteArg(reg, args[1:])
	if err != nil {
		return err
	}
	cats, err := st.Shop.Categories(ctx)
	if err != nil {
		return err
	}
	find := func(slug string) *shop.Category {
		for i := range cats {
			if cats[i].Slug == slug {
				return &cats[i]
			}
		}
		return nil
	}
	switch args[0] {
	case "list":
		slugOf := map[int64]string{}
		for _, c := range cats {
			slugOf[c.ID] = c.Slug
		}
		tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "CATEGORY\tSLUG\tPARENT\tPRODUCTS")
		for _, n := range shop.CategoryTree(cats) {
			fmt.Fprintf(tw, "%s%s\t%s\t%s\t%d\n", strings.Repeat("  ", n.Depth), n.Name, n.Slug, slugOf[n.ParentID], n.Count)
		}
		return tw.Flush()
	case "set":
		if len(args) < 3 {
			return fmt.Errorf("usage: sheaf shop category set SITE SLUG [--name TEXT] [--parent SLUG] [--description TEXT]")
		}
		fs := flag.NewFlagSet("shop category set", flag.ContinueOnError)
		name := fs.String("name", "", "name")
		parent := fs.String("parent", "", "parent category slug (empty: top level)")
		desc := fs.String("description", "", "text shown on the category page")
		if err := fs.Parse(args[3:]); err != nil {
			return err
		}
		given := map[string]bool{}
		fs.Visit(func(f *flag.Flag) { given[f.Name] = true })
		c := shop.Category{Slug: args[2]}
		if ex := find(args[2]); ex != nil {
			c = *ex
		} else if *name == "" {
			return fmt.Errorf("a new category needs --name")
		}
		if given["name"] {
			c.Name = *name
		}
		if given["description"] {
			c.Description = *desc
		}
		if given["parent"] {
			c.ParentID = 0
			if *parent != "" {
				p := find(*parent)
				if p == nil {
					return fmt.Errorf("no category with slug %q to use as parent", *parent)
				}
				c.ParentID = p.ID
			}
		}
		id, err := st.Shop.SaveCategory(ctx, c)
		if err != nil {
			return err
		}
		fmt.Printf("saved category %s (id %d)\n", c.Slug, id)
		return nil
	case "delete":
		if len(args) < 3 {
			return fmt.Errorf("usage: sheaf shop category delete SITE SLUG")
		}
		c := find(args[2])
		if c == nil {
			return fmt.Errorf("no category with slug %q", args[2])
		}
		if err := st.Shop.DeleteCategory(ctx, c.ID); err != nil {
			return err
		}
		fmt.Printf("deleted category %s; its products stay in the shop\n", c.Slug)
		return nil
	}
	return fmt.Errorf("unknown category command %q", args[0])
}
