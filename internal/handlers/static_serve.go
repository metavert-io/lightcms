package handlers

import (
	"net/http"
	"os"
	"strings"

	"github.com/metavert-io/lightcms/v7/internal/services"
)

// precompressedOrder is the order precompressed copies are tried in.
var precompressedOrder = []struct{ suffix, encoding string }{{".br", "br"}, {".gz", "gzip"}}

// serveStaticFile sends a file from the asset root with the Content-Type its
// extension stands for. If a precompressed copy was uploaded next to it
// ("data.bin.br" beside "data.bin") and the client accepts that encoding, the
// copy is sent in its place. Range requests always get the file itself, so
// byte offsets mean what the client expects (video seeking).
func serveStaticFile(w http.ResponseWriter, r *http.Request, path, cacheControl string) {
	w.Header().Set("Content-Type", services.StaticContentType(path))
	w.Header().Set("Cache-Control", cacheControl)
	w.Header().Add("Vary", "Accept-Encoding")

	if r.Header.Get("Range") == "" {
		for _, c := range precompressedOrder {
			if !acceptsEncoding(r, c.encoding) {
				continue
			}
			f, err := os.Open(path + c.suffix)
			if err != nil {
				continue
			}
			info, err := f.Stat()
			if err != nil || info.IsDir() {
				f.Close()
				continue
			}
			defer f.Close()
			w.Header().Set("Content-Encoding", c.encoding)
			// An empty name keeps ServeContent from replacing the Content-Type set above.
			http.ServeContent(w, r, "", info.ModTime(), f)
			return
		}
	}

	f, err := os.Open(path)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || info.IsDir() {
		http.NotFound(w, r)
		return
	}
	http.ServeContent(w, r, "", info.ModTime(), f)
}

// acceptsEncoding reports whether the request's Accept-Encoding lists enc
// without refusing it (q=0).
func acceptsEncoding(r *http.Request, enc string) bool {
	for _, part := range strings.Split(r.Header.Get("Accept-Encoding"), ",") {
		name, params, _ := strings.Cut(strings.TrimSpace(part), ";")
		if !strings.EqualFold(strings.TrimSpace(name), enc) {
			continue
		}
		q := strings.TrimSpace(params)
		return !(q == "q=0" || q == "q=0.0" || q == "q=0.00" || q == "q=0.000")
	}
	return false
}
