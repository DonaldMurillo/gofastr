package upload

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/DonaldMurillo/gofastr/core/bodylimit"
	"github.com/DonaldMurillo/gofastr/core/i18n"
)

const (
	// DefaultChunkSize is the chunk size advertised to clients when ChunkedConfig.ChunkSize is zero.
	DefaultChunkSize int64 = 1 << 20
	// DefaultMaxChunkSize is the largest single PATCH body accepted when ChunkedConfig.MaxChunkSize is zero.
	DefaultMaxChunkSize int64 = 8 << 20
	// DefaultMaxChunkedSessions bounds concurrent in-flight chunked uploads per uploader.
	DefaultMaxChunkedSessions = 256
	// DefaultChunkedSessionTTL expires abandoned chunked upload sessions and removes their temp files.
	DefaultChunkedSessionTTL = time.Hour

	maxChunkInitBody = 8 << 10
)

// ChunkedConfig configures a resumable chunked upload handler.
type ChunkedConfig struct {
	MaxSize      int64         // maximum assembled file size in bytes; <= 0 uses DefaultMaxSize
	ChunkSize    int64         // suggested client chunk size in bytes; <= 0 uses DefaultChunkSize
	MaxChunkSize int64         // hard per-PATCH cap in bytes; <= 0 uses max(DefaultMaxChunkSize, ChunkSize)
	MaxSessions  int           // maximum concurrent active sessions; <= 0 uses DefaultMaxChunkedSessions
	SessionTTL   time.Duration // idle expiration before staging cleanup; <= 0 uses DefaultChunkedSessionTTL
	TempDir      string        // staging directory for partial uploads; empty uses os.TempDir()
	AllowedTypes []string      // sniffed MIME types allowed at completion; empty allows all
	AllowedExts  []string      // extensions allowed at init; empty allows all
	Storage      Storage
}

// ChunkedSession describes the state of a resumable chunked upload.
type ChunkedSession struct {
	UploadID  string `json:"uploadId"`
	Offset    int64  `json:"offset"`
	TotalSize int64  `json:"totalSize"`
	ChunkSize int64  `json:"chunkSize"`
	MaxSize   int64  `json:"maxSize"`
	Complete  bool   `json:"complete"`
}

type chunkedState struct {
	mu        sync.Mutex
	id        string
	safeName  string
	totalSize int64
	maxSize   int64
	offset    int64
	updatedAt time.Time
	file      *os.File
	path      string
	closed    bool
}

func (s *chunkedState) cleanup() {
	if s.closed {
		return
	}
	s.closed = true
	if s.file != nil {
		_ = s.file.Close()
		s.file = nil
	}
	if s.path != "" {
		_ = os.Remove(s.path)
		s.path = ""
	}
}

// ChunkedUploader manages resumable chunked upload sessions and serves the
// init / status / patch / complete / abort HTTP endpoints.
type ChunkedUploader struct {
	cfg      ChunkedConfig
	mu       sync.Mutex
	sessions map[string]*chunkedState
}

// NewChunkedUploader constructs a ChunkedUploader whose Close releases any
// remaining staged temp files.
func NewChunkedUploader(cfg ChunkedConfig) *ChunkedUploader {
	if cfg.MaxSize <= 0 {
		cfg.MaxSize = DefaultMaxSize
	}
	if cfg.ChunkSize <= 0 {
		cfg.ChunkSize = DefaultChunkSize
	}
	if cfg.MaxChunkSize <= 0 {
		cfg.MaxChunkSize = DefaultMaxChunkSize
		if cfg.ChunkSize > cfg.MaxChunkSize {
			cfg.MaxChunkSize = cfg.ChunkSize
		}
	}
	if cfg.MaxSessions <= 0 {
		cfg.MaxSessions = DefaultMaxChunkedSessions
	}
	if cfg.SessionTTL <= 0 {
		cfg.SessionTTL = DefaultChunkedSessionTTL
	}
	return &ChunkedUploader{
		cfg:      cfg,
		sessions: make(map[string]*chunkedState),
	}
}

// ChunkedHandler returns an http.HandlerFunc serving a resumable chunked upload
// endpoint:
//   - POST <base>              initiates a session ({filename, size, contentType})
//   - HEAD/GET <base>/<id>     returns the confirmed Upload-Offset for resume
//   - PATCH <base>/<id>        appends the chunk starting at Upload-Offset
//   - POST <base>/<id>/complete sniffs MIME, saves to Storage, returns Metadata
//   - DELETE <base>/<id>       aborts and deletes staged bytes
func ChunkedHandler(cfg ChunkedConfig) http.HandlerFunc {
	return NewChunkedUploader(cfg).ServeHTTP
}

// Close aborts every active session and removes its temporary staging file.
func (u *ChunkedUploader) Close() error {
	u.mu.Lock()
	all := make([]*chunkedState, 0, len(u.sessions))
	for id, s := range u.sessions {
		all = append(all, s)
		delete(u.sessions, id)
	}
	u.mu.Unlock()
	for _, s := range all {
		s.mu.Lock()
		s.cleanup()
		s.mu.Unlock()
	}
	return nil
}

