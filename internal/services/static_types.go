package services

import (
	"path/filepath"
	"strings"
	"syscall"

	"github.com/metavert-io/lightcms/v7/internal/middleware"
)

var errNoSpace = syscall.ENOSPC

// staticContentTypes is the Content-Type each standard asset extension is
// served with. Media types come from middleware.MediaFileTypes.
var staticContentTypes = map[string]string{
	".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".gif": "image/gif",
	".svg": "image/svg+xml", ".webp": "image/webp", ".ico": "image/x-icon", ".bmp": "image/bmp", ".avif": "image/avif",
	".css": "text/css; charset=utf-8", ".js": "application/javascript; charset=utf-8", ".json": "application/json",
	".woff": "font/woff", ".woff2": "font/woff2", ".ttf": "font/ttf", ".otf": "font/otf", ".eot": "application/vnd.ms-fontobject",
	".pdf": "application/pdf", ".xml": "application/xml", ".txt": "text/plain; charset=utf-8",
	".csv": "text/csv; charset=utf-8", ".html": "text/html; charset=utf-8",
}

// StaticContentType returns the Content-Type a file under the asset root is
// served with, from its extension alone. Unknown types are
// application/octet-stream: with nosniff, a browser downloads them.
func StaticContentType(name string) string {
	ext := strings.ToLower(filepath.Ext(name))
	if t, ok := staticContentTypes[ext]; ok {
		return t
	}
	if t, ok := middleware.MediaFileTypes[ext]; ok {
		return t
	}
	return "application/octet-stream"
}
