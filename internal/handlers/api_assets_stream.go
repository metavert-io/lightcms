package handlers

import (
	"errors"
	"fmt"
	"net/http"
	"path"
	"time"

	"github.com/metavert-io/lightcms/v7/internal/auth"
	"github.com/metavert-io/lightcms/v7/internal/database"
	"github.com/metavert-io/lightcms/v7/internal/services"
)

// streamUploadTimeout is how long one streamed upload may take. The server's
// normal 15-second read deadline is lifted to this for the upload request only.
const streamUploadTimeout = 30 * time.Minute

// streamUploadLimit is the largest body a streamed upload may have under cfg:
// the ordinary upload limit, or the large-media limit when the owner has
// turned large media on.
func streamUploadLimit(cfg *database.SiteConfig) int64 {
	limit := cfg.MaxUploadBytes
	if cfg.LargeMediaEnabled && cfg.LargeMediaMaxBytes > limit {
		limit = cfg.LargeMediaMaxBytes
	}
	return limit
}

// APIUploadAssetStream stores the request body as an asset without holding it
// in memory. PUT /api/v1/assets/stream?serve_path=/media/clip.mp4 with the
// file as the body. It takes every type POST /api/v1/assets does, up to the
// site's upload limit, and, when the owner has turned large media on, rich
// media and binary files up to the large-media limit.
func (a *APIHandler) APIUploadAssetStream(w http.ResponseWriter, r *http.Request) {
	if !a.requirePermission(w, r, auth.PermAssetUpload) {
		return
	}
	q := r.URL.Query()
	servePath := q.Get("serve_path")
	filename := q.Get("filename")
	if servePath == "" {
		a.jsonError(w, http.StatusBadRequest, "serve_path is required (query parameter)")
		return
	}
	if !isValidAssetServePath(servePath) {
		a.jsonError(w, http.StatusBadRequest, "serve_path must begin with /assets/, /images/, /docs/, /media/, or /files/")
		return
	}
	if filename == "" {
		filename = path.Base(servePath)
	}
	if !a.callerMayUpload(w, r, filename, servePath) {
		return
	}

	cfg, err := a.settingsService.GetSiteConfig(r.Context())
	if err != nil {
		a.jsonError(w, http.StatusInternalServerError, "could not read the upload settings")
		return
	}
	limit := streamUploadLimit(cfg)
	if r.ContentLength > limit {
		a.jsonError(w, http.StatusRequestEntityTooLarge, tooLargeMessage(cfg, limit))
		return
	}

	// A large file takes longer than the server's read deadline allows.
	// (Not supported on in-process requests, which never carry one.)
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Now().Add(streamUploadTimeout))
	_ = rc.SetWriteDeadline(time.Now().Add(streamUploadTimeout + time.Minute))

	res, err := a.assetService.UploadAssetStream(r.Context(), http.MaxBytesReader(w, r.Body, limit), services.StreamUpload{
		ServePath:   servePath,
		Filename:    filename,
		Description: q.Get("description"),
		MaxBytes:    limit,
		Size:        r.ContentLength,
		AllowMedia:  cfg.LargeMediaEnabled,
	})
	if err != nil {
		switch {
		case uploadTooLarge(err):
			a.jsonError(w, http.StatusRequestEntityTooLarge, tooLargeMessage(cfg, limit))
		case uploadNoSpace(err):
			a.jsonError(w, http.StatusInsufficientStorage, fmt.Sprintf("not enough free disk space: an upload must leave %s free on the content volume", formatBytes(services.MinFreeAfterUpload())))
		default:
			a.jsonError(w, http.StatusBadRequest, err.Error())
		}
		return
	}

	asset := res.Asset
	a.auditLog(r, "asset.upload", "asset", asset.ID.Hex(), map[string]interface{}{"filename": asset.Filename, "serve_path": asset.ServePath, "size": asset.Size, "sha256": res.SHA256})
	a.jsonResponse(w, http.StatusCreated, map[string]interface{}{
		"id":         asset.ID.Hex(),
		"filename":   asset.Filename,
		"serve_path": asset.ServePath,
		"mime_type":  asset.MimeType,
		"size":       asset.Size,
		"sha256":     res.SHA256,
	})
}

func uploadTooLarge(err error) bool { return errors.Is(err, services.ErrUploadTooLarge) }
func uploadNoSpace(err error) bool  { return errors.Is(err, services.ErrInsufficientSpace) }

func tooLargeMessage(cfg *database.SiteConfig, limit int64) string {
	if cfg.LargeMediaEnabled {
		return fmt.Sprintf("file is larger than the large-media limit (%s)", formatBytes(limit))
	}
	return fmt.Sprintf("file is larger than the upload limit (%s); an owner can turn on large media in Configuration", formatBytes(limit))
}

// APIAssetStorage reports what the asset library holds, how much disk is
// free, and the upload limits in force, so a client can tell before sending a
// large file whether it will be accepted.
func (a *APIHandler) APIAssetStorage(w http.ResponseWriter, r *http.Request) {
	if !a.requirePermission(w, r, auth.PermAssetUpload) {
		return
	}
	cfg, err := a.settingsService.GetSiteConfig(r.Context())
	if err != nil {
		a.jsonError(w, http.StatusInternalServerError, "could not read the upload settings")
		return
	}
	st, err := a.assetService.Storage(r.Context())
	if err != nil {
		a.jsonError(w, http.StatusInternalServerError, err.Error())
		return
	}
	a.jsonResponse(w, http.StatusOK, map[string]interface{}{
		"assets":                st.Assets,
		"bytes":                 st.Bytes,
		"free_bytes":            st.FreeBytes,
		"reserve_bytes":         services.MinFreeAfterUpload(),
		"max_upload_bytes":      cfg.MaxUploadBytes,
		"large_media_enabled":   cfg.LargeMediaEnabled,
		"large_media_max_bytes": cfg.LargeMediaMaxBytes,
		"stream_limit_bytes":    streamUploadLimit(cfg),
	})
}
