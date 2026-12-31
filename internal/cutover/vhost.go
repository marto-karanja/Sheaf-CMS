package cutover

import (
	"fmt"
	"regexp"
	"strings"
)

// VhostPlan is the text to put in front of a person doing the cutover.
type VhostPlan struct {
	Vhost    string // the new nginx vhost for the site
	Steps    string // numbered steps, including rollback
	Upstream string
}

var upstreamRe = regexp.MustCompile(`^127\.0\.0\.1:\d{2,5}$`)

// NginxVhost writes the vhost for a site that moves to Sheaf: the same
// shape as the WordPress vhosts on the old server, with the proxy target changed.
// sheafUpstream is where sheaf listens (a free 127.0.0.1 port).
func NginxVhost(site string, domains []string, sheafUpstream string) (*VhostPlan, error) {
	if !upstreamRe.MatchString(sheafUpstream) {
		return nil, fmt.Errorf("upstream must look like 127.0.0.1:8740, got %q", sheafUpstream)
	}
	if len(domains) == 0 {
		return nil, fmt.Errorf("the site has no domains")
	}
	for _, d := range domains {
		if !regexp.MustCompile(`^[a-z0-9.-]+$`).MatchString(d) {
			return nil, fmt.Errorf("unexpected domain %q", d)
		}
	}
	primary := domains[0]
	names := primary
	if !strings.HasPrefix(primary, "www.") {
		names += " www." + primary
	}
	for _, d := range domains[1:] {
		if d != "www."+primary {
			names += " " + d
		}
	}
	short := strings.ReplaceAll(strings.TrimPrefix(primary, "www."), ".", "_")
	v := fmt.Sprintf(`server {
    listen 80;
    listen [::]:80;
    server_name %s;
    access_log /var/log/nginx/%s.access.log;
    error_log /var/log/nginx/%s.error.log;
    client_max_body_size 100M;

    # sheaf (Go) serves pages, uploads, the admin and the API. It sets its own
    # cache headers, so there is no separate static-file location.
    location / {
        proxy_pass http://%s;
        proxy_set_header Host $host;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto https;
        proxy_set_header X-Forwarded-Host $host;
        # The visitor's address for comment rate limits (Cloudflare sets it).
        proxy_set_header CF-Connecting-IP $http_cf_connecting_ip;
        proxy_http_version 1.1;
        proxy_connect_timeout 10;
        proxy_send_timeout 60;
        proxy_read_timeout 60;
    }
}
`, names, short, short, sheafUpstream)
	steps := fmt.Sprintf(`Cutover steps for %[1]s (run each yourself; nothing here changes the server):

Before the switch
  1. Back up the WordPress site off the server: wp db export and a tarball of wp-content/uploads.
  2. Freeze publishing: pause the daily publisher for this site.
  3. Run a final export and re-import so the new site has every post.
  4. Start sheaf on %[2]s with the data directory for this site, behind a systemd unit that restarts it.
  5. Check it through the proxy path before changing nginx:
       curl -s -H 'Host: %[3]s' http://%[2]s/healthz
       sheaf cutover check %[1]s --old https://%[3]s --new http://%[2]s --new-host %[3]s
     Fix anything marked hard before going on.

The switch (one change)
  6. Save the current vhost:
       sudo cp /etc/nginx/sites-available/%[3]s /etc/nginx/sites-available/%[3]s.bak-$(date -u +%%Y%%m%%dT%%H%%M%%SZ)
  7. Put the new vhost in place (printed above), then:
       sudo nginx -t && sudo systemctl reload nginx
  8. Purge the Cloudflare cache for the domain.

After the switch
  9. Re-run sheaf cutover check against the live domain, and sheaf import check for the old URL list.
 10. Submit the sitemap in Search Console and watch Coverage and Crawl stats daily for a week.
 11. Point the publisher at Sheaf API (token with the publish scope), then resume it.

Rollback (takes about a minute)
  R1. sudo cp /etc/nginx/sites-available/%[3]s.bak-<stamp> /etc/nginx/sites-available/%[3]s
  R2. sudo nginx -t && sudo systemctl reload nginx
  R3. Purge the Cloudflare cache again, and point the publisher back at wp-cli.
  WordPress, its database and uploads stay untouched until you decide to retire them.
`, site, sheafUpstream, primary)
	return &VhostPlan{Vhost: v, Steps: steps, Upstream: sheafUpstream}, nil
}
