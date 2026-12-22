package cache

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/internal/asciicase"
	"github.com/DonaldMurillo/gofastr/internal/credheader"
)

type cachedResponse struct {
	StatusCode int                 `json:"status_code"`
	Headers    map[string][]string `json:"headers"`
	Body       []byte              `json:"body"`
	Vary       []string            `json:"vary,omitempty"`
	Generation string              `json:"generation,omitempty"`
	// AgeZero is when the origin made the response, by its Age and Date.
	AgeZero time.Time `json:"age_zero,omitzero"`
}

// DefaultMaxCacheableBytes caps how large a response CacheMiddleware will
// buffer for caching (8 MiB).
const DefaultMaxCacheableBytes = 8 << 20

func CacheMiddleware(cache Cache, ttl time.Duration) func(http.Handler) http.Handler {
	return CacheMiddlewareWithLimit(cache, ttl, DefaultMaxCacheableBytes)
}

// CacheMiddlewareWithLimit is CacheMiddleware with an explicit cap on the
// response size that may be buffered for caching.
func CacheMiddlewareWithLimit(cache Cache, ttl time.Duration, maxBodyBytes int) func(http.Handler) http.Handler {
	if maxBodyBytes < 0 {
		panic(fmt.Sprintf("cache: CacheMiddlewareWithLimit: maxBodyBytes %d is negative (0 means unbounded)", maxBodyBytes))
	}
	pages := newPageStore(cache)
	return func(next http.Handler) http.Handler {
		return &pageCache{next: next, pages: pages, ttl: ttl, maxBodyBytes: maxBodyBytes}
	}
}

type pageCache struct {
	next         http.Handler
	pages        pageStore
	ttl          time.Duration
	maxBodyBytes int
}

func (c *pageCache) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet || isPartialOrConditional(r) {
		w.Header().Set("X-Cache", "BYPASS")
		if !safeMethod(r.Method) {
			defer c.pages.evict(getKeys(r))
		}
		c.next.ServeHTTP(w, r)
		return
	}

	reqCC := parseCacheControl(allValues("Cache-Control", r.Header))
	hasCreds := credheader.Carries(r.Header)
	baseKey := getKey(r)
	if !hasCreds && !reqCC["no-cache"] && !reqCC["no-store"] {
		if cached := lookupStored(r.Context(), c.pages.cache, r, baseKey); cached != nil {
			writeCached(w, cached, "HIT")
			return
		}
	}

	rec := &responseRecorder{
		header:     make(http.Header),
		body:       &bytes.Buffer{},
		statusCode: http.StatusOK,
		w:          w,
		maxBytes:   c.maxBodyBytes,
	}
	page := c.pages.begin(baseKey)
	defer page.end()
	c.next.ServeHTTP(rec, r)
	if rec.overflow {
		return
	}

	now := time.Now()
	responseTTL, fresh := originTTL(c.ttl, now, w.Header(), rec.header)
	if fresh && isStoreable(rec, w.Header(), hasCreds, reqCC["no-store"]) {
		page.storeRecorded(r, rec, w.Header(), now, responseTTL)
	}
	rec.replay(w)
}

func (f pageFill) storeRecorded(r *http.Request, rec *responseRecorder, outer http.Header, now time.Time, ttl time.Duration) {
	varyHeader := allValues("Vary", outer, rec.header)
	if varyHasStar(varyHeader) {
		return
	}
	vary := parseVary(varyHeader)
	age, _ := originAge(now, outer, rec.header)
	f.store(vary, cachedResponse{
		StatusCode: rec.statusCode,
		Headers:    cloneHeader(rec.header),
		Body:       append([]byte(nil), rec.body.Bytes()...),
		Vary:       captureVariant(r, vary),
		AgeZero:    now.Add(-wholeSeconds(age)),
	}, ttl)
}

// isPartialOrConditional reports whether the origin has to answer r itself.
func isPartialOrConditional(r *http.Request) bool {
	return r.Header.Get("Range") != "" || r.Header.Get("X-Gofastr-Navigate") == "1" || hasPrecondition(r.Header)
}

