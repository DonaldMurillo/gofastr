package webhook

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/DonaldMurillo/gofastr/core/backoff"
	"github.com/DonaldMurillo/gofastr/core/deploy"
	"github.com/DonaldMurillo/gofastr/core/netguard"
	"github.com/DonaldMurillo/gofastr/core/settle"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/core/tracing"
)

// MaxPayloadBytes caps a published payload; Publish refuses a larger one.
const MaxPayloadBytes = 1 << 20

func validateEventName(name string) error {
	if name == "" {
		return errors.New("webhook: event name required")
	}
	for _, r := range name {
		if textsafe.IsUnsafe(r) {
			return fmt.Errorf("webhook: event name contains forbidden control character")
		}
	}
	return nil
}

// Subscriber is an HTTP endpoint that receives signed POSTs for the events its
// patterns match ("*" one segment, "**" one or more).
type Subscriber struct {
	ID      string
	URL     string
	Secret  string
	Events  []string
	Active  bool
	Paused  bool // Paused is an explicit opt-out; Subscribe honors it.
	Created time.Time
	// Auth is the credential each delivery sends, sealed at rest; Subscribe
	// replaces it with the rest of the subscriber.
	Auth Auth
	// Owner and Tenant are the subscriber's scope (see Scope.Admits); both
	// empty is a global subscriber. Set only with Options.Scoped.
	Owner  string
	Tenant string
	// PreviousSecret is the secret RotateSecret replaced; until
	// PreviousSecretUntil, deliveries sign the format's Header with it and
	// NextHeader with Secret. Sealed at rest like Secret.
	PreviousSecret      string
	PreviousSecretUntil time.Time
	// ConsecutiveFailures is how many of its deliveries in a row were
	// dead-lettered, kept by the worker for Options.AutoPauseAfter; Subscribe
	// stores what it is given, so resume with it zeroed.
	ConsecutiveFailures int
	// CreatedBy is the principal that created an owner or tenant subscriber
	// (webhookapi sets the signed-in user), so AuthorizeScoped can check
	// them again later. Stored on the first write and never changed.
	CreatedBy string
	// Revision counts the stored record's writes. Subscribe of a subscriber
	// read from the store (non-zero Revision) writes only while the record
	// is still at that revision, and is ErrConflict otherwise; zero writes
	// unconditionally.
	Revision int64
}

// ErrConflict is returned by Subscribe when the subscriber changed in the
// store since it was read: read it again and reapply the change.
var ErrConflict = errors.New("webhook: subscriber changed since it was read")

// DeliveryStatus is the lifecycle state of a single delivery attempt.
type DeliveryStatus string

const (
	StatusPending DeliveryStatus = "pending"
	StatusSuccess DeliveryStatus = "success"
	StatusFailed  DeliveryStatus = "failed"
	StatusDead    DeliveryStatus = "dead"
)

func isTerminalStatus(s DeliveryStatus) bool {
	return s == StatusSuccess || s == StatusDead
}

func settleFence(next DeliveryStatus) []DeliveryStatus {
	switch {
	case !isTerminalStatus(next):
		return []DeliveryStatus{StatusSuccess, StatusDead}
	case next != StatusSuccess:
		return []DeliveryStatus{StatusSuccess}
	}
	return nil
}

func claimFenced(d Delivery, rowNextAttemptAt time.Time) bool {
	return leaseFenced(d) && !rowNextAttemptAt.Equal(d.claimedUntil)
}

func leaseFenced(d Delivery) bool {
	return !d.claimedUntil.IsZero() && d.Status != StatusSuccess
}

// Delivery is one attempt-set against a Subscriber for a single event.
type Delivery struct {
	ID            string
	SubscriberID  string
	Event         string
	Payload       []byte
	Attempts      int
	Status        DeliveryStatus
	LastError     string
	NextAttemptAt time.Time
	CreatedAt     time.Time
	UpdatedAt     time.Time
	// Owner is the user id PublishFor queued the delivery for, or empty.
	Owner string

	// ResponseStatus is the HTTP status of the last attempt that got a
	// response, or 0.
	ResponseStatus int
	// ResponseBody is the first Options.ResponseBodyLimit bytes of that
	// response, as safe text with the credential redacted.
	ResponseBody string

	claimedUntil time.Time

	unclaimedAttempt bool
}

// Store is the persistence interface. A pending delivery with a zero
// NextAttemptAt is due now.
type Store interface {
	AddSubscriber(ctx context.Context, s Subscriber) error
	GetSubscriber(ctx context.Context, id string) (*Subscriber, error)
	ListSubscribers(ctx context.Context) ([]Subscriber, error)
	DeleteSubscriber(ctx context.Context, id string) error

	AddDelivery(ctx context.Context, d Delivery) error
	UpdateDelivery(ctx context.Context, d Delivery) error
	ListDeliveries(ctx context.Context, subscriberID string, limit int) ([]Delivery, error)
	DueDeliveries(ctx context.Context, now time.Time, limit int) ([]Delivery, error)
}

// LeasedStore is the optional Store upgrade for several workers on one store:
// it claims due rows under a lease and consumes one attempt per claim.
type LeasedStore interface {
	Store
	ClaimDueDeliveries(ctx context.Context, now time.Time, limit int, leasePeriod time.Duration) ([]Delivery, error)
}

