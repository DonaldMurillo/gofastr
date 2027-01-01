package upload

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/url"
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
)

var (
	reasonSessionNotFound  = i18n.Define("upload.session_not_found", "upload session not found")
	reasonOffsetMismatch   = i18n.Define("upload.offset_mismatch", "upload offset mismatch")
	reasonIncompleteUpload = i18n.Define("upload.incomplete", "upload is incomplete")
	reasonTooManySessions  = i18n.Define("upload.too_many_sessions", "too many active upload sessions")
	reasonInvalidRequest   = i18n.Define("upload.invalid_request", "invalid upload request")
)

// ChunkedConfig configures a resumable chunked upload handler.
type ChunkedConfig struct {
	MaxSize      int64         // maximum assembled file size in bytes; <= 0 uses DefaultMaxSize
	ChunkSize    int64         // suggested client chunk size in bytes; <= 0 uses DefaultChunkSize
	MaxChunkSize int64         // hard per-PATCH cap in bytes; <= 0 uses max(DefaultMaxChunkSize, ChunkSize)
	MaxSessions  int           // maximum concurrent active sessions; <= 0 uses DefaultMaxChunkedSessions
	SessionTTL   time.Duration // idle expiration before staging cleanup; <= 0 uses DefaultChunkedSessionTTL
	TempDir      string        // staging directory for partial uploads; empty uses os.TempDir()
	AllowedTypes []string      // sniffed MIME types allowed at completion (also pre-checked if declared at init); empty allows all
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
	mu           sync.Mutex
	id           string
	safeName     string
	totalSize    int64
	hasTotalSize bool
	maxSize      int64
	offset       int64
	updatedAt    time.Time
	file         *os.File
	path         string
	closed       bool
	aborted      bool
	abortBody    func() // cancels an in-flight PATCH read on DELETE/Close
}

func (s *chunkedState) cleanupLocked() {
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
	closed   bool
	reserved int // slots reserved during TempFile creation outside u.mu
	sessions map[string]*chunkedState
	reaper   *time.Timer
}

// NewChunkedUploader constructs a ChunkedUploader whose Close releases any
// remaining staged temp files. Panics if cfg.Storage is nil.
func NewChunkedUploader(cfg ChunkedConfig) *ChunkedUploader {
	if cfg.Storage == nil {
		panic("upload: ChunkedConfig requires Storage")
	}
	if cfg.MaxSize <= 0 {
		cfg.MaxSize = DefaultMaxSize
	}
	if cfg.MaxChunkSize <= 0 {
		cfg.MaxChunkSize = DefaultMaxChunkSize
		if cfg.ChunkSize > cfg.MaxChunkSize {
			cfg.MaxChunkSize = cfg.ChunkSize
		}
	}
	if cfg.ChunkSize <= 0 {
		cfg.ChunkSize = DefaultChunkSize
	}
	if cfg.ChunkSize > cfg.MaxChunkSize {
		cfg.ChunkSize = cfg.MaxChunkSize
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
// endpoint. Prefer NewChunkedUploader when graceful shutdown cleanup via Close is needed:
//   - POST <base>               initiates a session ({filename, size, contentType})
//   - HEAD/GET <base>/<id>      returns the confirmed Upload-Offset for resume
//   - PATCH <base>/<id>         appends the chunk starting at Upload-Offset
//   - POST <base>/<id>/complete sniffs MIME, saves to Storage, returns Metadata
//   - DELETE <base>/<id>        aborts and deletes staged bytes
func ChunkedHandler(cfg ChunkedConfig) http.HandlerFunc {
	return NewChunkedUploader(cfg).ServeHTTP
}

// Close aborts every active session and removes its temporary staging file.
// After Close, new init requests are refused with 503 Service Unavailable.
func (u *ChunkedUploader) Close() error {
	u.mu.Lock()
	u.closed = true
	if u.reaper != nil {
		u.reaper.Stop()
		u.reaper = nil
	}
	all := make([]*chunkedState, 0, len(u.sessions))
	for id, s := range u.sessions {
		all = append(all, s)
		delete(u.sessions, id)
	}
	u.mu.Unlock()
	for _, s := range all {
		u.abortSession(s)
	}
	return nil
}

func (u *ChunkedUploader) armReaperLocked() {
	if u.closed || u.reaper != nil || len(u.sessions) == 0 {
		return
	}
	wait := min(max(u.cfg.SessionTTL, time.Millisecond), time.Minute)
	u.reaper = time.AfterFunc(wait, u.reapExpired)
}

func (u *ChunkedUploader) reapExpired() {
	u.mu.Lock()
	u.reaper = nil
	if u.closed {
		u.mu.Unlock()
		return
	}
	expired := u.collectExpiredLocked(time.Now().UTC())
	u.armReaperLocked()
	u.mu.Unlock()
	for _, s := range expired {
		u.abortSession(s)
	}
}

func (u *ChunkedUploader) abortSession(s *chunkedState) {
	// Mark aborted and cancel any in-flight PATCH read before acquiring s.mu so slow clients cannot block DELETE/Close.
	u.mu.Lock()
	s.aborted = true
	fn := s.abortBody
	u.mu.Unlock()
	if fn != nil {
		func() {
			defer func() { _ = recover() }()
			fn()
		}()
	}
	s.mu.Lock()
	s.cleanupLocked()
	s.mu.Unlock()
}

// ServeHTTP dispatches chunked upload requests by method and path.
func (u *ChunkedUploader) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	id, complete, invalidID := resolveChunkedRoute(r)
	if invalidID {
		writeJSONErr(w, r, http.StatusNotFound, reasonSessionNotFound)
		return
	}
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
		switch {
		case id == "" && !complete:
			w.Header().Set("Allow", http.MethodPost)
		case complete:
			w.Header().Set("Allow", http.MethodPost)
		default:
			w.Header().Set("Allow", "GET, HEAD, PATCH, DELETE")
		}
		writeJSONErr(w, r, http.StatusMethodNotAllowed, i18n.StatusPhrase(http.StatusMethodNotAllowed))
	}
}

