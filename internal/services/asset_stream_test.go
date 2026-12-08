package services

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/metavert-io/lightcms/v7/internal/middleware"
)

// inTempDir runs the test from an empty folder, so content/ is created there.
func inTempDir(t *testing.T) {
	t.Helper()
	orig, _ := os.Getwd()
	if err := os.Chdir(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chdir(orig) })
}

func leftoverUploads(t *testing.T) int {
	t.Helper()
	entries, _ := os.ReadDir(uploadTempDir)
	return len(entries)
}

var tinyPNG = []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0, 0, 0, 0x0d, 0x49, 0x48, 0x44, 0x52, 0, 0, 0, 1, 0, 0, 0, 1, 8, 2, 0, 0, 0, 0x90, 0x77, 0x53, 0xde}

func TestUploadAssetStream_MediaFile(t *testing.T) {
	svc, cleanup := newTestAssetService(t)
	defer cleanup()
	inTempDir(t)
	ctx := context.Background()

	data := bytes.Repeat([]byte{1, 2, 3, 4, 5, 6, 7}, 300000) // 2.1 MB of opaque bytes
	sum := sha256.Sum256(data)

	res, err := svc.UploadAssetStream(ctx, bytes.NewReader(data), StreamUpload{
		ServePath: "/media/sim/field.bin", MaxBytes: 8 << 20, Size: int64(len(data)), AllowMedia: true,
	})
	if err != nil {
		t.Fatalf("UploadAssetStream: %v", err)
	}
	if res.SHA256 != hex.EncodeToString(sum[:]) {
		t.Errorf("sha256 = %s, want %s", res.SHA256, hex.EncodeToString(sum[:]))
	}
	if res.Asset.Size != int64(len(data)) || res.Asset.MimeType != "application/octet-stream" || res.Asset.ServePath != "/media/sim/field.bin" {
		t.Errorf("asset = %+v", res.Asset)
	}
	if res.Asset.ID.IsZero() {
		t.Error("asset has no id")
	}
	stored, err := os.ReadFile(filepath.Join(assetRoot, "media/sim/field.bin"))
	if err != nil || !bytes.Equal(stored, data) {
		t.Fatalf("stored file differs (err %v)", err)
	}
	if info, _ := os.Stat(filepath.Join(assetRoot, "media/sim/field.bin")); info.Mode().Perm() != 0644 {
		t.Errorf("mode = %v, want 0644", info.Mode().Perm())
	}
	if n := leftoverUploads(t); n != 0 {
		t.Errorf("%d temp files left behind", n)
	}

	// Sending it again replaces the file and keeps one record.
	data2 := append([]byte("v2"), data[:1000]...)
	if _, err := svc.UploadAssetStream(ctx, bytes.NewReader(data2), StreamUpload{ServePath: "/media/sim/field.bin", MaxBytes: 8 << 20, Size: -1, AllowMedia: true}); err != nil {
		t.Fatalf("replace: %v", err)
	}
	assets, _ := svc.ListAssets(ctx, "")
	if len(assets) != 1 || assets[0].Size != int64(len(data2)) {
		t.Errorf("after replace: %d assets, size %d", len(assets), assets[0].Size)
	}
}