// RetentionSweeper is the optional capability the retention pass uses to
// delete terminal rows older than cutoff.
type RetentionSweeper interface {
	ReapTerminalBefore(ctx context.Context, cutoff time.Time) (int64, error)
}

// ReplayableStore is the optional Store capability for dead-letter inspection
// and replay.
type ReplayableStore interface {
	Store
	// ListDeadDeliveries returns up to limit dead deliveries, newest first.
	ListDeadDeliveries(ctx context.Context, limit int) ([]Delivery, error)
	// ResetDelivery returns a dead delivery to pending and due now; any other
	// id is a no-op.
	ResetDelivery(ctx context.Context, id string) error
}

// DeadDeliveries lists terminally-failed deliveries when the store supports it.
func (m *Manager) DeadDeliveries(ctx context.Context, limit int) ([]Delivery, error) {
	rs, ok := m.store.(ReplayableStore)
	if !ok {
		return nil, fmt.Errorf("webhook: store %T does not support dead-letter listing", m.store)
	}
	return rs.ListDeadDeliveries(ctx, limit)
}

// Replay re-queues a dead delivery when the store supports it.
func (m *Manager) Replay(ctx context.Context, id string) error {
	rs, ok := m.store.(ReplayableStore)
	if !ok {
		return fmt.Errorf("webhook: store %T does not support replay", m.store)
	}
	return rs.ResetDelivery(ctx, id)
}

// DefaultMaxResponseBodyBytes is the response read cap when
// Options.MaxResponseBodyBytes is unset.
const DefaultMaxResponseBodyBytes int64 = 64 << 10

// Options configures the Manager.
// caller-supplied client gets a dial-time guard when it uses the default
// transport or when its transport can be cloned with a guarded dialer.
// Other transports get a resolved-IP check on the request target before
// the transport runs.
type Options struct {
	MaxAttempts          int             // attempts before a delivery is dead; default 6
	Backoff              []time.Duration // wait after attempt i at [i-1], the last reused; default 30s to 3h
	HTTPClient           *http.Client    // default: 10s timeout, no redirects, SSRF-guarded
	PollInterval         time.Duration   // default 1s
	MaxResponseBodyBytes int64           // response read cap; default 64 KiB, negative for none
	AllowPrivateNetworks bool            // turns the SSRF guard off for global subscribers; owner and tenant ones keep it

	// AllowPlaintextAuth lets a subscriber with Auth use an http:// URL.
	AllowPlaintextAuth bool
	SignatureTolerance time.Duration // documentation only: receivers pass it to VerifyTimestamped
	LeasePeriod        time.Duration // claim lease with a LeasedStore; default 30s, raised past the client timeout and, with AuthorizeScoped, to hold its deadline and a send

	// Signature signs deliveries in a receiver's existing scheme; nil keeps
	// the GoFastr format.
	Signature *SignatureFormat

	// ResponseBodyLimit is how many bytes of each response are kept on the
	// delivery. Zero means 1024; negative keeps none.
	ResponseBodyLimit int64

	// Retention, when positive, reaps successful deliveries and processed
	// envelopes older than it. Zero keeps every row.
	Retention time.Duration

	// InboundStore, when set, is swept by the same retention pass.
	InboundStore InboundStore

	// Logger receives warnings the worker cannot return to a caller. Default
	// log.Printf.
	Logger func(format string, args ...any)

	// AutoPauseAfter, when positive, pauses a subscriber once that many of
	// its deliveries in a row were dead-lettered after their retries; a
	// success resets the count. It needs a FailureCounter store (MemoryStore
	// and SQLStore are); New panics without one.
	AutoPauseAfter int
	// OnAutoPause is called once, on the worker, when AutoPauseAfter pauses
	// a subscriber: tell its owner (battery/notify), say.
	OnAutoPause func(ctx context.Context, sub Subscriber)
	// AuthorizeScoped, when set, is asked about every owner or tenant
	// subscriber at publish and again before each send: false skips it at
	// publish and dead-letters the delivery unsent. It must be fast: it runs
	// under a 5s deadline, and a timeout or a panic counts as false; New
	// raises LeasePeriod to hold that deadline and a send. Global
	// subscribers are never asked. Subscriber.CreatedBy names who made it.
	AuthorizeScoped func(ctx context.Context, sub Subscriber, event string) bool

	// Scoped turns on owner and tenant subscribers. It needs a ScopedStore
	// (MemoryStore, or SQLStore with WithSQLScoping); New panics without one.
	// Off, every subscriber is global and Subscribe refuses Owner and Tenant.
	Scoped bool
}

// Manager owns the worker goroutine and is the entry point for Publish and
// subscriber management.
type Manager struct {
	store      Store
	opts       Options
	sig        SignatureFormat
	credClient *http.Client

	// scopedClient and scopedCredClient deliver to owner and tenant
	// subscribers: SSRF-guarded even with AllowPrivateNetworks, which is for
	// the app's own integrations.
	scopedClient     *http.Client
	scopedCredClient *http.Client

	authorizeTimeout time.Duration
	// beforeAuthorizeWait, when set, runs just before askAuthorize waits for
	// the hook's answer or its deadline.
	beforeAuthorizeWait func()

	startOnce sync.Once
	stopOnce  sync.Once
	stopCh    chan struct{}
	wg        sync.WaitGroup

	runCtx    context.Context
	runCancel context.CancelFunc

	nowFn func() time.Time

	deliveriesTotal atomic.Uint64
	failuresTotal   atomic.Uint64
}

