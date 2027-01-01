package upload

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/core/bodylimit"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
)

// The refusals this package writes, under their catalog keys.
var (
	reasonMIMENotAllowed   = i18n.Define("upload.mime_not_allowed", "unsupported MIME type: {{type}} (allowed: {{allowed}})")
	reasonSizeExceeded     = i18n.Define("upload.size_exceeded", "file size {{size}} exceeds maximum {{max}} bytes")
	reasonNoExtension      = i18n.Define("upload.no_extension", "file has no extension")
	reasonExtNotAllowed    = i18n.Define("upload.ext_not_allowed", "file extension .{{ext}} not allowed (allowed: {{allowed}})")
	reasonFileTooLarge     = i18n.Define("upload.too_large", "file too large")
	reasonInvalidKey       = i18n.Define("upload.invalid_key", "invalid key")
	reasonMissingFile      = i18n.Define("upload.missing_file", "missing file field")
	reasonSniffFailed      = i18n.Define("upload.sniff_failed", "failed to sniff content")
	reasonSessionNotFound  = i18n.Define("upload.session_not_found", "upload session not found")
	reasonOffsetMismatch   = i18n.Define("upload.offset_mismatch", "upload offset mismatch")
	reasonIncompleteUpload = i18n.Define("upload.incomplete", "upload is incomplete")
	reasonTooManySessions  = i18n.Define("upload.too_many_sessions", "too many active upload sessions")
	reasonInvalidRequest   = i18n.Define("upload.invalid_request", "invalid upload request")
)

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
//
// Size and AllowedTypes checks performed by PresignHandler are pre-flight checks
// on client-declared metadata; for untrusted clients, Presign should sign
// Content-Length and Content-Type constraints (or use POST policies / post-upload
// verification) so object storage enforces them at PUT time.
type PresignConfig struct {
	MaxSize      int64    // maximum file size in bytes; <= 0 uses DefaultMaxSize
	AllowedTypes []string // allowed base media types (fail-closed when non-empty); empty allows all
	AllowedExts  []string // allowed file extensions; empty allows all
	KeyPrefix    string   // optional slash-delimited key prefix (e.g. "uploads/avatars")
	Presign      func(ctx context.Context, req PresignRequest) (PresignResult, error)
}

type presignPayload struct {
	Filename    string `json:"filename"`
	Size        int64  `json:"size"`
	ContentType string `json:"contentType"`
}

func validateKeyPrefix(raw string) (string, error) {
	prefix := strings.Trim(raw, "/")
	if prefix == "" {
		return "", nil
	}
	for _, seg := range strings.Split(prefix, "/") {
		if err := CheckKeySegment(seg); err != nil {
			return "", err
		}
	}
	return prefix, nil
}

