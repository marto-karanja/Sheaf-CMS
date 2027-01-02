package admin

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/marto-karanja/sheaf-cms/internal/auth"
)

func (a *Admin) routes() {
	m := http.NewServeMux()
	a.mux = m
	m.HandleFunc("GET /admin/static/{file}", a.serveStatic)
	m.HandleFunc("GET /admin/login", a.public(a.loginPage))
	m.HandleFunc("POST /admin/login", a.public(a.loginPost))
	m.HandleFunc("GET /admin/login/2fa", a.public(a.totpPage))
	m.HandleFunc("POST /admin/login/2fa", a.public(a.totpPost))
	m.HandleFunc("GET /admin/invite/{token}", a.public(a.invitePage))
	m.HandleFunc("POST /admin/invite/{token}", a.public(a.inviteAccept))
	m.HandleFunc("POST /admin/logout", a.user(a.logout))

	m.HandleFunc("GET /admin/{$}", a.user(a.home))
	m.HandleFunc("GET /admin/account", a.user(a.account))
	m.HandleFunc("POST /admin/account", a.user(a.accountPost))
	m.HandleFunc("GET /admin/account/2fa", a.user(a.totpSetup))
	m.HandleFunc("POST /admin/account/2fa", a.user(a.totpSetupPost))
	m.HandleFunc("GET /admin/notifications", a.user(a.notifications))
	m.HandleFunc("POST /admin/notifications/read", a.user(a.notificationsRead))

	s := func(pattern string, c auth.Cap, h handler) { m.HandleFunc(pattern, a.site(c, h)) }
	s("GET /admin/s/{site}/{$}", auth.CapRead, a.dashboard)
	s("GET /admin/s/{site}/entries", auth.CapRead, a.entries)
	s("POST /admin/s/{site}/entries/new", auth.CapEditOwn, a.entryNew)
	s("POST /admin/s/{site}/entries/bulk", auth.CapRead, a.entriesBulk)
	s("GET /admin/s/{site}/entries/{id}", auth.CapRead, a.editor)
	s("POST /admin/s/{site}/entries/{id}/save", auth.CapRead, a.entrySave)
	s("POST /admin/s/{site}/entries/{id}/status", auth.CapRead, a.entryStatus)
	s("POST /admin/s/{site}/entries/{id}/quick", auth.CapRead, a.entryQuick)
	s("GET /admin/s/{site}/entries/{id}/preview", auth.CapRead, a.entryPreview)
	s("GET /admin/s/{site}/entries/{id}/revisions", auth.CapRead, a.revisions)
	s("GET /admin/s/{site}/entries/{id}/revisions/{v}", auth.CapRead, a.revisionDiff)
	s("POST /admin/s/{site}/entries/{id}/revisions/{v}/restore", auth.CapRead, a.revisionRestore)
	s("GET /admin/s/{site}/entries/{id}/notes", auth.CapRead, a.notes)
	s("POST /admin/s/{site}/entries/{id}/notes", auth.CapNote, a.noteAdd)
	s("POST /admin/s/{site}/entries/{id}/notes/{nid}", auth.CapNote, a.noteResolve)
	s("POST /admin/s/{site}/entries/{id}/assign", auth.CapRead, a.entryAssign)
	s("POST /admin/s/{site}/entries/{id}/presence", auth.CapRead, a.presencePing)
	s("POST /admin/s/{site}/entries/{id}/delete", auth.CapEditAny, a.entryDelete)

	s("GET /admin/s/{site}/suggestions", auth.CapRead, a.suggestions)
	s("GET /admin/s/{site}/suggestions/{sid}", auth.CapRead, a.suggestion)
	s("POST /admin/s/{site}/suggestions/{sid}", auth.CapReview, a.suggestionDecide)

	s("GET /admin/s/{site}/media", auth.CapRead, a.media)
	s("GET /admin/s/{site}/media/pick", auth.CapRead, a.mediaPick)
	s("POST /admin/s/{site}/media/upload", auth.CapUpload, a.mediaUpload)
	s("GET /admin/s/{site}/media/{mid}", auth.CapRead, a.mediaItem)
	s("POST /admin/s/{site}/media/{mid}", auth.CapUpload, a.mediaUpdate)
	s("POST /admin/s/{site}/media/{mid}/delete", auth.CapEditAny, a.mediaDelete)

	s("GET /admin/s/{site}/comments", auth.CapModerate, a.comments)
	s("POST /admin/s/{site}/comments/action", auth.CapModerate, a.commentsAction)
	s("POST /admin/s/{site}/comments/{cid}/reply", auth.CapModerate, a.commentReply)
	s("GET /admin/s/{site}/comments/export", auth.CapModerate, a.commentsExport)
	s("POST /admin/s/{site}/comments/erase", auth.CapModerate, a.commentsErase)

	s("GET /admin/s/{site}/messages", auth.CapModerate, a.messages)
	s("POST /admin/s/{site}/messages/action", auth.CapModerate, a.messagesAction)

	s("GET /admin/s/{site}/terms", auth.CapRead, a.terms)
	s("POST /admin/s/{site}/terms", auth.CapStructure, a.termSave)
	s("POST /admin/s/{site}/terms/merge", auth.CapStructure, a.termMerge)
	s("POST /admin/s/{site}/terms/{tid}/delete", auth.CapStructure, a.termDelete)
	s("GET /admin/s/{site}/menus", auth.CapStructure, a.menus)
	s("POST /admin/s/{site}/menus", auth.CapStructure, a.menuSave)
	s("GET /admin/s/{site}/redirects", auth.CapStructure, a.redirects)
	s("POST /admin/s/{site}/redirects", auth.CapStructure, a.redirectAdd)
	s("POST /admin/s/{site}/redirects/delete", auth.CapStructure, a.redirectDelete)
	s("POST /admin/s/{site}/notfound/clear", auth.CapStructure, a.notFoundClear)

	s("GET /admin/s/{site}/shop/orders", auth.CapSettings, a.shopOrders)
	s("GET /admin/s/{site}/shop/orders/{oid}", auth.CapSettings, a.shopOrder)
	s("POST /admin/s/{site}/shop/orders/{oid}/{action}", auth.CapSettings, a.shopOrderAction)
	s("GET /admin/s/{site}/shop/products", auth.CapSettings, a.shopProducts)
	s("POST /admin/s/{site}/shop/products/new", auth.CapSettings, a.shopProductNew)
	s("GET /admin/s/{site}/shop/products/{eid}", auth.CapSettings, a.shopProduct)
	s("POST /admin/s/{site}/shop/products/{eid}", auth.CapSettings, a.shopProductSave)
	s("POST /admin/s/{site}/shop/products/{eid}/remove", auth.CapSettings, a.shopProductRemove)
	s("GET /admin/s/{site}/shop/categories", auth.CapSettings, a.shopCategories)
	s("POST /admin/s/{site}/shop/categories", auth.CapSettings, a.shopCategoryNew)
	s("POST /admin/s/{site}/shop/categories/{cid}", auth.CapSettings, a.shopCategorySave)
	s("POST /admin/s/{site}/shop/categories/{cid}/delete", auth.CapSettings, a.shopCategoryDelete)
	s("GET /admin/s/{site}/shop/settings", auth.CapSettings, a.shopSettings)
	s("POST /admin/s/{site}/shop/settings", auth.CapSettings, a.shopSettingsSave)
	s("POST /admin/s/{site}/shop/providers", auth.CapSettings, a.shopProviderSave)
	s("POST /admin/s/{site}/shop/providers/remove", auth.CapSettings, a.shopProviderRemove)
	s("POST /admin/s/{site}/shop/emails/{mid}/retry", auth.CapSettings, a.shopEmailRetry)
	s("POST /admin/s/{site}/shop/settings/testmail", auth.CapSettings, a.shopTestMail)

	s("GET /admin/s/{site}/people", auth.CapMembers, a.people)
	s("POST /admin/s/{site}/people/invite", auth.CapMembers, a.peopleInvite)
	s("POST /admin/s/{site}/people/invite/cancel", auth.CapMembers, a.peopleInviteCancel)
	s("POST /admin/s/{site}/people/{uid}", auth.CapMembers, a.peopleUpdate)

	s("GET /admin/s/{site}/settings", auth.CapSettings, a.settings)
	s("POST /admin/s/{site}/settings", auth.CapSettings, a.settingsPost)
	s("GET /admin/s/{site}/appearance", auth.CapSettings, a.appearance)
	s("POST /admin/s/{site}/appearance", auth.CapSettings, a.appearancePost)
	s("GET /admin/s/{site}/import", auth.CapSettings, a.importPage)
	s("POST /admin/s/{site}/import", auth.CapSettings, a.importPost)
	s("GET /admin/s/{site}/audit", auth.CapSettings, a.audit)
	s("GET /admin/s/{site}/agents", auth.CapSettings, a.agents)
	s("POST /admin/s/{site}/agents/tokens", auth.CapSettings, a.tokenCreate)
	s("POST /admin/s/{site}/agents/tokens/{tid}/revoke", auth.CapSettings, a.tokenRevoke)
	s("POST /admin/s/{site}/agents/rollback", auth.CapSettings, a.rollback)
}

