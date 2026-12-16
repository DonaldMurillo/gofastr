package semantic

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/DonaldMurillo/gofastr/core/bodylimit"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/framework/ratelimit"
)

// maxRequestBody caps the JSON body of /index and /query at the repo's
// bodylimit.MaxJSONBodyBytes, so a hostile or buggy client cannot
// exhaust memory by streaming a huge payload at us.
const maxRequestBody = bodylimit.MaxJSONBodyBytes

// Handler returns an http.Handler exposing the index over HTTP; with no auth
// option it refuses every request.
func Handler(idx Index, opts ...HandlerOption) http.Handler {
	cfg := handlerConfig{}
	for _, o := range opts {
		o(&cfg)
	}
	mux := http.NewServeMux()
	auth := requireAuth(cfg)
	mux.Handle("POST /index", auth(limitBody(requireJSON(indexHandler(idx)))))
	mux.Handle("POST /query", auth(limitBody(requireJSON(queryHandler(idx)))))
	mux.Handle("GET /stats", auth(statsHandler(idx)))
	mux.Handle("DELETE /doc/{id}", auth(deleteHandler(idx)))
	mux.Handle("DELETE /doc", auth(deleteHandler(idx)))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		mux.ServeHTTP(w, r)
	})
}

const (
	authFailMaxAttempts   = 10
	authFailWindow        = 15 * time.Minute
	authFailBlockDuration = 30 * time.Minute
	authFailMaxKeys       = 100_000
)

type authFailLimiter struct {
	mu        sync.Mutex
	states    map[string]*authFailState
	lastSweep time.Time
	blockSeq  uint64
}

type authFailState struct {
	attempts     []time.Time
	blockedUntil time.Time
	blockOrder   uint64
}

func newAuthFailLimiter() *authFailLimiter {
	return &authFailLimiter{states: make(map[string]*authFailState)}
}

func (s *authFailState) expireBlock(now time.Time) {
	if !s.blockedUntil.IsZero() && !now.Before(s.blockedUntil) {
		s.blockedUntil = time.Time{}
		s.attempts = s.attempts[:0]
		s.blockOrder = 0
	}
}

func (s *authFailState) pruneAttempts(cutoff time.Time) {
	valid := s.attempts[:0]
	for _, t := range s.attempts {
		if t.After(cutoff) {
			valid = append(valid, t)
		}
	}
	s.attempts = valid
}

func (l *authFailLimiter) checkBlocked(key string, now time.Time) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	st, ok := l.states[key]
	if !ok {
		return false, 0
	}
	st.expireBlock(now)
	if !st.blockedUntil.IsZero() {
		return true, st.blockedUntil.Sub(now)
	}
	return false, 0
}

func (l *authFailLimiter) recordFailure(key string, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.states) >= authFailMaxKeys || now.Sub(l.lastSweep) >= authFailWindow {
		l.evictLocked(now)
		l.lastSweep = now
	}
	st, ok := l.states[key]
	if !ok {
		st = &authFailState{}
		l.states[key] = st
	}
	st.expireBlock(now)
	if !st.blockedUntil.IsZero() {
		return
	}
	st.pruneAttempts(now.Add(-authFailWindow))
	st.attempts = append(st.attempts, now)
	if len(st.attempts) >= authFailMaxAttempts {
		st.blockedUntil = now.Add(authFailBlockDuration)
		l.blockSeq++
		st.blockOrder = l.blockSeq
	}
}

func (l *authFailLimiter) evictLocked(now time.Time) {
	cutoff := now.Add(-authFailWindow)
	for key, st := range l.states {
		st.expireBlock(now)
		if !st.blockedUntil.IsZero() {
			continue
		}
		st.pruneAttempts(cutoff)
		if len(st.attempts) == 0 {
			delete(l.states, key)
		}
	}
	if len(l.states) >= authFailMaxKeys {
		l.evictOverflowLocked()
	}
}

func (l *authFailLimiter) evictOverflowLocked() {
	lowWater := authFailMaxKeys * 9 / 10
	for key, st := range l.states {
		if len(l.states) <= lowWater {
			return
		}
		if st.blockedUntil.IsZero() {
			delete(l.states, key)
		}
	}
	for key := range l.states {
		if len(l.states) <= lowWater {
			return
		}
		delete(l.states, key)
	}
}

