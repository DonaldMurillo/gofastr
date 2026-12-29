package uihost

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/backoff"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	fembed "github.com/DonaldMurillo/gofastr/framework/embed"
)

// PageCDN is a CDN that drops cached pages by tag.
type PageCDN interface {
	// TagHeader returns the response header that tells the CDN a page's tags.
	TagHeader(tags []string) (name, value string)
	// Purge drops every cached page that carries one of tags, at most [MaxPurgeTags] of them. The host
	// calls it again, later each time, until it returns nil.
	Purge(ctx context.Context, tags []string) error
}

// PageCDNConfig is the argument of [WithPageCDN].
type PageCDNConfig struct {
	CDN PageCDN
	// MaxAge bounds how long the CDN answers with a page when a purge never reaches it. Zero is an
	// hour.
	MaxAge time.Duration
}

// MaxPurgeTags is the most tags the host hands one [PageCDN] Purge call.
const MaxPurgeTags = 100

const (
	defaultEdgeMaxAge = time.Hour

	tagEveryPage = "gofastr-pages"
	tagManyTags  = "gofastr-many"
	maxTagHeader = 4096
	maxTagLen    = 128

	purgeGather  = 50 * time.Millisecond
	purgeAgain   = 5 * time.Second
	purgeTimeout = 15 * time.Second
	purgeMaxWait = time.Minute
	maxPurgeHeld = 5000

	// edgeMaxAgeFailing is what a page gets while purges fail, since nothing else would drop it.
	edgeMaxAgeFailing = time.Minute
)

// WithPageCDN lets the CDN in front of the app keep the pages of app.Shared screens. The host tags
// each page, purges the tags a write changes, and purges every page when the app starts, since a new
// build may render them differently. It panics without a CDN or with a MaxAge under a second.
func WithPageCDN(cfg PageCDNConfig) Option {
	if cfg.CDN == nil {
		panic("uihost: WithPageCDN needs a CDN")
	}
	if cfg.MaxAge == 0 {
		cfg.MaxAge = defaultEdgeMaxAge
	}
	if cfg.MaxAge < time.Second {
		panic("uihost: WithPageCDN MaxAge is under a second")
	}
	return func(ds *UIHost) {
		ds.shared.edge = cfg.MaxAge
		ds.shared.cdn = newCDNPurger(cfg.CDN)
	}
}

// setSharedCacheHeaders lets the CDN keep the answer, unless something on it belongs to one visitor.
func (ds *UIHost) setSharedCacheHeaders(h http.Header, scr *app.Screen, e *sharedEntry) {
	noStore, private := cacheDenied(h)
	if noStore || len(h.Values("Set-Cookie")) > 0 {
		h.Set("Cache-Control", "private, no-store")
	} else {
		h.Set("Cache-Control", "private, no-cache")
	}
	p := &ds.shared
	if p.cdn == nil {
		return
	}
	why := edgeRefusal(h)
	if noStore || private {
		why = "middleware set Cache-Control to private or no-store"
	}
	if why != "" {
		p.warnOnce("edge "+scr.Path+why, "uihost: the CDN may not keep a shared page", "screen", scr.Path, "because", why)
		return
	}
	h.Set("Cache-Control", "public, max-age=0, s-maxage="+seconds(scr.Shared.EdgeMaxAge(p.cdn.maxAge(p.edge))))
	name, value := p.cdn.cdn.TagHeader(edgeTags(p.cdn.cdn, e.tags))
	h.Set(name, value)
}

func cacheDenied(h http.Header) (noStore, private bool) {
	for _, line := range h.Values("Cache-Control") {
		for d := range strings.SplitSeq(line, ",") {
			name, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(d)), "=")
			noStore = noStore || name == "no-store"
			private = private || name == "private"
		}
	}
	return noStore, private
}