// ---------- login ----------

func safeNext(next string) string {
	if !strings.HasPrefix(next, "/admin/") || strings.HasPrefix(next, "//") || strings.Contains(next, "\\") {
		return "/admin/"
	}
	return next
}

func (a *Admin) loginPage(q *req) error {
	if q.user != nil && (!q.user.TOTPEnabled || q.sess.MFAOK) {
		return q.redirect(safeNext(q.r.URL.Query().Get("next")))
	}
	return a.render(q, "login", "Log in", "", map[string]any{"Next": q.r.URL.Query().Get("next"), "Email": ""})
}

func (a *Admin) loginPost(q *req) error {
	email, pw := q.r.FormValue("email"), q.r.FormValue("password")
	next := safeNext(q.r.FormValue("next"))
	u, err := a.Auth.Authenticate(q.ctx, email, pw, clientIP(q.r))
	if err != nil {
		if errors.Is(err, auth.ErrBadLogin) || errors.Is(err, auth.ErrRateLimited) || errors.Is(err, auth.ErrSuspended) {
			q.w.WriteHeader(http.StatusUnauthorized)
			return a.render(q, "login", "Log in", "", map[string]any{"Next": next, "Email": email, "Error": err.Error()})
		}
		return err
	}
	if q.sess != nil {
		_ = a.Auth.EndSession(q.ctx, q.sess.IDHash)
	}
	tok, _, err := a.Auth.NewSession(q.ctx, u.ID, !u.TOTPEnabled, clientIP(q.r), q.r.UserAgent())
	if err != nil {
		return err
	}
	a.setSessionCookie(q, tok)
	if u.TOTPEnabled {
		return q.redirect("/admin/login/2fa?next=" + urlQuery(next))
	}
	return q.redirect(next)
}

