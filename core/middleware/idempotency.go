package middleware

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/DonaldMurillo/gofastr/core/deploy"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/internal/expiryheap"
)

// IdempotencyKeyHeader is the request header that names a write, so a retry with the same value is answered from the cache.
const IdempotencyKeyHeader = "Idempotency-Key"

// IdempotencyStore holds claims and cached responses.
type IdempotencyStore interface {
	Begin(ctx context.Context, key, fingerprint string) (replay *IdempotentResponse, ok bool, err error)
	Finish(ctx context.Context, key, fingerprint string, resp *IdempotentResponse) error
}

// InFlightTTLStore is implemented by a store that reports how long an in-flight claim holds its key.
type InFlightTTLStore interface{ InFlightTTL() time.Duration }

// IdempotentResponse is the cached snapshot of a completed write.
type IdempotentResponse struct {
	Status int
	Header http.Header
	Body   []byte
}

// Sentinel errors returned by IdempotencyStore.Begin.
var (
	ErrFingerprintMismatch = errors.New("idempotency: key reused with different request")
	ErrInFlight            = errors.New("idempotency: concurrent request in flight")
)

// IdempotencyConfig configures the idempotency middleware; empty Principal serves uncached, and Tenant/Scope join the storage key.
type IdempotencyConfig struct {
	Store                          IdempotencyStore
	TTL                            time.Duration
	MaxBodyBytes, MaxResponseBytes int64
	Methods                        []string
	Required                       bool
	Principal, Tenant, Scope       func(r *http.Request) string
	FailOpen                       bool
	Logger                         *slog.Logger
	// MaxStoreEntries caps the default memory store's entries; 0 means 100_000. Ignored when Store is set.
	MaxStoreEntries int
	// MaxStoreEntryBytes caps one cached response in the default memory store; 0 means 1 MiB. Ignored when Store is set.
	MaxStoreEntryBytes int64
}

var headersStrippedFromReplay = map[string]struct{}{
	"Set-Cookie": {}, "Cookie": {}, "Authorization": {},
	"Proxy-Authorization": {}, "Www-Authenticate": {},
}

func normalizeIdempotencyConfig(cfg *IdempotencyConfig) map[string]bool {
	if cfg.TTL < 0 {
		panic(fmt.Sprintf("idempotency: Idempotency: TTL must be >= 0 (got %v)", cfg.TTL))
	}
	if cfg.TTL == 0 {
		cfg.TTL = 24 * time.Hour
	}
	if cfg.MaxBodyBytes <= 0 {
		cfg.MaxBodyBytes = 1 << 20
	}
	if cfg.MaxResponseBytes <= 0 {
		cfg.MaxResponseBytes = 1 << 20
	}
	if len(cfg.Methods) == 0 {
		cfg.Methods = []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete}
	}
	if cfg.Store == nil {
		cfg.Store = NewMemoryIdempotencyStore(cfg.TTL,
			WithMemoryStoreMaxEntries(cfg.MaxStoreEntries),
			WithMemoryStoreMaxEntryBytes(cfg.MaxStoreEntryBytes),
		)
	}
	cfg.Logger = cmp.Or(cfg.Logger, slog.Default())
	methods := make(map[string]bool, len(cfg.Methods))
	for _, m := range cfg.Methods {
		methods[m] = true
	}
	return methods
}

// Idempotency returns middleware that replays the cached 2xx response, with Idempotent-Replay: true, for a repeated Idempotency-Key; a negative TTL panics.
func Idempotency(cfg IdempotencyConfig) Middleware {
	methods := normalizeIdempotencyConfig(&cfg)
	if cfg.Principal == nil {
		slog.Default().Warn("middleware: Idempotency has no Principal function — replay caching is DISABLED. " +
			"Set IdempotencyConfig.Principal (e.g. the authenticated user or tenant id) to enable it; " +
			"without one, two callers sharing an Idempotency-Key would receive each other's responses.")
		return func(next http.Handler) http.Handler { return next }
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !methods[r.Method] {
				next.ServeHTTP(w, r)
				return
			}
			serveIdemRequest(w, r, next, cfg)
		})
	}
}