func TestUploadAssetStream_Refusals(t *testing.T) {
	svc, cleanup := newTestAssetService(t)
	defer cleanup()
	inTempDir(t)
	ctx := context.Background()
	glb := append([]byte("glTF\x02\x00\x00\x00"), make([]byte, 600)...)

	cases := []struct {
		name string
		body []byte
		up   StreamUpload
		want string // substring of the error; "" means it must succeed
		is   error
	}{
		{"media needs the owner's switch", glb, StreamUpload{ServePath: "/media/a.glb", MaxBytes: 1 << 20, Size: -1}, "large media turned on", nil},
		{"glb accepted with the switch", glb, StreamUpload{ServePath: "/media/a.glb", MaxBytes: 1 << 20, Size: -1, AllowMedia: true}, "", nil},
		{"glb with the wrong signature", []byte("not a model at all"), StreamUpload{ServePath: "/media/b.glb", MaxBytes: 1 << 20, Size: -1, AllowMedia: true}, "does not match", nil},
		{"html dressed as png", []byte("<html><script>alert(1)</script></html>"), StreamUpload{ServePath: "/images/c.png", MaxBytes: 1 << 20, Size: -1, AllowMedia: true}, "does not match", nil},
		{"png without the switch", tinyPNG, StreamUpload{ServePath: "/images/d.png", MaxBytes: 1 << 20, Size: -1}, "", nil},
		{"unknown type", []byte("MZ...."), StreamUpload{ServePath: "/files/e.exe", MaxBytes: 1 << 20, Size: -1, AllowMedia: true}, "not allowed", nil},
		{"unknown type, precompressed", []byte("xx"), StreamUpload{ServePath: "/files/e.exe.br", MaxBytes: 1 << 20, Size: -1, AllowMedia: true}, "not allowed", nil},
		{"precompressed copy", []byte("\x1b\x00brotli-bytes"), StreamUpload{ServePath: "/media/f.bin.br", MaxBytes: 1 << 20, Size: -1, AllowMedia: true}, "", nil},
		{"gzip copy with a bad header", []byte("plain"), StreamUpload{ServePath: "/media/f.json.gz", MaxBytes: 1 << 20, Size: -1, AllowMedia: true}, "does not match", nil},
		{"precompressed needs the switch", []byte("\x1b\x00"), StreamUpload{ServePath: "/media/g.js.br", MaxBytes: 1 << 20, Size: -1}, "large media turned on", nil},
		{"past the limit, size declared", make([]byte, 5000), StreamUpload{ServePath: "/media/h.bin", MaxBytes: 4096, Size: 5000, AllowMedia: true}, "", ErrUploadTooLarge},
		{"past the limit, size unknown", make([]byte, 5000), StreamUpload{ServePath: "/media/i.bin", MaxBytes: 4096, Size: -1, AllowMedia: true}, "", ErrUploadTooLarge},
		{"exactly the limit", make([]byte, 4096), StreamUpload{ServePath: "/media/j.bin", MaxBytes: 4096, Size: 4096, AllowMedia: true}, "", nil},
		{"shorter than declared", make([]byte, 100), StreamUpload{ServePath: "/media/k.bin", MaxBytes: 4096, Size: 200, AllowMedia: true}, "ended after 100 of 200", nil},
		{"empty", nil, StreamUpload{ServePath: "/media/l.bin", MaxBytes: 4096, Size: 0, AllowMedia: true}, "empty", nil},
		{"filename and path disagree", tinyPNG, StreamUpload{ServePath: "/images/m.png", Filename: "m.html", MaxBytes: 4096, Size: -1}, "must match", nil},
		{"traversal", tinyPNG, StreamUpload{ServePath: "/images/../../n.png", MaxBytes: 4096, Size: -1}, "invalid file path", nil},
		{"hidden file", tinyPNG, StreamUpload{ServePath: "/images/.secret.png", MaxBytes: 4096, Size: -1}, "invalid file path", nil},
		{"no extension", tinyPNG, StreamUpload{ServePath: "/images/noext", MaxBytes: 4096, Size: -1}, "extension", nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := svc.UploadAssetStream(ctx, bytes.NewReader(c.body), c.up)
			switch {
			case c.is != nil:
				if !errors.Is(err, c.is) {
					t.Fatalf("err = %v, want %v", err, c.is)
				}
			case c.want == "":
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			default:
				if err == nil || !strings.Contains(err.Error(), c.want) {
					t.Fatalf("err = %v, want one containing %q", err, c.want)
				}
			}
			// A refused upload leaves nothing behind: no file, no temp file.
			p, _ := cleanAssetServePath(c.up.ServePath, "")
			if p != "" {
				if _, statErr := os.Stat(filepath.Join(assetRoot, p)); statErr == nil {
					t.Errorf("refused upload was stored at %s", p)
				}
			}
			if n := leftoverUploads(t); n != 0 {
				t.Errorf("%d temp files left behind", n)
			}
		})
	}
}

func TestMediaSignatureOK(t *testing.T) {
	ok := map[string]string{
		".glb": "glTF\x02\x00\x00\x00", ".wasm": "\x00asm\x01\x00\x00\x00", ".mp4": "\x00\x00\x00\x20ftypisom",
		".webm": "\x1a\x45\xdf\xa3\x9f", ".ogg": "OggS\x00", ".wav": "RIFF\x24\x00\x00\x00WAVEfmt ", ".flac": "fLaC\x00",
		".hdr": "#?RADIANCE\n", ".exr": "\x76\x2f\x31\x01\x02", ".gltf": "  {\"asset\":{}}", ".bin": "anything", ".mov": "\x00\x00\x00\x14ftypqt  ",
	}
	for ext, head := range ok {
		if !middleware.MediaSignatureOK(ext, []byte(head)) {
			t.Errorf("%s: real signature refused", ext)
		}
		if ext != ".bin" && middleware.MediaSignatureOK(ext, []byte("<html><script>")) {
			t.Errorf("%s: HTML accepted", ext)
		}
	}
	if middleware.MediaSignatureOK(".exe", []byte("MZ")) {
		t.Error(".exe accepted")
	}
}

func TestSplitPrecompressed(t *testing.T) {
	for name, want := range map[string][2]string{
		"a.bin.br": {"a.bin", "br"}, "a.json.GZ": {"a.json", "gzip"}, "a.bin": {"a.bin", ""}, ".br": {".br", ""},
	} {
		base, enc := middleware.SplitPrecompressed(name)
		if base != want[0] || enc != want[1] {
			t.Errorf("%s → (%q, %q), want %v", name, base, enc, want)
		}
	}
}

func TestStaticContentType(t *testing.T) {
	for name, want := range map[string]string{
		"x.html": "text/html; charset=utf-8", "x.JS": "application/javascript; charset=utf-8", "x.glb": "model/gltf-binary",
		"x.bin": "application/octet-stream", "x.mp4": "video/mp4", "x.unknown": "application/octet-stream", "x.wasm": "application/wasm",
	} {
		if got := StaticContentType(name); got != want {
			t.Errorf("%s → %q, want %q", name, got, want)
		}
	}
}