var edgeSafeVary = map[string]bool{
	"accept": true, "accept-encoding": true, "host": true, "x-forwarded-proto": true, "origin": true,
	"sec-fetch-site": true, "sec-fetch-mode": true, "sec-fetch-dest": true,
	strings.ToLower(fembed.GrantHeader): true, "idempotency-key": true,
}

// edgeRefusal names what makes the answer h describes wrong for the next visitor, or returns "". A
// CDN may ignore Vary, so a page that differs by language or browser stays off it.
func edgeRefusal(h http.Header) string {
	if lines := h.Values("Set-Cookie"); len(lines) > 0 {
		name, _, _ := strings.Cut(lines[0], "=")
		return "the answer sets the cookie " + name
	}
	if h.Get("Access-Control-Allow-Origin") != "" {
		return "the answer names the origin that may read it"
	}
	for _, line := range h.Values("Vary") {
		for name := range strings.SplitSeq(line, ",") {
			if name = strings.TrimSpace(name); name != "" && !edgeSafeVary[strings.ToLower(name)] {
				return "the answer varies by " + name
			}
		}
	}
	return ""
}

// edgeTags is what a page's tag header names: its tags and the one every page has. A page with more
// than the header holds takes the tag that every purge names instead.
func edgeTags(cdn PageCDN, tags []string) []string {
	out := []string{tagEveryPage}
	for _, t := range tags {
		out = append(out, edgeTag(t))
	}
	if _, value := cdn.TagHeader(out); len(value) > maxTagHeader {
		return []string{tagEveryPage, tagManyTags}
	}
	return out
}

// edgeTag spells tag in the characters every CDN takes: a tag with others becomes its hash.
func edgeTag(tag string) string {
	plain := len(tag) <= maxTagLen && !strings.ContainsFunc(tag, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("_-.:", r))
	})
	if plain {
		return tag
	}
	sum := sha256.Sum256([]byte(tag))
	return "x-" + hex.EncodeToString(sum[:16])
}

type heldPurge struct {
	at    time.Time
	first bool // the purge after this one is still to come
	sent  bool // a purge took this change; the next one needs a purge of its own
}

// changed is h after one more change: it joins the purge that waits, or a purge at at.
func (h heldPurge) changed(at time.Time) heldPurge {
	if h.first && !h.sent {
		at = h.at
	}
	return heldPurge{at: at, first: true}
}

// cdnPurger sends purges from one goroutine: gathered into batches, retried until they succeed, and
// each sent twice, since a page the app was already answering can reach the CDN after the first.
type cdnPurger struct {
	cdn   PageCDN
	again time.Duration
	retry time.Duration

	failing atomic.Bool

	mu      sync.Mutex
	held    map[string]heldPurge
	running bool
	stopped bool
	wake    chan struct{}
	stop    chan struct{}
	done    chan struct{}
}

func newCDNPurger(cdn PageCDN) *cdnPurger {
	return &cdnPurger{
		cdn: cdn, again: purgeAgain, retry: time.Second, held: map[string]heldPurge{},
		wake: make(chan struct{}, 1), stop: make(chan struct{}), done: make(chan struct{}),
	}
}

func (p *cdnPurger) maxAge(set time.Duration) time.Duration {
	if p.failing.Load() {
		return min(set, edgeMaxAgeFailing)
	}
	return set
}