// New constructs a Manager with defaults applied; it panics on an invalid
// Options.Signature.
func New(s Store, opts Options) *Manager {
	sig := resolveSignatureFormat(opts.Signature)
	if opts.Scoped {
		checkScopedStore(s)
	}
	if opts.AutoPauseAfter > 0 {
		if _, ok := s.(FailureCounter); !ok {
			panic(fmt.Sprintf("webhook: Options.AutoPauseAfter needs a store that counts failures (MemoryStore or SQLStore); got %T", s))
		}
	}
	opts = applyOptionDefaults(opts)
	callerClient := opts.HTTPClient
	opts.HTTPClient = deliveryClient(callerClient, opts.AllowPrivateNetworks)
	sizeLeaseForStore(s, &opts)
	m := &Manager{
		authorizeTimeout: defaultAuthorizeTimeout,
		credClient:       noRedirectClient(opts.HTTPClient),
		sig:              sig,
		store:            s,
		opts:             opts,
		stopCh:           make(chan struct{}),
		nowFn:            time.Now,
	}
	if c, ok := s.(clockedStore); ok {
		c.useClock(func() time.Time { return m.nowFn() })
	}
	m.scopedClient = noRedirectClient(opts.HTTPClient)
	if opts.AllowPrivateNetworks {
		m.scopedClient = noRedirectClient(deliveryClient(callerClient, false))
	}
	m.scopedCredClient = m.scopedClient
	return m
}

func resolveSignatureFormat(f *SignatureFormat) SignatureFormat {
	if f == nil {
		return defaultSignatureFormat
	}
	if err := f.Validate(); err != nil {
		panic(err.Error())
	}
	return *f
}

func applyOptionDefaults(opts Options) Options {
	if opts.MaxAttempts <= 0 {
		opts.MaxAttempts = 6
	}
	if len(opts.Backoff) == 0 {
		opts.Backoff = []time.Duration{
			30 * time.Second,
			1 * time.Minute,
			5 * time.Minute,
			15 * time.Minute,
			1 * time.Hour,
			3 * time.Hour,
		}
	}
	if opts.PollInterval <= 0 {
		opts.PollInterval = 1 * time.Second
	}
	if opts.MaxResponseBodyBytes == 0 {
		opts.MaxResponseBodyBytes = DefaultMaxResponseBodyBytes
	}
	if opts.LeasePeriod <= 0 {
		opts.LeasePeriod = 30 * time.Second
	}
	if opts.Retention < 0 {
		opts.Retention = 0
	}
	if opts.Logger == nil {
		opts.Logger = log.Printf
	}
	if opts.ResponseBodyLimit == 0 {
		opts.ResponseBodyLimit = defaultResponseBodyLimit
	}
	return opts
}

func sizeLeaseForStore(s Store, opts *Options) {
	if _, leased := s.(LeasedStore); !leased {
		return
	}
	if t := opts.HTTPClient.Timeout; t > 0 && opts.LeasePeriod <= t {
		raised := leaseForClientTimeout(t)
		opts.Logger("webhook: LeasePeriod %s is not longer than the HTTP client timeout %s; raised to %s "+
			"so a slow receiver cannot outlive its claim and be sent the delivery twice", opts.LeasePeriod, t, raised)
		opts.LeasePeriod = raised
	}
	if need := leaseForAuthorize(opts.HTTPClient.Timeout, defaultAuthorizeTimeout); opts.AuthorizeScoped != nil && opts.LeasePeriod < need {
		opts.Logger("webhook: LeasePeriod %s cannot hold AuthorizeScoped's %s deadline, a full send and time to claim; raised to %s "+
			"so a slow hook cannot hand the delivery back on every tick", opts.LeasePeriod, defaultAuthorizeTimeout, need)
		opts.LeasePeriod = need
	}
}

// deliveryClient is the caller's client, or the default one, SSRF-guarded
// unless allowPrivate, and refusing redirects when the caller set no policy.
func deliveryClient(c *http.Client, allowPrivate bool) *http.Client {
	if c == nil {
		return &http.Client{
			Timeout:       10 * time.Second,
			CheckRedirect: refuseRedirect,
			Transport:     tracing.Transport(netguard.GuardedTransport(allowPrivate, "webhook")),
		}
	}
	var out *http.Client
	if allowPrivate {
		cp := *c
		out = &cp
	} else {
		out = ssrfGuardClient(c)
	}
	if out.CheckRedirect == nil {
		out.CheckRedirect = refuseRedirect
	}
	return out
}

func noRedirectClient(c *http.Client) *http.Client {
	nr := *c
	nr.CheckRedirect = refuseRedirect
	return &nr
}

func leaseForClientTimeout(timeout time.Duration) time.Duration {
	const maxLease = time.Duration(1<<63 - 1)
	if timeout > maxLease/2 {
		return maxLease
	}
	return 2 * timeout
}

// minAuthorizeSlack is the least time a lease sized for AuthorizeScoped
// sets aside for the claim and the subscriber lookup before the hook runs.
const minAuthorizeSlack = 2 * time.Second

