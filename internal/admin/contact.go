package admin

import (
	"context"
	"fmt"
	"net/http"
	"strconv"

	"github.com/marto-karanja/sheaf-cms/internal/auth"
	"github.com/marto-karanja/sheaf-cms/internal/site"
	"github.com/marto-karanja/sheaf-cms/internal/tenant"
)

// messages lists what visitors sent through contact forms.
func (a *Admin) messages(q *req) error {
	v := q.r.URL.Query()
	page, _ := strconv.Atoi(v.Get("page"))
	if page < 1 {
		page = 1
	}
	const per = 50
	status := v.Get("status")
	if status == "" {
		status = "new"
	}
	filter := status
	if status == "all" {
		filter = ""
	}
	list, total, err := q.site.Store.ListContactMessages(q.ctx, filter, per, (page-1)*per)
	if err != nil {
		return err
	}
	return a.render(q, "messages", "Messages", "messages", map[string]any{
		"List": list, "Total": total, "Status": status, "Counts": q.site.Store.ContactCounts(q.ctx), "Query": v,
		"Page": page, "Pages": max(1, (total+per-1)/per),
	})
}

// messagesAction marks messages read, new or spam, or deletes them.
func (a *Admin) messagesAction(q *req) error {
	if err := q.r.ParseForm(); err != nil {
		return err
	}
	var ids []int64
	for _, raw := range q.r.Form["ids"] {
		if id, err := strconv.ParseInt(raw, 10, 64); err == nil {
			ids = append(ids, id)
		}
	}
	to := q.base() + "/messages?" + q.r.FormValue("return")
	if len(ids) == 0 {
		return q.back(to, "Select messages first")
	}
	action := q.r.FormValue("action")
	var err error
	switch action {
	case "delete":
		err = q.site.Store.DeleteContactMessages(q.ctx, ids)
	default:
		err = q.site.Store.SetContactStatus(q.ctx, ids, action)
	}
	if err != nil {
		return errStatus(http.StatusBadRequest, "%s", err.Error())
	}
	return q.back(to, fmt.Sprintf("%d messages updated", len(ids)))
}

// ContactHook tells moderators about a new contact message. Set it as
// web.Server.OnContact.
func (a *Admin) ContactHook(st *tenant.Site, m *site.ContactMessage) {
	ctx := context.Background()
	ids, err := a.Auth.UsersWithCap(ctx, st.Name, auth.CapModerate)
	if err != nil || len(ids) == 0 {
		return
	}
	title := "Message from " + m.Name
	if m.Subject != "" {
		title += ": " + m.Subject
	}
	if err := a.Auth.Notify(ctx, ids, 0, st.Name, "contact", title, "/admin/s/"+st.Name+"/messages"); err != nil {
		a.Log.Warn("notify failed", "err", err)
	}
}
