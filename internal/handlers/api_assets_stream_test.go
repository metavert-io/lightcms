package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/metavert-io/lightcms/v7/internal/database"
	"github.com/metavert-io/lightcms/v7/internal/middleware"
)

func streamPut(t *testing.T, ah *APIHandler, query string, body []byte) (*httptest.ResponseRecorder, map[string]interface{}) {
	t.Helper()
	req := authReq(http.MethodPut, "/api/v1/assets/stream?"+query, bytes.NewReader(body))
	w := httptest.NewRecorder()
	ah.APIUploadAssetStream(w, req)
	var out map[string]interface{}
	json.Unmarshal(w.Body.Bytes(), &out)
	return w, out
}

func TestAPIUploadAssetStream(t *testing.T) {
	ah, db, cleanup := newTestAPIHandler(t)
	defer cleanup()
	orig, _ := os.Getwd()
	os.Chdir(t.TempDir())
	defer os.Chdir(orig)
	ctx := context.Background()

	glb := append([]byte("glTF\x02\x00\x00\x00"), make([]byte, 3<<20)...) // 3 MiB, past the 1 MiB default

	// Large media is off by default: a model is refused by type, and a big
	// ordinary file by size.
	w, out := streamPut(t, ah, "serve_path=/media/model.glb", glb)
	if w.Code != http.StatusRequestEntityTooLarge || !strings.Contains(out["error"].(string), "turn on large media") {
		t.Fatalf("large media off, big file: %d %v", w.Code, out)
	}
	w, out = streamPut(t, ah, "serve_path=/media/small.glb", glb[:2000])
	if w.Code != http.StatusBadRequest || !strings.Contains(out["error"].(string), "large media turned on") {
		t.Fatalf("large media off, small model: %d %v", w.Code, out)
	}
	// An ordinary small file streams fine without it.
	w, out = streamPut(t, ah, "serve_path=/images/dot.png&description=a+dot", []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR"))
	if w.Code != http.StatusCreated || out["mime_type"] != "image/png" {
		t.Fatalf("png: %d %v", w.Code, out)
	}

	// The owner turns it on with a 4 MiB limit.
	if err := db.SaveSiteConfig(ctx, &database.SiteConfig{MaxUploadBytes: 1 << 20, LargeMediaEnabled: true, LargeMediaMaxBytes: 4 << 20}); err != nil {
		t.Fatal(err)
	}
	w, out = streamPut(t, ah, "serve_path=/media/model.glb", glb)
	if w.Code != http.StatusCreated {
		t.Fatalf("large media on: %d %v", w.Code, out)
	}
	if out["mime_type"] != "model/gltf-binary" || int(out["size"].(float64)) != len(glb) || len(out["sha256"].(string)) != 64 {
		t.Errorf("response = %v", out)
	}
	if info, err := os.Stat("content/generated/media/model.glb"); err != nil || info.Size() != int64(len(glb)) {
		t.Errorf("stored file: %v", err)
	}

	// Past the owner's limit is still refused.
	w, out = streamPut(t, ah, "serve_path=/media/huge.bin", make([]byte, 5<<20))
	if w.Code != http.StatusRequestEntityTooLarge || !strings.Contains(out["error"].(string), "large-media limit") {
		t.Errorf("over the limit: %d %v", w.Code, out)
	}

	// The path rules of the JSON upload apply.
	for _, q := range []string{"", "serve_path=/static/css/x.css", "serve_path=/model.glb"} {
		if w, _ = streamPut(t, ah, q, glb[:100]); w.Code != http.StatusBadRequest {
			t.Errorf("%q: %d, want 400", q, w.Code)
		}
	}

	// Storage report.
	req := authReq(http.MethodGet, "/api/v1/assets/storage", nil)
	w = httptest.NewRecorder()
	ah.APIAssetStorage(w, req)
	json.Unmarshal(w.Body.Bytes(), &out)
	if w.Code != http.StatusOK || int(out["assets"].(float64)) != 2 || out["large_media_enabled"] != true || int64(out["stream_limit_bytes"].(float64)) != 4<<20 {
		t.Errorf("storage: %d %v", w.Code, out)
	}
}

// The 10 MiB JSON body cap must not cut a streamed upload short, and must
// still cover everything else.
func TestAPIBodySizeLimit_SkipsStreamedUpload(t *testing.T) {
	var read int
	h := middleware.APIBodySizeLimit(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		buf := new(bytes.Buffer)
		n, _ := buf.ReadFrom(r.Body)
		read = int(n)
	}))
	big := make([]byte, 11<<20)

	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPut, middleware.AssetStreamPath, bytes.NewReader(big)))
	if read != len(big) {
		t.Errorf("streamed upload read %d of %d bytes", read, len(big))
	}
	for _, c := range [][2]string{{http.MethodPost, "/api/v1/assets"}, {http.MethodPost, middleware.AssetStreamPath}, {http.MethodPut, "/api/v1/content/x"}} {
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(c[0], c[1], bytes.NewReader(big)))
		if read > 10<<20 {
			t.Errorf("%s %s read %d bytes, past the cap", c[0], c[1], read)
		}
	}
}

// A large upload takes longer than the server's read deadline. Over a real
// connection, with a deadline far shorter than the upload, the body must
// still arrive whole.
func TestAPIUploadAssetStream_OutlivesServerReadDeadline(t *testing.T) {
	ah, db, cleanup := newTestAPIHandler(t)
	defer cleanup()
	orig, _ := os.Getwd()
	os.Chdir(t.TempDir())
	defer os.Chdir(orig)
	if err := db.SaveSiteConfig(context.Background(), &database.SiteConfig{MaxUploadBytes: 1 << 20, LargeMediaEnabled: true, LargeMediaMaxBytes: 64 << 20}); err != nil {
		t.Fatal(err)
	}

	handler := middleware.APIBodySizeLimit(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ah.APIUploadAssetStream(w, r.WithContext(middleware.InjectAPIUser(r.Context(), adminAPIUser())))
	}))
	srv := httptest.NewUnstartedServer(handler)
	srv.Config.ReadTimeout = 300 * time.Millisecond
	srv.Start()
	defer srv.Close()

	// 12 MiB (past the JSON body cap) sent in pieces over about 1.2 seconds.
	const pieces, pieceSize = 12, 1 << 20
	pr, pw := io.Pipe()
	go func() {
		chunk := bytes.Repeat([]byte{7}, pieceSize)
		for i := 0; i < pieces; i++ {
			time.Sleep(100 * time.Millisecond)
			if _, err := pw.Write(chunk); err != nil {
				return
			}
		}
		pw.Close()
	}()
	req, _ := http.NewRequest(http.MethodPut, srv.URL+middleware.AssetStreamPath+"?serve_path=/media/slow.bin", pr)
	req.ContentLength = pieces * pieceSize
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("upload failed: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	if info, err := os.Stat("content/generated/media/slow.bin"); err != nil || info.Size() != pieces*pieceSize {
		t.Fatalf("stored file: %v", err)
	}
}
