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
**Orders** and **Products** appear too. All shop screens need the *settings* permission,
because orders hold customer addresses and products hold supplier costs.

- **Orders**: filter by status or search by order number or email. An order shows its items
  with a supplier link and cost per line, the payments, the full history and any flag. The
  buttons offered follow the order's state: mark paid (manual payments), ordered from supplier,
  shipped (with tracking), delivered, cancel (unpaid only) and refund. A refund the payment
  method cannot send itself tells you to pay the money back by hand.
- **Products**: a product is an ordinary page. Write the page under Entries, then enter its
  address under *Make a page a product* to add price, stock, pictures, options and supplier
  details. Prices are typed in major units ("19.99") in the shop currency.
- **Payment methods** are saved from the settings screen. Secrets are never shown again;
  leave a secret blank to keep the saved one. Methods with secrets need `SHEAF_SECRET_KEY`.

## Not included yet

Discount codes, customer accounts, multiple currencies, product categories and search,
order emails, and WooCommerce import.
