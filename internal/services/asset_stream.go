package services

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/metavert-io/lightcms/v7/internal/database"
	"github.com/metavert-io/lightcms/v7/internal/middleware"
)

const (
	// assetRoot is where uploaded assets (and generated pages) are served from.
	assetRoot = "content/generated"
	// uploadTempDir holds uploads while they stream in. It is on the same
	// volume as assetRoot, so the finished file moves into place atomically,
	// and outside it, so a partial file is never served.
	uploadTempDir = "content/.uploads-tmp"
	// minFreeAfterUpload is the disk space an upload must leave free. The same
	// volume holds every generated page, so a full disk would stop publishing.
	minFreeAfterUpload = 64 << 20 // 64 MiB
	// staleUploadAge is how old an abandoned temp file is before it is removed.
	staleUploadAge = 2 * time.Hour
)

var (
	// ErrUploadTooLarge means the body went past the caller's size limit.
	ErrUploadTooLarge = errors.New("file is larger than the upload limit")
	// ErrInsufficientSpace means the upload would leave too little disk free.
	ErrInsufficientSpace = errors.New("not enough free disk space for this upload")
)

// StreamUpload describes one streamed upload.
type StreamUpload struct {
	ServePath   string // URL path the file is served at; its extension decides the type
	Filename    string // original name; optional, and if it has an extension it must match ServePath's
	Description string
	MaxBytes    int64 // the body is refused once it passes this
	Size        int64 // declared size (Content-Length), or -1 when unknown
	AllowMedia  bool  // large media is on: middleware.MediaFileTypes and precompressed copies are accepted
}

// StreamResult is a stored upload.
type StreamResult struct {
	Asset  *database.Asset
	SHA256 string // of the bytes as stored
}

