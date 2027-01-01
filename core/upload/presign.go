package upload

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/core/i18n"
)

const maxPresignBody = 8 << 10

// PresignRequest describes the validated file metadata passed to PresignConfig.Presign.
type PresignRequest struct {
	Filename    string
	Original    string
	Size        int64
	ContentType string
	Key         string
}

// PresignResult is returned as JSON to the browser upload client so it can PUT
// directly to object storage (such as S3) and submit the returned Key.
type PresignResult struct {
	URL       string            `json:"url"`
	Key       string            `json:"key"`
	Method    string            `json:"method"`
	Headers   map[string]string `json:"headers,omitempty"`
	ExpiresAt *time.Time        `json:"expiresAt,omitempty"`
}

// PresignConfig configures PresignHandler.
type PresignConfig struct {
	MaxSize      int64    // maximum file size in bytes; <= 0 uses DefaultMaxSize
	AllowedTypes []string // allowed base media types; empty allows all
	AllowedExts  []string // allowed file extensions; empty allows all
	KeyPrefix    string   // optional slash-delimited key prefix (e.g. "uploads/avatars")
	Presign      func(ctx context.Context, req PresignRequest) (PresignResult, error)
}

type presignPayload struct {
	Filename    string `json:"filename"`
	Size        int64  `json:"size"`
	ContentType string `json:"contentType"`
}

// PresignHandler validates file metadata from a JSON POST ({filename, size, contentType}),
// mints a unique storage key, invokes cfg.Presign, and responds with PresignResult JSON.
func PresignHandler(cfg PresignConfig) http.HandlerFunc {
	maxSize := cfg.MaxSize
	if maxSize <= 0 {
		maxSize = DefaultMaxSize
	}
	prefix := strings.Trim(cfg.KeyPrefix, "/")
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			i18n.HTTPError(w, r, http.StatusMethodNotAllowed, i18n.StatusPhrase(http.StatusMethodNotAllowed))
			return
		}
		if cfg.Presign == nil {
			i18n.HTTPError(w, r, http.StatusInternalServerError, i18n.StatusPhrase(http.StatusInternalServerError))
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxPresignBody)
		var payload presignPayload
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			i18n.HTTPError(w, r, http.StatusBadRequest, reasonInvalidRequest)
			return
		}
		if payload.Size < 0 {
			i18n.HTTPError(w, r, http.StatusBadRequest, reasonInvalidRequest)
			return
		}
		if err := ValidateExt(payload.Filename, cfg.AllowedExts); err != nil {
			i18n.HTTPErrorFor(w, r, http.StatusBadRequest, err)
			return
		}
		if err := ValidateSize(payload.Size, maxSize); err != nil {
			i18n.HTTPErrorFor(w, r, http.StatusRequestEntityTooLarge, err)
			return
		}
		if len(cfg.AllowedTypes) > 0 && payload.ContentType != "" && !MIMEAllowed(payload.ContentType, cfg.AllowedTypes) {
			i18n.HTTPErrorFor(w, r, http.StatusUnsupportedMediaType, i18n.NewError(reasonMIMENotAllowed, map[string]any{
				"type":    payload.ContentType,
				"allowed": strings.Join(cfg.AllowedTypes, ", "),
			}))
			return
		}

		safeName := SanitizeFilename(payload.Filename)
		key := uniqueSanitizedFilename(safeName)
		if prefix != "" {
			key = prefix + "/" + key
		}
		res, err := cfg.Presign(r.Context(), PresignRequest{
			Filename:    safeName,
			Original:    payload.Filename,
			Size:        payload.Size,
			ContentType: MediaType(payload.ContentType),
			Key:         key,
		})
		if err != nil {
			i18n.HTTPError(w, r, http.StatusInternalServerError, i18n.StatusPhrase(http.StatusInternalServerError))
			return
		}
		if res.Key == "" {
			res.Key = key
		}
		if res.Method == "" {
			res.Method = http.MethodPut
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(res)
	}
}
