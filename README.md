# Sheaf CMS

A multi-site CMS written in Go, built to replace WordPress for my own
SEO-focused content sites. One process serves every site on a VPS; each
site keeps its data in its own SQLite file (pure-Go driver, no C toolchain).

Content is stored as a typed block tree and changed only through validated,
versioned operations. The admin editor, the REST API and AI agents all use
the same path, so every change is checked, attributed and reversible.

## Status

Personal project, in active development, **not yet used in production**.
Five milestones are in place:

| Milestone | What it adds |
|---|---|
| 1. Foundation | Multi-site routing, a SQLite database per site, block model with schemas and validation, version-checked block operations, page cache, Caddy config generation, `article` theme |
| 2. WordPress importer | Exports a WordPress site and imports posts, pages, terms, media and redirects, with an import report and URL checks |
| 3. Admin | Admin UI, block editor, editorial workflow, comments, users with roles and two-factor sign-in |
| 4. Agent interface | REST API and MCP server, scoped tokens, suggestions that a person approves, rollback, markdown and `llms.txt` output |
| 5. Themes and operations | `magazine` and `tool` themes, Elementor and tool-page import, backups with verified restore, monitoring report, cutover tooling |

Known limits: the project is new and has a short history, and the cutover
runbook in [docs/CUTOVER.md](docs/CUTOVER.md) describes a planned migration
of my own sites that has not been carried out yet. Expect rough edges and
breaking changes.

## What is in it

- **Multi-tenant serving:** host-to-site registry, per-site SQLite, per-site
  themes, one byte-capped LRU page cache shared by all sites, with a test
  gate that an uncached render stays under 5 ms.
- **Block model:** typed blocks with schemas, validation and operations
  (`replace_text`, `insert_block`, `set_meta`, ...) applied against a known
  version. A stale base version is rejected with the blocks that changed.
- **Revisions and audit log:** every change records who made it and why, and
  can be rolled back. Changing a published slug adds a 301 from the old URL.
- **SEO output:** sitemap, robots, RSS, redirects, menus, structured SEO
  fields, and a plain-markdown copy of each page.
- **Agent-friendly:** REST API and MCP tools with scoped tokens, plus an
  `llms.txt` and an agent text format for pages.
- **WordPress migration:** importer (Gutenberg, classic and Elementor
  content), parity checker that compares what search engines read on the old
  and new site, nginx vhost generation, and a step-by-step runbook.
- **Operations:** backups with a restore-and-compare verify step, and a
  monitoring report.

## Quick start

Requires Go 1.27+. No C toolchain is needed (the SQLite driver is pure Go).

```sh
go build -o bin/sheaf ./cmd/sheaf

# Create a site and fill it with demo content
bin/sheaf site add demo --domain demo.localhost --title "Demo Site"
bin/sheaf seed demo

# Serve (dev mode builds links from the request host)
bin/sheaf serve --dev --addr 127.0.0.1:8080
# open http://demo.localhost:8080/
```

Most browsers resolve `*.localhost` to 127.0.0.1 automatically. With curl:
`curl -H "Host: demo.localhost" http://127.0.0.1:8080/`.

## Commands

```
sheaf serve [--addr 127.0.0.1:8080] [--dev] [--no-cache] [--cache-mb 64]
sheaf site add NAME --domain example.com [--domain alias.com] [--theme article] [--title T]
sheaf site list | theme NAME THEME | settings NAME [--json '{...}']
sheaf seed NAME
sheaf entry list NAME [--type post,page] [--status published]
sheaf entry get NAME SLUG [--format json|md|html]
sheaf entry create NAME --file entry.json
sheaf entry apply NAME ID --base VERSION --ops ops.json [--actor NAME] [--reason TEXT]
sheaf entry revisions NAME ID
sheaf schema                       # block type schemas (JSON)
sheaf caddy sync [--upstream 127.0.0.1:8080] [--email you@example.com] [--out Caddyfile]
sheaf import exporter | wp SITE --bundle FILE | check SITE      # WordPress migration
sheaf user add | grant | revoke | list | passwd | reset-2fa | owner
sheaf token scopes | create | list | revoke                      # scoped API/MCP tokens
sheaf rollback ...                 # revert an entry to an earlier revision
sheaf backup [--to DIR] [--media] | restore | verify
sheaf report                       # monitoring report
sheaf cutover check | vhost        # compare old and new site, print nginx vhost and steps
```

Run `sheaf help` for the exact flags of each command.

Global flags go before the command: `--data DIR` (default `./data`) and
`--themes DIR` (default `./themes`).

### Editing with block operations

Every change goes through validated block operations against a known
version. This is the same path the editor and AI agents will use.

```json
[
  {"op": "replace_text", "id": "b_7Kq2xA", "find": "A clear invoice", "replace": "A well-made invoice"},
  {"op": "insert_block", "after": "b_7Kq2xA", "block": {"type": "paragraph", "content": [{"text": "New paragraph."}]}},
  {"op": "set_meta", "meta": {"slug": "invoice-guide", "seo": {"description": "How to write an invoice."}}}
]
```

```sh
bin/sheaf entry get demo how-to-write-an-invoice-that-gets-paid-on-time   # read ids and version
bin/sheaf entry apply demo 1 --base 1 --ops ops.json --actor agent:test --reason "tighten intro"
```

A stale `--base` is rejected and the error lists the blocks changed since
that version. Changing a published entry's slug adds a 301 from the old URL.

## Layout

```
cmd/sheaf/            CLI and server entry point
editor/             source for the browser block editor (built into internal/admin/static)
docs/               cutover runbook
internal/content/   block tree, schemas, validation, ops, HTML/Markdown rendering
internal/site/      one site's store: entries, terms, SEO, redirects, menus, revisions, audit log
internal/tenant/    host -> site registry, theme attachment, cache generations
internal/theme/     theme loading, sections, tokens -> CSS variables, assets
internal/web/       public routes, page views, sitemap, robots, RSS, llms.txt, .md copies
internal/admin/     admin UI: templates, static assets, management handlers
internal/api/       REST API, MCP server, upload, checks
internal/auth/      users, roles, passwords, sessions, scoped tokens
internal/media/     media handling
internal/wpimport/  WordPress exporter, importer, Gutenberg/Elementor/tool-page conversion
internal/cutover/   old-vs-new parity checker, nginx vhost generation
internal/ops/       backups, restore verify, monitoring report
internal/cache/     LRU page cache (byte-capped, shared by all sites)
internal/caddy/     Caddyfile generation
internal/seed/      demo content
internal/db/        SQLite open + embedded migrations
themes/             article (default), magazine, tool
```

## Tests

```sh
go test ./...
go test ./internal/web -run TestRenderBudget -v     # milestone 1 gate: uncached render < 5 ms
go test ./internal/web -bench . -run '^$'
```

The block editor has its own tests (Node's built-in runner):

```sh
cd editor && npm install && npm test
```

## Editor build

The browser editor is built from `editor/` with esbuild and the output is
committed to `internal/admin/static`, so building the Go binary needs no
Node. Rebuild only if you change the editor:

```sh
cd editor && npm install && npm run build
```
