package uihost

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
)

type fakeCDN struct {
	mu     sync.Mutex
	fail   error
	calls  int
	purged []string
}

func (c *fakeCDN) TagHeader(tags []string) (string, string) {
	return "Cache-Tag", strings.Join(tags, ",")
}

func (c *fakeCDN) Purge(_ context.Context, tags []string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls++
	if c.fail != nil {
		return c.fail
	}
	c.purged = append(c.purged, tags...)
	return nil
}

func (c *fakeCDN) set(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.fail = err
}

func (c *fakeCDN) count(tag string) (n int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, t := range c.purged {
		if t == tag {
			n++
		}
	}
	return n
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !ok(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("never happened: " + what)
		}
	}
}

func cdnHost(t *testing.T, probe *sharedProbe) (*UIHost, http.Handler, *fakeCDN) {
	t.Helper()
	cdn := &fakeCDN{}
	ds, h := sharedHost(t, probe, app.SharedPage{Tags: []string{"nav"}}, WithPageCDN(PageCDNConfig{CDN: cdn, MaxAge: 10 * time.Minute}))
	ds.shared.cdn.again, ds.shared.cdn.retry = 30*time.Millisecond, time.Millisecond
	t.Cleanup(func() { cdn.set(nil); _ = ds.StopPageCDN(context.Background()) })
	return ds, h, cdn
}

func TestPageCDNPurgesTwiceAndRetries(t *testing.T) {
	ds, h, cdn := cdnHost(t, &sharedProbe{})
	age := func() string { return visit(h, "/p").Header().Get("Cache-Control") }
	if got := age(); got != "public, max-age=0, s-maxage=600" {
		t.Fatalf("Cache-Control = %q", got)
	}
	cdn.set(errors.New("down"))
	if err := ds.BustPages(context.Background(), "nav"); err != nil {
		t.Fatal(err)
	}
	eventually(t, "a page leaves with a short s-maxage while purges fail", func() bool { return age() == "public, max-age=0, s-maxage=60" })
	cdn.set(nil)
	eventually(t, "the tag is purged, and once more for a page that was on its way", func() bool { return cdn.count("nav") == 2 })
	eventually(t, "the full s-maxage is back", func() bool { return age() == "public, max-age=0, s-maxage=600" })
	time.Sleep(80 * time.Millisecond)
	if n := cdn.count("nav"); n != 2 {
		t.Errorf("the tag was purged %d times", n)
	}
}

type panicsOnce struct {
	*fakeCDN
	done atomic.Bool
}

func (c *panicsOnce) Purge(ctx context.Context, tags []string) error {
	if c.done.CompareAndSwap(false, true) {
		panic("boom")
	}
	return c.fakeCDN.Purge(ctx, tags)
}

func TestPageCDNPurgeThatPanicsIsTriedAgain(t *testing.T) {
	ds, _, cdn := cdnHost(t, &sharedProbe{})
	ds.shared.cdn.cdn = &panicsOnce{fakeCDN: cdn}
	if err := ds.BustPages(context.Background(), "nav"); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the purge after the panic", func() bool { return cdn.count("nav") > 0 })
}

