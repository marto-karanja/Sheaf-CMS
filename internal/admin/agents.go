package admin

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/marto-karanja/sheaf-cms/internal/auth"
	"github.com/marto-karanja/sheaf-cms/internal/site"
)

// ---------- activity log ----------

func (a *Admin) audit(q *req) error {
	v := q.r.URL.Query()
	aq := site.AuditQuery{RequestID: strings.TrimSpace(v.Get("request")), Target: strings.TrimSpace(v.Get("target")), Limit: 300}
	if actor := strings.TrimSpace(v.Get("actor")); strings.HasSuffix(actor, ":") {
		aq.ActorPrefix = actor
	} else {
		aq.Actor = actor
	}
	list, err := q.site.Store.AuditFiltered(q.ctx, aq)
	if err != nil {
		return err
	}
	return a.render(q, "audit", "Activity log", "audit", map[string]any{"List": list, "Query": v})
}

// ---------- agents ----------

type rollbackForm struct {
	Actor, Since, Until string
}

func (a *Admin) agentsData(q *req) (map[string]any, error) {
	toks, err := a.Auth.Tokens(q.ctx, q.site.Name)
	if err != nil {
		return nil, err
	}
	activity, err := q.site.Store.AuditFiltered(q.ctx, site.AuditQuery{ActorPrefix: "agent:", Limit: 25})
	if err != nil {
		return nil, err
	}
	origin := a.siteOrigin(q)
	return map[string]any{
		"Tokens": toks, "Scopes": auth.Scopes, "Defaults": auth.DefaultScopes, "Activity": activity,
		"Pending": q.site.Store.CountSuggestions(q.ctx), "Owner": q.role == "owner",
		"MCPURL": origin + "/mcp", "RESTURL": origin + "/api/v1/",
		"RB": rollbackForm{Since: time.Now().Add(-24 * time.Hour).Local().Format("2006-01-02T15:04")},
	}, nil
}

func (a *Admin) agents(q *req) error {
	d, err := a.agentsData(q)
	if err != nil {
		return err
	}
	return a.render(q, "agents", "Agents", "agents", d)
}

func (a *Admin) tokenCreate(q *req) error {
	if err := q.r.ParseForm(); err != nil {
		return err
	}
	in := auth.NewToken{Name: q.r.FormValue("name"), Sites: []string{q.site.Name}, Scopes: q.r.Form["scopes"], CreatedBy: q.user.ID}
	if q.r.FormValue("all_sites") == "1" {
		if q.role != "owner" {
			return errForbidden
		}
		in.Sites = []string{"*"}
	}
	if len(in.Scopes) == 0 {
		return errStatus(http.StatusBadRequest, "Choose at least one scope.")
	}
	in.RateLimit, _ = strconv.Atoi(q.r.FormValue("rate"))
	if days, _ := strconv.Atoi(q.r.FormValue("days")); days > 0 {
		in.TTL = time.Duration(days) * 24 * time.Hour
	}
	plain, t, err := a.Auth.CreateToken(q.ctx, in)
	if err != nil {
		return errStatus(http.StatusBadRequest, "%s", err.Error())
	}
	_ = q.site.Store.LogAction(q.ctx, q.actor(), "token.create", "agent:"+t.Name, map[string]any{"scopes": t.Scopes, "sites": t.Sites})
	d, err := a.agentsData(q)
	if err != nil {
		return err
	}
	// Rendered directly (not redirected) so the token never appears in a URL.
	d["NewToken"], d["NewTokenName"] = plain, t.Name
	return a.render(q, "agents", "Agents", "agents", d)
}

func (a *Admin) tokenRevoke(q *req) error {
	t, err := a.Auth.TokenByID(q.ctx, q.pathInt("tid"))
	if err != nil || !t.AllowsSite(q.site.Name) {
		return errNotFound
	}
	// A token that reaches other sites can only be revoked by an owner.
	if q.role != "owner" && (len(t.Sites) != 1 || t.Sites[0] != q.site.Name) {
		return errStatus(http.StatusForbidden, "This token also reaches other sites; ask an owner to revoke it.")
	}
	if err := a.Auth.RevokeToken(q.ctx, t.ID); err != nil {
		return errStatus(http.StatusBadRequest, "The token is already revoked.")
	}
	_ = q.site.Store.LogAction(q.ctx, q.actor(), "token.revoke", "agent:"+t.Name, nil)
	return q.back(q.base()+"/agents", "Revoked "+t.Name)
}

func (a *Admin) rollback(q *req) error {
	form := rollbackForm{Actor: q.r.FormValue("actor"), Since: q.r.FormValue("since"), Until: q.r.FormValue("until")}
	if !strings.HasPrefix(form.Actor, "agent:") {
		return errStatus(http.StatusBadRequest, "Choose an agent.")
	}
	since, err := time.ParseInLocation("2006-01-02T15:04", form.Since, time.Local)
	if err != nil {
		return errStatus(http.StatusBadRequest, "Give a start time.")
	}
	var until time.Time
	if form.Until != "" {
		if until, err = time.ParseInLocation("2006-01-02T15:04", form.Until, time.Local); err != nil {
			return errStatus(http.StatusBadRequest, "The end time is not valid.")
		}
		until = until.Add(59 * time.Second)
	}
	apply := q.r.FormValue("apply") == "1"
	rep, err := q.site.Store.Rollback(q.ctx, form.Actor, since, until, q.actor(), !apply)
	if err != nil {
		return errStatus(http.StatusBadRequest, "%s", err.Error())
	}
	d, err := a.agentsData(q)
	if err != nil {
		return err
	}
	d["Report"], d["RB"] = rep, form
	return a.render(q, "agents", "Agents", "agents", d)
}
