// Package ratelimit is a per-key sliding-window rate limiter with lockout: [NewLimiter], [Limiter.AllowContext], [Limiter.Middleware].
package ratelimit

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/DonaldMurillo/gofastr/core/deploy"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/internal/clientip"
	"github.com/DonaldMurillo/gofastr/internal/expiryheap"
)

// NamespaceScope escapes "%" and "|" in a Store scope so the scope/key boundary stays unambiguous.
func NamespaceScope(scope string) string {
	return strings.NewReplacer("%", "%25", "|", "%7C").Replace(scope)
}

// Config admits MaxAttempts requests per key within Window, then refuses the key for BlockDuration
// (defaults 10, 15m, 30m). Store shares it across replicas under Scope; TrustForwardedFor keys on X-Forwarded-For from TrustedProxies.
type Config struct {
	MaxAttempts       int
	Window            time.Duration
	BlockDuration     time.Duration
	TrustForwardedFor bool
	TrustedProxies    []string
	Store             Store
	Scope             string

	// DevMode admits every attempt without touching either backend; never set it in production.
	DevMode bool
}

// Store is a shared attempt ledger for a Limiter (battery/auth.SQLRateLimitStore is one); Allow must
// decide atomically per namespaced key so a concurrent burst admits at most MaxAttempts.
type Store interface {
	Allow(ctx context.Context, key string, cfg Config) (allowed bool, retryAfter time.Duration, err error)
}

const (
	maxKeys   = 100_000
	numShards = 64
)

const storeErrRetryAfter = 30 * time.Second

// Limiter is a sliding-window rate limiter keyed by an arbitrary string; construct one with NewLimiter.
type Limiter struct {
	cfg       Config
	proxies   clientip.Proxies
	shards    [numShards]rlShard
	totalKeys atomic.Int64
	lastSweep atomic.Int64
	blockSeq  atomic.Uint64
}

type rlShard struct {
	mu     sync.Mutex
	states map[string]*rlState
	heap   expiryheap.Heap[*rlState]
}

type rlState struct {
	key          string
	attempts     []time.Time
	blockedUntil time.Time
	blockOrder   uint64
	deadline     time.Time
	heapSlot     int
}

func (s *rlState) Deadline() time.Time { return s.deadline }
func (s *rlState) Slot() *int          { return &s.heapSlot }

func (s *rlState) expireBlock(now time.Time) {
	if !s.blockedUntil.IsZero() && !now.Before(s.blockedUntil) {
		s.blockedUntil = time.Time{}
		s.attempts = s.attempts[:0]
		s.blockOrder = 0
	}
}

func stateDeadline(st *rlState, window time.Duration) time.Time {
	if !st.blockedUntil.IsZero() {
		return st.blockedUntil
	}
	var latest time.Time
	for _, t := range st.attempts {
		if t.After(latest) {
			latest = t
		}
	}
	if latest.IsZero() {
		return time.Time{}
	}
	return latest.Add(window)
}

func shardIndex(key string) uint {
	const (
		offset64 = 14695981039346656037
		prime64  = 1099511628211
	)
	var h uint64 = offset64
	for i := 0; i < len(key); i++ {
		h ^= uint64(key[i])
		h *= prime64
	}
	return uint(h & (numShards - 1))
}

// NewLimiter constructs a Limiter, filling zero Config fields with their defaults.
func NewLimiter(cfg Config) *Limiter {
	if cfg.MaxAttempts <= 0 {
		cfg.MaxAttempts = 10
	}
	if cfg.Window <= 0 {
		cfg.Window = 15 * time.Minute
	}
	if cfg.BlockDuration <= 0 {
		cfg.BlockDuration = 30 * time.Minute
	}
	rl := &Limiter{
		cfg:     cfg,
		proxies: clientip.MustParseProxies("ratelimit: Config.TrustedProxies", cfg.TrustedProxies),
	}
	rl.lastSweep.Store(time.Now().UnixNano())
	for i := range rl.shards {
		rl.shards[i] = rlShard{
			states: make(map[string]*rlState),
		}
	}
	return rl
}

// Allow is AllowContext with a background context.
func (rl *Limiter) Allow(key string) (allowed bool, retryAfter time.Duration) {
	return rl.AllowContext(context.Background(), key)
}

const maxKeyLen = 256

