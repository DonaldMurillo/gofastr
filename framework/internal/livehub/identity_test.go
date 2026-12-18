package livehub

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/island"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
)

// refreshed runs next as the user and in the tenant the two pointers
// name at each principal check, as a session and a tenant resolver
// re-read on every RecheckPrincipal would.
func refreshed(uid, tnt *atomic.Pointer[string], next http.Handler) http.Handler {
	inTenant := tenant.ResolveMiddleware(func(context.Context) string { return *tnt.Load() })(next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := handler.WithPrincipalCheck(r.Context(), func(c context.Context) (context.Context, bool) {
			return handler.SetUser(c, testUser{*uid.Load()}), true
		})
		ctx, _ = handler.RecheckPrincipal(ctx)
		inTenant.ServeHTTP(w, r.WithContext(ctx))
	})
}

// streamText is what a stream sent so far.
type streamText struct {
	mu    sync.Mutex
	b     strings.Builder
	ended bool
}

func readStream(body io.Reader) *streamText {
	s := &streamText{}
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := body.Read(buf)
			s.mu.Lock()
			s.b.Write(buf[:n])
			s.ended = err != nil
			s.mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	return s
}

func (s *streamText) text() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func (s *streamText) done() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ended
}

// A stream keeps the viewer and tenant it was admitted as. Once the
// refreshed request names another tenant or another user, both of which
// the channel's join would admit to the same address with the same
// audience, the stream closes before it sends another live frame, so the
// page reconnects and runs admission again.
func TestStreamClosesWhenItsViewerOrTenantMoves(t *testing.T) {
	for _, move := range []string{"tenant", "viewer"} {
		for _, each := range []bool{false, true} {
			name := move
			if each {
				name += " checking each change"
			}
			t.Run(name, func(t *testing.T) { streamAfterMove(t, move, each) })
		}
	}
}

func streamAfterMove(t *testing.T, move string, each bool) {
	h, c := projectHub(t, nil)
	if each {
		h.SetEachChange(c)
	}
	mgr := island.NewManager()
	h.Attach(mgr)
	var uid, tnt atomic.Pointer[string]
	u1, t1, u2, t2 := "u1", "t1", "u2", "t2"
	uid.Store(&u1)
	tnt.Store(&t1)
	server := httptest.NewServer(refreshed(&uid, &tnt, http.HandlerFunc(mgr.ServeSSE)))
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"?session=s1&"+joinQuery("project/7").Encode(), nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	got := readStream(resp.Body)
	waitFor(t, "the ready frame", func() bool { return strings.Contains(got.text(), `{"ready":1,"denied":[]`) })
	if move == "tenant" {
		tnt.Store(&t2)
	} else {
		uid.Store(&u2)
	}
	for _, in := range []string{"t1", "t2"} {
		h.Changed(inTenant(context.Background(), in), "issues", "9", map[string]any{"project_id": "7"})
	}
	leaked := func() bool { return strings.Contains(got.text(), `"b":[`) }
	waitFor(t, "the stream to close or send a bump", func() bool { return got.done() || leaked() })
	if leaked() {
		t.Fatalf("a live frame reached the stream after its %s moved:\n%s", move, got.text())
	}
}