// The origin evaluates preconditions against the current representation.
func hasPrecondition(header http.Header) bool {
	for _, name := range []string{"If-Match", "If-None-Match", "If-Modified-Since", "If-Unmodified-Since"} {
		if len(header.Values(name)) != 0 {
			return true
		}
	}
	return false
}

// getKey is the key r's GET is stored under. It includes the request
// authority (Host) so distinct virtual hosts / tenants sharing one Cache
// do not collide on the same path+query. The path is the escaped one:
// /a%2Fb (one segment) and /a/b (two) are different pages. Under locale
// prefixes the router strips /es before any middleware runs, so
// /es/pricing and /pricing arrive as the same URL: the locale the path
// named keeps them apart.
func getKey(r *http.Request) string {
	k := keyPrefix(r)
	if _, tag, ok := i18n.PathLocale(r.Context()); ok {
		k += "#" + tag
	}
	return k
}

func keyPrefix(r *http.Request) string {
	return http.MethodGet + ":" + r.Host + ":" + r.URL.EscapedPath() + "?" + r.URL.RawQuery
}

func getKeys(r *http.Request) []string {
	set, _, ok := i18n.PathLocale(r.Context())
	if !ok {
		return []string{keyPrefix(r)}
	}
	keys := []string{keyPrefix(r) + "#" + set.Default}
	for _, tag := range set.Prefixed {
		keys = append(keys, keyPrefix(r)+"#"+tag)
	}
	return keys
}

func lookupStored(ctx context.Context, cache Cache, r *http.Request, baseKey string) *cachedResponse {
	var stored cachedResponse
	if err := cache.Get(ctx, baseKey, &stored); err != nil {
		return nil
	}
	if stored.Generation != "" {
		key := variantKey(baseKey, stored.Generation, captureVariant(r, stored.Vary))
		var variant cachedResponse
		if err := cache.Get(ctx, key, &variant); err != nil {
			return nil
		}
		stored = variant
	}
	if stored.Generation != "" || stored.StatusCode == http.StatusNotModified ||
		stored.StatusCode < 200 || stored.StatusCode >= 400 {
		return nil
	}
	if !variantMatches(r, stored.Vary) {
		return nil
	}
	return &stored
}

type varyIndex struct {
	Vary       []string `json:"vary"`
	Generation string   `json:"generation"`
}

func storeResponse(cache Cache, baseKey string, vary []string, response cachedResponse, ttl time.Duration) {
	ctx := context.Background()
	if len(vary) == 0 {
		_ = cache.Set(ctx, baseKey, response, ttl)
		return
	}
	var index varyIndex
	if err := cache.Get(ctx, baseKey, &index); err != nil || index.Generation == "" {
		index.Generation = rand.Text()
	}
	index.Vary = vary
	if err := cache.Set(ctx, variantKey(baseKey, index.Generation, response.Vary), response, ttl); err != nil {
		return
	}
	_ = cache.Set(ctx, baseKey, index, ttl)
}

func variantKey(baseKey, generation string, variant []string) string {
	digest := sha256.New()
	for _, field := range variant {
		digest.Write([]byte(strconv.Itoa(len(field)) + ":" + field))
	}
	return baseKey + "|vary:" + generation + ":" + hex.EncodeToString(digest.Sum(nil))
}

func safeMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace:
		return true
	}
	return false
}

func writeCached(w http.ResponseWriter, cached *cachedResponse, cacheStatus string) {
	for k, vals := range cached.Headers {
		for _, v := range vals {
			w.Header().Add(k, v)
		}
	}
	w.Header().Set("X-Cache", cacheStatus)
	if !cached.AgeZero.IsZero() {
		age := max(0, time.Since(cached.AgeZero))
		w.Header().Set("Age", strconv.FormatInt(int64(age/time.Second), 10))
	}
	w.WriteHeader(cached.StatusCode)
	w.Write(cached.Body)
}

