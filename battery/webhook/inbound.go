package webhook

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/textproto"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/queue"
	"github.com/DonaldMurillo/gofastr/core/bodylimit"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/settle"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
)

// Inbound lifecycle status values for an InboundEnvelope.
const (
	InboundStatusReceived   = "received"
	InboundStatusProcessing = "processing"
	InboundStatusProcessed  = "processed"
	InboundStatusFailed     = "failed"
)

func isTerminalInboundStatus(s string) bool {
	return s == InboundStatusProcessed
}

// defaultInboundMaxBody is the cap applied when IngestConfig.MaxBodyBytes
// is unset: MaxPayloadBytes, so an inbound envelope is never larger than
// what the outbound side would send.
const defaultInboundMaxBody int64 = MaxPayloadBytes

// InboundEnvelope is one persisted inbound request, walking received,
// processing, then processed or failed.
type InboundEnvelope struct {
	ID         string
	Source     string            // Source is the config-supplied source label, e.g. "github".
	DedupeKey  string            // DedupeKey is empty for no dedupe.
	Headers    map[string]string // Headers holds the allowlisted subset only.
	Payload    []byte
	Status     string
	Attempts   int
	LastError  string
	ReceivedAt time.Time
	UpdatedAt  time.Time
	// Owner is the local user IngestConfig.Owner mapped the event to, or
	// empty.
	Owner string
}

// InboundStore persists inbound envelopes. GetEnvelope returns (nil, nil) for
// an unknown ID.
type InboundStore interface {
	AddEnvelope(ctx context.Context, e InboundEnvelope) error
	GetEnvelope(ctx context.Context, id string) (*InboundEnvelope, error)
	UpdateEnvelope(ctx context.Context, e InboundEnvelope) error
	ListEnvelopes(ctx context.Context, status string, limit int) ([]InboundEnvelope, error)
	// SeenDedupeKey reports whether key was already persisted for source; an
	// empty key returns false.
	SeenDedupeKey(ctx context.Context, source, key string) (bool, error)
}

type envelopeProcessingClaimer interface {
	MarkEnvelopeProcessing(ctx context.Context, id string) (bool, error)
}

type dedupeKeyRegistrar interface {
	RegisterDedupeKey(ctx context.Context, id, key string) error
}

type inboundDedupeClaimer interface {
	ClaimEnvelope(ctx context.Context, e InboundEnvelope) error
	CommitDedupeKey(ctx context.Context, id string) error
	ReleaseDedupeKey(ctx context.Context, id, lastError string, now time.Time) error
}

const (
	defaultInboundClaimTTL = 30 * time.Second
	inboundEnqueueTimeout  = defaultInboundClaimTTL / 2
	// inboundClaimExpired fences an envelope whose in-flight ingest claim
	// timed out and was reclaimed by a retry, so any late-arriving worker or
	// commit for the abandoned attempt is refused.
	inboundClaimExpired int64 = -1
)

// InboundVerifier verifies an inbound request's authenticity.
type InboundVerifier func(r *http.Request, body []byte) error

// ErrDuplicateDedupeKey is returned by InboundStore.AddEnvelope when a
// non-empty (source, dedupe_key) pair is already persisted.
var ErrDuplicateDedupeKey = errors.New("webhook: duplicate inbound dedupe key")

var errDedupeInFlight = errors.New("webhook: inbound dedupe key in flight")

// errDedupeClaimLost reports a commit for an envelope whose claim a retry
// already took over, or whose row is gone: its queued job will not run.
var errDedupeClaimLost = errors.New("webhook: inbound dedupe claim lost")

var errVerifyFailed = i18n.NewError(reasonVerifyFailed)

var reasonVerifyFailed = i18n.Define("webhook.verify_failed", "signature verification failed")

var reasonUnstorableText = i18n.Define("webhook.unstorable_text", "dedupe key or owner holds bytes the store cannot save")