// leaseForAuthorize is the least lease that leaves the hook its full
// deadline and the send its full budget after a claim: deadline + send +
// slack, where send is the client timeout (with none, it keeps half the
// lease, so it equals deadline + slack) and slack is the larger of
// minAuthorizeSlack and a fifth of deadline + timeout.
func leaseForAuthorize(timeout, deadline time.Duration) time.Duration {
	const maxLease = time.Duration(1<<63 - 1)
	timeout = max(timeout, 0)
	if timeout > maxLease/2-deadline {
		return maxLease
	}
	base := deadline + timeout
	hook := deadline + max(minAuthorizeSlack, base/5)
	if timeout == 0 {
		return 2 * hook
	}
	return hook + timeout
}

func (m *Manager) logf(format string, args ...any) {
	if m.opts.Logger != nil {
		m.opts.Logger(format, args...)
		return
	}
	log.Printf(format, args...)
}

// Subscribe registers or replaces a Subscriber, assigning an ID when empty. It
// refuses an internal URL unless AllowPrivateNetworks is set.
func (m *Manager) Subscribe(ctx context.Context, s Subscriber) (Subscriber, error) {
	if err := m.checkSubscriber(s); err != nil {
		return Subscriber{}, refusal{err}
	}
	if s.ID == "" {
		s.ID = newID()
	}
	if s.Created.IsZero() {
		s.Created = m.nowFn()
	}
	if len(s.Events) == 0 {
		s.Events = []string{"*"}
	}
	if s.Paused {
		s.Active = false
	} else if !s.Active {
		s.Active = true
	}
	revision, err := m.addSubscriber(ctx, s)
	if err != nil {
		return Subscriber{}, err
	}
	s.Revision = revision
	return s, nil
}

// revisionAdder is a store that answers the revision a subscriber write
// left stored; MemoryStore and SQLStore are.
type revisionAdder interface {
	addSubscriber(ctx context.Context, s Subscriber) (int64, error)
}

// addSubscriber writes s and answers the revision the store now holds. A
// store that cannot say answers s.Revision+1 after a revisioned write and
// zero after a blind one.
func (m *Manager) addSubscriber(ctx context.Context, s Subscriber) (int64, error) {
	if ra, ok := m.store.(revisionAdder); ok {
		return ra.addSubscriber(ctx, s)
	}
	if err := m.store.AddSubscriber(ctx, s); err != nil {
		return 0, err
	}
	if s.Revision != 0 {
		return s.Revision + 1, nil
	}
	return 0, nil
}

// maxConflictRetries bounds a read-modify-write that loses to another write.
const maxConflictRetries = 3

// RetryOnConflict runs readModifyWrite again, up to a few times, while it
// answers ErrConflict: each run must read the subscriber afresh.
func RetryOnConflict[T any](readModifyWrite func() (T, error)) (T, error) {
	var out T
	var err error
	for range maxConflictRetries {
		if out, err = readModifyWrite(); !errors.Is(err, ErrConflict) {
			return out, err
		}
	}
	return out, err
}

// ErrRefused matches, through errors.Is, every error Subscribe returns for a
// subscriber it will not store (a bad URL, secret, credential, scope or
// event pattern), as opposed to a store failure.
var ErrRefused = errors.New("webhook: subscriber refused")

type refusal struct{ err error }

func (r refusal) Error() string        { return r.err.Error() }
func (r refusal) Unwrap() error        { return r.err }
func (r refusal) Is(target error) bool { return target == ErrRefused }

func (m *Manager) checkSubscriber(s Subscriber) error {
	if !textsafe.Storable(s.Secret) {
		return errors.New("webhook: subscriber Secret must be valid UTF-8 without NUL")
	}
	if !textsafe.Storable(s.ID) {
		return errors.New("webhook: subscriber ID must be valid UTF-8 without NUL")
	}
	if s.Secret == "" {
		return errors.New("webhook: subscriber Secret required")
	}
	if !textsafe.Storable(s.PreviousSecret) {
		return errors.New("webhook: subscriber PreviousSecret must be valid UTF-8 without NUL")
	}
	if s.PreviousSecret != "" && s.PreviousSecretUntil.After(m.nowFn().Add(MaxRotationOverlap)) {
		return errors.New("webhook: subscriber PreviousSecretUntil is further off than MaxRotationOverlap")
	}
	if s.Revision < 0 {
		return errors.New("webhook: subscriber Revision must not be negative")
	}
	if s.ConsecutiveFailures < 0 {
		return errors.New("webhook: subscriber ConsecutiveFailures must not be negative")
	}
	if !textsafe.Storable(s.CreatedBy) {
		return errors.New("webhook: subscriber CreatedBy must be valid UTF-8 without NUL")
	}
	if err := s.Scope().validate(); err != nil {
		return err
	}
	if !s.Scope().IsGlobal() && !m.opts.Scoped {
		return errScopingOff
	}
	if err := s.Auth.validate(); err != nil {
		return err
	}
	if m.plaintextAuth(s) {
		return errPlaintextAuth
	}
	if m.authOnSignatureHeader(s) {
		return errAuthOnSignatureHeader
	}
	if err := validateSubscriberURL(s.URL, m.opts.AllowPrivateNetworks && s.Scope().IsGlobal()); err != nil {
		return err
	}
	for _, p := range s.Events {
		if err := validateEventName(p); err != nil {
			return fmt.Errorf("webhook: event pattern: %w", err)
		}
	}
	return nil
}

// Unsubscribe removes a Subscriber. Missing IDs are not an error.
func (m *Manager) Unsubscribe(ctx context.Context, id string) error {
	if !textsafe.Storable(id) {
		return errors.New("webhook: subscriber ID must be valid UTF-8 without NUL")
	}
	return m.store.DeleteSubscriber(ctx, id)
}

