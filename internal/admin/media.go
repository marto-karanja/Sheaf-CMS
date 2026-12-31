package admin

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"

	"github.com/marto-karanja/sheaf-cms/internal/media"
	"github.com/marto-karanja/sheaf-cms/internal/site"
)

// MaxUpload is the largest file the media library accepts.
const MaxUpload = media.MaxUpload

func (a *Admin) media(q *req) error {
	v := q.r.URL.Query()
	page, _ := strconv.Atoi(v.Get("page"))
	if page < 1 {
		page = 1
	}
	const per = 60
	var list []*site.Media
	var total int
	var err error
	if v.Get("filter") == "unused" {
		list, err = q.site.Store.UnusedMedia(q.ctx, 500)
		total = len(list)
	} else {
		list, total, err = q.site.Store.ListMedia(q.ctx, site.MediaQuery{Search: v.Get("q"), MissingAlt: v.Get("filter") == "noalt", Limit: per, Offset: (page - 1) * per})
	}
	if err != nil {
		return err
	}
	return a.render(q, "media", "Media", "media", map[string]any{"List": list, "Total": total, "Page": page, "Pages": max(1, (total+per-1)/per), "Query": v})
}

func (a *Admin) mediaPick(q *req) error {
	list, _, err := q.site.Store.ListMedia(q.ctx, site.MediaQuery{Search: q.r.URL.Query().Get("q"), ImageOnly: true, Limit: 60})
	if err != nil {
		return err
	}
	out := make([]map[string]any, 0, len(list))
	for _, m := range list {
		out = append(out, mediaJSON(m))
	}
	return q.json(http.StatusOK, out)
}

func mediaJSON(m *site.Media) map[string]any {
	return map[string]any{"id": m.ID, "path": m.Path, "alt": m.Alt, "width": m.Width, "height": m.Height, "mime": m.Mime}
}

func (a *Admin) mediaUpload(q *req) error {
	q.r.Body = http.MaxBytesReader(q.w, q.r.Body, MaxUpload+1<<20)
	f, hdr, err := q.r.FormFile("file")
	if err != nil {
		return a.uploadError(q, "Choose a file to upload (up to 25 MB).")
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, MaxUpload+1))
	if err != nil {
		return a.uploadError(q, "The upload failed: "+err.Error())
	}
	if len(data) > MaxUpload {
		return a.uploadError(q, "The file is larger than 25 MB.")
	}
	m, err := a.storeUpload(q, hdr.Filename, data, q.r.FormValue("alt"))
	if err != nil {
		return a.uploadError(q, err.Error())
	}
	if q.wantsJSON() || q.r.Header.Get("X-CSRF-Token") != "" {
		return q.json(http.StatusOK, mediaJSON(m))
	}
	return q.back(q.base()+"/media/"+strconv.FormatInt(m.ID, 10), "Uploaded "+m.Name())
}

func (a *Admin) uploadError(q *req, msg string) error {
	if q.wantsJSON() || q.r.Header.Get("X-CSRF-Token") != "" {
		return q.json(http.StatusBadRequest, map[string]any{"error": msg})
	}
	return errStatus(http.StatusBadRequest, "%s", msg)
}

func (a *Admin) storeUpload(q *req, name string, data []byte, alt string) (*site.Media, error) {
	return media.Store(q.ctx, q.site, name, data, alt, q.actor())
}

func (a *Admin) mediaItem(q *req) error {
	m, err := q.site.Store.GetMedia(q.ctx, q.pathInt("mid"))
	if err != nil {
		return err
	}
	used, err := q.site.Store.EntriesUsing(q.ctx, m.Path)
	if err != nil {
		return err
	}
	var size int64
	if fi, err := os.Stat(a.mediaFile(q, m)); err == nil {
		size = fi.Size()
	}
	return a.render(q, "media_item", m.Name(), "media", map[string]any{"M": m, "Used": used, "Size": size})
}

func (a *Admin) mediaFile(q *req, m *site.Media) string { return media.File(q.site, m) }

func (a *Admin) mediaUpdate(q *req) error {
	id := q.pathInt("mid")
	if err := q.site.Store.UpdateMedia(q.ctx, id, q.r.FormValue("alt"), q.r.FormValue("caption"), q.actor()); err != nil {
		return errStatus(http.StatusBadRequest, "%s", err.Error())
	}
	if q.isHTMX() {
		q.w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, err := fmt.Fprint(q.w, `<span class="ok">Saved</span>`)
		return err
	}
	return q.back(q.base()+"/media/"+strconv.FormatInt(id, 10), "Saved")
}

func (a *Admin) mediaDelete(q *req) error {
	m, err := q.site.Store.GetMedia(q.ctx, q.pathInt("mid"))
	if err != nil {
		return err
	}
	used, _ := q.site.Store.EntriesUsing(q.ctx, m.Path)
	if len(used) > 0 && q.r.FormValue("force") != "1" {
		return errStatus(http.StatusBadRequest, "%d entries use this file; remove it from them first.", len(used))
	}
	if _, err := q.site.Store.DeleteMedia(q.ctx, m.ID, q.actor()); err != nil {
		return err
	}
	if err := os.Remove(a.mediaFile(q, m)); err != nil && !errors.Is(err, os.ErrNotExist) {
		a.Log.Warn("media file not removed", "path", m.Path, "err", err)
	}
	return q.back(q.base()+"/media", "Deleted "+m.Name())
}