// TimestampedVerifier verifies a GoFastr delivery with VerifyRequest: its
// X-GoFastr-Signature or, during a rotation, X-GoFastr-Signature-Next.
func TimestampedVerifier(secret string, tolerance time.Duration) InboundVerifier {
	return func(r *http.Request, body []byte) error {
		if !VerifyRequest(secret, r.Header, r.Header.Get(EventHeader), r.Header.Get(DeliveryIDHeader), body, tolerance) {
			return errVerifyFailed
		}
		return nil
	}
}

// HMACSHA256Verifier verifies "<prefix><hex HMAC-SHA256 of the body>" in
// header, as GitHub signs; it binds no timestamp, so pair it with a dedupe
// key.
func HMACSHA256Verifier(header, prefix, secret string) InboundVerifier {
	return func(r *http.Request, body []byte) error {
		if strings.TrimSpace(secret) == "" {
			return errVerifyFailed
		}
		vals := r.Header.Values(header)
		if len(vals) != 1 || vals[0] == "" {
			return errVerifyFailed
		}
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write(body)
		want := prefix + hex.EncodeToString(mac.Sum(nil))
		if !hmac.Equal([]byte(vals[0]), []byte(want)) {
			return errVerifyFailed
		}
		return nil
	}
}

// IngestConfig configures IngestHandler. Source, Verifier and Store are
// required; JobType is required with a Queue.
type IngestConfig struct {
	Source       string
	Verifier     InboundVerifier
	Store        InboundStore
	Queue        queue.Queue // nil persists only
	JobType      string      // required with a Queue
	MaxBodyBytes int64       // default 1 MiB
	KeepHeaders  []string    // header allowlist to persist; default none
	// DedupeKeyFunc extracts a provider idempotency key; an empty return means
	// no dedupe.
	DedupeKeyFunc func(r *http.Request, body []byte) string
	// Owner maps a verified event to the local user it concerns; erasing that
	// user deletes the envelope.
	Owner func(r *http.Request, body []byte) string
	// Logger receives warnings the response cannot carry. Default log.Printf.
	Logger func(format string, args ...any)
}

// IngestHandler builds the inbound handler: verify, dedupe, persist, then
// enqueue when a Queue is wired.
func IngestHandler(cfg IngestConfig) (http.Handler, error) {
	if err := validateIngestConfig(cfg); err != nil {
		return nil, err
	}
	maxBody := cfg.MaxBodyBytes
	if maxBody <= 0 {
		maxBody = defaultInboundMaxBody
	}
	logf := cfg.Logger
	if logf == nil {
		logf = log.Printf
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		serveIngestRequest(w, r, cfg, maxBody, logf)
	}), nil
}

func validateIngestConfig(cfg IngestConfig) error {
	if cfg.Source == "" {
		return errors.New("webhook: IngestConfig.Source required")
	}
	if cfg.Verifier == nil {
		return errors.New("webhook: IngestConfig.Verifier required")
	}
	if cfg.Store == nil {
		return errors.New("webhook: IngestConfig.Store required")
	}
	if cfg.Queue != nil && cfg.JobType == "" {
		return errors.New("webhook: IngestConfig.JobType required when Queue is set")
	}
	return nil
}

func serveIngestRequest(w http.ResponseWriter, r *http.Request, cfg IngestConfig, maxBody int64, logf func(string, ...any)) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		i18n.HTTPError(w, r, http.StatusMethodNotAllowed, i18n.StatusPhrase(http.StatusMethodNotAllowed))
		return
	}
	w.Header().Set("Cache-Control", "no-store")

	body, ok := readAndVerifyInbound(w, r, cfg, maxBody)
	if !ok {
		return
	}
	dedupeKey, proceed := resolveInboundDedupe(w, r, cfg, body)
	if !proceed {
		return
	}
	env, ok := buildInboundEnvelope(w, r, cfg, body, dedupeKey)
	if !ok {
		return
	}
	if !persistInboundEnvelope(w, r, cfg, env) {
		return
	}
	if cfg.Queue != nil && !enqueueInboundEnvelope(w, r, cfg, env, dedupeKey, logf) {
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(w).Encode(map[string]string{"id": env.ID})
}

