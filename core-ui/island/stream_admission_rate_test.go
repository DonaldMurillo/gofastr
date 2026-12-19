package island

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/liveseam"
)

// A stream request whose live joins pass its client's rate is refused
// with 429 and a Retry-After before it takes a seat or runs a join; the
// rate is charged to the request's ClientKey.
func TestLiveJoinsPastTheClientRateAreRefused(t *testing.T) {
	m := NewManager()
	isl, _ := liveseam.IslandsOf(m)
	var mu sync.Mutex
	var charged []string
	admitted := false
	isl.SetLiveHooks(&liveseam.Hooks{
		Limit: func(client string, _ url.Values) error {
			mu.Lock()
			defer mu.Unlock()
			charged = append(charged, client)
			return errors.New("past the rate")
		},
		Admit: func(context.Context, url.Values, liveseam.Mailbox) (liveseam.Conn, string) {
			mu.Lock()
			defer mu.Unlock()
			admitted = true
			return nil, ""
		},
	})
	server := httptest.NewServer(http.HandlerFunc(m.ServeSSE))
	t.Cleanup(server.Close)
	resp, cancel := openStream(t, server.URL+"?session=s1")
	defer cancel()
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusTooManyRequests || resp.Header.Get("Retry-After") == "" {
		t.Fatalf("status %d, Retry-After %q: want 429 with a Retry-After", resp.StatusCode, resp.Header.Get("Retry-After"))
	}
	mu.Lock()
	defer mu.Unlock()
	if admitted {
		t.Fatal("a refused stream ran its admission")
	}
	if len(charged) != 1 || charged[0] != "ip:127.0.0.1" {
		t.Fatalf("charged %v, want the request's ClientKey once", charged)
	}
}

// An explicit check never spends the join budget, whether it comes before
// or after a reset check that would: the check they make together is
// unbudgeted.
func TestMailboxExplicitCheckBesideAResetSpendsNoBudget(t *testing.T) {
	for name, asks := range map[string][]func(*mailbox){
		"recheck then reset": {
			func(mb *mailbox) { mb.Check(nil, liveseam.ThenRecheck) },
			func(mb *mailbox) { mb.Check(nil, liveseam.ThenReset) },
		},
		"reset then address": {
			func(mb *mailbox) { mb.Check(nil, liveseam.ThenReset) },
			func(mb *mailbox) { mb.Check([]string{"a"}, liveseam.ThenNothing) },
		},
	} {
		mb := newClockedMailbox(&fakeClock{t: time.Unix(0, 0)})
		mb.Join(joined("a"))
		for _, ask := range asks {
			ask(mb)
		}
		if c := mb.startCheck(); c == nil || c.tick || c.then != liveseam.ThenReset {
			t.Fatalf("%s: startCheck = %+v, want one unbudgeted check ending in a reset", name, c)
		}
	}
}