func TestPageCDNPurgesEverythingAtStartAndStop(t *testing.T) {
	ds, _, cdn := cdnHost(t, &sharedProbe{})
	ds.StartPageCDN()
	eventually(t, "the start purge", func() bool { return cdn.count(tagEveryPage) == 2 })
	if err := ds.StopPageCDN(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := cdn.count(tagEveryPage); n != 3 {
		t.Errorf("%d purges of every page by the end, want 3", n)
	}
	if err := ds.StopPageCDN(context.Background()); err != nil || cdn.count(tagEveryPage) != 3 {
		t.Error("a second stop purged again")
	}
}

func TestPurgerCollapsesAFlood(t *testing.T) {
	p := newCDNPurger(&fakeCDN{})
	p.running = true // hold the worker back
	for i := range maxPurgeHeld + 10 {
		p.purge([]string{fmt.Sprint("posts:", i)}, false)
	}
	if _, all := p.held[tagEveryPage]; !all || len(p.held) > 20 {
		t.Errorf("%d tags held, every page among them: %v", len(p.held), all)
	}
}

func TestEdgeTagsFitEveryCDN(t *testing.T) {
	cdn := &fakeCDN{}
	got := edgeTags(cdn, []string{"posts:1", "posts:ü, x", "posts:" + strings.Repeat("9", 200)})
	if len(got) != 4 || got[1] != "posts:1" || strings.ContainsAny(strings.Join(got, ""), " ,ü") || len(got[3]) > maxTagLen {
		t.Errorf("tags = %q", got)
	}
	var many []string
	for i := range 1000 {
		many = append(many, fmt.Sprint("posts:", i))
	}
	if got := edgeTags(cdn, many); !slices.Equal(got, []string{tagEveryPage, tagManyTags}) {
		t.Errorf("1000 tags became %d", len(got))
	}
	p := newCDNPurger(cdn)
	p.running = true
	p.purge([]string{"posts:3"}, false)
	if _, ok := p.held[tagManyTags]; !ok {
		t.Error("a purge does not name the pages with too many tags")
	}
}

func TestOnlyAPageForEveryoneReachesTheCDN(t *testing.T) {
	cases := []struct {
		name string
		add  http.Header
		want string
	}{
		{"nothing", nil, "public, max-age=0, s-maxage=600"},
		{"a cookie", http.Header{"Set-Cookie": {"seen=1"}}, "private, no-store"},
		{"Vary by language", http.Header{"Vary": {"Accept-Encoding, Accept-Language"}}, "private, no-cache"},
		{"one origin's CORS", http.Header{"Access-Control-Allow-Origin": {"https://a.example"}}, "private, no-cache"},
		{"Vary by encoding", http.Header{"Vary": {"Accept-Encoding"}}, "public, max-age=0, s-maxage=600"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			captureLog(t)
			_, h, _ := cdnHost(t, &sharedProbe{})
			rec := visit(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				for name, vals := range tc.add {
					w.Header()[name] = vals
				}
				h.ServeHTTP(w, r)
			}), "/p")
			if got := rec.Header().Get("Cache-Control"); got != tc.want {
				t.Errorf("Cache-Control = %q, want %q", got, tc.want)
			}
			if public := strings.HasPrefix(tc.want, "public"); (rec.Header().Get("Cache-Tag") != "") != public {
				t.Errorf("Cache-Tag = %q", rec.Header().Get("Cache-Tag"))
			}
		})
	}
}

func TestWithPageCDNRefusesABadConfig(t *testing.T) {
	for name, cfg := range map[string]PageCDNConfig{"no CDN": {}, "a short MaxAge": {CDN: &fakeCDN{}, MaxAge: time.Millisecond}} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s: no panic", name)
				}
			}()
			WithPageCDN(cfg)
		}()
	}
}

// This test and the next run the numbers framework/docs/content/shared-pages.md quotes.
func TestSharedPageDefaults(t *testing.T) {
	cdn := &fakeCDN{}
	ds, h := sharedHost(t, &sharedProbe{}, app.SharedPage{}, WithPageCDN(PageCDNConfig{CDN: cdn}))
	before := time.Now()
	if got := visit(h, "/p").Header().Get("Cache-Control"); got != "public, max-age=0, s-maxage=3600" {
		t.Errorf("Cache-Control = %q, want an hour at the CDN", got)
	}
	for _, e := range ds.shared.store.entries {
		if kept := e.Value.(*sharedEntry).expires.Sub(before); kept < 5*time.Minute || kept > 5*time.Minute+10*time.Second {
			t.Errorf("a copy is kept for %v, want 5 minutes", kept)
		}
	}
	if len(ds.shared.store.entries) != 1 {
		t.Errorf("%d copies kept, want 1", len(ds.shared.store.entries))
	}
}

func TestPurgerDefaults(t *testing.T) {
	cdn := &fakeCDN{}
	p := newCDNPurger(cdn)
	p.running = true // drive it by hand
	var tags []string
	for i := range 150 {
		tags = append(tags, fmt.Sprint("posts:", i))
	}
	now := time.Now()
	p.purge(tags, false)
	if batch, wait := p.due(now); len(batch) != 0 || wait < 40*time.Millisecond || wait > 60*time.Millisecond+time.Since(now) {
		t.Errorf("%d tags due at once, the rest in %v; want none for 50 ms", len(batch), wait)
	}
	batch, _ := p.due(now.Add(time.Second))
	if len(batch) != 100 {
		t.Errorf("a call purges %d tags, want 100", len(batch))
	}
	if err := p.send(context.Background(), batch); err != nil {
		t.Fatal(err)
	}
	for tag := range batch {
		if again := p.held[tag].at.Sub(now); again < 5*time.Second || again > 6*time.Second {
			t.Fatalf("%s is purged again after %v, want 5 seconds", tag, again)
		}
	}
	cdn.set(errors.New("down"))
	_ = p.send(context.Background(), batch)
	if got := p.maxAge(time.Hour); got != 60*time.Second {
		t.Errorf("while purges fail a page is kept for %v, want 60 seconds", got)
	}
}