// Subscribers returns every registered Subscriber.
func (m *Manager) Subscribers(ctx context.Context) ([]Subscriber, error) {
	return m.store.ListSubscribers(ctx)
}

// Publish fans the event out to every active matching subscriber, owned by no
// user.
func (m *Manager) Publish(ctx context.Context, event string, payload []byte) (int, error) {
	return m.PublishScoped(ctx, Scope{}, event, payload)
}

// PublishFor is Publish for a payload that belongs to owner; erasing owner
// deletes the deliveries.
func (m *Manager) PublishFor(ctx context.Context, owner, event string, payload []byte) (int, error) {
	return m.PublishScoped(ctx, Scope{Owner: owner}, event, payload)
}

// PublishScoped is Publish for an event about the record of scope ev: it
// reaches the active matching subscribers whose scope admits ev, and each
// delivery belongs to ev.Owner.
func (m *Manager) PublishScoped(ctx context.Context, ev Scope, event string, payload []byte) (int, error) {
	return m.PublishScopedFunc(ctx, ev, event, payload, func(Subscriber) ([]byte, bool) { return payload, true })
}

// PublishScopedFunc is PublishScoped with appPayload for global subscribers
// and, for each owner or tenant subscriber the event reaches, the payload
// scoped returns for it. A nil scoped, a false answer, or a payload that is
// too large or not JSON skips only that subscriber. Every payload is
// settled before the first delivery is queued.
func (m *Manager) PublishScopedFunc(ctx context.Context, ev Scope, event string, appPayload []byte,
	scoped func(Subscriber) ([]byte, bool)) (int, error) {
	if err := ev.validate(); err != nil {
		return 0, err
	}
	if err := validateEventName(event); err != nil {
		return 0, err
	}
	if err := checkPayload(appPayload); err != nil {
		return 0, err
	}
	subs, err := m.subscribersAdmitting(ctx, ev)
	if err != nil {
		return 0, err
	}
	type queuedFor struct {
		sub     Subscriber
		payload []byte
	}
	var plan []queuedFor
	for _, s := range subs {
		if !s.Active {
			continue
		}
		if !matchesAny(event, s.Events) {
			continue
		}
		if !m.authorized(ctx, s, event) {
			continue
		}
		payload := appPayload
		if !s.Scope().IsGlobal() {
			var ok bool
			if scoped == nil {
				continue
			}
			if payload, ok = scoped(s); !ok || checkPayload(payload) != nil {
				continue
			}
		}
		plan = append(plan, queuedFor{s, payload})
	}
	now := m.nowFn()
	queued := 0
	for _, p := range plan {
		s, payload := p.sub, p.payload
		d := Delivery{
			ID:            newID(),
			SubscriberID:  s.ID,
			Event:         event,
			Payload:       cloneBytes(payload),
			Attempts:      0,
			Status:        StatusPending,
			NextAttemptAt: now,
			CreatedAt:     now,
			UpdatedAt:     now,
			Owner:         ev.Owner,
		}
		if err := m.store.AddDelivery(ctx, d); err != nil {
			return queued, err
		}
		queued++
	}
	return queued, nil
}

func checkPayload(payload []byte) error {
	if len(payload) > MaxPayloadBytes {
		return fmt.Errorf("webhook: payload size %d exceeds max %d bytes", len(payload), MaxPayloadBytes)
	}
	if len(payload) > 0 && !json.Valid(payload) {
		return errors.New("webhook: payload is not valid JSON")
	}
	return nil
}

// Start launches the worker goroutine; later calls are no-ops.
func (m *Manager) Start() {
	m.startOnce.Do(func() {
		m.runCtx, m.runCancel = context.WithCancel(context.Background())
		m.wg.Add(1)
		go m.runWorker()
	})
}