func persistInboundEnvelope(w http.ResponseWriter, r *http.Request, cfg IngestConfig, env InboundEnvelope) bool {
	var perr error
	if claimer, ok := cfg.Store.(inboundDedupeClaimer); ok && cfg.Queue != nil {
		perr = claimer.ClaimEnvelope(r.Context(), env)
	} else {
		perr = addUnclaimedEnvelope(r.Context(), cfg.Store, env)
	}
	if perr == nil {
		return true
	}
	if errors.Is(perr, ErrDuplicateDedupeKey) {
		w.WriteHeader(http.StatusOK)
		return false
	}
	if errors.Is(perr, errDedupeInFlight) {
		writeInboundRetry(w, r)
		return false
	}
	i18n.HTTPError(w, r, http.StatusInternalServerError, i18n.StatusPhrase(http.StatusInternalServerError))
	return false
}

// addUnclaimedEnvelope adds env without holding its dedupe key. A duplicate can
// be another endpoint's uncommitted claim, so ClaimEnvelope judges it: a live
// claim is errDedupeInFlight, and an expired one gives its key to env.
func addUnclaimedEnvelope(ctx context.Context, store InboundStore, env InboundEnvelope) error {
	err := store.AddEnvelope(ctx, env)
	claimer, ok := store.(inboundDedupeClaimer)
	if !ok || !errors.Is(err, ErrDuplicateDedupeKey) {
		return err
	}
	if err := claimer.ClaimEnvelope(ctx, env); err != nil {
		return err
	}
	settleCtx, cancel := settle.Context(ctx)
	defer cancel()
	if err := claimer.CommitDedupeKey(settleCtx, env.ID); err != nil {
		return errors.Join(errDedupeInFlight, err)
	}
	return nil
}

func readAndVerifyInbound(w http.ResponseWriter, r *http.Request, cfg IngestConfig, maxBody int64) ([]byte, bool) {
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		status, phrase := bodylimit.ReadRefusal(err)
		i18n.HTTPError(w, r, status, phrase)
		return nil, false
	}
	if verr := cfg.Verifier(r, body); verr != nil {
		i18n.HTTPError(w, r, http.StatusUnauthorized, reasonVerifyFailed)
		return nil, false
	}
	return body, true
}

func resolveInboundDedupe(w http.ResponseWriter, r *http.Request, cfg IngestConfig, body []byte) (string, bool) {
	if cfg.DedupeKeyFunc == nil {
		return "", true
	}
	dedupeKey := cfg.DedupeKeyFunc(r, body)
	if dedupeKey == "" {
		return "", true
	}
	if !textsafe.Storable(dedupeKey) {
		i18n.HTTPError(w, r, http.StatusBadRequest, reasonUnstorableText)
		return "", false
	}
	seen, serr := cfg.Store.SeenDedupeKey(r.Context(), cfg.Source, dedupeKey)
	if serr != nil {
		i18n.HTTPError(w, r, http.StatusInternalServerError, i18n.StatusPhrase(http.StatusInternalServerError))
		return "", false
	}
	if seen {
		w.WriteHeader(http.StatusOK)
		return "", false
	}
	return dedupeKey, true
}

func buildInboundEnvelope(w http.ResponseWriter, r *http.Request, cfg IngestConfig, body []byte, dedupeKey string) (InboundEnvelope, bool) {
	env := InboundEnvelope{
		ID:         newID(),
		Source:     cfg.Source,
		Headers:    allowlistedHeaders(r, cfg.KeepHeaders),
		Payload:    cloneBytes(body),
		Status:     InboundStatusReceived,
		ReceivedAt: time.Now().UTC(),
		UpdatedAt:  time.Now().UTC(),
	}
	if cfg.Owner != nil {
		owner := cfg.Owner(r, body)
		if !textsafe.Storable(owner) {
			i18n.HTTPError(w, r, http.StatusBadRequest, reasonUnstorableText)
			return InboundEnvelope{}, false
		}
		env.Owner = owner
	}
	_, canClaimDedupe := cfg.Store.(inboundDedupeClaimer)
	if cfg.Queue == nil || canClaimDedupe {
		env.DedupeKey = dedupeKey
	}
	return env, true
}

