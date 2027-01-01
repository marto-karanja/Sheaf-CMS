# Shop

Turn the storefront on for a site and it serves `/shop/`, product pages, `/cart/`,
`/checkout/` and `/order/<token>/`. Payment methods are described in
[PAYMENTS.md](PAYMENTS.md).

```
sheaf shop enable SITE
sheaf shop config SITE --json '{"currency":"KES","tax_bp":1600,"tax_name":"VAT",
  "shipping":[{"name":"Nairobi courier","countries":["KE"],"price":30000,"free_over":500000},
              {"name":"International","countries":["*"],"price":250000}]}'
sheaf shop provider add SITE --id bank --kind manual --label "Bank transfer" --set "instructions=..."
sheaf entry create SITE ...                                # a page: title, description, pictures
sheaf shop product set SITE away-shirt --price 150000 --compare 180000 \
      --variant "M::5" --variant "L:160000:2" --supplier-url https://... --supplier-cost 70000
```

Amounts are whole numbers in the currency's smallest unit (150000 = KES 1,500.00).

## How it works

- **A product is a page.** The page holds the title, description, pictures and SEO fields,
  and is edited like any other page (editor, API, agents). `shop product set` adds the
  commerce data. A product keeps the page's address (`/away-shirt/`), so existing URLs do
  not change. Product pages carry `Product` structured data with price and availability.
- **Prices are never taken from the browser.** The cart cookie holds only product ids,
  options and quantities; every price, shipping charge and tax is looked up again on each
  page and at checkout.
- **Stock** is optional per product or variant. It is reserved when the order is placed
  and returned if the order is cancelled unpaid. Two buyers cannot take the last unit.
  Refunding a paid order does not return stock.
- **Shipping** is a flat rate per country list, with an optional free-over amount. The first
  matching rate wins; `"*"` matches any country. A country with no rate is refused at checkout.
- **Tax** is one percentage added to the goods (not to shipping), in basis points.
- **Cart, checkout and order pages** are never cached, are marked `noindex`, and forms are
  accepted only from pages of the same site.
- Product and shop pages are cached like other pages; a price, stock or order change
  invalidates them.
- **Supplier fields** (link and cost) are stored on products and copied onto order lines for
  your own ordering and margins; customers never see them.

## Admin screens

Under **Shop settings** (always in the sidebar for site admins and owners) you open the shop,
set the currency, tax and flat shipping rates, and add payment methods. Once the shop is open,
**Orders**, **Products** and **Categories** appear too. All shop screens need the *settings* permission,
because orders hold customer addresses and products hold supplier costs.

- **Orders**: filter by status or search by order number or email. An order shows its items
  with a supplier link and cost per line, the payments, the full history and any flag. The
  buttons offered follow the order's state: mark paid (manual payments), ordered from supplier,
  shipped (with tracking), delivered, cancel (unpaid only) and refund. A refund the payment
  method cannot send itself tells you to pay the money back by hand.
- **Products**: a product is an ordinary page. Write the page under Entries, then enter its
  address under *Make a page a product* to add price, stock, pictures, options and supplier
  details. Prices are typed in major units ("19.99") in the shop currency.
  The product screen also has a *Categories* field: type names separated by commas (the first is the main
  one); a name that does not exist yet creates a category.
- **Categories**: add, rename, nest (up to three levels deep) and delete categories, and give each a
  description for its page. Deleting a category keeps its products and moves its subcategories up one level.
- **Payment methods** are saved from the settings screen. Secrets are never shown again;
  leave a secret blank to keep the saved one. Methods with secrets need `SHEAF_SECRET_KEY`.

## Categories, search and sorting

- **Categories** group products. They are separate from the blog's categories: a product category lives at
  `/shop/category/name/`, never under `/category/`. A category can sit inside another, three levels deep
  at most. A category page lists the products of its subcategories too.
- **The shop page** (`/shop/`) shows a category menu (only categories that have a published product, each
  with its count), a search box and a sort menu, and lists 24 products per page. Further pages are at
  `/shop/page/2/` and `/shop/category/name/page/2/`. Each category page has its own title, description
  and canonical address, and is in the sitemap, together with `/shop/`.
- **Search** looks for every word you type in a product's title, summary, SKU, option names and option SKUs
  and category names, in any letter case. Titles that contain the whole phrase come first. **Sorting** is by
  newest (the default), lowest or highest price (the lowest price a customer can pay), or name.