// Stop stops the worker, cancels in-flight attempts and waits, or returns
// ctx.Err if ctx ends first.
func (m *Manager) Stop(ctx context.Context) error {
	m.stopOnce.Do(func() {
		close(m.stopCh)
		if m.runCancel != nil {
			m.runCancel()
		}
	})
	done := make(chan struct{})
	go func() {
		m.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (m *Manager) runWorker() {
	defer m.wg.Done()
	t := time.NewTicker(m.opts.PollInterval)
	defer t.Stop()
	for {
		select {
		case <-m.stopCh:
			return
		case <-t.C:
			m.tick(m.runCtx)
		}
	}
}

func (m *Manager) tick(ctx context.Context) {
	defer func() {
		if v := recover(); v != nil {
			m.logf("webhook: store panic in tick (due deliveries stay pending): %s", textsafe.Recovered(v))
		}
	}()
	if ctx == nil {
		ctx = context.Background()
	}
	now := m.nowFn()
	var due []Delivery
	var err error
	if ls, ok := m.store.(LeasedStore); ok {
		due, err = ls.ClaimDueDeliveries(ctx, now, 32, m.opts.LeasePeriod)
	} else {
		due, err = m.store.DueDeliveries(ctx, now, 32)
		for i := range due {
			due[i].Attempts++
			due[i].unclaimedAttempt = true
		}
	}
	if err != nil {
		m.logf("webhook: read due deliveries failed: %v", err)
		return
	}
	for i, d := range due {
		if ctx.Err() != nil {
			if r, ok := m.store.(claimReleaser); ok {
				m.releaseClaims(ctx, r, due[i:])
			}
			return
		}
		if m.leaseTooShort(d) {
			if r, ok := m.store.(claimReleaser); ok {
				m.releaseClaims(ctx, r, due[i:])
				break
			}
		}
		m.attempt(ctx, d)
	}
	m.sweepTerminal(ctx)
}

type claimReleaser interface {
	releaseClaim(ctx context.Context, d Delivery, now time.Time) error
}

func (m *Manager) claimTooShortToSendAuthorized(d Delivery) bool {
	return !d.claimedUntil.IsZero() && m.nowFn().Add(m.authorizedSendBudget()).After(d.claimedUntil)
}

func (m *Manager) leaseTooShort(d Delivery) bool {
	if d.claimedUntil.IsZero() {
		return false
	}
	return m.nowFn().Add(m.sendBudget()).After(d.claimedUntil)
}

// authorizedSendBudget is how much of a claim a send needs left once
// AuthorizeScoped has answered: the full client timeout, or half the lease
// with none.
func (m *Manager) authorizedSendBudget() time.Duration {
	if t := m.opts.HTTPClient.Timeout; t > 0 {
		return t
	}
	return m.opts.LeasePeriod / 2
}

// sendBudget is how much of a claim a send needs left: half the lease, or
// the client timeout when that is shorter.
func (m *Manager) sendBudget() time.Duration {
	need := m.opts.LeasePeriod / 2
	if t := m.opts.HTTPClient.Timeout; t > 0 {
		need = min(t, need)
	}
	return need
}

func (m *Manager) releaseClaims(ctx context.Context, r claimReleaser, ds []Delivery) {
	defer func() {
		if v := recover(); v != nil {
			m.logf("webhook: release of unstarted claims panicked (they are re-claimed when the lease expires): %s", textsafe.Recovered(v))
		}
	}()
	now := m.nowFn()
	settleCtx, cancel := settle.Context(ctx)
	defer cancel()
	for _, d := range ds {
		if err := r.releaseClaim(settleCtx, d, now); err != nil {
			m.logf("webhook: delivery %s: release unstarted claim failed (it is re-claimed when the lease expires): %v", d.ID, err)
		}
	}
}

func (m *Manager) sweepTerminal(ctx context.Context) {
	if m.opts.Retention <= 0 {
		return
	}
	cutoff := m.nowFn().Add(-m.opts.Retention)
	if s, ok := m.store.(RetentionSweeper); ok {
		if _, err := s.ReapTerminalBefore(ctx, cutoff); err != nil {
			m.logf("webhook: retention sweep of terminal deliveries failed (rows retained): %v", err)
		}
	}
	if s, ok := m.opts.InboundStore.(RetentionSweeper); ok {
		if _, err := s.ReapTerminalBefore(ctx, cutoff); err != nil {
			m.logf("webhook: retention sweep of processed envelopes failed (rows retained): %v", err)
		}
	}
}

func (m *Manager) attempt(ctx context.Context, d Delivery) {
	defer func() {
		if v := recover(); v != nil {
			m.logf("webhook: delivery %s: attempt panicked (row stays pending → duplicate delivery): %s", d.ID, textsafe.Recovered(v))
		}
	}()
	if d.Attempts > m.opts.MaxAttempts {
		m.deadLetterExhausted(ctx, d)
		return
	}
	m.deliveriesTotal.Add(1)
	sub, ok := m.lookupAttemptSubscriber(ctx, &d)
	if !ok {
		return
	}
	if !m.authorizeAttempt(ctx, *sub, &d) {
		return
	}
	d.UpdatedAt = m.nowFn()
	req, client, err := m.prepareAttemptRequest(ctx, *sub, d)
	if err != nil {
		m.failuresTotal.Add(1)
		d.Status = StatusFailed
		d.LastError = err.Error()
		d.ResponseStatus, d.ResponseBody = 0, ""
		m.settleFailure(ctx, *sub, &d)
		return
	}
	m.executeAttempt(ctx, *sub, &d, client, req)
}

func (m *Manager) deadLetterExhausted(ctx context.Context, d Delivery) {
	m.deliveriesTotal.Add(1)
	m.failuresTotal.Add(1)
	d.Status = StatusDead
	d.LastError = fmt.Sprintf("attempt budget exhausted: claimed %d times, max %d (a worker died between claim and settle)",
		d.Attempts, m.opts.MaxAttempts)
	d.NextAttemptAt = time.Time{}
	d.UpdatedAt = m.nowFn()
	m.logf("webhook: delivery %s: dead-lettered without sending, %s", d.ID, d.LastError)
	if m.saveDelivery(d) {
		m.recordOutcome(ctx, Subscriber{ID: d.SubscriberID}, d.Event, true)
	}
}

func (m *Manager) lookupAttemptSubscriber(ctx context.Context, d *Delivery) (*Subscriber, bool) {
	sub, err := m.store.GetSubscriber(ctx, d.SubscriberID)
	if err != nil && ctx.Err() != nil {
		m.refundShutdown(ctx, *d)
		return nil, false
	}
	if err != nil {
		m.failuresTotal.Add(1)
		d.Status = StatusFailed
		d.LastError = fmt.Sprintf("subscriber lookup failed: %v", err)
		m.schedule(d)
		m.saveDelivery(*d)
		return nil, false
	}
	if sub == nil || !sub.Active {
		m.failuresTotal.Add(1)
		d.Status = StatusDead
		d.LastError = "subscriber gone or inactive"
		d.UpdatedAt = m.nowFn()
		m.saveDelivery(*d)
		return nil, false
	}
	return sub, true
}

func (m *Manager) authorizeAttempt(ctx context.Context, sub Subscriber, d *Delivery) bool {
	if !m.asksAuthorization(sub) {
		return true
	}
	budget := m.authorizeBudget(*d)
	if budget <= 0 {
		m.refundShutdown(ctx, *d)
		return false
	}
	allowed, answered := m.askAuthorize(ctx, sub, d.Event, budget)
	if !answered && ctx.Err() == nil {
		if budget < m.authorizeTimeout {
			m.logf("webhook: delivery %s: AuthorizeScoped did not answer within the %s its claim could spare; handed back", d.ID, budget)
			m.refundShutdown(ctx, *d)
			return false
		}
		m.logf("webhook: AuthorizeScoped did not answer within %s (subscriber %s refused)", budget, sub.ID)
	}
	if ctx.Err() != nil || m.claimTooShortToSendAuthorized(*d) {
		m.refundShutdown(ctx, *d)
		return false
	}
	if !allowed {
		m.failuresTotal.Add(1)
		d.Status = StatusDead
		d.LastError = "subscriber no longer authorized"
		d.NextAttemptAt = time.Time{}
		d.UpdatedAt = m.nowFn()
		m.saveDelivery(*d)
		return false
	}
	return true
}

func (m *Manager) prepareAttemptRequest(ctx context.Context, sub Subscriber, d Delivery) (*http.Request, *http.Client, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, sub.URL, bytes.NewReader(d.Payload))
	if err != nil {
		return nil, nil, errors.New(transportError(err, sub.Auth))
	}
	now := m.nowFn()
	ts := now.Unix()
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "GoFastr-Webhook/1")
	primary, next := m.signingSecrets(sub, now)
	m.sig.setHeaders(req.Header, primary, ts, d.Event, d.ID, d.Payload)
	if next != "" {
		req.Header.Set(m.sig.NextHeader, m.sig.Sign(next, ts, d.Event, d.ID, d.Payload))
	}
	client, credClient := m.opts.HTTPClient, m.credentialClient()
	if !sub.Scope().IsGlobal() {
		client, credClient = m.scopedClient, m.scopedCredClient
	}
	if m.plaintextAuth(sub) {
		return nil, nil, errPlaintextAuth
	}
	if m.authOnSignatureHeader(sub) {
		return nil, nil, errAuthOnSignatureHeader
	}
	if sub.Auth.Kind != AuthNone {
		sub.Auth.apply(req)
		client = credClient
	}
	return req, client, nil
}