// UploadAssetStream stores an upload without holding it in memory: the body is
// written to a temp file as it arrives, checked against its type from the first
// bytes, and moved into place only when complete. It accepts everything
// UploadAsset does and, with AllowMedia, the large-media types.
func (s *AssetService) UploadAssetStream(ctx context.Context, src io.Reader, up StreamUpload) (*StreamResult, error) {
	servePath, err := cleanAssetServePath(up.ServePath, up.Filename)
	if err != nil {
		return nil, err
	}
	name := filepath.Base(servePath)
	ext := strings.ToLower(filepath.Ext(name))
	if fext := strings.ToLower(filepath.Ext(up.Filename)); fext != "" && fext != ext {
		return nil, fmt.Errorf("filename ends in %s but serve_path ends in %s; they must match", fext, ext)
	}

	// What kind of file is this?
	inner, encoding := middleware.SplitPrecompressed(name)
	innerExt := strings.ToLower(filepath.Ext(inner))
	var kind string // "standard", "media" or "precompressed"
	switch {
	case encoding != "" && (middleware.IsAllowedFileType(innerExt) || middleware.IsMediaFileType(innerExt)):
		kind = "precompressed"
	case middleware.IsAllowedFileType(ext):
		kind = "standard"
	case middleware.IsMediaFileType(ext):
		kind = "media"
	default:
		return nil, fmt.Errorf("file type not allowed: %s", ext)
	}
	if kind != "standard" && !up.AllowMedia {
		return nil, fmt.Errorf("%s files need large media turned on (Configuration → File Uploads, or large_media_enabled)", ext)
	}

	if up.MaxBytes <= 0 {
		return nil, fmt.Errorf("upload limit is not set")
	}
	if up.Size > up.MaxBytes {
		return nil, ErrUploadTooLarge
	}

	// Resolve the destination and make sure it stays inside the asset root.
	baseDir, _ := filepath.Abs(assetRoot)
	staticPath := filepath.Join(assetRoot, servePath)
	absStaticPath, err := filepath.Abs(staticPath)
	if err != nil {
		return nil, fmt.Errorf("invalid path: %w", err)
	}
	if !strings.HasPrefix(absStaticPath, baseDir+string(filepath.Separator)) {
		return nil, fmt.Errorf("path traversal not allowed")
	}
	if info, err := os.Stat(staticPath); err == nil && info.IsDir() {
		return nil, fmt.Errorf("serve_path is a folder")
	}

	if err := os.MkdirAll(uploadTempDir, 0755); err != nil {
		return nil, fmt.Errorf("failed to create upload folder: %w", err)
	}
	removeStaleUploads()

	// Refuse early when the declared size cannot fit; checked again as bytes land.
	if free := diskFreeBytes(uploadTempDir); free >= 0 && up.Size > 0 && free-up.Size < minFreeAfterUpload {
		return nil, ErrInsufficientSpace
	}

	tmp, err := os.CreateTemp(uploadTempDir, "upload-*.part")
	if err != nil {
		return nil, fmt.Errorf("failed to create temp file: %w", err)
	}
	tmpPath := tmp.Name()
	done := false
	defer func() {
		if !done {
			tmp.Close()
			os.Remove(tmpPath)
		}
	}()

	// Check the first bytes against the type before taking the rest.
	head := make([]byte, 512)
	n, err := io.ReadFull(src, head)
	if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
		return nil, uploadReadError(err)
	}
	head = head[:n]
	if n == 0 {
		return nil, fmt.Errorf("the upload is empty")
	}
	detected := http.DetectContentType(head)
	mimeType := detected
	switch kind {
	case "standard":
		if !middleware.ValidateMIMEType(ext, detected) {
			return nil, fmt.Errorf("file content does not match extension")
		}
		if m, ok := staticContentTypes[ext]; ok {
			mimeType = strings.Split(m, ";")[0]
		}
	case "media":
		if !middleware.MediaSignatureOK(ext, head) {
			return nil, fmt.Errorf("file content does not match extension")
		}
		mimeType = middleware.MediaFileTypes[ext]
	case "precompressed":
		switch encoding {
		case "gzip":
			if n < 2 || head[0] != 0x1f || head[1] != 0x8b {
				return nil, fmt.Errorf("file content does not match extension")
			}
			mimeType = "application/gzip"
		default:
			mimeType = "application/x-brotli" // brotli has no signature to check
		}
	}

	hash := sha256.New()
	out := io.MultiWriter(&spaceGuard{w: tmp, dir: uploadTempDir}, hash)
	if _, err := out.Write(head); err != nil {
		return nil, uploadWriteError(err)
	}
	// Read one byte past the limit so an oversized body is noticed, not truncated.
	copied, err := io.Copy(out, io.LimitReader(src, up.MaxBytes-int64(n)+1))
	if err != nil {
		if errors.Is(err, ErrInsufficientSpace) || errors.Is(err, errNoSpace) {
			return nil, ErrInsufficientSpace
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, uploadReadError(err)
	}
	total := int64(n) + copied
	if total > up.MaxBytes {
		return nil, ErrUploadTooLarge
	}
	if up.Size >= 0 && total != up.Size {
		return nil, fmt.Errorf("upload ended after %d of %d bytes", total, up.Size)
	}
	if free := diskFreeBytes(uploadTempDir); free >= 0 && free < minFreeAfterUpload {
		return nil, ErrInsufficientSpace
	}
	if err := tmp.Sync(); err != nil {
		return nil, uploadWriteError(err)
	}
	if err := tmp.Close(); err != nil {
		return nil, uploadWriteError(err)
	}
	if err := os.Chmod(tmpPath, 0644); err != nil {
		return nil, fmt.Errorf("failed to set file mode: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(staticPath), 0755); err != nil {
		return nil, fmt.Errorf("failed to create directory: %w", err)
	}
	if err := os.Rename(tmpPath, staticPath); err != nil {
		return nil, fmt.Errorf("failed to store file: %w", err)
	}
	done = true

	folder := filepath.Dir(servePath)
	if folder == "." {
		folder = "/"
	}
	asset := &database.Asset{
		Filename:    name,
		Folder:      folder,
		FullPath:    servePath,
		ServePath:   servePath,
		MimeType:    mimeType,
		Size:        total,
		Description: up.Description,
	}
	if err := s.db.SaveAsset(ctx, asset); err != nil {
		os.Remove(staticPath)
		return nil, fmt.Errorf("failed to save asset: %w", err)
	}
	// SaveAsset upserts by path and does not hand back the id.
	if saved, err := s.db.GetAssetByPath(ctx, servePath); err == nil && saved != nil {
		asset = saved
	}
	return &StreamResult{Asset: asset, SHA256: hex.EncodeToString(hash.Sum(nil))}, nil
}

// spaceGuard stops a write once the volume is down to its reserve. A body of
// undeclared length cannot be checked up front, so it is checked as it lands.
type spaceGuard struct {
	w     io.Writer
	dir   string
	since int64
}

const spaceCheckEvery = 8 << 20 // bytes written between free-space checks

func (g *spaceGuard) Write(p []byte) (int, error) {
	g.since += int64(len(p))
	if g.since >= spaceCheckEvery {
		g.since = 0
		if free := diskFreeBytes(g.dir); free >= 0 && free < minFreeAfterUpload {
			return 0, ErrInsufficientSpace
		}
	}
	return g.w.Write(p)
}

// cleanAssetServePath applies the same rules as UploadAsset to a serve path.
func cleanAssetServePath(servePath, filename string) (string, error) {
	if servePath == "" {
		if filename == "" {
			return "", fmt.Errorf("serve_path is required")
		}
		servePath = "/" + filename
	}
	if !strings.HasPrefix(servePath, "/") {
		servePath = "/" + servePath
	}
	if !middleware.ValidateFilePath(servePath) {
		return "", fmt.Errorf("invalid file path")
	}
	servePath = filepath.Clean(servePath)
	if !strings.HasPrefix(servePath, "/") {
		servePath = "/" + servePath
	}
	if strings.Contains(servePath, "..") {
		return "", fmt.Errorf("invalid file path")
	}
	// Stored without the /assets URL prefix, as UploadAsset does.
	if strings.HasPrefix(servePath, "/assets/") {
		servePath = strings.TrimPrefix(servePath, "/assets")
	}
	if servePath == "/" || strings.HasSuffix(servePath, "/") || filepath.Ext(servePath) == "" {
		return "", fmt.Errorf("serve_path must name a file with an extension")
	}
	for _, part := range strings.Split(servePath, "/") {
		if strings.HasPrefix(part, ".") {
			return "", fmt.Errorf("invalid file path")
		}
	}
	return servePath, nil
}

func uploadReadError(err error) error {
	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) {
		return ErrUploadTooLarge
	}
	return fmt.Errorf("upload was interrupted: %w", err)
}