func (a *Admin) totpPage(q *req) error {
	if q.user == nil {
		return q.redirect("/admin/login")
	}
	return a.render(q, "login2fa", "Two-factor check", "", map[string]any{"Next": q.r.URL.Query().Get("next")})
}

func (a *Admin) totpPost(q *req) error {
	if q.user == nil || q.sess == nil {
		return q.redirect("/admin/login")
	}
	if !a.csrfOK(q) {
		return errStatus(http.StatusForbidden, "The form expired. Reload and try again.")
	}
	next := safeNext(q.r.FormValue("next"))
	key := "totp:" + q.user.Email
	if err := a.Auth.CheckLimit(key); err != nil {
		return errStatus(http.StatusTooManyRequests, "%s", err.Error())
	}
	if !auth.CheckTOTP(q.user.TOTPSecret(), q.r.FormValue("code"), time.Now()) {
		a.Auth.Fail(key)
		q.w.WriteHeader(http.StatusUnauthorized)
		return a.render(q, "login2fa", "Two-factor check", "", map[string]any{"Next": next, "Error": "That code is not right. Codes change every 30 seconds."})
	}
	if err := a.Auth.SetSessionMFA(q.ctx, q.sess.IDHash); err != nil {
		return err
	}
	return q.redirect(next)
}