func requireAuth(cfg handlerConfig) func(http.Handler) http.Handler {
	limiter := newAuthFailLimiter()
	want := sha256.Sum256([]byte(cfg.authToken))
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if cfg.insecure {
				next.ServeHTTP(w, r)
				return
			}
			key := ratelimit.IPKey(ratelimit.ClientIP(r, false))
			now := time.Now()
			if blocked, retry := limiter.checkBlocked(key, now); blocked {
				w.Header().Set("Retry-After", ratelimit.RetryAfterSeconds(retry))
				writeErr(w, r, http.StatusTooManyRequests, i18n.StatusPhrase(http.StatusTooManyRequests))
				return
			}
			if !bearerMatches(r.Header.Get("Authorization"), cfg.authToken, want) {
				limiter.recordFailure(key, now)
				writeErr(w, r, http.StatusUnauthorized, handler.ReasonAuthenticationRequired)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func bearerMatches(header, configured string, want [sha256.Size]byte) bool {
	const bearerPrefix = "Bearer "
	if configured == "" || !strings.HasPrefix(header, bearerPrefix) {
		return false
	}
	got := sha256.Sum256([]byte(strings.TrimSpace(header[len(bearerPrefix):])))
	return subtle.ConstantTimeCompare(got[:], want[:]) == 1
}

// HandlerOption configures [Handler]'s auth policy.
type HandlerOption func(*handlerConfig)

type handlerConfig struct {
	authToken string
	insecure  bool
}

// WithAuthToken requires this bearer token, compared in constant time.
func WithAuthToken(token string) HandlerOption {
	return func(c *handlerConfig) {
		c.authToken = token
		c.insecure = false
	}
}

// WithInsecureDisabledAuth turns authentication off, for local development
// only.
func WithInsecureDisabledAuth() HandlerOption {
	return func(c *handlerConfig) { c.insecure = true }
}

func requireJSON(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !handler.IsJSONContentType(r.Header.Get("Content-Type")) {
			writeErr(w, r, http.StatusUnsupportedMediaType, i18n.ReasonJSONMediaType)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func limitBody(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ContentLength > maxRequestBody {
			writeErr(w, r, http.StatusRequestEntityTooLarge, i18n.StatusPhrase(http.StatusRequestEntityTooLarge))
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxRequestBody)
		next.ServeHTTP(w, r)
	})
}

type indexRequest struct {
	Documents []Document `json:"documents"`
}

type indexResponse struct {
	Added int `json:"added"`
}

type queryResponse struct {
	Hits []Hit `json:"hits"`
}

func indexHandler(idx Index) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body indexRequest
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			if isBodyTooLarge(err) {
				writeErr(w, r, http.StatusRequestEntityTooLarge, i18n.StatusPhrase(http.StatusRequestEntityTooLarge))
				return
			}
			writeErr(w, r, http.StatusBadRequest, i18n.ReasonInvalidJSONBody)
			return
		}
		if err := handler.UnmarshalStrict(raw, &body, handler.UseNumber()); err != nil {
			writeErr(w, r, http.StatusBadRequest, i18n.ReasonInvalidJSONBody)
			return
		}
		if len(body.Documents) == 0 {
			writeErr(w, r, http.StatusBadRequest, reasonDocumentsRequired)
			return
		}
		for _, d := range body.Documents {
			if d.ID == "" {
				writeErr(w, r, http.StatusBadRequest, reasonDocIdIsRequired)
				return
			}
		}
		if err := idx.Add(r.Context(), body.Documents...); err != nil {
			if invalid := (*InvalidDocumentTextError)(nil); errors.As(err, &invalid) {
				writeErr(w, r, http.StatusBadRequest, reasonDocumentInvalidText)
				return
			}
			if outOfRange := (*MetadataNumberRangeError)(nil); errors.As(err, &outOfRange) {
				writeErr(w, r, http.StatusBadRequest, reasonMetadataNumberOutOfRange)
				return
			}
			if ce := (*chunkError)(nil); errors.As(err, &ce) {
				writeErr(w, r, http.StatusBadRequest, reasonDocumentUnchunkable)
				return
			}
			writeErr(w, r, http.StatusInternalServerError, i18n.StatusPhrase(http.StatusInternalServerError))
			return
		}
		writeJSON(w, r, http.StatusAccepted, indexResponse{Added: len(body.Documents)})
	})
}

func queryHandler(idx Index) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var q Query
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			if isBodyTooLarge(err) {
				writeErr(w, r, http.StatusRequestEntityTooLarge, i18n.StatusPhrase(http.StatusRequestEntityTooLarge))
				return
			}
			writeErr(w, r, http.StatusBadRequest, i18n.ReasonInvalidJSONBody)
			return
		}
		if err := handler.UnmarshalStrict(raw, &q, handler.UseNumber()); err != nil {
			writeErr(w, r, http.StatusBadRequest, i18n.ReasonInvalidJSONBody)
			return
		}
		if strings.TrimSpace(q.Text) == "" {
			writeErr(w, r, http.StatusBadRequest, reasonQueryTextIsRequired)
			return
		}
		hits, err := idx.Query(r.Context(), q)
		if err != nil {
			if invalid := (*InvalidQueryError)(nil); errors.As(err, &invalid) {
				writeErr(w, r, http.StatusBadRequest, reasonQueryInvalid)
				return
			}
			writeErr(w, r, http.StatusInternalServerError, i18n.StatusPhrase(http.StatusInternalServerError))
			return
		}
		writeJSON(w, r, http.StatusOK, queryResponse{Hits: hits})
	})
}

func statsHandler(idx Index) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, r, http.StatusOK, idx.Stats())
	})
}

func deleteHandler(idx Index) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if id == "" {
			id = r.URL.Query().Get("id")
		}
		if id == "" {
			writeErr(w, r, http.StatusBadRequest, reasonDocIdIsRequired)
			return
		}
		if !textsafe.Storable(id) {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if err := idx.Remove(r.Context(), id); err != nil {
			writeErr(w, r, http.StatusInternalServerError, i18n.StatusPhrase(http.StatusInternalServerError))
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

func isBodyTooLarge(err error) bool {
	var mbe *http.MaxBytesError
	return errors.As(err, &mbe)
}

func writeJSON(w http.ResponseWriter, r *http.Request, code int, v any) {
	var buf bytes.Buffer
	if err := json.NewEncoder(&buf).Encode(v); err != nil {
		buf.Reset()
		p := i18n.StatusPhrase(http.StatusInternalServerError)
		code = http.StatusInternalServerError
		_ = json.NewEncoder(&buf).Encode(handler.ErrorBody(code, p.Text(r.Context()), p.Code())) //gofastr:allow(discardeddecode) a fixed status phrase and code hold nothing that can fail to encode
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_, _ = w.Write(buf.Bytes())
}

func writeErr(w http.ResponseWriter, r *http.Request, code int, reason i18n.Phrase, params ...map[string]any) {
	code = handler.ErrorStatus(code)
	writeJSON(w, r, code, handler.ErrorBody(code, reason.Text(r.Context(), params...), reason.Code()))
}