func uploadWriteError(err error) error {
	if errors.Is(err, ErrInsufficientSpace) || errors.Is(err, errNoSpace) {
		return ErrInsufficientSpace
	}
	return fmt.Errorf("failed to write file: %w", err)
}

// removeStaleUploads clears temp files left by uploads that never finished.
func removeStaleUploads() {
	entries, err := os.ReadDir(uploadTempDir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if info, err := e.Info(); err == nil && !info.IsDir() && time.Since(info.ModTime()) > staleUploadAge {
			os.Remove(filepath.Join(uploadTempDir, e.Name()))
		}
	}
}

// AssetStorage is how much the asset library holds and how much room is left.
type AssetStorage struct {
	Assets    int   `json:"assets"`
	Bytes     int64 `json:"bytes"`
	FreeBytes int64 `json:"free_bytes"` // on the content volume; -1 when unknown
}

// Storage reports the size of the asset library and the free disk space.
func (s *AssetService) Storage(ctx context.Context) (*AssetStorage, error) {
	assets, err := s.ListAssets(ctx, "")
	if err != nil {
		return nil, err
	}
	st := &AssetStorage{Assets: len(assets)}
	for _, a := range assets {
		st.Bytes += a.Size
	}
	dir := assetRoot
	if _, err := os.Stat(dir); err != nil {
		dir = "."
	}
	st.FreeBytes = diskFreeBytes(dir)
	return st, nil
}

// MinFreeAfterUpload is the disk space an upload must leave free.
func MinFreeAfterUpload() int64 { return minFreeAfterUpload }