func enqueueInboundEnvelope(w http.ResponseWriter, r *http.Request, cfg IngestConfig, env InboundEnvelope, dedupeKey string, logf func(string, ...any)) bool {
	payload, _ := json.Marshal(map[string]string{
		"envelope_id": env.ID,
		"source":      cfg.Source,
	})
	enqueueCtx, enqueueCancel := context.WithTimeout(r.Context(), inboundEnqueueTimeout)
	defer enqueueCancel()
	qerr := cfg.Queue.Enqueue(enqueueCtx, queue.Job{
		Type:    cfg.JobType,
		Payload: payload,
	})
	ctx, cancel := settle.Context(r.Context())
	defer cancel()
	if qerr != nil {
		recordInboundEnqueueFailure(ctx, cfg.Store, env, qerr, logf)
		i18n.HTTPError(w, r, http.StatusInternalServerError, i18n.StatusPhrase(http.StatusInternalServerError))
		return false
	}
	if !commitOrRegisterInboundDedupe(ctx, cfg.Store, env, dedupeKey, logf) {
		writeInboundRetry(w, r)
		return false
	}
	return true
}

func writeInboundRetry(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Retry-After", "1")
	i18n.HTTPError(w, r, http.StatusServiceUnavailable, i18n.StatusPhrase(http.StatusServiceUnavailable))
}

func recordInboundEnqueueFailure(ctx context.Context, store InboundStore, env InboundEnvelope, qerr error, logf func(string, ...any)) {
	lastErr := "enqueue failed: " + textsafe.StorableText(qerr.Error())
	now := time.Now().UTC()
	if claimer, ok := store.(inboundDedupeClaimer); ok && env.DedupeKey != "" {
		if err := claimer.ReleaseDedupeKey(ctx, env.ID, lastErr, now); err != nil {
			logf("webhook: envelope %s: releasing dedupe key after enqueue failure failed: %v", env.ID, err)
		}
		return
	}
	env.Status = InboundStatusFailed
	env.LastError = lastErr
	env.UpdatedAt = now
	if uerr := store.UpdateEnvelope(ctx, env); uerr != nil {
		logf("webhook: envelope %s: marking enqueue failure failed too (row stays received): %v", env.ID, uerr)
	}
}

// commitOrRegisterInboundDedupe settles the dedupe key of a queued envelope.
// It reports false when the claim was not committed: a later retry can still
// fence this envelope, so the sender must not be told it was accepted.
func commitOrRegisterInboundDedupe(ctx context.Context, store InboundStore, env InboundEnvelope, dedupeKey string, logf func(string, ...any)) bool {
	if dedupeKey == "" {
		return true
	}
	if claimer, ok := store.(inboundDedupeClaimer); ok && env.DedupeKey != "" {
		if err := claimer.CommitDedupeKey(ctx, env.ID); err != nil {
			logf("webhook: envelope %s: committing dedupe key after enqueue failed: %v", env.ID, err)
			return false
		}
		return true
	}
	if env.DedupeKey == "" {
		registerInboundDedupeKey(ctx, store, env, dedupeKey, logf)
	}
	return true
}

func registerInboundDedupeKey(ctx context.Context, store InboundStore, env InboundEnvelope, dedupeKey string, logf func(string, ...any)) {
	var uerr error
	if reg, ok := store.(dedupeKeyRegistrar); ok {
		uerr = reg.RegisterDedupeKey(ctx, env.ID, dedupeKey)
	} else {
		env.DedupeKey = dedupeKey
		env.UpdatedAt = time.Now().UTC()
		uerr = store.UpdateEnvelope(ctx, env)
	}
	if uerr != nil {
		logf("webhook: envelope %s: dedupe key not registered after enqueue (redelivery will duplicate): %v", env.ID, uerr)
	}
}