func (m *Manager) executeAttempt(ctx context.Context, sub Subscriber, d *Delivery, client *http.Client, req *http.Request) {
	resp, err := client.Do(req)
	if err != nil && ctx.Err() != nil {
		m.refundShutdown(ctx, *d)
		return
	}
	if err != nil {
		m.failuresTotal.Add(1)
		d.Status = StatusFailed
		d.LastError = transportError(err, sub.Auth)
		d.ResponseStatus, d.ResponseBody = 0, ""
		m.settleFailure(ctx, sub, d)
		return
	}
	d.ResponseStatus = resp.StatusCode
	d.ResponseBody = m.readResponse(resp.Body, sub.Auth)
	_ = resp.Body.Close()

	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		d.Status = StatusSuccess
		d.LastError = ""
		d.NextAttemptAt = time.Time{}
		if m.saveDelivery(*d) {
			m.recordOutcome(ctx, sub, d.Event, false)
		}
		return
	}
	d.Status = StatusFailed
	m.failuresTotal.Add(1)
	d.LastError = fmt.Sprintf("http %d", resp.StatusCode)
	m.settleFailure(ctx, sub, d)
}

// settleFailure schedules a failed attempt's retry, or dead-letters it, and
// counts a dead delivery toward the subscriber's auto-pause once its dead
// write lands.
func (m *Manager) settleFailure(ctx context.Context, sub Subscriber, d *Delivery) {
	m.schedule(d)
	if m.saveDelivery(*d) && d.Status == StatusDead {
		m.recordOutcome(ctx, sub, d.Event, true)
	}
}

var errPlaintextAuth = errors.New("webhook: Subscriber.Auth needs an https:// URL; set Options.AllowPlaintextAuth for a trusted plain-HTTP receiver")

func (m *Manager) plaintextAuth(sub Subscriber) bool {
	if sub.Auth.Kind == AuthNone || m.opts.AllowPlaintextAuth {
		return false
	}
	u, err := url.Parse(sub.URL)
	return err != nil || !strings.EqualFold(u.Scheme, "https")
}

var errAuthOnSignatureHeader = errors.New("webhook: Subscriber.Auth header is one the signature format writes")

func (m *Manager) authOnSignatureHeader(sub Subscriber) bool {
	if sub.Auth.Kind == AuthNone {
		return false
	}
	return slices.Contains(m.sig.headers(), http.CanonicalHeaderKey(sub.Auth.headerName()))
}

const defaultResponseBodyLimit = 1024

func refuseRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