- **Search and sort pages are not cached and not indexed**: they carry `noindex, follow`, point their canonical
  address at the plain page and are sent with `Cache-Control: no-store`. The page cache keys on the address
  alone, so these pages are built fresh each time; an extra tracking parameter such as `utm_source` or an
  unknown `sort` leaves the normal cached page alone. Search text is cut at 100 characters and at most
  six words are used.
- A product page lists its categories as links, and names the main one in its `Product` structured data.
- **Command line:** `sheaf shop category list|set|delete SITE`, and `--category NAME` (repeatable) on
  `sheaf shop product set`.

## Order emails

Customers and the shop owner get plain emails (text plus a simple HTML version) as an order moves.

| Email | Sent to | When |
|---|---|---|
| Order received | customer | the order is placed and the payment has offline instructions (bank transfer, cash) |
| Payment received | customer | the order is paid |
| Order shipped | customer | you mark it shipped; includes the carrier and tracking number |
| Order cancelled | customer | the order is cancelled |
| Order refunded | customer | the order is refunded |
| New paid order | you | the order is paid, only if *Notify email* is set |

Each kind is sent at most once per order. Customer text is escaped, so a hostile name or note
cannot inject markup or extra mail headers.

### Setting it up

Sheaf sends through any SMTP server. Set these environment variables for the `sheaf` process
and restart it:

| Variable | Meaning |
|---|---|
| `SHEAF_SMTP_HOST` | server name. Leave unset to turn sending off |
| `SHEAF_SMTP_PORT` | default 587 for `starttls`, 465 for `tls`, 25 for `none` |
| `SHEAF_SMTP_USER`, `SHEAF_SMTP_PASS` | login, if the server needs one |
| `SHEAF_SMTP_FROM` | the sender address, for example `shop@example.com` |
| `SHEAF_SMTP_SECURITY` | `starttls` (default), `tls` or `none` |

A password is refused over an unencrypted connection to any host except localhost. Use an
address on your own domain for `SHEAF_SMTP_FROM` and set up SPF and DKIM for it, or mail will
often land in spam.