func serveIdemRequest(w http.ResponseWriter, r *http.Request, next http.Handler, cfg IdempotencyConfig) {
	key := r.Header.Get(IdempotencyKeyHeader)
	if key == "" {
		if cfg.Required {
			i18n.HTTPError(w, r, http.StatusBadRequest, reasonIdemKeyMissing)
			return
		}
		next.ServeHTTP(w, r)
		return
	}
	if len(key) > 255 {
		i18n.HTTPError(w, r, http.StatusBadRequest, reasonIdemKeyTooLong)
		return
	}
	if !printableASCII(key) {
		i18n.HTTPError(w, r, http.StatusBadRequest, reasonIdemKeyInvalid)
		return
	}
	body, ok := readIdemBody(w, r, next, cfg.MaxBodyBytes)
	if !ok {
		return
	}
	principal := cfg.Principal(r)
	if principal == "" {
		next.ServeHTTP(w, r)
		return
	}
	fp := requestFingerprint(r, body, principal)
	storeKey := idemStoreKey(principal, callExtractor(cfg.Tenant, r), callExtractor(cfg.Scope, r), key)
	//gofastr:allow(textbind) the store key's NUL bytes are escaped injectively by pgKey at bind time (Postgres) and invalid UTF-8 is refused by columnPrincipal before any write; SQLite stores raw bytes, so no half of the check applies there
	replay, hit, beginErr := cfg.Store.Begin(r.Context(), storeKey, fp)
	if beginErr != nil {
		handleIdemBeginErr(w, r, next, cfg.FailOpen, beginErr)
		return
	}
	if hit && replay != nil {
		writeReplay(w, replay)
		return
	}
	recordIdemResponse(w, r, next, cfg, storeKey, fp, key)
}

func readIdemBody(w http.ResponseWriter, r *http.Request, next http.Handler, maxBody int64) ([]byte, bool) {
	body, tooLarge, err := readBodyCapped(r, maxBody)
	if err != nil {
		i18n.HTTPError(w, r, http.StatusBadRequest, i18n.ReasonBodyUnreadable)
		return nil, false
	}
	if tooLarge {
		w.Header().Add("Vary", "Idempotency-Key")
		w.Header().Set("Idempotent-Bypass", "body-too-large")
		next.ServeHTTP(w, r)
		return nil, false
	}
	return body, true
}

func callExtractor(fn func(*http.Request) string, r *http.Request) string {
	if fn == nil {
		return ""
	}
	return fn(r)
}

func handleIdemBeginErr(w http.ResponseWriter, r *http.Request, next http.Handler, failOpen bool, err error) {
	switch {
	case errors.Is(err, ErrFingerprintMismatch):
		i18n.HTTPError(w, r, http.StatusUnprocessableEntity, reasonIdemKeyReused)
	case errors.Is(err, ErrInFlight):
		w.Header().Set("Retry-After", "1")
		i18n.HTTPError(w, r, http.StatusConflict, reasonIdemInFlight)
	case failOpen:
		next.ServeHTTP(w, r)
	default:
		i18n.HTTPError(w, r, http.StatusServiceUnavailable, reasonIdemStoreDown)
	}
}

func recordIdemResponse(w http.ResponseWriter, r *http.Request, next http.Handler, cfg IdempotencyConfig, storeKey, fp, key string) {
	upstreamKeys := make(map[string]bool, len(w.Header()))
	for k := range w.Header() {
		upstreamKeys[k] = true
	}
	rec := &idempotencyRecorder{
		statusRecorder: statusRecorder{ResponseWriter: w, status: http.StatusOK},
		upstreamKeys:   upstreamKeys,
		maxBody:        cfg.MaxResponseBytes,
	}
	finish := func(resp *IdempotentResponse) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		//gofastr:allow(textbind) Finish binds the same pgKey-escaped column Begin claimed under; the key was vetted by columnPrincipal on the Begin that must precede it, and NUL keys are stored, not refused (the round-trip contract)
		if err := cfg.Store.Finish(ctx, storeKey, fp, resp); err != nil {
			cfg.Logger.Error("idempotency: Finish failed (claim stranded; retries of this key will 409 until TTL)",
				"key", textsafe.ScrubControlBytes(key), "error", err)
		}
	}
	defer func() {
		if v := recover(); v != nil {
			finish(nil)
			panic(v)
		}
	}()
	next.ServeHTTP(rec, r)
	if rec.bodyOverflow || rec.streamed || (!rec.wroteHeader && r.Context().Err() != nil) || rec.status < 200 || rec.status >= 300 {
		finish(nil)
		return
	}
	finish(&IdempotentResponse{Status: rec.status, Header: rec.handlerHeaders(), Body: rec.body.Bytes()})
}

