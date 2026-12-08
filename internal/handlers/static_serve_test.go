package handlers

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestServeStaticFile_PrecompressedCopy(t *testing.T) {
	dir := t.TempDir()
	plain := filepath.Join(dir, "field.bin")
	os.WriteFile(plain, []byte("0123456789"), 0644)
	os.WriteFile(plain+".br", []byte("BR!"), 0644)
	page := filepath.Join(dir, "demo.html")
	os.WriteFile(page, []byte("<!doctype html><title>x</title>"), 0644)

	get := func(path string, hdr map[string]string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "/x", nil)
		for k, v := range hdr {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		serveStaticFile(w, r, path, "no-cache")
		return w
	}

	// A browser that takes brotli gets the copy, labelled as the real file's type.
	w := get(plain, map[string]string{"Accept-Encoding": "gzip, deflate, br"})
	if w.Body.String() != "BR!" || w.Header().Get("Content-Encoding") != "br" || w.Header().Get("Content-Type") != "application/octet-stream" {
		t.Errorf("br: body %q, encoding %q, type %q", w.Body.String(), w.Header().Get("Content-Encoding"), w.Header().Get("Content-Type"))
	}
	if w.Header().Get("Vary") != "Accept-Encoding" || w.Header().Get("Cache-Control") != "no-cache" {
		t.Errorf("br: Vary %q, Cache-Control %q", w.Header().Get("Vary"), w.Header().Get("Cache-Control"))
	}

	// One that doesn't, or that refuses it, gets the file itself.
	for _, ae := range []string{"", "gzip", "br;q=0, gzip"} {
		w = get(plain, map[string]string{"Accept-Encoding": ae})
		if w.Body.String() != "0123456789" || w.Header().Get("Content-Encoding") != "" {
			t.Errorf("Accept-Encoding %q: body %q, encoding %q", ae, w.Body.String(), w.Header().Get("Content-Encoding"))
		}
	}

	// A range request is answered from the file itself, so offsets are real.
	w = get(plain, map[string]string{"Accept-Encoding": "br", "Range": "bytes=2-4"})
	if w.Code != http.StatusPartialContent || w.Body.String() != "234" || w.Header().Get("Content-Encoding") != "" {
		t.Errorf("range: %d %q encoding %q", w.Code, w.Body.String(), w.Header().Get("Content-Encoding"))
	}

	// HTML is served as a page, not as a download.
	w = get(page, nil)
	if w.Header().Get("Content-Type") != "text/html; charset=utf-8" {
		t.Errorf("html type = %q", w.Header().Get("Content-Type"))
	}

	// Revalidation works against the file's time.
	w = get(page, map[string]string{"If-Modified-Since": w.Header().Get("Last-Modified")})
	if w.Code != http.StatusNotModified {
		t.Errorf("revalidation = %d, want 304", w.Code)
	}

	if w = get(filepath.Join(dir, "missing.bin"), nil); w.Code != http.StatusNotFound {
		t.Errorf("missing = %d", w.Code)
	}
}