In **Shop settings**, *Order emails* has two optional fields: *Notify email* (where the
"new paid order" message goes) and *Reply-to* (where customers' replies go). *Email check* sends a
test message to an address you type, so you can confirm delivery before opening the shop.

### How delivery works

Emails are saved with the order and sent by a background worker every 30 seconds, so a slow or
broken mail server never delays a checkout and nothing is lost if Sheaf restarts. Without
`SHEAF_SMTP_HOST` they simply wait in the queue.

- A temporary failure is retried after 1 minute, 5 minutes, 30 minutes, 2 hours and 6 hours. After
  six attempts the email is marked *failed*.
- A permanent refusal (for example, the server rejects the recipient) fails at once.
- An email still unsent after 48 hours is marked *expired* rather than sent late.
- An order page lists its emails and their state. Failed and expired ones have a *Retry* button.

From the command line:

```
sheaf shop mail SITE status          # recent emails and their state
sheaf shop mail SITE send            # send what is due now
sheaf shop mail SITE test ADDRESS    # send a test message
sheaf shop mail SITE retry ID        # requeue a failed or expired email
```

## Order limits and housekeeping

An unpaid order holds its stock, so a few orders nobody pays for could empty a shelf. The public
checkout therefore limits them. Each limit has a default and can be changed under **Shop settings →
Order limits** (leave a box blank for the default, or set `limits` in `sheaf shop config`).

| Limit | Default |
|---|---|
| Orders one visitor may place per hour | 10 |
| Unpaid orders one email address may have | 3 |
| Unpaid orders one visitor may have | 5 |
| Unpaid orders in the whole shop | 300 |
| Stock held for an order paid online (card, mobile money) | 120 minutes |
| Stock held for an order paid by hand (bank transfer, cash) | 168 hours |

A visitor is told in plain words what to do ("pay for your unpaid orders, or wait for them to expire")
and the page answers 429 with a `Retry-After` header. The shop keeps a one-way hash of the visitor's
address on the order, not the address. The limits are checked in the same step that creates the order,
so two orders placed at the same moment cannot both slip under them. They do not apply to orders made in
the admin, with the command line or by agents.

The running server sweeps every shop every five minutes: it asks providers about payments whose notice
never arrived (and marks them paid), then cancels unpaid orders whose hold is over and puts the stock
back. `sheaf shop reconcile SITE --config` does the same by hand. If a provider's notice arrives after its
order was cancelled, the money is flagged for refund on the order and nothing is lost.

## Importing from WooCommerce

The WordPress exporter (`sheaf import exporter`) also reads WooCommerce, when it is active, through
WooCommerce's own functions. It only reads. `sheaf import wp SITE --bundle FILE` then brings the
products over together with the rest of the site.

- **Products** become ordinary pages with their text, excerpt, pictures and SEO, plus a shop
  product with price, sale price, SKU, stock, gallery and variants. The old `/product/name/` address
  redirects to the new page.
- **Prices:** the sale price becomes the price and the regular price the crossed-out price. If the shop
  has no currency yet, it takes WooCommerce's. If it already has a different one, products are imported
  as plain pages and the report says why.
- **Variable products:** each enabled variation becomes a variant named after its options, for example
  "Large / Red". Disabled variations are skipped. A variation with no price is imported but not for sale.
- **Stock:** counted only where WooCommerce counted it, and not when backorders are allowed. Stock
  that WooCommerce shared across all variations is copied to each one, so check it.
- **Pages:** the shop, cart and checkout pages are replaced by the built-in ones at the same
  addresses. The account page redirects home. Product category pages redirect to the matching shop category (see below).
- **Left as pages only:** external/affiliate and grouped products, and products with no price. The
  report lists them. Virtual and downloadable products are imported with a note, since the shop ships
  physical goods.
- **Categories:** product categories become shop categories, with their nesting (deeper than three levels
  is flattened to top level, and the report says so). Each product is put in its categories. WooCommerce's
  default "Uncategorized" is skipped. An old `/product-category/name/` address redirects to the new category
  page, or to `/shop/` when nothing is in it. A category that already exists here (same address) is left
  as you edited it.
- **Not imported:** orders, customers, coupons, reviews, product tags as such (their names are kept on the
  page's fields), supplier costs and links, and variation pictures.
- **Re-running:** a product whose WooCommerce data did not change is left alone, so prices and stock you
  change in sheaf afterwards survive another import. Changed ones are updated.

The import does not open the shop. When you are ready, add shipping rates and a payment method in
Shop settings and run `sheaf shop enable SITE`. Import the product list with `--dry-run` first
to read the report.

## Agent tools

Agents reach the shop through the same REST and MCP interface as the content tools. Four scopes
control it, and none is given by default; grant them when you create a token.

| Scope | Tools | What it allows |
|---|---|---|
| `shop:read` | `get_shop`, `list_products`, `get_product`, `list_product_categories` | Read settings, products, categories, stock and the private supplier links and costs |
| `shop:write` | `set_product`, `set_stock`, `set_product_category` | Make a page a product, change prices, variants, stock and categories |
| `orders:read` | `list_orders`, `get_order` | Read orders, which hold customers' names, emails and addresses |
| `orders:write` | `update_order` | Mark an order ordered, shipped, delivered or cancelled |

- A product is a page: an agent creates the page with `create_draft`, then `set_product` adds the price.
  Prices are strings in major units ("19.99"). Only the fields you send change; variants, when sent,
  replace the list and are matched by name.
- `set_product` takes `categories` (names or slugs, replacing the list; unknown names create categories), and
  `list_products` takes `category` (a slug). `set_product_category` creates or changes a category by its slug.
  Agents cannot delete categories.
- `set_stock` sets an amount or adds or removes some in one step, so it is safe while customers are
  buying.
- `list_orders` with `status: paid` is the supplier to-do list: each line carries the supplier link
  and cost. It leaves out customer details; `get_order` returns them.
- Text a customer typed (name, address, note) comes back as `untrusted_content`, so an agent treats
  it as data and does not follow instructions inside it.
- Agents **cannot** mark an order paid, refund it, open the shop, or change payment methods, tax or
  shipping rates. Those move money or the business rules and stay with people.
- `ship` and `cancel` email the customer. A price change on a published page is live at once, so give
  a token `shop:write` only to an agent you trust with prices. Every change is recorded with the
  token's name in the order history or audit log.

## Not included yet

Discount codes, customer accounts, multiple currencies, product tags, category pictures, and a search across
the whole site (the search here covers the shop only).