// ServeHTTP dispatches chunked upload requests by method and trailing path segments.
func (u *ChunkedUploader) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	id, complete := parseChunkedPath(r.URL.Path)
	switch {
	case r.Method == http.MethodPost && id == "" && !complete:
		u.handleInit(w, r)
	case r.Method == http.MethodPost && id != "" && complete:
		u.handleComplete(w, r, id)
	case (r.Method == http.MethodHead || r.Method == http.MethodGet) && id != "" && !complete:
		u.handleStatus(w, r, id)
	case r.Method == http.MethodPatch && id != "" && !complete:
		u.handlePatch(w, r, id)
	case r.Method == http.MethodDelete && id != "" && !complete:
		u.handleDelete(w, r, id)
	default:
		i18n.HTTPError(w, r, http.StatusMethodNotAllowed, i18n.StatusPhrase(http.StatusMethodNotAllowed))
	}
}

func parseChunkedPath(p string) (id string, complete bool) {
	trimmed := strings.TrimSuffix(p, "/")
	if trimmed == "" {
		return "", false
	}
	parts := strings.Split(trimmed, "/")
	last := parts[len(parts)-1]
	if last == "complete" && len(parts) >= 2 {
		prev := parts[len(parts)-2]
		if isUploadSessionID(prev) {
			return prev, true
		}
		return "", false
	}
	if isUploadSessionID(last) {
		return last, false
	}
	return "", false
}

func isUploadSessionID(s string) bool {
	if len(s) != 32 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func newUploadSessionID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func (u *ChunkedUploader) evictExpiredLocked(now time.Time) {
	for id, s := range u.sessions {
		if s.mu.TryLock() {
			expired := now.Sub(s.updatedAt) > u.cfg.SessionTTL
			if expired {
				s.cleanup()
				delete(u.sessions, id)
			}
			s.mu.Unlock()
		}
	}
}

type chunkedInitRequest struct {
	Filename    string `json:"filename"`
	Size        int64  `json:"size"`
	ContentType string `json:"contentType"`
}

func (u *ChunkedUploader) handleInit(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxChunkInitBody)
	var req chunkedInitRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		i18n.HTTPError(w, r, http.StatusBadRequest, reasonInvalidRequest)
		return
	}
	if req.Size < 0 {
		i18n.HTTPError(w, r, http.StatusBadRequest, reasonInvalidRequest)
		return
	}
	if err := ValidateExt(req.Filename, u.cfg.AllowedExts); err != nil {
		i18n.HTTPErrorFor(w, r, http.StatusBadRequest, err)
		return
	}
	if err := ValidateSize(req.Size, u.cfg.MaxSize); err != nil {
		i18n.HTTPErrorFor(w, r, http.StatusRequestEntityTooLarge, err)
		return
	}

	now := time.Now().UTC()
	u.mu.Lock()
	u.evictExpiredLocked(now)
	if len(u.sessions) >= u.cfg.MaxSessions {
		u.mu.Unlock()
		i18n.HTTPError(w, r, http.StatusTooManyRequests, reasonTooManySessions)
		return
	}
	f, err := os.CreateTemp(u.cfg.TempDir, "gofastr-chunk-*")
	if err != nil {
		u.mu.Unlock()
		i18n.HTTPError(w, r, http.StatusInternalServerError, i18n.StatusPhrase(http.StatusInternalServerError))
		return
	}
	id := newUploadSessionID()
	sess := &chunkedState{
		id:        id,
		safeName:  SanitizeFilename(req.Filename),
		totalSize: req.Size,
		maxSize:   u.cfg.MaxSize,
		updatedAt: now,
		file:      f,
		path:      f.Name(),
	}
	u.sessions[id] = sess
	u.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Upload-Offset", "0")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(ChunkedSession{
		UploadID:  id,
		Offset:    0,
		TotalSize: req.Size,
		ChunkSize: u.cfg.ChunkSize,
		MaxSize:   u.cfg.MaxSize,
	})
}

func (u *ChunkedUploader) lookup(id string) *chunkedState {
	u.mu.Lock()
	sess := u.sessions[id]
	u.mu.Unlock()
	return sess
}

func (u *ChunkedUploader) handleStatus(w http.ResponseWriter, r *http.Request, id string) {
	sess := u.lookup(id)
	if sess == nil {
		i18n.HTTPError(w, r, http.StatusNotFound, reasonSessionNotFound)
		return
	}
	sess.mu.Lock()
	if sess.closed {
		sess.mu.Unlock()
		i18n.HTTPError(w, r, http.StatusNotFound, reasonSessionNotFound)
		return
	}
	resp := ChunkedSession{
		UploadID:  sess.id,
		Offset:    sess.offset,
		TotalSize: sess.totalSize,
		ChunkSize: u.cfg.ChunkSize,
		MaxSize:   sess.maxSize,
	}
	sess.mu.Unlock()

	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Upload-Offset", strconv.FormatInt(resp.Offset, 10))
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(resp)
}

