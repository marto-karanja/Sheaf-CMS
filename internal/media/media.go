// Package media stores uploaded files for a site. The admin and the agent
// API share it, so both apply the same type checks and file layout.
package media

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	_ "image/gif" // register decoders for DecodeConfig
	_ "image/jpeg"
	_ "image/png"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/marto-karanja/sheaf-cms/internal/content"
	"github.com/marto-karanja/sheaf-cms/internal/site"
	"github.com/marto-karanja/sheaf-cms/internal/tenant"
)

// UploadsPrefix is the public URL path of a site's uploads folder (the
// WordPress layout, so imported URLs keep working).
const UploadsPrefix = "/wp-content/uploads/"

// MaxUpload is the largest file accepted.
const MaxUpload = 25 << 20

// Allowed maps extensions to MIME types. SVG is left out on purpose: it can
// carry scripts.
var Allowed = map[string]string{
	".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".png": "image/png", ".gif": "image/gif", ".webp": "image/webp",
	".avif": "image/avif", ".pdf": "application/pdf", ".mp4": "video/mp4", ".webm": "video/webm", ".mp3": "audio/mpeg",
	".txt": "text/plain", ".csv": "text/csv",
}

// Store writes a file to uploads/YYYY/MM/ and records it. Identical bytes
// already in the library return the existing item.
func Store(ctx context.Context, st *tenant.Site, name string, data []byte, alt, actor string) (*site.Media, error) {
	if len(data) == 0 {
		return nil, fmt.Errorf("the file is empty")
	}
	if len(data) > MaxUpload {
		return nil, fmt.Errorf("the file is larger than 25 MB")
	}
	ext := strings.ToLower(filepath.Ext(name))
	mime, ok := Allowed[ext]
	if !ok {
		return nil, fmt.Errorf("files of type %q are not allowed", ext)
	}
	if strings.HasPrefix(mime, "image/") && ext != ".avif" && ext != ".webp" {
		if sniff := http.DetectContentType(data); !strings.HasPrefix(sniff, "image/") {
			return nil, fmt.Errorf("the file is not a valid image")
		}
	}
	if ext == ".webp" && !(len(data) > 12 && string(data[0:4]) == "RIFF" && string(data[8:12]) == "WEBP") {
		return nil, fmt.Errorf("the file is not a valid WebP image")
	}
	sum := sha256.Sum256(data)
	hexSum := hex.EncodeToString(sum[:])
	if m, err := st.Store.MediaBySHA(ctx, hexSum); err == nil {
		return m, nil
	}
	w, h := ImageSize(data, ext)
	base := content.Slugify(strings.TrimSuffix(filepath.Base(name), filepath.Ext(name)))
	if base == "" {
		base = "file"
	}
	now := time.Now()
	rel := path.Join(now.Format("2006"), now.Format("01"))
	dir := filepath.Join(st.Dir, "uploads", filepath.FromSlash(rel))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	file := base + ext
	for n := 2; ; n++ {
		if _, err := os.Stat(filepath.Join(dir, file)); errors.Is(err, os.ErrNotExist) {
			break
		}
		file = base + "-" + strconv.Itoa(n) + ext
	}
	tmp := filepath.Join(dir, "."+file+".tmp")
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return nil, err
	}
	if err := os.Rename(tmp, filepath.Join(dir, file)); err != nil {
		os.Remove(tmp)
		return nil, err
	}
	return st.Store.AddMedia(ctx, site.MediaItem{Path: UploadsPrefix + rel + "/" + file, Mime: mime, Width: w, Height: h,
		Alt: strings.TrimSpace(alt), SHA256: hexSum}, actor)
}

// File returns the path on disk of a media item.
func File(st *tenant.Site, m *site.Media) string {
	rel := strings.TrimPrefix(m.Path, UploadsPrefix)
	return filepath.Join(st.Dir, "uploads", filepath.FromSlash(rel))
}

// ImageSize reads dimensions without decoding pixels (WebP by header).
func ImageSize(data []byte, ext string) (int, int) {
	if ext == ".webp" {
		return webpSize(data)
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return 0, 0
	}
	return cfg.Width, cfg.Height
}

func webpSize(b []byte) (int, int) {
	if len(b) < 30 || string(b[0:4]) != "RIFF" || string(b[8:12]) != "WEBP" {
		return 0, 0
	}
	switch string(b[12:16]) {
	case "VP8 ":
		return int(binary.LittleEndian.Uint16(b[26:28]) & 0x3fff), int(binary.LittleEndian.Uint16(b[28:30]) & 0x3fff)
	case "VP8L":
		bits := binary.LittleEndian.Uint32(b[21:25])
		return int(bits&0x3fff) + 1, int((bits>>14)&0x3fff) + 1
	case "VP8X":
		w := int(b[24]) | int(b[25])<<8 | int(b[26])<<16
		h := int(b[27]) | int(b[28])<<8 | int(b[29])<<16
		return w + 1, h + 1
	}
	return 0, 0
}
