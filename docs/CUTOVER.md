# Moving a WordPress site to Sheaf

This is the runbook for switching a site on the old server. Nothing in Sheaf changes a server for you: every step below is a command you run, and each one can be undone.

Order of sites: futboltrivia.site first (plain article site, magazine theme), then billtoolbox.com (tool theme, invoice generator).

## 1. Prepare the new site (no effect on the live site)

1. Export from WordPress with the importer's exporter (`sheaf import exporter`, run with `wp eval-file`), and copy uploads with a tar stream. Both are read-only on the old site.
2. Import into a scratch data directory: `sheaf --data DIR import wp SITE --bundle FILE`.
3. Choose the theme: `sheaf --data DIR site theme SITE magazine` (futboltrivia.site) or `tool` (billtoolbox.com).
4. Create accounts: `sheaf user add ...`, `sheaf user grant ...`. Editors, admins and owners need two-factor sign-in.
5. Read the import report (`sheaf import check SITE`, and the report page in the admin). Rebuild the pages flagged "rebuild as a landing page" by hand; pages Elementor could be converted fully are marked "converted ... check the layout".
6. Run the site on a spare local port: `sheaf --data DIR serve --addr 127.0.0.1:8740`.

## 2. Compare against the live site

```
sheaf --data DIR cutover check SITE --old https://futboltrivia.site --new http://127.0.0.1:8740 --new-host futboltrivia.site --sample 80
```

This fetches the same pages from both sites (slowly, 3 at a time) and compares what search engines read: status, redirect target, canonical, robots, title, description, h1, structured data types, word count and language. Differences are marked `HARD` (can change rankings: lost structured data, noindex changes, missing description, wrong status or canonical) or `WARN` (worth a look). It exits non-zero if any page has a hard difference. Use `--all` for every page before the cutover.

Then check every old URL still answers: `sheaf --data DIR import check SITE`.

## 3. Backups before the switch

On the old server there is no scheduled backup of the WordPress databases or `/wp-data` today, so take your own, off the box:

- `wp db export` and a tarball of `wp-content/uploads`, per site.
- For Sheaf: `sheaf --data DIR backup --to /var/backups/sheaf --media`, then `sheaf --data DIR backup verify /var/backups/sheaf` (restores into a scratch folder, opens it, compares counts and renders each home page).
- Schedule both: a nightly systemd timer for `sheaf backup`, a weekly one for `sheaf backup verify`, and sync `/var/backups/sheaf` off the machine (restic to B2 or S3). `sheaf report --backups /var/backups/sheaf` warns when the last backup is older than 30 hours.

## 4. The switch

`sheaf --data DIR cutover vhost SITE --upstream 127.0.0.1:8740` prints the new nginx vhost and the numbered steps, with the rollback. In short:

1. Pause the daily publisher for the site.
2. Final export and re-import (picks up posts published since the last run).
3. Save the current vhost, put the new one in place, `sudo nginx -t && sudo systemctl reload nginx`, purge the Cloudflare cache.
4. Re-run `cutover check` against the live domain.

Rollback is restoring the saved vhost and reloading nginx; WordPress is untouched until you retire it.

Pick the port with `ss -tlnH` first. Ports 8710, 8720, 8730 and everything listed in SERVER_INFRASTRUCTURE.md are taken; 8740 and above are free as of its last revision.

## 5. Point the daily publisher at Sheaf

The publisher today creates posts with wp-cli over SSH. With Sheaf it calls the API over HTTPS instead:

1. Create a token for the publisher: `sheaf token create publisher-futbol --site futbol --scopes read,drafts:write,seo:write,media:write,publish --days 0`. Keep it in the publisher's secrets, not in the repo. Its changes are logged as `agent:publisher-futbol` and can be undone with `sheaf rollback`.
2. For each article: `POST https://SITE/api/v1/create_draft` with `{"title", "text" (agent text format), "slug", "categories", "tags", "seo": {"title","description"}, "featured_image"}`, then `POST /api/v1/publish` with `{"id"}`. Send `Authorization: Bearer <token>`. Both calls answer with `request_id`, which goes in the publisher's log.
3. Slugs: pass the same slug the publisher chose today. A duplicate slug is refused rather than renamed, so a retry cannot publish twice.
4. Images: `upload_media` with a URL or base64, then reference the returned path in the text.

The agent text format is documented by the `get_schema` tool and `sheaf schema`.

## 6. After the switch

- Submit the sitemap (`/sitemap.xml`) in Search Console; watch Coverage and Crawl stats daily for a week.
- `sheaf report` each morning (or via a timer that mails its output): comments and suggestions waiting, the most requested missing URLs (turn them into redirects), backup age.
- `/healthz` (liveness), `/readyz` (every database answers) and `/metrics` (Prometheus text, reachable only straight from the machine, never through nginx) feed an uptime monitor.