func scrubMediaType(ct string) string {
	mt := MediaType(ct)
	if len(mt) > 128 {
		mt = mt[:128]
	}
	var b strings.Builder
	b.Grow(len(mt))
	for _, r := range mt {
		if r >= 0x20 && r != 0x7f {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func writeJSONErr(w http.ResponseWriter, r *http.Request, code int, p i18n.Phrase, params ...map[string]any) {
	var pm map[string]any
	if len(params) > 0 {
		pm = params[0]
	}
	handler.WriteError(w, r, &handler.Error{Code: code, Reason: p, Params: pm})
}

func writeJSONErrFor(w http.ResponseWriter, r *http.Request, code int, err error) {
	if e, ok := errors.AsType[i18n.Phrased](err); ok {
		if p, params := e.Phrased(); !p.IsZero() {
			handler.WriteError(w, r, &handler.Error{Code: code, Reason: p, Params: params})
			return
		}
	}
	handler.WriteError(w, r, &handler.Error{Code: code, Reason: i18n.StatusPhrase(code)})
}

func writeUploadJSON(w http.ResponseWriter, r *http.Request, status int, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		writeJSONErr(w, r, http.StatusInternalServerError, i18n.StatusPhrase(http.StatusInternalServerError))
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(b)
	_, _ = w.Write([]byte("\n"))
}

func decodeUploadJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	if !handler.IsJSONContentType(r.Header.Get("Content-Type")) {
		writeJSONErr(w, r, http.StatusUnsupportedMediaType, i18n.ReasonJSONMediaType)
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, bodylimit.MaxJSONBodyBytes)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		writeDecodeJSONErr(w, r, err)
		return false
	}
	var trailing json.RawMessage
	if err := dec.Decode(&trailing); err != io.EOF {
		writeDecodeJSONErr(w, r, err)
		return false
	}
	return true
}

func writeDecodeJSONErr(w http.ResponseWriter, r *http.Request, err error) {
	if bodylimit.TooLarge(err) {
		writeJSONErr(w, r, http.StatusRequestEntityTooLarge, i18n.StatusPhrase(http.StatusRequestEntityTooLarge))
		return
	}
	writeJSONErr(w, r, http.StatusBadRequest, i18n.ReasonInvalidJSONBody)
}

func validatePresignPayload(w http.ResponseWriter, r *http.Request, cfg PresignConfig, maxSize int64, p presignPayload) (string, bool) {
	if strings.TrimSpace(p.Filename) == "" || p.Size < 0 {
		writeJSONErr(w, r, http.StatusBadRequest, reasonInvalidRequest)
		return "", false
	}
	if err := ValidateExt(p.Filename, cfg.AllowedExts); err != nil {
		writeJSONErrFor(w, r, http.StatusBadRequest, err)
		return "", false
	}
	if err := ValidateSize(p.Size, maxSize); err != nil {
		writeJSONErrFor(w, r, http.StatusRequestEntityTooLarge, err)
		return "", false
	}
	mt := scrubMediaType(p.ContentType)
	if len(cfg.AllowedTypes) > 0 && !MIMEAllowed(mt, cfg.AllowedTypes) {
		writeJSONErrFor(w, r, http.StatusUnsupportedMediaType, i18n.NewError(reasonMIMENotAllowed, map[string]any{
			"type":    mt,
			"allowed": strings.Join(cfg.AllowedTypes, ", "),
		}))
		return "", false
	}
	return mt, true
}

func servePresignRequest(w http.ResponseWriter, r *http.Request, cfg PresignConfig, maxSize int64, prefix string, prefixErr error) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeJSONErr(w, r, http.StatusMethodNotAllowed, i18n.StatusPhrase(http.StatusMethodNotAllowed))
		return
	}
	if cfg.Presign == nil || prefixErr != nil {
		writeJSONErr(w, r, http.StatusInternalServerError, i18n.StatusPhrase(http.StatusInternalServerError))
		return
	}
	var payload presignPayload
	if !decodeUploadJSON(w, r, &payload) {
		return
	}
	mt, ok := validatePresignPayload(w, r, cfg, maxSize, payload)
	if !ok {
		return
	}
	safeName := SanitizeFilename(payload.Filename)
	key := uniqueSanitizedFilename(safeName)
	if prefix != "" {
		key = prefix + "/" + key
	}
	res, err := cfg.Presign(r.Context(), PresignRequest{
		Filename: safeName, Original: payload.Filename, Size: payload.Size, ContentType: mt, Key: key,
	})
	if err != nil || strings.TrimSpace(res.URL) == "" {
		writeJSONErr(w, r, http.StatusInternalServerError, i18n.StatusPhrase(http.StatusInternalServerError))
		return
	}
	if res.Key == "" {
		res.Key = key
	}
	if res.Method == "" {
		res.Method = http.MethodPut
	}
	writeUploadJSON(w, r, http.StatusOK, res)
}

// PresignHandler validates file metadata from a JSON POST ({filename, size, contentType}),
// mints a unique storage key, invokes cfg.Presign, and responds with PresignResult JSON.
func PresignHandler(cfg PresignConfig) http.HandlerFunc {
	maxSize := cfg.MaxSize
	if maxSize <= 0 {
		maxSize = DefaultMaxSize
	}
	prefix, prefixErr := validateKeyPrefix(cfg.KeyPrefix)
	return func(w http.ResponseWriter, r *http.Request) {
		servePresignRequest(w, r, cfg, maxSize, prefix, prefixErr)
	}
}