type restoredBody struct {
	io.Reader
	io.Closer
}

func readBodyCapped(r *http.Request, limit int64) ([]byte, bool, error) {
	if r.Body == nil {
		r.Body = http.NoBody
		return nil, false, nil
	}
	orig := r.Body
	buf, err := io.ReadAll(io.LimitReader(orig, sentinelLimit(limit)))
	tooLarge := int64(len(buf)) > limit
	if err == nil && !tooLarge {
		r.Body = restoredBody{bytes.NewReader(buf), orig}
		return buf, false, nil
	}
	r.Body = restoredBody{io.MultiReader(bytes.NewReader(buf), orig), orig}
	if err != nil {
		return nil, false, err
	}
	return buf, true, nil
}

func sentinelLimit(limit int64) int64 {
	if limit >= math.MaxInt64 {
		return limit
	}
	return limit + 1
}

func idemStoreKey(principal, tenant, scope, key string) string {
	return strconv.Itoa(len(principal)) + "\x00" + principal +
		strconv.Itoa(len(tenant)) + "\x00" + tenant +
		strconv.Itoa(len(scope)) + "\x00" + scope + key
}

func idemPrincipal(storeKey string) string {
	n, rest, ok := strings.Cut(storeKey, "\x00")
	if !ok {
		return ""
	}
	if size, err := strconv.Atoi(n); err == nil && size >= 0 && size <= len(rest) {
		return rest[:size]
	}
	return ""
}

func requestFingerprint(r *http.Request, body []byte, principal string) string {
	h := sha256.New()
	var lenBuf [4]byte
	writePart := func(p []byte) {
		binary.BigEndian.PutUint32(lenBuf[:], uint32(len(p)))
		h.Write(lenBuf[:])
		h.Write(p)
	}
	for _, field := range []string{principal, r.Method, r.URL.EscapedPath(), r.URL.RawQuery, r.Header.Get("Content-Type")} {
		writePart([]byte(field))
	}
	writePart(body)
	return hex.EncodeToString(h.Sum(nil))
}

func writeReplay(w http.ResponseWriter, replay *IdempotentResponse) {
	maps.Copy(w.Header(), replay.Header)
	w.Header().Set("Idempotent-Replay", "true")
	//gofastr:allow(statusrange) replays the status this middleware recorded, kept by the store only for a 2xx response
	w.WriteHeader(replay.Status)
	_, _ = w.Write(replay.Body)
}

type idempotencyRecorder struct {
	mu sync.Mutex
	statusRecorder
	upstreamKeys           map[string]bool
	maxBody                int64
	body                   bytes.Buffer
	bodyOverflow, streamed bool
}

func (r *idempotencyRecorder) WriteHeader(code int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.statusRecorder.WriteHeader(code)
}

func (r *idempotencyRecorder) Flush() { _ = r.FlushError() }

func (r *idempotencyRecorder) FlushError() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.streamed, r.body = true, bytes.Buffer{}
	return http.NewResponseController(r.ResponseWriter).Flush()
}

func (r *idempotencyRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	conn, rw, err := http.NewResponseController(r.ResponseWriter).Hijack()
	if err == nil {
		r.streamed, r.body = true, bytes.Buffer{}
	}
	return conn, rw, err
}