func allowlistedHeaders(r *http.Request, keep []string) map[string]string {
	if len(keep) == 0 {
		return nil
	}
	out := make(map[string]string, len(keep))
	for _, h := range keep {
		canon := textproto.CanonicalMIMEHeaderKey(h)
		if v := r.Header.Get(canon); v != "" {
			out[canon] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

type inboundJobPayload struct {
	EnvelopeID string `json:"envelope_id"`
	Source     string `json:"source"`
}

// ProcessInbound adapts fn into a queue.Handler that loads the job's envelope
// and drives its lifecycle. Pass the built-in store itself: behind a wrapper that
// has only the InboundStore methods, a job whose delivery a retry already
// replaced still runs fn.
func ProcessInbound(store InboundStore, fn func(ctx context.Context, e InboundEnvelope) error, opts ...ProcessInboundOption) queue.Handler {
	o := processInboundOpts{logger: log.Printf}
	for _, opt := range opts {
		opt(&o)
	}
	logf := o.logger
	return func(ctx context.Context, job queue.Job) error {
		env, err := loadInboundEnvelope(ctx, store, job)
		if err != nil || env == nil {
			return err
		}
		admitted, err := claimInboundProcessing(ctx, store, env)
		if err != nil || !admitted {
			return err
		}
		err = fn(ctx, *env)
		settleCtx, cancel := settle.Context(ctx)
		defer cancel()
		return settleInboundOutcome(settleCtx, store, *env, err, logf)
	}
}

func loadInboundEnvelope(ctx context.Context, store InboundStore, job queue.Job) (*InboundEnvelope, error) {
	var p inboundJobPayload
	if err := json.Unmarshal(job.Payload, &p); err != nil {
		return nil, fmt.Errorf("webhook: unmarshal inbound job payload: %w", err)
	}
	if p.EnvelopeID == "" {
		return nil, errors.New("webhook: inbound job payload missing envelope_id")
	}
	env, err := store.GetEnvelope(ctx, p.EnvelopeID)
	if err != nil {
		return nil, fmt.Errorf("webhook: load envelope %q: %w", p.EnvelopeID, err)
	}
	if env == nil {
		return nil, fmt.Errorf("webhook: envelope %q not found", p.EnvelopeID)
	}
	if env.Status == InboundStatusProcessed {
		return nil, nil
	}
	return env, nil
}

func claimInboundProcessing(ctx context.Context, store InboundStore, env *InboundEnvelope) (bool, error) {
	env.Status = InboundStatusProcessing
	env.LastError = ""
	env.UpdatedAt = time.Now().UTC()
	if claimer, ok := store.(envelopeProcessingClaimer); ok {
		admitted, err := claimer.MarkEnvelopeProcessing(ctx, env.ID)
		if err != nil {
			return false, fmt.Errorf("webhook: mark envelope processing: %w", err)
		}
		return admitted, nil
	}
	env.Attempts++
	if err := store.UpdateEnvelope(ctx, *env); err != nil {
		return false, fmt.Errorf("webhook: mark envelope processing: %w", err)
	}
	return true, nil
}

func settleInboundOutcome(settleCtx context.Context, store InboundStore, env InboundEnvelope, fnErr error, logf func(string, ...any)) error {
	if fnErr != nil {
		failed := env
		failed.Status = InboundStatusFailed
		failed.LastError = textsafe.StorableText(fnErr.Error())
		failed.UpdatedAt = time.Now().UTC()
		if uerr := store.UpdateEnvelope(settleCtx, failed); uerr != nil {
			logf("webhook: envelope %s: mark failed after handler error lost (state left stale; queue retries): %v", env.ID, uerr)
		}
		return fnErr
	}
	done := env
	done.Status = InboundStatusProcessed
	done.UpdatedAt = time.Now().UTC()
	if err := store.UpdateEnvelope(settleCtx, done); err != nil {
		return fmt.Errorf("webhook: mark envelope processed: %w", err)
	}
	return nil
}

// ProcessInboundOption configures ProcessInbound.
type ProcessInboundOption func(*processInboundOpts)

type processInboundOpts struct {
	logger func(format string, args ...any)
}

// WithProcessInboundLogger installs the logger for warnings ProcessInbound
// cannot return. Default log.Printf.
func WithProcessInboundLogger(fn func(format string, args ...any)) ProcessInboundOption {
	return func(o *processInboundOpts) {
		if fn != nil {
			o.logger = fn
		}
	}
}