func (a *Admin) logout(q *req) error {
	_ = a.Auth.EndSession(q.ctx, q.sess.IDHash)
	a.clearSessionCookie(q)
	return q.redirect("/admin/login")
}

// ---------- invitations ----------

func (a *Admin) invitePage(q *req) error {
	in, err := a.Auth.InvitationByToken(q.ctx, q.r.PathValue("token"))
	if err != nil {
		return errStatus(http.StatusGone, "%s", err.Error())
	}
	_, uerr := a.Auth.UserByEmail(q.ctx, in.Email)
	st := a.Reg.Site(in.Site)
	title := in.Site
	if st != nil {
		title = st.Store.Settings().Title
	}
	return a.render(q, "invite", "Invitation", "", map[string]any{"Invite": in, "SiteTitle": title, "HasAccount": uerr == nil, "Token": q.r.PathValue("token")})
}

func (a *Admin) inviteAccept(q *req) error {
	tok := q.r.PathValue("token")
	in, err := a.Auth.InvitationByToken(q.ctx, tok)
	if err != nil {
		return errStatus(http.StatusGone, "%s", err.Error())
	}
	existing, uerr := a.Auth.UserByEmail(q.ctx, in.Email)
	if uerr == nil {
		// Existing accounts must prove who they are first.
		if q.user == nil || q.user.ID != existing.ID {
			return q.redirect("/admin/login?next=" + urlQuery("/admin/invite/"+tok))
		}
		if !a.csrfOK(q) {
			return errStatus(http.StatusForbidden, "The form expired. Reload and try again.")
		}
	} else if q.r.FormValue("password") != q.r.FormValue("password2") {
		return a.render(q, "invite", "Invitation", "", map[string]any{"Invite": in, "Token": tok, "Error": "The passwords do not match."})
	}
	u, err := a.Auth.AcceptInvitation(q.ctx, tok, q.r.FormValue("name"), q.r.FormValue("password"))
	if err != nil {
		return a.render(q, "invite", "Invitation", "", map[string]any{"Invite": in, "Token": tok, "Error": err.Error()})
	}
	if q.user == nil {
		sessTok, _, err := a.Auth.NewSession(q.ctx, u.ID, !u.TOTPEnabled, clientIP(q.r), q.r.UserAgent())
		if err != nil {
			return err
		}
		a.setSessionCookie(q, sessTok)
	}
	return q.redirect("/admin/s/" + in.Site + "/")
}

// ---------- home, account, notifications ----------

func (a *Admin) home(q *req) error {
	sites := a.sites(q)
	// On a site's own domain, go straight to that site.
	if st, err := a.Reg.ForHost(q.r.Host); err == nil {
		for _, s := range sites {
			if s.Name == st.Name {
				return q.redirect("/admin/s/" + s.Name + "/")
			}
		}
	}
	if len(sites) == 1 {
		return q.redirect("/admin/s/" + sites[0].Name + "/")
	}
	return a.render(q, "sites", "Sites", "sites", map[string]any{"Sites": sites})
}

func (a *Admin) account(q *req) error {
	return a.render(q, "account", "Your account", "account", map[string]any{"Needs2FA": a.needs2FA(q.ctx, q.user)})
}