func isStoreable(rec *responseRecorder, outer http.Header, hasCreds, reqNoStore bool) bool {
	if reqNoStore || hasCreds {
		return false
	}
	if rec.statusCode == http.StatusNotModified ||
		rec.statusCode < 200 || rec.statusCode >= 400 {
		return false
	}
	if rec.statusCode == http.StatusPartialContent || rec.header.Get("Content-Range") != "" {
		return false
	}
	if len(rec.header.Values("Set-Cookie")) > 0 || len(outer.Values("Set-Cookie")) > 0 {
		return false
	}
	cc := parseCacheControl(allValues("Cache-Control", outer, rec.header))
	if cc["private"] || cc["no-store"] || cc["no-cache"] {
		return false
	}
	if varyHasStar(allValues("Vary", rec.header)) {
		return false
	}
	return true
}

func originTTL(ttl time.Duration, now time.Time, headers ...http.Header) (time.Duration, bool) {
	if ttl < 0 {
		return ttl, false
	}
	limits := make(map[string]uint64)
	for part := range strings.SplitSeq(allValues("Cache-Control", headers...), ",") {
		name, value, assigned := strings.Cut(part, "=")
		name = asciicase.Lower(strings.TrimSpace(name))
		if name != "max-age" && name != "s-maxage" {
			continue
		}
		seconds, valid := deltaSeconds(strings.TrimSpace(value))
		if _, duplicate := limits[name]; duplicate || !assigned || !valid {
			return 0, false
		}
		limits[name] = seconds
	}
	lifetime, explicit := limits["s-maxage"]
	if !explicit {
		lifetime, explicit = limits["max-age"]
	}
	if !explicit {
		return ttl, allValues("Expires", headers...) == ""
	}
	age, valid := originAge(now, headers...)
	if !valid || age >= lifetime {
		return 0, false
	}
	bounded := wholeSeconds(lifetime - age)
	if ttl == 0 || bounded < ttl {
		ttl = bounded
	}
	return ttl, ttl > 0
}

// originAge is how old the response already was at now, in seconds, by its
// Age and Date; valid is false when either cannot be read.
func originAge(now time.Time, headers ...http.Header) (age uint64, valid bool) {
	if raw := allValues("Age", headers...); raw != "" {
		if age, valid = deltaSeconds(strings.TrimSpace(raw)); !valid {
			return 0, false
		}
	}
	raw := allValues("Date", headers...)
	if raw == "" {
		return age, true
	}
	date, err := http.ParseTime(raw)
	if err != nil {
		return 0, false
	}
	if elapsed := now.Sub(date); elapsed > 0 {
		apparent := uint64(elapsed / time.Second)
		if elapsed%time.Second != 0 {
			apparent++
		}
		age = max(age, apparent)
	}
	return age, true
}

func wholeSeconds(n uint64) time.Duration {
	const most = uint64((1<<63 - 1) / time.Second)
	return time.Duration(min(n, most)) * time.Second
}

func deltaSeconds(raw string) (uint64, bool) {
	if len(raw) >= 2 && raw[0] == '"' && raw[len(raw)-1] == '"' {
		raw = raw[1 : len(raw)-1]
	}
	if raw == "" {
		return 0, false
	}
	for i := range len(raw) {
		if raw[i] < '0' || raw[i] > '9' {
			return 0, false
		}
	}
	seconds, err := strconv.ParseUint(raw, 10, 64)
	return seconds, err == nil
}

func allValues(name string, hs ...http.Header) string {
	var vals []string
	for _, h := range hs {
		vals = append(vals, h.Values(name)...)
	}
	return strings.Join(vals, ",")
}

func varyHasStar(v string) bool {
	for p := range strings.SplitSeq(v, ",") {
		if strings.TrimSpace(p) == "*" {
			return true
		}
	}
	return false
}

func parseCacheControl(v string) map[string]bool {
	out := map[string]bool{}
	if v == "" {
		return out
	}
	for part := range strings.SplitSeq(v, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if i := strings.IndexByte(part, '='); i >= 0 {
			part = part[:i]
		}
		out[asciicase.Lower(part)] = true
	}
	return out
}