func resolveChunkedRoute(r *http.Request) (id string, complete bool, invalidID bool) {
	trimmed := strings.TrimSuffix(r.URL.Path, "/")
	if pv := r.PathValue("id"); pv != "" {
		isComplete := strings.HasSuffix(trimmed, "/complete")
		if !isUploadSessionID(pv) {
			return "", isComplete, true
		}
		return pv, isComplete, false
	}
	if trimmed == "" {
		return "", false, false
	}
	parts := strings.Split(trimmed, "/")
	last := parts[len(parts)-1]
	if last == "complete" && len(parts) >= 2 {
		prev := parts[len(parts)-2]
		if isUploadSessionID(prev) {
			return prev, true, false
		}
		return "", true, true
	}
	if isUploadSessionID(last) {
		return last, false, false
	}
	// Non-POST methods without a valid upload ID target an unknown item rather than the collection.
	if r.Method != http.MethodPost {
		return "", false, true
	}
	return "", false, false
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

// collectExpiredLocked removes expired idle sessions from u.sessions and returns
// them so the caller can close/remove their temp files outside u.mu.
func (u *ChunkedUploader) collectExpiredLocked(now time.Time) []*chunkedState {
	var expired []*chunkedState
	for id, s := range u.sessions {
		if s.mu.TryLock() {
			isExp := now.Sub(s.updatedAt) > u.cfg.SessionTTL
			s.mu.Unlock()
			if isExp {
				delete(u.sessions, id)
				expired = append(expired, s)
			}
		}
	}
	return expired
}

func (u *ChunkedUploader) removeAndCleanup(id string, s *chunkedState) {
	u.mu.Lock()
	if u.sessions[id] == s {
		delete(u.sessions, id)
	}
	u.mu.Unlock()
	s.cleanupLocked()
}

type chunkedInitRequest struct {
	Filename    string `json:"filename"`
	Size        *int64 `json:"size"`
	ContentType string `json:"contentType"`
}

func (u *ChunkedUploader) validateInitRequest(w http.ResponseWriter, r *http.Request, req chunkedInitRequest) (totalSize int64, hasTotalSize bool, ok bool) {
	hasTotalSize = req.Size != nil
	if hasTotalSize {
		totalSize = *req.Size
		if totalSize < 0 {
			writeJSONErr(w, r, http.StatusBadRequest, reasonInvalidRequest)
			return 0, false, false
		}
	}
	if err := ValidateExt(req.Filename, u.cfg.AllowedExts); err != nil {
		writeJSONErrFor(w, r, http.StatusBadRequest, err)
		return 0, false, false
	}
	if hasTotalSize {
		if err := ValidateSize(totalSize, u.cfg.MaxSize); err != nil {
			writeJSONErrFor(w, r, http.StatusRequestEntityTooLarge, err)
			return 0, false, false
		}
	}
	if len(u.cfg.AllowedTypes) > 0 && strings.TrimSpace(req.ContentType) != "" {
		mt := scrubMediaType(req.ContentType)
		if !MIMEAllowed(mt, u.cfg.AllowedTypes) {
			writeJSONErrFor(w, r, http.StatusUnsupportedMediaType, i18n.NewError(reasonMIMENotAllowed, map[string]any{
				"type":    mt,
				"allowed": strings.Join(u.cfg.AllowedTypes, ", "),
			}))
			return 0, false, false
		}
	}
	return totalSize, hasTotalSize, true
}

func (u *ChunkedUploader) reserveSessionSlot(w http.ResponseWriter, r *http.Request, now time.Time) bool {
	u.mu.Lock()
	if u.closed {
		u.mu.Unlock()
		writeJSONErr(w, r, http.StatusServiceUnavailable, i18n.StatusPhrase(http.StatusServiceUnavailable))
		return false
	}
	expired := u.collectExpiredLocked(now)
	full := len(u.sessions)+u.reserved >= u.cfg.MaxSessions
	if !full {
		u.reserved++
	}
	u.mu.Unlock()

	for _, s := range expired {
		u.abortSession(s)
	}
	if full {
		writeJSONErr(w, r, http.StatusTooManyRequests, reasonTooManySessions)
		return false
	}
	return true
}

func (u *ChunkedUploader) handleInit(w http.ResponseWriter, r *http.Request) {
	var req chunkedInitRequest
	if !decodeUploadJSON(w, r, &req) {
		return
	}
	totalSize, hasTotalSize, ok := u.validateInitRequest(w, r, req)
	if !ok {
		return
	}
	now := time.Now().UTC()
	if !u.reserveSessionSlot(w, r, now) {
		return
	}

	f, err := os.CreateTemp(u.cfg.TempDir, "gofastr-chunk-*")
	if err != nil {
		u.mu.Lock()
		u.reserved--
		u.mu.Unlock()
		writeJSONErr(w, r, http.StatusInternalServerError, i18n.StatusPhrase(http.StatusInternalServerError))
		return
	}
	id := newUploadSessionID()
	sess := &chunkedState{
		id:           id,
		safeName:     SanitizeFilename(req.Filename),
		totalSize:    totalSize,
		hasTotalSize: hasTotalSize,
		maxSize:      u.cfg.MaxSize,
		updatedAt:    now,
		file:         f,
		path:         f.Name(),
	}

	u.mu.Lock()
	u.reserved--
	if u.closed {
		u.mu.Unlock()
		sess.mu.Lock()
		sess.cleanupLocked()
		sess.mu.Unlock()
		writeJSONErr(w, r, http.StatusServiceUnavailable, i18n.StatusPhrase(http.StatusServiceUnavailable))
		return
	}
	u.sessions[id] = sess
	u.armReaperLocked()
	u.mu.Unlock()

	loc := strings.TrimSuffix((&url.URL{Path: r.URL.Path}).EscapedPath(), "/") + "/" + id
	w.Header().Set("Location", loc)
	w.Header().Set("Upload-Offset", "0")
	writeUploadJSON(w, r, http.StatusCreated, ChunkedSession{
		UploadID:  id,
		Offset:    0,
		TotalSize: totalSize,
		ChunkSize: u.cfg.ChunkSize,
		MaxSize:   u.cfg.MaxSize,
		Complete:  hasTotalSize && totalSize == 0,
	})
}

func (u *ChunkedUploader) lookup(id string) *chunkedState {
	u.mu.Lock()
	sess := u.sessions[id]
	u.mu.Unlock()
	return sess
}

func (u *ChunkedUploader) checkAliveLocked(id string, sess *chunkedState, now time.Time) bool {
	if sess.closed || sess.file == nil {
		return false
	}
	if now.Sub(sess.updatedAt) > u.cfg.SessionTTL {
		u.removeAndCleanup(id, sess)
		return false
	}
	return true
}

func (u *ChunkedUploader) handleStatus(w http.ResponseWriter, r *http.Request, id string) {
	sess := u.lookup(id)
	if sess == nil {
		writeJSONErr(w, r, http.StatusNotFound, reasonSessionNotFound)
		return
	}
	sess.mu.Lock()
	if !u.checkAliveLocked(id, sess, time.Now().UTC()) {
		sess.mu.Unlock()
		writeJSONErr(w, r, http.StatusNotFound, reasonSessionNotFound)
		return
	}
	resp := ChunkedSession{
		UploadID:  sess.id,
		Offset:    sess.offset,
		TotalSize: sess.totalSize,
		ChunkSize: u.cfg.ChunkSize,
		MaxSize:   sess.maxSize,
		Complete:  sess.hasTotalSize && sess.offset == sess.totalSize,
	}
	sess.mu.Unlock()

	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Upload-Offset", strconv.FormatInt(resp.Offset, 10))
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	writeUploadJSON(w, r, http.StatusOK, resp)
}

type diskErrWriter struct {
	w   io.Writer
	err error
}

func (d *diskErrWriter) Write(p []byte) (int, error) {
	n, err := d.w.Write(p)
	if err != nil {
		d.err = err
	}
	return n, err
}

func parseUploadOffset(w http.ResponseWriter, r *http.Request) (int64, bool) {
	offVals := r.Header.Values("Upload-Offset")
	if len(offVals) != 1 {
		writeJSONErr(w, r, http.StatusBadRequest, reasonOffsetMismatch)
		return 0, false
	}
	clientOff, err := strconv.ParseInt(strings.TrimSpace(offVals[0]), 10, 64)
	if err != nil || clientOff < 0 {
		writeJSONErr(w, r, http.StatusBadRequest, reasonOffsetMismatch)
		return 0, false
	}
	return clientOff, true
}

func (u *ChunkedUploader) chunkWriteCap(sess *chunkedState) int64 {
	remaining := sess.maxSize - sess.offset
	if sess.hasTotalSize && sess.totalSize-sess.offset < remaining {
		remaining = sess.totalSize - sess.offset
	}
	chunkCap := min(u.cfg.MaxChunkSize, remaining)
	return max(chunkCap, 0)
}

func (u *ChunkedUploader) bindAbortBody(w http.ResponseWriter, r *http.Request, sess *chunkedState, body io.ReadCloser) (func(), bool) {
	rc := http.NewResponseController(w)
	u.mu.Lock()
	if sess.aborted {
		u.mu.Unlock()
		writeJSONErr(w, r, http.StatusNotFound, reasonSessionNotFound)
		return nil, false
	}
	sess.abortBody = func() {
		if err := rc.SetReadDeadline(time.Now()); err != nil {
			_ = body.Close()
		}
	}
	u.mu.Unlock()
	return func() {
		u.mu.Lock()
		sess.abortBody = nil
		u.mu.Unlock()
	}, true
}

func (u *ChunkedUploader) writeChunkLocked(w http.ResponseWriter, r *http.Request, id string, sess *chunkedState, body io.Reader) (int64, bool) {
	if _, err := sess.file.Seek(sess.offset, io.SeekStart); err != nil {
		writeJSONErr(w, r, http.StatusInternalServerError, i18n.StatusPhrase(http.StatusInternalServerError))
		return 0, false
	}
	dw := &diskErrWriter{w: sess.file}
	written, err := io.Copy(dw, body)
	if err == nil {
		return written, true
	}
	// Roll back partial writes from a failed or oversized chunk so the confirmed offset stays exact.
	if tErr := sess.file.Truncate(sess.offset); tErr != nil {
		u.removeAndCleanup(id, sess)
		writeJSONErr(w, r, http.StatusInternalServerError, i18n.StatusPhrase(http.StatusInternalServerError))
		return 0, false
	}
	if dw.err != nil {
		writeJSONErr(w, r, http.StatusInternalServerError, i18n.StatusPhrase(http.StatusInternalServerError))
		return 0, false
	}
	if bodylimit.TooLarge(err) {
		writeJSONErr(w, r, http.StatusRequestEntityTooLarge, reasonFileTooLarge)
		return 0, false
	}
	writeJSONErr(w, r, http.StatusBadRequest, reasonInvalidRequest)
	return 0, false
}

func (u *ChunkedUploader) handlePatch(w http.ResponseWriter, r *http.Request, id string) {
	clientOff, ok := parseUploadOffset(w, r)
	if !ok {
		return
	}
	sess := u.lookup(id)
	if sess == nil {
		writeJSONErr(w, r, http.StatusNotFound, reasonSessionNotFound)
		return
	}

	sess.mu.Lock()
	defer sess.mu.Unlock()
	if !u.checkAliveLocked(id, sess, time.Now().UTC()) {
		writeJSONErr(w, r, http.StatusNotFound, reasonSessionNotFound)
		return
	}
	if clientOff != sess.offset {
		w.Header().Set("Upload-Offset", strconv.FormatInt(sess.offset, 10))
		writeJSONErr(w, r, http.StatusConflict, reasonOffsetMismatch)
		return
	}

	body := http.MaxBytesReader(w, r.Body, u.chunkWriteCap(sess))
	r.Body = body
	unbind, ok := u.bindAbortBody(w, r, sess, body)
	if !ok {
		return
	}
	defer unbind()

	written, ok := u.writeChunkLocked(w, r, id, sess, body)
	if !ok {
		return
	}
	sess.offset += written
	if written > 0 {
		sess.updatedAt = time.Now().UTC()
	}

	resp := ChunkedSession{
		UploadID:  sess.id,
		Offset:    sess.offset,
		TotalSize: sess.totalSize,
		ChunkSize: u.cfg.ChunkSize,
		MaxSize:   sess.maxSize,
		Complete:  sess.hasTotalSize && sess.offset == sess.totalSize,
	}
	w.Header().Set("Upload-Offset", strconv.FormatInt(resp.Offset, 10))
	writeUploadJSON(w, r, http.StatusOK, resp)
}

func (u *ChunkedUploader) handleComplete(w http.ResponseWriter, r *http.Request, id string) {
	sess := u.lookup(id)
	if sess == nil {
		writeJSONErr(w, r, http.StatusNotFound, reasonSessionNotFound)
		return
	}

	sess.mu.Lock()
	defer sess.mu.Unlock()
	if !u.checkAliveLocked(id, sess, time.Now().UTC()) {
		writeJSONErr(w, r, http.StatusNotFound, reasonSessionNotFound)
		return
	}
	if sess.hasTotalSize && sess.offset != sess.totalSize {
		// Preserve session & staged bytes so the client can resume missing chunks.
		writeJSONErr(w, r, http.StatusBadRequest, reasonIncompleteUpload)
		return
	}
	if err := ValidateSize(sess.offset, u.cfg.MaxSize); err != nil {
		u.removeAndCleanup(id, sess)
		writeJSONErrFor(w, r, http.StatusRequestEntityTooLarge, err)
		return
	}
	if _, err := sess.file.Seek(0, io.SeekStart); err != nil {
		writeJSONErr(w, r, http.StatusInternalServerError, i18n.StatusPhrase(http.StatusInternalServerError))
		return
	}
	if err := ValidateMIME(sess.file, u.cfg.AllowedTypes); err != nil {
		u.removeAndCleanup(id, sess)
		writeJSONErrFor(w, r, http.StatusUnsupportedMediaType, err)
		return
	}
	detectedMime, err := sniffContentType(sess.file)
	if err != nil && !errors.Is(err, io.EOF) {
		writeJSONErr(w, r, http.StatusBadRequest, reasonSniffFailed)
		return
	}
	if detectedMime == "" {
		detectedMime = "application/octet-stream"
	}

	key := uniqueSanitizedFilename(sess.safeName)
	if err := u.cfg.Storage.Save(r.Context(), key, io.LimitReader(sess.file, sess.offset)); err != nil {
		// Keep staged bytes on transient storage errors so the client can retry /complete.
		writeJSONErr(w, r, http.StatusInternalServerError, i18n.StatusPhrase(http.StatusInternalServerError))
		return
	}

	meta := Metadata{
		OriginalName: sess.safeName,
		Size:         sess.offset,
		MimeType:     detectedMime,
		UploadedAt:   time.Now().UTC(),
		Key:          key,
	}
	u.removeAndCleanup(id, sess)
	writeUploadJSON(w, r, http.StatusOK, meta)
}

func (u *ChunkedUploader) handleDelete(w http.ResponseWriter, r *http.Request, id string) {
	u.mu.Lock()
	sess := u.sessions[id]
	if sess != nil {
		delete(u.sessions, id)
	}
	u.mu.Unlock()
	if sess == nil {
		writeJSONErr(w, r, http.StatusNotFound, reasonSessionNotFound)
		return
	}
	u.abortSession(sess)
	w.WriteHeader(http.StatusNoContent)
}
