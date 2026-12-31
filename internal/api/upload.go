package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"path"
	"strings"
	"syscall"
	"time"

	"github.com/marto-karanja/sheaf-cms/internal/media"
)

func uploadMedia(c *call, args json.RawMessage) (map[string]any, error) {
	var a struct {
		siteArg
		URL        string `json:"url"`
		DataBase64 string `json:"data_base64"`
		Filename   string `json:"filename"`
		Alt        string `json:"alt"`
		Caption    string `json:"caption"`
	}
	if err := decode(args, &a); err != nil {
		return nil, err
	}
	var data []byte
	name := a.Filename
	switch {
	case a.URL != "" && a.DataBase64 != "":
		return nil, badArgs("give url or data_base64, not both")
	case a.URL != "":
		body, fetched, err := c.s.fetch(c.ctx, a.URL)
		if err != nil {
			return nil, badArgs("could not fetch %s: %v", a.URL, err)
		}
		data = body
		if name == "" {
			name = fetched
		}
	case a.DataBase64 != "":
		raw := a.DataBase64
		if i := strings.Index(raw, ";base64,"); i >= 0 && strings.HasPrefix(raw, "data:") {
			raw = raw[i+8:]
		}
		var err error
		if data, err = base64.StdEncoding.DecodeString(strings.TrimSpace(raw)); err != nil {
			return nil, badArgs("data_base64 is not valid base64")
		}
		if name == "" {
			return nil, badArgs("filename is required with data_base64 (its extension sets the type)")
		}
	default:
		return nil, badArgs("give url or data_base64")
	}
	m, err := media.Store(c.ctx, c.st, name, data, a.Alt, c.actor())
	if err != nil {
		return nil, badArgs("%v", err)
	}
	if (a.Caption != "" && a.Caption != m.Caption) || (a.Alt != "" && a.Alt != m.Alt) {
		alt, caption := m.Alt, m.Caption
		if a.Alt != "" {
			alt = a.Alt
		}
		if a.Caption != "" {
			caption = a.Caption
		}
		if err := c.st.Store.UpdateMedia(c.ctx, m.ID, alt, caption, c.actor()); err != nil {
			return nil, err
		}
		m.Alt, m.Caption = alt, caption
	}
	res := mediaInfo(c, m)
	if m.IsImage() {
		res["block"] = map[string]any{"type": "image", "props": map[string]any{"src": m.Path, "alt": m.Alt, "width": m.Width, "height": m.Height, "media_id": fmt.Sprint(m.ID)}}
	}
	return res, nil
}

var errPrivate = errors.New("the address is private or local")

// fetch downloads a public URL, refusing private and local addresses (so an
// agent cannot reach into the server's own network).
func (s *Server) fetch(ctx context.Context, raw string) ([]byte, string, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, "", fmt.Errorf("only http(s) URLs can be fetched")
	}
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	if !s.AllowPrivateFetch {
		dialer.Control = func(network, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return err
			}
			ip := net.ParseIP(host)
			if ip == nil || ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
				ip.IsUnspecified() || ip.IsMulticast() || ip.IsInterfaceLocalMulticast() {
				return errPrivate
			}
			return nil
		}
	}
	client := &http.Client{
		Timeout:   45 * time.Second,
		Transport: &http.Transport{DialContext: dialer.DialContext, Proxy: nil, TLSHandshakeTimeout: 10 * time.Second, ResponseHeaderTimeout: 20 * time.Second},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return fmt.Errorf("too many redirects")
			}
			if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
				return fmt.Errorf("redirect to a non-http URL")
			}
			return nil
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("User-Agent", "sheaf-media-fetch/1")
	resp, err := client.Do(req)
	if err != nil {
		if errors.Is(err, errPrivate) {
			return nil, "", errPrivate
		}
		return nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("the server answered %s", resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, media.MaxUpload+1))
	if err != nil {
		return nil, "", err
	}
	if len(data) > media.MaxUpload {
		return nil, "", fmt.Errorf("the file is larger than 25 MB")
	}
	name := path.Base(resp.Request.URL.Path)
	if name == "." || name == "/" || name == "" {
		name = "file"
	}
	if _, ok := media.Allowed[strings.ToLower(path.Ext(name))]; !ok {
		ct, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
		for ext, m := range media.Allowed {
			if m == ct && ext != ".jpeg" {
				name = strings.TrimSuffix(name, path.Ext(name)) + ext
				break
			}
		}
	}
	return data, name, nil
}