func foldKey(key string) string {
	if len(key) <= maxKeyLen && textsafe.Storable(key) && !strings.HasPrefix(key, "sha256:") {
		return key
	}
	sum := sha256.Sum256([]byte(key))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// StoreKey is the key a Limiter over a Store hands it for key: the scope, a
// "|", then the key as written, or its sha256 once the key is too long or
// cannot be stored. Whatever erases a store's rows by key names this.
func StoreKey(scope, key string) string {
	return scopedKey(scope, foldKey(key))
}

func scopedKey(scope, key string) string {
	return NamespaceScope(scope) + "|" + key
}

// AllowContext records an attempt for key and reports whether it is allowed and, if not, how long to wait.
func (rl *Limiter) AllowContext(ctx context.Context, key string) (allowed bool, retryAfter time.Duration) {
	allowed, retryAfter, err := rl.Admit(ctx, key)
	if err != nil {
		slog.Default().Warn("ratelimit: shared store error: failing closed",
			"scope", rl.cfg.Scope, "err", err)
	}
	return allowed, retryAfter
}

// Admit is AllowContext that also returns the shared store's error; a store error still denies.
func (rl *Limiter) Admit(ctx context.Context, key string) (allowed bool, retryAfter time.Duration, err error) {
	if rl.cfg.DevMode {
		return true, 0, nil
	}
	key = foldKey(key)
	if rl.cfg.Store != nil {
		ok, retry, err := rl.cfg.Store.Allow(ctx, scopedKey(rl.cfg.Scope, key), rl.cfg)
		if err != nil {
			return false, storeErrRetryAfter, err
		}
		return ok, retry, nil
	}

	now := time.Now()
	rl.sweepIfDue(now)
	return rl.admitShard(&rl.shards[shardIndex(key)], key, now)
}

func (rl *Limiter) sweepIfDue(now time.Time) {
	nowNano := now.UnixNano()
	prev := rl.lastSweep.Load()
	if nowNano-prev < int64(rl.cfg.Window) {
		return
	}
	if !rl.lastSweep.CompareAndSwap(prev, nowNano) {
		return
	}
	rl.drainAllShards(now)
}

func (rl *Limiter) drainAllShards(now time.Time) {
	for i := range rl.shards {
		s := &rl.shards[i]
		s.mu.Lock()
		removed := s.drainExpiredLocked(now)
		s.mu.Unlock()
		if removed > 0 {
			rl.totalKeys.Add(-int64(removed))
		}
	}
}

func (rl *Limiter) lockAllShards() {
	for i := range rl.shards {
		rl.shards[i].mu.Lock()
	}
}

func (rl *Limiter) unlockAllShards() {
	for i := len(rl.shards) - 1; i >= 0; i-- {
		rl.shards[i].mu.Unlock()
	}
}

func (rl *Limiter) admitShard(s *rlShard, key string, now time.Time) (bool, time.Duration, error) {
	if rl.totalKeys.Load() >= maxKeys {
		rl.evictGlobal(now)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	state, ok := s.states[key]
	if !ok {
		state = &rlState{key: key, heapSlot: -1}
		s.states[key] = state
		rl.totalKeys.Add(1)
	}

	state.expireBlock(now)
	if !state.blockedUntil.IsZero() {
		return false, state.blockedUntil.Sub(now), nil
	}

	cutoff := now.Add(-rl.cfg.Window)
	valid := state.attempts[:0]
	for _, t := range state.attempts {
		if t.After(cutoff) {
			valid = append(valid, t)
		}
	}
	state.attempts = valid

	if len(state.attempts) >= rl.cfg.MaxAttempts {
		state.blockedUntil = now.Add(rl.cfg.BlockDuration)
		state.blockOrder = rl.blockSeq.Add(1)
		s.trackDeadlineLocked(state, state.blockedUntil)
		return false, rl.cfg.BlockDuration, nil
	}

	state.attempts = append(state.attempts, now)
	s.trackDeadlineLocked(state, now.Add(rl.cfg.Window))
	return true, 0, nil
}

func (s *rlShard) trackDeadlineLocked(st *rlState, deadline time.Time) {
	st.deadline = deadline
	if st.heapSlot < 0 {
		s.heap.Push(st)
		return
	}
	s.heap.Fix(st)
}

func (s *rlShard) drainExpiredLocked(now time.Time) int {
	removed := 0
	s.heap.Drain(func(st *rlState) bool {
		return !st.deadline.After(now)
	}, func(st *rlState) {
		delete(s.states, st.key)
		removed++
	})
	return removed
}

func (rl *Limiter) evictGlobal(now time.Time) {
	rl.drainAllShards(now)
	if rl.totalKeys.Load() < maxKeys {
		return
	}
	rl.lockAllShards()
	defer rl.unlockAllShards()
	rl.evictAllLocked(now)
}

func (rl *Limiter) evictAllLocked(now time.Time) {
	total := 0
	for i := range rl.shards {
		s := &rl.shards[i]
		if removed := s.drainExpiredLocked(now); removed > 0 {
			rl.totalKeys.Add(-int64(removed))
		}
		total += len(s.states)
	}
	if total < maxKeys {
		return
	}
	lowWater := maxKeys * 9 / 10
	pending := make([]*rlState, 0, total)
	for i := range rl.shards {
		for _, st := range rl.shards[i].states {
			pending = append(pending, st)
		}
	}
	sort.Slice(pending, func(i, j int) bool {
		return shedBefore(pending[i], pending[j])
	})
	removed := 0
	for i := 0; i < len(pending) && total-removed > lowWater; i++ {
		st := pending[i]
		s := &rl.shards[shardIndex(st.key)]
		s.heap.Remove(st)
		delete(s.states, st.key)
		removed++
	}
	if removed > 0 {
		rl.totalKeys.Add(-int64(removed))
	}
}

func shedBefore(a, b *rlState) bool {
	aBlocked, bBlocked := !a.blockedUntil.IsZero(), !b.blockedUntil.IsZero()
	if aBlocked != bBlocked {
		return !aBlocked
	}
	if !aBlocked {
		return false
	}
	if !a.blockedUntil.Equal(b.blockedUntil) {
		return a.blockedUntil.After(b.blockedUntil)
	}
	return a.blockOrder > b.blockOrder
}

// Middleware rate-limits by ClientKey, answering a blocked request 429 with Retry-After.
func (rl *Limiter) Middleware() func(http.Handler) http.Handler {
	return rl.MiddlewareByKey(rl.ClientKey)
}

// MiddlewareByKey is Middleware keyed by keyFunc; a nil keyFunc means ClientKey.
func (rl *Limiter) MiddlewareByKey(keyFunc func(*http.Request) string) func(http.Handler) http.Handler {
	if keyFunc == nil {
		keyFunc = rl.ClientKey
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			allowed, retry := rl.AllowContext(r.Context(), keyFunc(r))
			if !allowed {
				w.Header().Set("Retry-After", RetryAfterSeconds(retry))
				i18n.HTTPError(w, r, http.StatusTooManyRequests, reasonRateLimited)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// RetryAfterSeconds formats a wait as whole seconds rounded up, "0" for a non-positive one.
func RetryAfterSeconds(d time.Duration) string {
	if d <= 0 {
		return "0"
	}
	secs := d / time.Second
	if d%time.Second > 0 {
		secs++
	}
	return strconv.FormatInt(int64(secs), 10)
}

// ClientIP returns the peer address, or the rightmost untrusted X-Forwarded-For hop for a trusted proxy.
func ClientIP(r *http.Request) string {
	proxies := clientip.TrustedFrom(r.Context())
	return clientIPFor(r, !proxies.Empty(), proxies)
}

// ClientIP is the package ClientIP under this limiter's TrustForwardedFor and TrustedProxies.
func (rl *Limiter) ClientIP(r *http.Request) string {
	return clientIPFor(r, rl.cfg.TrustForwardedFor, rl.proxies)
}

// ClientKey is the per-client rate-limit key: IPKey of ClientIP.
func (rl *Limiter) ClientKey(r *http.Request) string {
	return IPKey(rl.ClientIP(r))
}

// IPKey is a client address as a rate-limit key: IPv4 as is, IPv6 as its /64, anything else unchanged.
func IPKey(addr string) string {
	return clientip.RateKey(addr)
}

func clientIPFor(r *http.Request, trustXFF bool, proxies clientip.Proxies) string {
	peer := r.RemoteAddr
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		peer = host
	}
	if !trustXFF {
		return peer
	}
	if !proxies.Empty() && !proxies.ContainsAddr(peer) {
		return peer
	}
	if ip, ok := clientip.Forwarded(r.Header, proxies); ok {
		return ip.String()
	}
	return peer
}

// Scope returns the limiter's Config.Scope.
func (rl *Limiter) Scope() string { return rl.cfg.Scope }

// Shared reports whether the limiter counts in a shared Store (or admits all in DevMode).
func (rl *Limiter) Shared() bool { return rl.cfg.Store != nil || rl.cfg.DevMode }

// CheckDeployShape warns when the limiter counts only in local process memory.
func (rl *Limiter) CheckDeployShape(shape deploy.Shape) []deploy.Finding {
	if rl.Shared() {
		return nil
	}
	name := "A rate limiter"
	if rl.cfg.Scope != "" {
		name = "The " + rl.cfg.Scope + " rate limiter"
	}
	var out []deploy.Finding
	if shape.Replicated() {
		out = append(out, deploy.Finding{
			Problem: fmt.Sprintf("%s counts attempts in memory, so each of the %d replicas admits the full budget.", name, shape.Replicas),
			Fix:     "Set its Config.Store to a shared store (battery/auth.NewSQLRateLimitStore).",
		})
	}
	if shape.ScaleToZero {
		out = append(out, deploy.Finding{
			Problem: name + " counts attempts in memory and forgets them each time the host stops the idle app.",
			Fix:     "Set its Config.Store to a shared store (battery/auth.NewSQLRateLimitStore).",
		})
	}
	return out
}