func (r *idempotencyRecorder) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.wroteHeader {
		r.statusRecorder.WriteHeader(http.StatusOK)
	}
	switch {
	case r.bodyOverflow, r.streamed:
	case int64(r.body.Len())+int64(len(p)) > r.maxBody:
		r.bodyOverflow, r.body = true, bytes.Buffer{}
	default:
		r.body.Write(p)
	}
	return r.ResponseWriter.Write(p)
}

func (r *idempotencyRecorder) recordStringLocked(s string) {
	switch {
	case r.bodyOverflow, r.streamed:
	case int64(r.body.Len())+int64(len(s)) > r.maxBody:
		r.bodyOverflow, r.body = true, bytes.Buffer{}
	default:
		r.body.WriteString(s)
	}
}

func (r *idempotencyRecorder) WriteString(s string) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.wroteHeader {
		r.statusRecorder.WriteHeader(http.StatusOK)
	}
	r.recordStringLocked(s)
	return io.WriteString(r.ResponseWriter, s)
}

func (r *idempotencyRecorder) WritePrecompressedDeflate(flateBytes []byte, rawCRC uint32, raw string) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.wroteHeader {
		r.statusRecorder.WriteHeader(http.StatusOK)
	}
	r.recordStringLocked(raw)
	return writePreFlateOrRaw(r.ResponseWriter, flateBytes, rawCRC, raw)
}

func (r *idempotencyRecorder) handlerHeaders() http.Header {
	hdr := r.ResponseWriter.Header()
	out := make(http.Header, len(hdr))
	for k, vs := range hdr {
		if _, stripped := headersStrippedFromReplay[http.CanonicalHeaderKey(k)]; !r.upstreamKeys[k] && !stripped {
			out[k] = slices.Clone(vs)
		}
	}
	return out
}

const defaultMaxIdemEntries = 100_000
const defaultMaxIdemEntryBytes = 1 << 20
const idemReapEvery = time.Minute

type memoryIdempotencyStore struct {
	ttl, inFlightTTL          time.Duration
	maxEntries, maxEntryBytes int
	mu                        sync.Mutex
	entries                   map[string]*idemEntry
	expiries                  expiryheap.Heap[*idemEntry]
	lastReap                  time.Time
	expiryChecks              *int
}

type idemEntry struct {
	key, fingerprint    string
	resp                *IdempotentResponse
	expires, lastAccess time.Time
	expiryIndex         int
}

func (e *idemEntry) Deadline() time.Time { return e.expires }
func (e *idemEntry) Slot() *int          { return &e.expiryIndex }

// MemoryIdempotencyOption configures the in-process store.
type MemoryIdempotencyOption func(*memoryIdempotencyStore)

// WithMemoryStoreMaxEntries caps the entries the store holds; n <= 0 keeps 100_000.
func WithMemoryStoreMaxEntries(n int) MemoryIdempotencyOption {
	return func(s *memoryIdempotencyStore) { s.maxEntries = positiveOr(n, s.maxEntries) }
}

// WithMemoryIdempotencyInFlightTTL sets how long an in-flight claim holds its key; d <= 0 keeps 30s.
func WithMemoryIdempotencyInFlightTTL(d time.Duration) MemoryIdempotencyOption {
	return func(s *memoryIdempotencyStore) { s.inFlightTTL = positiveOr(d, s.inFlightTTL) }
}

// InFlightTTL implements InFlightTTLStore.
func (s *memoryIdempotencyStore) InFlightTTL() time.Duration { return s.inFlightTTL }

// WithMemoryStoreMaxEntryBytes caps one cached response; a larger one is not kept. n <= 0 keeps 1 MiB.
func WithMemoryStoreMaxEntryBytes(n int64) MemoryIdempotencyOption {
	return func(s *memoryIdempotencyStore) { s.maxEntryBytes = positiveOr(int(n), s.maxEntryBytes) }
}