func (p *cdnPurger) purge(tags []string, all bool) {
	at := time.Now().Add(purgeGather)
	p.mu.Lock()
	if p.stopped {
		p.mu.Unlock()
		slog.Default().Warn("uihost: pages changed after the CDN purger stopped; the CDN keeps them until their MaxAge")
		return
	}
	if all || len(p.held)+len(tags) > maxPurgeHeld {
		p.held = map[string]heldPurge{tagEveryPage: p.held[tagEveryPage].changed(at)}
	} else {
		for _, t := range tags {
			t = edgeTag(t)
			p.held[t] = p.held[t].changed(at)
		}
		p.held[tagManyTags] = p.held[tagManyTags].changed(at)
	}
	if !p.running {
		p.running = true
		go p.run()
	}
	p.mu.Unlock()
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

// due returns the tags to send now, and otherwise how long until the next one.
func (p *cdnPurger) due(now time.Time) (batch map[string]heldPurge, wait time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	wait = time.Hour
	batch = map[string]heldPurge{}
	for t, h := range p.held {
		switch {
		case h.at.After(now):
			wait = min(wait, h.at.Sub(now))
		case len(batch) < MaxPurgeTags:
			h.sent = true
			p.held[t], batch[t] = h, h
		}
	}
	return batch, wait
}

func (p *cdnPurger) send(ctx context.Context, batch map[string]heldPurge) error {
	tags := make([]string, 0, len(batch))
	for t := range batch {
		tags = append(tags, t)
	}
	slices.Sort(tags)
	ctx, cancel := context.WithTimeout(ctx, purgeTimeout)
	defer cancel()
	err := p.callCDN(ctx, tags)
	p.failing.Store(err != nil)
	if err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for t, sent := range batch {
		switch now, ok := p.held[t]; {
		case !ok || now != sent: // changed again while the purge ran
		case sent.first:
			p.held[t] = heldPurge{at: time.Now().Add(p.again)}
		default:
			delete(p.held, t)
		}
	}
	return nil
}

// callCDN runs the app's own CDN type, whose panic is a purge that failed.
func (p *cdnPurger) callCDN(ctx context.Context, tags []string) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("the CDN's Purge panicked: %s", textsafe.Recovered(r))
		}
	}()
	return p.cdn.Purge(ctx, tags)
}

func (p *cdnPurger) run() {
	defer close(p.done)
	fails := 0
	for {
		batch, wait := p.due(time.Now())
		wake := p.wake
		if len(batch) > 0 {
			err := p.send(context.Background(), batch)
			if err == nil {
				fails = 0
				continue
			}
			fails++
			wake = nil // a new change does not shorten the wait
			wait = purgeWait(err, backoff.Exponential(p.retry, purgeMaxWait, fails))
			slog.Default().Error("uihost: a CDN purge failed; trying again", "tags", len(batch), "in", wait, "err", err)
		}
		timer := time.NewTimer(wait)
		select {
		case <-timer.C:
		case <-wake:
		case <-p.stop:
			timer.Stop()
			return
		}
		timer.Stop()
	}
}

// purgeWait is how long to wait after err: what the CDN asked for, if it did.
func purgeWait(err error, wait time.Duration) time.Duration {
	var asked interface{ RetryAfter() time.Duration }
	if errors.As(err, &asked) {
		wait = max(wait, min(asked.RetryAfter(), 10*time.Minute))
	}
	return wait
}

// flush stops the purger, then purges every page once more: an old build answers until it stops, and
// its pages would outlive a deploy at the CDN.
func (p *cdnPurger) flush(ctx context.Context) error {
	p.mu.Lock()
	running, stopped := p.running, p.stopped
	p.stopped = true
	p.mu.Unlock()
	if stopped || !running {
		return nil
	}
	close(p.stop)
	select {
	case <-p.done:
	case <-ctx.Done():
		return ctx.Err()
	}
	return p.send(ctx, map[string]heldPurge{tagEveryPage: {}})
}

// StartPageCDN purges every shared page from the CDN, for a build that may render them differently.
// framework.App calls it when it starts.
func (ds *UIHost) StartPageCDN() {
	if ds.shared.cdn == nil {
		return
	}
	if len(ds.sharedDecls()) == 0 {
		slog.Default().Warn("uihost: WithPageCDN does nothing: no screen is app.Shared")
	}
	ds.shared.cdn.purge(nil, true)
}

// StopPageCDN purges every shared page once more and stops. framework.App calls it when it shuts
// down, after the last request.
func (ds *UIHost) StopPageCDN(ctx context.Context) error {
	if ds.shared.cdn == nil {
		return nil
	}
	return ds.shared.cdn.flush(ctx)
}