func parseVary(v string) []string {
	if v == "" {
		return nil
	}
	parts := strings.Split(v, ",")
	out := make([]string, 0, len(parts))
	seen := map[string]bool{}
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "*" {
			continue
		}
		p = http.CanonicalHeaderKey(p)
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

func captureVariant(r *http.Request, vary []string) []string {
	if len(vary) == 0 {
		return nil
	}
	out := make([]string, 0, len(vary))
	for _, h := range vary {
		out = append(out, h+":"+headerFieldValue(r, h))
	}
	return out
}

func headerFieldValue(r *http.Request, name string) string {
	values := r.Header.Values(name)
	// Count field lines so a missing field differs from one empty line.
	// A newline cannot occur in an HTTP field value.
	return strconv.Itoa(len(values)) + "\n" + strings.Join(values, "\n")
}

func variantMatches(r *http.Request, vary []string) bool {
	for _, hv := range vary {
		before, after, ok := strings.Cut(hv, ":")
		if !ok {
			return false
		}
		name, want := before, after
		if headerFieldValue(r, name) != want {
			return false
		}
	}
	return true
}

func cloneHeader(h http.Header) map[string][]string {
	out := make(map[string][]string, len(h))
	for k, v := range h {
		cp := make([]string, len(v))
		copy(cp, v)
		out[k] = cp
	}
	return out
}

type responseRecorder struct {
	mu         sync.Mutex // a handler may flush from one goroutine and write from another
	header     http.Header
	body       *bytes.Buffer
	statusCode int
	wrote      bool

	w        http.ResponseWriter
	maxBytes int
	overflow bool
}

func (r *responseRecorder) Header() http.Header {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.overflow {
		return r.w.Header()
	}
	return r.header
}

func (r *responseRecorder) WriteHeader(code int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.writeHeaderLocked(code)
}

func (r *responseRecorder) writeHeaderLocked(code int) {
	if r.wrote || r.overflow {
		return
	}
	// An informational response carries its own header snapshot.
	if code >= 100 && code < 200 && code != http.StatusSwitchingProtocols {
		dst := r.w.Header()
		original := dst.Clone()
		for k, vals := range r.header {
			for _, v := range vals {
				dst.Add(k, v)
			}
		}
		r.w.WriteHeader(code)
		clear(dst)
		maps.Copy(dst, original)
		return
	}
	r.statusCode = code
	r.wrote = true
}

func (r *responseRecorder) Write(b []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.wrote {
		r.writeHeaderLocked(http.StatusOK)
	}
	if r.overflow {
		return r.w.Write(b)
	}
	if r.maxBytes > 0 && r.body.Len()+len(b) > r.maxBytes {
		r.streamThroughLocked()
		return r.w.Write(b)
	}
	return r.body.Write(b)
}

// replay sends the client a response that was buffered whole.
func (r *responseRecorder) replay(w http.ResponseWriter) {
	w.Header().Set("X-Cache", "MISS")
	for k, vals := range r.header {
		for _, v := range vals {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(r.statusCode)
	w.Write(r.body.Bytes())
}

func (r *responseRecorder) streamThroughLocked() {
	if r.overflow {
		return
	}
	r.overflow = true
	dst := r.w.Header()
	for k, vals := range r.header {
		for _, v := range vals {
			dst.Add(k, v)
		}
	}
	dst.Set("X-Cache", "MISS")
	r.w.WriteHeader(r.statusCode)
	if r.body.Len() > 0 {
		_, _ = r.w.Write(r.body.Bytes())
	}
	r.body = &bytes.Buffer{}
}

// FlushError is a streaming response's signal that its bytes must reach
// the client now, so the response streams through and is not cached.
func (r *responseRecorder) FlushError() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.streamThroughLocked()
	return http.NewResponseController(r.w).Flush()
}

// Flush is FlushError for handlers that assert http.Flusher.
func (r *responseRecorder) Flush() { _ = r.FlushError() }

// Hijack hands the connection to the handler (a websocket upgrade); the
// response is the handler's from then on, and nothing is cached.
func (r *responseRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, rw, err := http.NewResponseController(r.w).Hijack()
	if err == nil {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.overflow = true
		r.body = &bytes.Buffer{}
	}
	return conn, rw, err
}

// Unwrap lets http.ResponseController reach the client writer's
// deadlines; Flush and Hijack stop at the methods above.
func (r *responseRecorder) Unwrap() http.ResponseWriter { return r.w }