// NewMemoryIdempotencyStore returns an in-process, bounded IdempotencyStore; ttl 0 means 24h and a negative ttl panics.
func NewMemoryIdempotencyStore(ttl time.Duration, opts ...MemoryIdempotencyOption) IdempotencyStore {
	if ttl < 0 {
		panic(fmt.Sprintf("idempotency: NewMemoryIdempotencyStore: ttl must be >= 0 (got %v)", ttl))
	}
	if ttl == 0 {
		ttl = 24 * time.Hour
	}
	s := &memoryIdempotencyStore{
		ttl: ttl, inFlightTTL: 30 * time.Second,
		maxEntries: defaultMaxIdemEntries, maxEntryBytes: defaultMaxIdemEntryBytes,
		entries: map[string]*idemEntry{},
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

func (s *memoryIdempotencyStore) Begin(_ context.Context, key, fingerprint string) (*IdempotentResponse, bool, error) {
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if e, ok := s.entries[key]; ok && now.Before(e.expires) {
		if e.fingerprint != fingerprint {
			return nil, false, ErrFingerprintMismatch
		}
		if e.resp == nil {
			return nil, false, ErrInFlight
		}
		e.lastAccess = now
		return e.resp, true, nil
	}
	if now.Sub(s.lastReap) > idemReapEvery {
		s.reapLocked(now)
		s.lastReap = now
	}
	if e := s.entries[key]; e != nil {
		s.removeLocked(e)
	}
	if s.maxEntries > 0 && len(s.entries) >= s.maxEntries {
		s.evictLocked(now)
	}
	e := &idemEntry{key: key, fingerprint: fingerprint, expires: now.Add(s.inFlightTTL), lastAccess: now}
	s.entries[key] = e
	s.expiries.Push(e)
	return nil, false, nil
}

func (s *memoryIdempotencyStore) evictLocked(now time.Time) {
	s.reapLocked(now)
	if len(s.entries) < s.maxEntries {
		return
	}
	shedToLowWater(slices.Collect(maps.Values(s.entries)), func(a, b *idemEntry) int {
		if (a.resp == nil) != (b.resp == nil) {
			if a.resp != nil {
				return -1
			}
			return 1
		}
		return cmp.Or(a.lastAccess.Compare(b.lastAccess), strings.Compare(a.key, b.key))
	}, s.maxEntries, func() int { return len(s.entries) }, s.removeLocked)
}

func (s *memoryIdempotencyStore) Finish(_ context.Context, key, fingerprint string, resp *IdempotentResponse) error {
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.entries[key]
	if !ok || e.fingerprint != fingerprint {
		return nil
	}
	if resp == nil || responseBytes(resp) > s.maxEntryBytes {
		s.removeLocked(e)
		return nil
	}
	e.resp, e.expires, e.lastAccess = resp, now.Add(s.ttl), now
	s.expiries.Fix(e)
	return nil
}

func (s *memoryIdempotencyStore) removeLocked(e *idemEntry) {
	delete(s.entries, e.key)
	s.expiries.Remove(e)
}

func responseBytes(resp *IdempotentResponse) int {
	n := len(resp.Body)
	for k, vs := range resp.Header {
		n += len(k)
		for _, v := range vs {
			n += len(v)
		}
	}
	return n
}

func (s *memoryIdempotencyStore) reapLocked(now time.Time) {
	s.expiries.Drain(func(e *idemEntry) bool {
		if s.expiryChecks != nil {
			(*s.expiryChecks)++
		}
		return !now.Before(e.expires)
	}, s.removeLocked)
}

func printableASCII(s string) bool {
	for i := range len(s) {
		if s[i] < 0x20 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

// CheckDeployShape refuses replicas and warns on scale-to-zero hosts.
func (s *memoryIdempotencyStore) CheckDeployShape(shape deploy.Shape) []deploy.Finding {
	const fix = "Set IdempotencyConfig.Store to middleware.NewSQLIdempotencyStore."
	var out []deploy.Finding
	if shape.Replicated() {
		out = append(out, deploy.Finding{
			Refuse:  true,
			Problem: "The in-memory idempotency store keeps keys in one process, so a retry that reaches another replica runs the write again.",
			Fix:     fix,
		})
	}
	if shape.ScaleToZero {
		out = append(out, deploy.Finding{
			Problem: "The in-memory idempotency store forgets its keys each time the host stops the idle app, so a late retry runs the write again.",
			Fix:     fix,
		})
	}
	return out
}