func (m *Manager) credentialClient() *http.Client {
	if m.credClient != nil {
		return m.credClient
	}
	if m.opts.HTTPClient == nil {
		return &http.Client{Timeout: 10 * time.Second, CheckRedirect: refuseRedirect}
	}
	c := *m.opts.HTTPClient
	c.CheckRedirect = refuseRedirect
	return &c
}

func (m *Manager) readResponse(body io.Reader, auth Auth) string {
	total := m.opts.MaxResponseBodyBytes
	if total > 0 {
		body = io.LimitReader(body, total)
	}
	keep := m.opts.ResponseBodyLimit
	if total > 0 && keep > total {
		keep = total
	}
	var kept string
	if keep > 0 {
		buf, _ := io.ReadAll(io.LimitReader(body, keep+int64(auth.longestSecret())))
		kept = auth.redactHead(string(buf), int(keep))
		if int64(len(buf)) > keep && int64(len(kept)) > keep {
			kept = kept[:keep]
		}
		kept = textsafe.ScrubControlBytes(strings.ToValidUTF8(kept, "\uFFFD"))
	}
	if total != 0 {
		_, _ = io.Copy(io.Discard, body)
	}
	return kept
}

func (m *Manager) refundShutdown(ctx context.Context, d Delivery) {
	if d.unclaimedAttempt {
		return
	}
	if r, ok := m.store.(claimReleaser); ok {
		m.releaseClaims(ctx, r, []Delivery{d})
	}
}

// saveDelivery persists d's state and reports whether the write landed; a
// failed write is logged, and a write fenced as stale did not land.
func (m *Manager) saveDelivery(d Delivery) (applied bool) {
	defer func() {
		if v := recover(); v != nil {
			applied = false
			m.logf("webhook: delivery %s: persist %s state panicked (row may be stale → duplicate delivery): %s", d.ID, d.Status, textsafe.Recovered(v))
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), settle.Timeout)
	defer cancel()
	var err error
	if fc, ok := m.store.(FailureCounter); ok && m.opts.AutoPauseAfter > 0 {
		applied, err = fc.UpdateDeliveryApplied(ctx, d)
	} else {
		err = m.store.UpdateDelivery(ctx, d)
		applied = err == nil
	}
	if err != nil {
		m.logf("webhook: delivery %s: persist %s state failed (row may be stale → duplicate delivery): %v", d.ID, d.Status, err)
		return false
	}
	return applied
}

func (m *Manager) schedule(d *Delivery) {
	if d.Attempts >= m.opts.MaxAttempts {
		d.Status = StatusDead
		d.NextAttemptAt = time.Time{}
		return
	}
	wait := backoff.At(m.opts.Backoff, d.Attempts)
	d.NextAttemptAt = m.nowFn().Add(wait)
	d.Status = StatusPending
}

// DeliveriesTotal returns the number of delivery attempts the worker has
// processed.
func (m *Manager) DeliveriesTotal() uint64 {
	return m.deliveriesTotal.Load()
}

// FailuresTotal returns the number of attempts that did not succeed, never
// more than DeliveriesTotal.
func (m *Manager) FailuresTotal() uint64 {
	return m.failuresTotal.Load()
}

// MetricsCollector returns a Prometheus text collector for the delivery
// counters.
func (m *Manager) MetricsCollector() func(w io.Writer) {
	return func(w io.Writer) {
		fmt.Fprintf(w, "# HELP webhook_deliveries_total Total webhook delivery attempts.\n")
		fmt.Fprintf(w, "# TYPE webhook_deliveries_total counter\n")
		fmt.Fprintf(w, "webhook_deliveries_total %d\n", m.deliveriesTotal.Load())
		fmt.Fprintf(w, "# HELP webhook_failures_total Webhook delivery attempts that did not succeed (transport error, non-2xx, dead-lettered).\n")
		fmt.Fprintf(w, "# TYPE webhook_failures_total counter\n")
		fmt.Fprintf(w, "webhook_failures_total %d\n", m.failuresTotal.Load())
	}
}

func matchesAny(event string, patterns []string) bool {
	for _, p := range patterns {
		if matchOne(event, p) {
			return true
		}
	}
	return false
}

func matchOne(event, pattern string) bool {
	if pattern == "*" || pattern == "**" || pattern == event {
		return true
	}
	return matchSegments(strings.Split(event, "."), strings.Split(pattern, "."))
}

func matchSegments(event, pattern []string) bool {
	if len(pattern) == 0 {
		return len(event) == 0
	}
	if pattern[0] == "**" {
		if len(event) == 0 {
			return false
		}
		for i := 1; i <= len(event); i++ {
			if matchSegments(event[i:], pattern[1:]) {
				return true
			}
		}
		return false
	}
	if len(event) == 0 {
		return false
	}
	if pattern[0] != "*" && pattern[0] != event[0] {
		return false
	}
	return matchSegments(event[1:], pattern[1:])
}

func cloneBytes(b []byte) []byte {
	cp := make([]byte, len(b))
	copy(cp, b)
	return cp
}

func newID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(fmt.Sprintf("webhook: crypto/rand failed: %v", err))
	}
	return hex.EncodeToString(b[:])
}

// CheckDeployShape asks the manager's delivery store and inbound store.
func (m *Manager) CheckDeployShape(shape deploy.Shape) []deploy.Finding {
	return append(deploy.Ask(m.store, shape), deploy.Ask(m.opts.InboundStore, shape)...)
}