func (u *ChunkedUploader) handlePatch(w http.ResponseWriter, r *http.Request, id string) {
	rawOff := strings.TrimSpace(r.Header.Get("Upload-Offset"))
	clientOff, err := strconv.ParseInt(rawOff, 10, 64)
	if err != nil || clientOff < 0 {
		i18n.HTTPError(w, r, http.StatusBadRequest, reasonOffsetMismatch)
		return
	}
	sess := u.lookup(id)
	if sess == nil {
		i18n.HTTPError(w, r, http.StatusNotFound, reasonSessionNotFound)
		return
	}

	sess.mu.Lock()
	defer sess.mu.Unlock()
	if sess.closed || sess.file == nil {
		i18n.HTTPError(w, r, http.StatusNotFound, reasonSessionNotFound)
		return
	}
	if clientOff != sess.offset {
		w.Header().Set("Upload-Offset", strconv.FormatInt(sess.offset, 10))
		i18n.HTTPError(w, r, http.StatusConflict, reasonOffsetMismatch)
		return
	}

	remaining := sess.maxSize - sess.offset
	if sess.totalSize > 0 && sess.totalSize-sess.offset < remaining {
		remaining = sess.totalSize - sess.offset
	}
	chunkCap := u.cfg.MaxChunkSize
	if remaining < chunkCap {
		chunkCap = remaining
	}
	if chunkCap < 0 {
		chunkCap = 0
	}

	r.Body = http.MaxBytesReader(w, r.Body, chunkCap)
	if _, err := sess.file.Seek(sess.offset, io.SeekStart); err != nil {
		i18n.HTTPError(w, r, http.StatusInternalServerError, i18n.StatusPhrase(http.StatusInternalServerError))
		return
	}
	written, err := io.Copy(sess.file, r.Body)
	if err != nil {
		// Roll back partial writes from a failed or oversized chunk so the confirmed offset stays exact.
		_ = sess.file.Truncate(sess.offset)
		if bodylimit.TooLarge(err) {
			i18n.HTTPError(w, r, http.StatusRequestEntityTooLarge, reasonFileTooLarge)
			return
		}
		i18n.HTTPError(w, r, http.StatusBadRequest, reasonInvalidRequest)
		return
	}
	sess.offset += written
	sess.updatedAt = time.Now().UTC()

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Upload-Offset", strconv.FormatInt(sess.offset, 10))
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(ChunkedSession{
		UploadID:  sess.id,
		Offset:    sess.offset,
		TotalSize: sess.totalSize,
		ChunkSize: u.cfg.ChunkSize,
		MaxSize:   sess.maxSize,
	})
}

func (u *ChunkedUploader) handleComplete(w http.ResponseWriter, r *http.Request, id string) {
	u.mu.Lock()
	sess := u.sessions[id]
	if sess != nil {
		delete(u.sessions, id)
	}
	u.mu.Unlock()
	if sess == nil {
		i18n.HTTPError(w, r, http.StatusNotFound, reasonSessionNotFound)
		return
	}

	sess.mu.Lock()
	defer func() {
		sess.cleanup()
		sess.mu.Unlock()
	}()
	if sess.closed || sess.file == nil {
		i18n.HTTPError(w, r, http.StatusNotFound, reasonSessionNotFound)
		return
	}
	if sess.totalSize > 0 && sess.offset != sess.totalSize {
		i18n.HTTPError(w, r, http.StatusBadRequest, reasonIncompleteUpload)
		return
	}
	if err := ValidateSize(sess.offset, u.cfg.MaxSize); err != nil {
		i18n.HTTPErrorFor(w, r, http.StatusRequestEntityTooLarge, err)
		return
	}
	if _, err := sess.file.Seek(0, io.SeekStart); err != nil {
		i18n.HTTPError(w, r, http.StatusInternalServerError, i18n.StatusPhrase(http.StatusInternalServerError))
		return
	}
	if err := ValidateMIME(sess.file, u.cfg.AllowedTypes); err != nil {
		i18n.HTTPErrorFor(w, r, http.StatusUnsupportedMediaType, err)
		return
	}
	detectedMime, err := sniffContentType(sess.file)
	if err != nil {
		i18n.HTTPError(w, r, http.StatusBadRequest, reasonSniffFailed)
		return
	}

	key := uniqueSanitizedFilename(sess.safeName)
	if err := u.cfg.Storage.Save(r.Context(), key, sess.file); err != nil {
		i18n.HTTPError(w, r, http.StatusInternalServerError, i18n.StatusPhrase(http.StatusInternalServerError))
		return
	}

	meta := Metadata{
		OriginalName: sess.safeName,
		Size:         sess.offset,
		MimeType:     detectedMime,
		UploadedAt:   time.Now().UTC(),
		Key:          key,
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(meta)
}

func (u *ChunkedUploader) handleDelete(w http.ResponseWriter, r *http.Request, id string) {
	u.mu.Lock()
	sess := u.sessions[id]
	if sess != nil {
		delete(u.sessions, id)
	}
	u.mu.Unlock()
	if sess == nil {
		i18n.HTTPError(w, r, http.StatusNotFound, reasonSessionNotFound)
		return
	}
	sess.mu.Lock()
	sess.cleanup()
	sess.mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}
