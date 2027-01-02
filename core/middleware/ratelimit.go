package middleware

import (
	"cmp"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/internal/clientip"
	"github.com/DonaldMurillo/gofastr/internal/expiryheap"
)

// RateLimitConfig controls the in-memory token-bucket rate limiter.
type RateLimitConfig struct {
	KeyFunc              func(*http.Request) string
	Capacity             int
	RefillEvery          time.Duration
	RefillBy, StatusCode int
	// Message is the refusal body; zero means "rate limit exceeded" (error.rate_limited).
	Message i18n.Phrase

	// TrustProxyHeaders keys on X-Forwarded-For (read from the right) or X-Real-IP, only when the TCP peer is in TrustedProxies.
	TrustProxyHeaders bool
	// TrustedProxies lists the peer IPs or CIDRs whose forwarding headers are trusted; empty trusts none.
	TrustedProxies []string
	// OmitBudgetHeaders drops the RateLimit-Limit, -Remaining and -Reset headers; Retry-After on a refusal stays.
	OmitBudgetHeaders bool
	// MaxKeys caps the buckets held at once, shedding the fullest first; zero means 100_000.
	MaxKeys int
}

// RateLimit returns middleware that enforces a per-key token bucket, keyed by default on the peer address with an IPv6 peer collapsed to its /64.
func RateLimit(cfg RateLimitConfig) Middleware {
	normalizeRateLimitConfig(&cfg)
	buckets := newBucketStoreCapped(cfg.Capacity, cfg.RefillEvery, cfg.RefillBy, cfg.MaxKeys)
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			allowed, retryAfter, remaining, resetAfter := buckets.take(cfg.KeyFunc(r))
			if !cfg.OmitBudgetHeaders {
				w.Header().Set("RateLimit-Limit", strconv.Itoa(cfg.Capacity))
				w.Header().Set("RateLimit-Remaining", strconv.Itoa(remaining))
				w.Header().Set("RateLimit-Reset", strconv.Itoa(ceilSeconds(resetAfter)))
			}
			if !allowed {
				if retryAfter > 0 {
					w.Header().Set("Retry-After", strconv.Itoa(ceilSeconds(retryAfter)))
				}
				i18n.HTTPError(w, r, cfg.StatusCode, cfg.Message)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func positiveOr[T ~int | ~int64](v, def T) T {
	if v <= 0 {
		return def
	}
	return v
}

func normalizeRateLimitConfig(cfg *RateLimitConfig) {
	cfg.Capacity = positiveOr(cfg.Capacity, 60)
	cfg.RefillEvery = positiveOr(cfg.RefillEvery, time.Minute)
	cfg.RefillBy = positiveOr(cfg.RefillBy, cfg.Capacity)
	proxies := clientip.MustParseProxies("middleware: RateLimitConfig.TrustedProxies", cfg.TrustedProxies)
	if cfg.KeyFunc == nil {
		if cfg.TrustProxyHeaders {
			cfg.KeyFunc = func(r *http.Request) string { return clientip.RateKey(proxyAwareClient(r, proxies)) }
		} else {
			cfg.KeyFunc = defaultRateLimitKey
		}
	}
	cfg.StatusCode = cmp.Or(cfg.StatusCode, http.StatusTooManyRequests)
	if cfg.Message.IsZero() {
		cfg.Message = reasonRateLimited
	}
}

const (
	defaultRateLimitMaxKeys = 100_000
	rateLimitShards         = 64
	rateLimitMinShardedCap  = rateLimitShards * 8
)

type (
	bucketStore struct {
		capacity, refill, maxKeys int
		rate                      time.Duration
		shards                    []bucketShard
	}
	bucketShard struct {
		mu        sync.Mutex
		maxKeys   int
		insertOps uint64
		buckets   map[string]*bucket
		expiries  expiryheap.Heap[*bucket]
	}
	bucket struct {
		key       string
		tokens    int
		lastSeen  time.Time
		fullAt    time.Time
		heapIndex int
	}
)

func (b *bucket) Deadline() time.Time { return b.fullAt }
func (b *bucket) Slot() *int          { return &b.heapIndex }

func newBucketStore(capacity int, rate time.Duration, refill int) *bucketStore {
	return newBucketStoreCapped(capacity, rate, refill, 0)
}

func newBucketStoreCapped(capacity int, rate time.Duration, refill, maxKeys int) *bucketStore {
	capKeys := positiveOr(maxKeys, defaultRateLimitMaxKeys)
	nShards := 1
	if capKeys >= rateLimitMinShardedCap {
		nShards = rateLimitShards
	}
	shards := make([]bucketShard, nShards)
	base, rem := capKeys/nShards, capKeys%nShards
	for i := range shards {
		limit := base
		if i < rem {
			limit++
		}
		shards[i] = bucketShard{
			maxKeys: limit,
			buckets: make(map[string]*bucket),
		}
	}
	return &bucketStore{
		capacity: capacity,
		rate:     rate,
		refill:   refill,
		maxKeys:  capKeys,
		shards:   shards,
	}
}

func fnv64aString(s string) uint64 {
	const (
		offset64 = 14695981039346656037
		prime64  = 1099511628211
	)
	var h uint64 = offset64
	for i := 0; i < len(s); i++ {
		h ^= uint64(s[i])
		h *= prime64
	}
	return h
}

func (s *bucketStore) shardFor(key string) *bucketShard {
	if len(s.shards) == 1 {
		return &s.shards[0]
	}
	return &s.shards[fnv64aString(key)&(rateLimitShards-1)]
}

func (s *bucketStore) fullAt(remaining int, lastSeen time.Time) time.Time {
	deficit := s.capacity - remaining
	if deficit <= 0 {
		return lastSeen
	}
	return lastSeen.Add(time.Duration((deficit+s.refill-1)/s.refill) * s.rate)
}

func (s *bucketStore) refillBucket(b *bucket, now time.Time) bool {
	if elapsed := now.Sub(b.lastSeen); elapsed > 0 {
		if ticks := int(elapsed / s.rate); ticks > 0 {
			b.tokens += ticks * s.refill
			b.lastSeen = b.lastSeen.Add(time.Duration(ticks) * s.rate)
			if b.tokens >= s.capacity {
				b.tokens, b.lastSeen = s.capacity, now
			}
			return true
		}
	}
	return false
}

func (s *bucketStore) take(key string) (bool, time.Duration, int, time.Duration) {
	now := time.Now()
	sh := s.shardFor(key)
	sh.mu.Lock()
	defer sh.mu.Unlock()
	b, ok := sh.buckets[key]
	if !ok {
		rem := s.capacity - 1
		b = &bucket{
			key:       key,
			tokens:    rem,
			lastSeen:  now,
			fullAt:    s.fullAt(rem, now),
			heapIndex: -1,
		}
		sh.buckets[key] = b
		sh.expiries.Push(b)
		sh.insertOps++
		if sh.insertOps&63 == 0 {
			s.reapShardLocked(sh, now)
		}
		if len(sh.buckets) > sh.maxKeys {
			s.evictShardLocked(sh, now)
		}
		return true, 0, rem, s.timeToFull(rem, now, now)
	}
	refilled := s.refillBucket(b, now)
	if b.tokens <= 0 {
		if refilled {
			b.fullAt = s.fullAt(b.tokens, b.lastSeen)
			sh.expiries.Fix(b)
		}
		return false, max(s.rate-now.Sub(b.lastSeen), time.Second), 0, s.timeToFull(0, b.lastSeen, now)
	}
	b.tokens--
	b.fullAt = s.fullAt(b.tokens, b.lastSeen)
	sh.expiries.Fix(b)
	return true, 0, b.tokens, s.timeToFull(b.tokens, b.lastSeen, now)
}

func (s *bucketStore) timeToFull(remaining int, lastSeen, now time.Time) time.Duration {
	deficit := s.capacity - remaining
	if deficit <= 0 {
		return 0
	}
	return max(lastSeen.Add(time.Duration((deficit+s.refill-1)/s.refill)*s.rate).Sub(now), 0)
}

func (s *bucketStore) tokensAt(b *bucket, now time.Time) int {
	elapsed := now.Sub(b.lastSeen)
	if elapsed <= 0 || s.rate <= 0 {
		return b.tokens
	}
	if ticks := int64(elapsed / s.rate); ticks >= int64(s.capacity) {
		return s.capacity
	} else {
		return min(b.tokens+int(ticks)*s.refill, s.capacity)
	}
}

func ceilSeconds(d time.Duration) int {
	if d <= 0 {
		return 0
	}
	secs := int(d / time.Second)
	if d%time.Second > 0 {
		secs++
	}
	return secs
}

func (s *bucketStore) reapShardLocked(sh *bucketShard, now time.Time) {
	sh.expiries.Drain(
		func(b *bucket) bool { return !b.fullAt.After(now) },
		func(b *bucket) { delete(sh.buckets, b.key) },
	)
}

func (s *bucketStore) evictShardLocked(sh *bucketShard, now time.Time) {
	type owingBucket struct {
		b      *bucket
		tokens int
		owing  time.Duration
	}
	pending := make([]owingBucket, 0, len(sh.buckets))
	for _, b := range sh.buckets {
		pending = append(pending, owingBucket{b, s.tokensAt(b, now), s.timeToFull(b.tokens, b.lastSeen, now)})
	}
	shedToLowWater(pending, func(a, b owingBucket) int {
		return cmp.Or(cmp.Compare(b.tokens, a.tokens), cmp.Compare(a.owing, b.owing))
	}, sh.maxKeys, func() int { return len(sh.buckets) }, func(ob owingBucket) {
		sh.expiries.Remove(ob.b)
		delete(sh.buckets, ob.b.key)
	})
}

func (s *bucketStore) len() int {
	total := 0
	for i := range s.shards {
		sh := &s.shards[i]
		sh.mu.Lock()
		total += len(sh.buckets)
		sh.mu.Unlock()
	}
	return total
}

func (s *bucketStore) hasBucket(key string) bool {
	sh := s.shardFor(key)
	sh.mu.Lock()
	_, ok := sh.buckets[key]
	sh.mu.Unlock()
	return ok
}

func (s *bucketStore) mutateBucket(key string, fn func(*bucket)) {
	sh := s.shardFor(key)
	sh.mu.Lock()
	if b, ok := sh.buckets[key]; ok {
		fn(b)
		b.fullAt = s.fullAt(b.tokens, b.lastSeen)
		sh.expiries.Fix(b)
	}
	sh.mu.Unlock()
}

func defaultRateLimitKey(r *http.Request) string { return clientip.RateKey(stripPort(r.RemoteAddr)) }

func proxyAwareClient(r *http.Request, trusted clientip.Proxies) string {
	peer := stripPort(r.RemoteAddr)
	if trusted.Empty() || !trusted.ContainsAddr(peer) {
		return peer
	}
	if r.Header.Get("X-Forwarded-For") != "" {
		if ip, ok := clientip.Forwarded(r.Header, trusted); ok && isTrustablePublicIP(ip) {
			return ip.String()
		}
		return peer
	}
	if xri := r.Header.Get("X-Real-IP"); xri != "" {
		if ip := clientip.ParseHop(xri); isTrustablePublicIP(ip) {
			return ip.String()
		}
	}
	return peer
}

func isTrustablePublicIP(ip net.IP) bool {
	return ip != nil && !ip.IsLoopback() && !ip.IsLinkLocalUnicast() && !ip.IsLinkLocalMulticast() &&
		!ip.IsPrivate() && !ip.IsUnspecified() && !ip.IsMulticast()
}

func stripPort(addr string) string {
	if host, _, err := net.SplitHostPort(addr); err == nil {
		return host
	}
	return addr
}
