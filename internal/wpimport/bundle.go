// Package wpimport imports a WordPress site into a sheaf site. The source is a
// JSON bundle printed by exporter.php (run on the WordPress host with
// wp eval-file); the uploads folder is copied separately.
package wpimport

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// ExporterPHP is the read-only exporter run on the WordPress host.
//
//go:embed exporter.php
var ExporterPHP string

// Bundle is the exporter's output.
type Bundle struct {
	Format       string        `json:"format"`
	Version      int           `json:"version"`
	ExportedAt   string        `json:"exported_at"`
	Since        string        `json:"since"`
	Site         SiteInfo      `json:"site"`
	Shortcodes   []string      `json:"shortcodes"`
	Users        []User        `json:"users"`
	Terms        []Term        `json:"terms"`
	Posts        []Post        `json:"posts"`
	Attachments  []Attachment  `json:"attachments"`
	Menus        []Menu        `json:"menus"`
	Redirections []Redirection `json:"redirections"`
	Comments     []Comment     `json:"comments"`
	SEO          PHPMap        `json:"seo"`
	// Shop, Products and ProductTerms are present when WooCommerce is active.
	Shop         *WooShop     `json:"shop"`
	Products     []WooProduct `json:"products"`
	ProductTerms []WooTerm    `json:"product_terms"`
}

// SiteInfo holds the site's options.
type SiteInfo struct {
	Home               string   `json:"home"`
	SiteURL            string   `json:"siteurl"`
	Name               string   `json:"name"`
	Description        string   `json:"description"`
	Language           string   `json:"language"`
	PermalinkStructure string   `json:"permalink_structure"`
	CategoryBase       string   `json:"category_base"`
	TagBase            string   `json:"tag_base"`
	ShowOnFront        string   `json:"show_on_front"`
	PageOnFront        int64    `json:"page_on_front"`
	PageForPosts       int64    `json:"page_for_posts"`
	PostsPerPage       int      `json:"posts_per_page"`
	Timezone           string   `json:"timezone"`
	BlogPublic         int      `json:"blog_public"`
	UploadsBaseURL     string   `json:"uploads_baseurl"`
	Theme              string   `json:"theme"`
	ActivePlugins      []string `json:"active_plugins"`
}

// User is a WordPress user's public identity.
type User struct {
	ID          int64  `json:"id"`
	Login       string `json:"login"`
	Nicename    string `json:"nicename"`
	DisplayName string `json:"display_name"`
}