func (a *Admin) accountPost(q *req) error {
	switch q.r.FormValue("action") {
	case "profile":
		if err := a.Auth.UpdateProfile(q.ctx, q.user.ID, q.r.FormValue("name"), q.r.FormValue("digest")); err != nil {
			return errStatus(http.StatusBadRequest, "%s", err.Error())
		}
		return q.back("/admin/account", "Profile saved")
	case "password":
		if _, err := a.Auth.Authenticate(q.ctx, q.user.Email, q.r.FormValue("current"), clientIP(q.r)); err != nil {
			return errStatus(http.StatusBadRequest, "The current password is not right.")
		}
		if q.r.FormValue("new") != q.r.FormValue("new2") {
			return errStatus(http.StatusBadRequest, "The new passwords do not match.")
		}
		if err := a.Auth.SetPassword(q.ctx, q.user.ID, q.r.FormValue("new")); err != nil {
			return errStatus(http.StatusBadRequest, "%s", err.Error())
		}
		// Changing the password ended every session; start a fresh one.
		tok, _, err := a.Auth.NewSession(q.ctx, q.user.ID, true, clientIP(q.r), q.r.UserAgent())
		if err != nil {
			return err
		}
		a.setSessionCookie(q, tok)
		return q.back("/admin/account", "Password changed; other sessions were logged out")
	case "disable2fa":
		if a.needs2FA(q.ctx, q.user) {
			return errStatus(http.StatusBadRequest, "Your role requires two-factor authentication.")
		}
		if !auth.CheckTOTP(q.user.TOTPSecret(), q.r.FormValue("code"), time.Now()) {
			return errStatus(http.StatusBadRequest, "That code is not right.")
		}
		if err := a.Auth.SetTOTP(q.ctx, q.user.ID, "", false); err != nil {
			return err
		}
		return q.back("/admin/account", "Two-factor authentication is off")
	}
	return errStatus(http.StatusBadRequest, "Unknown action.")
}

func (a *Admin) totpSetup(q *req) error {
	if q.user.TOTPEnabled {
		return q.back("/admin/account", "Two-factor authentication is already on")
	}
	secret := q.user.TOTPSecret()
	if secret == "" {
		secret = auth.NewTOTPSecret()
		if err := a.Auth.SetTOTP(q.ctx, q.user.ID, secret, false); err != nil {
			return err
		}
	}
	issuer := "sheaf"
	if st, err := a.Reg.ForHost(q.r.Host); err == nil {
		issuer = st.Store.Settings().Title
	}
	grouped := ""
	for i := 0; i < len(secret); i += 4 {
		grouped += secret[i:min(i+4, len(secret))] + " "
	}
	return a.render(q, "totp", "Two-factor authentication", "account", map[string]any{
		"Secret": strings.TrimSpace(grouped), "URI": auth.TOTPURI(issuer, q.user.Email, secret), "Required": q.r.URL.Query().Get("required") != "",
	})
}

func (a *Admin) totpSetupPost(q *req) error {
	secret := q.user.TOTPSecret()
	if secret == "" || q.user.TOTPEnabled {
		return q.redirect("/admin/account")
	}
	if !auth.CheckTOTP(secret, q.r.FormValue("code"), time.Now()) {
		return q.back("/admin/account/2fa", "That code is not right; check the device clock and try the next code")
	}
	if err := a.Auth.SetTOTP(q.ctx, q.user.ID, secret, true); err != nil {
		return err
	}
	if err := a.Auth.SetSessionMFA(q.ctx, q.sess.IDHash); err != nil {
		return err
	}
	return q.back("/admin/", "Two-factor authentication is on")
}

func (a *Admin) notifications(q *req) error {
	list, err := a.Auth.Notifications(q.ctx, q.user.ID, 100)
	if err != nil {
		return err
	}
	return a.render(q, "notifications", "Notifications", "notifications", map[string]any{"List": list})
}

func (a *Admin) notificationsRead(q *req) error {
	if err := a.Auth.MarkRead(q.ctx, q.user.ID, q.formInt("id")); err != nil {
		return err
	}
	if to := q.r.FormValue("to"); to != "" {
		return q.redirect(safeNext(to))
	}
	return q.redirect("/admin/notifications")
}

// notify sends an inbox item about a site to users (not the actor).
func (a *Admin) notify(q *req, users []int64, kind, title, link string) {
	if err := a.Auth.Notify(q.ctx, users, q.user.ID, q.site.Name, kind, title, link); err != nil {
		a.Log.Warn("notify failed", "err", err)
	}
}

// notifyCap notifies everyone on the site whose role has a capability.
func (a *Admin) notifyCap(q *req, c auth.Cap, kind, title, link string) {
	ids, err := a.Auth.UsersWithCap(q.ctx, q.site.Name, c)
	if err != nil {
		a.Log.Warn("notify failed", "err", err)
		return
	}
	a.notify(q, ids, kind, title, link)
}

func clientIP(r *http.Request) string { return webClientIP(r) }

func urlQuery(s string) string { return url.QueryEscape(s) }
