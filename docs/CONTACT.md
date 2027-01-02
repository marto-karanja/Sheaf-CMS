# Contact forms

A page can carry a contact form by using a `contact` section. Messages are
stored in the site's own database and shown in the admin under **Messages**;
people with the moderate permission also get an inbox notification. Nothing
depends on a mail server, so a message is never lost to a mail problem.

## Adding the form

Use a section block with `kind: "contact"`. Every field is optional:

| Field      | What it does                                                       |
| ---------- | ------------------------------------------------------------------ |
| `title`    | Heading above the form                                             |
| `intro`    | A line of text under the heading                                   |
| `subjects` | Up to 12 topics; adds a "Subject" drop-down the visitor must choose |
| `button`   | Button text (default "Send message")                               |
| `success`  | Text shown after sending                                           |

The form posts to `/_contact` on the same site. After sending, the visitor
returns to the page with `#sent`, which reveals the thank-you line. The page
stays cacheable because the thank-you uses a `:target` rule, not a query string.

## Spam and abuse

- The post must come from a page of the same site (Origin or Referer).
- A hidden field (`website2`) catches bots. Their post looks successful but is
  stored as spam and never notifies anyone.
- Each visitor (a hash of their address, never the address) can send 5
  messages per 10 minutes; more get a 429 page that keeps their text.
- Name up to 80 characters, message up to 5000, valid email address required.

## Reading and handling messages

Admin → **Messages** has tabs for new, read, spam and all. Select messages to
mark them read or new, move them to spam, or delete them for good. Reply from
your own mail program using the address shown.

## WordPress import

A hand-written contact form (name, email, message and an optional subject
drop-down) in a Custom HTML block is replaced by this section, with its subject
options carried over. Forms made by plugins (Contact Form 7, WPForms,
SureForms and so on) are not converted; add a `contact` section by hand.

The importer also removes two things that would otherwise show on the page:
an editor's note comment at the top of a page (including one that mentions a
block marker and so ends early), and a paragraph that holds only a plugin
shortcode such as `[prostandings]`. Both are listed in the import report.

## Adding the form to an imported page

The billtoolbox.com contact page had its form outside the page content, so the
import has no form to convert. Add one with an ops file, for example
[examples/billtoolbox-contact-ops.json](examples/billtoolbox-contact-ops.json):

```
sheaf entry get billtoolbox contact --format json     # note the entry id, its version, and a block id
sheaf entry apply billtoolbox ENTRY_ID --base VERSION --ops billtoolbox-contact-ops.json
```

Block ids are made up during each import, so before applying, change the
`after` value in the file to the id of the block the form should follow (in the
example, the paragraph holding the email address). Leave `after` out to put the
form at the end of the page.