// Term is a category or tag.
type Term struct {
	ID          int64  `json:"id"`
	Taxonomy    string `json:"taxonomy"`
	Slug        string `json:"slug"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Parent      int64  `json:"parent"`
	Count       int    `json:"count"`
	Link        string `json:"link"`
	Meta        PHPMap `json:"meta"`
}

// Post is a post or page.
type Post struct {
	ID            int64     `json:"id"`
	Type          string    `json:"type"`
	Status        string    `json:"status"`
	Slug          string    `json:"slug"`
	Title         string    `json:"title"`
	Excerpt       string    `json:"excerpt"`
	Content       string    `json:"content"`
	DateGMT       string    `json:"date_gmt"`
	ModifiedGMT   string    `json:"modified_gmt"`
	Author        string    `json:"author"`
	Parent        int64     `json:"parent"`
	MenuOrder     int       `json:"menu_order"`
	CommentStatus string    `json:"comment_status"`
	Permalink     string    `json:"permalink"`
	Terms         TermIDMap `json:"terms"`
	Meta          PHPMap    `json:"meta"`
}

// Attachment is a media library item.
type Attachment struct {
	ID      int64    `json:"id"`
	URL     string   `json:"url"`
	File    string   `json:"file"` // relative to the uploads folder
	Mime    string   `json:"mime"`
	Width   int      `json:"width"`
	Height  int      `json:"height"`
	Alt     string   `json:"alt"`
	Caption string   `json:"caption"`
	Title   string   `json:"title"`
	Parent  int64    `json:"parent"`
	Sizes   []string `json:"sizes"`
}

// Menu is a nav menu and the theme locations it is assigned to.
type Menu struct {
	Name      string     `json:"name"`
	Slug      string     `json:"slug"`
	Locations []string   `json:"locations"`
	Items     []MenuItem `json:"items"`
}

// MenuItem is one nav menu item.
type MenuItem struct {
	ID       int64  `json:"id"`
	Parent   int64  `json:"parent"`
	Title    string `json:"title"`
	URL      string `json:"url"`
	Object   string `json:"object"`
	ObjectID int64  `json:"object_id"`
	Type     string `json:"type"`
	Order    int    `json:"order"`
}

// Redirection is a Rank Math redirection rule.
type Redirection struct {
	Sources []RedirectionSource `json:"sources"`
	URLTo   string              `json:"url_to"`
	Code    int                 `json:"code"`
	Status  string              `json:"status"`
}

// RedirectionSource is one matcher of a redirection.
type RedirectionSource struct {
	Pattern    string `json:"pattern"`
	Comparison string `json:"comparison"`
}

// Comment is a public comment (no email or IP).
type Comment struct {
	ID        int64  `json:"id"`
	Post      int64  `json:"post"`
	Parent    int64  `json:"parent"`
	Author    string `json:"author"`
	AuthorURL string `json:"author_url"`
	DateGMT   string `json:"date_gmt"`
	Content   string `json:"content"`
	Approved  bool   `json:"approved"`
}

// PHPMap is a JSON object that PHP prints as [] when it is empty.
type PHPMap map[string]any

// UnmarshalJSON accepts an object or an empty array.
func (m *PHPMap) UnmarshalJSON(b []byte) error {
	if t := bytes.TrimSpace(b); bytes.Equal(t, []byte("[]")) || bytes.Equal(t, []byte("null")) {
		*m = PHPMap{}
		return nil
	}
	var v map[string]any
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	*m = v
	return nil
}

// String returns a string value ("" when missing or not a string).
func (m PHPMap) String(k string) string {
	switch v := m[k].(type) {
	case string:
		return v
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	}
	return ""
}

// Strings returns a value that PHP stored as a list (or a single string).
func (m PHPMap) Strings(k string) []string {
	switch v := m[k].(type) {
	case string:
		return []string{v}
	case []any:
		var out []string
		for _, x := range v {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
		return out
	case map[string]any:
		var out []string
		for _, x := range v {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

// TermIDMap maps a taxonomy to term IDs; PHP prints it as [] when empty.
type TermIDMap map[string][]int64

// UnmarshalJSON accepts an object or an empty array.
func (m *TermIDMap) UnmarshalJSON(b []byte) error {
	if t := bytes.TrimSpace(b); bytes.Equal(t, []byte("[]")) || bytes.Equal(t, []byte("null")) {
		*m = TermIDMap{}
		return nil
	}
	var v map[string][]int64
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	*m = v
	return nil
}

// UnmarshalJSON on Redirection tolerates sources printed as an object.
func (r *Redirection) UnmarshalJSON(b []byte) error {
	var raw struct {
		Sources json.RawMessage `json:"sources"`
		URLTo   string          `json:"url_to"`
		Code    int             `json:"code"`
		Status  string          `json:"status"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	r.URLTo, r.Code, r.Status = raw.URLTo, raw.Code, raw.Status
	if len(raw.Sources) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw.Sources, &r.Sources); err == nil {
		return nil
	}
	var obj map[string]RedirectionSource
	if err := json.Unmarshal(raw.Sources, &obj); err != nil {
		return fmt.Errorf("redirection sources: %w", err)
	}
	for _, s := range obj {
		r.Sources = append(r.Sources, s)
	}
	return nil
}

const (
	beginMarker = "@@SHEAF-BUNDLE-BEGIN@@"
	endMarker   = "@@SHEAF-BUNDLE-END@@"
)

// Parse reads exporter output. Anything printed around the markers (PHP
// notices, wp-cli warnings) is ignored.
func Parse(data []byte) (*Bundle, error) {
	if i := bytes.Index(data, []byte(beginMarker)); i >= 0 {
		data = data[i+len(beginMarker):]
		if j := bytes.Index(data, []byte(endMarker)); j >= 0 {
			data = data[:j]
		}
	}
	var b Bundle
	if err := json.Unmarshal(bytes.TrimSpace(data), &b); err != nil {
		return nil, fmt.Errorf("bundle: %w", err)
	}
	if b.Format != "sheaf-wp-bundle" {
		return nil, fmt.Errorf("bundle: format is %q, want sheaf-wp-bundle", b.Format)
	}
	if b.Version != 1 {
		return nil, fmt.Errorf("bundle: version %d is not supported", b.Version)
	}
	return &b, nil
}

// Load reads a bundle file.
func Load(path string) (*Bundle, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(data)
}

// parseGMT parses WordPress "Y-m-d H:i:s" GMT dates.
func parseGMT(s string) time.Time {
	if s == "" || strings.HasPrefix(s, "0000") {
		return time.Time{}
	}
	t, err := time.Parse("2006-01-02 15:04:05", s)
	if err != nil {
		return time.Time{}
	}
	return t.UTC()
}
