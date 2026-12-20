package livehub

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/island"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
	"github.com/DonaldMurillo/gofastr/internal/streamtest"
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
	got := streamtest.Read(resp.Body)
	waitFor(t, "the ready frame", func() bool { return strings.Contains(got.Text(), `{"ready":1,"denied":[]`) })
	if move == "tenant" {
		tnt.Store(&t2)
	} else {
		uid.Store(&u2)
	}
	for _, in := range []string{"t1", "t2"} {
		h.Changed(inTenant(context.Background(), in), "issues", "9", map[string]any{"project_id": "7"})
	}
	leaked := func() bool { return strings.Contains(got.Text(), `"b":[`) }
	waitFor(t, "the stream to close or send a bump", func() bool { return got.Done() || leaked() })
	if leaked() {
		t.Fatalf("a live frame reached the stream after its %s moved:\n%s", move, got.Text())
	}
}

// With the tenant's join budget spent, a CheckEachChange bump whose
// join fails stays off the stream, and the stream's retry runs the join
// again outside the budget and delivers the bump once the join answers.
// It runs the real hub, budget and island stream; the retry waits out
// the island's 5 second recheckSoon.
func TestUnansweredEachChangeCheckRetriesPastASpentBudget(t *testing.T) {
	var joins, failsLeft atomic.Int32
	h, c := projectHub(t, func(context.Context, map[string]string) (string, error) {
		joins.Add(1)
		if failsLeft.Add(-1) >= 0 {
			return "", errors.New("database is down")
		}
		return "member", nil
	})
	h.SetEachChange(c)
	mgr := island.NewManager()
	h.Attach(mgr)
	var uid, tnt atomic.Pointer[string]
	u1, t0 := "u1", ""
	uid.Store(&u1)
	tnt.Store(&t0)
	server := httptest.NewServer(refreshed(&uid, &tnt, http.HandlerFunc(mgr.ServeSSE)))
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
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
	got := streamtest.Read(resp.Body)
	waitFor(t, "the ready frame", func() bool { return strings.Contains(got.Text(), `{"ready":1,"denied":[]`) })
	h.ticks.mu.Lock()
	h.ticks.rollLocked(h.now())
	h.ticks.tenants.add("", tickBudgetMax, tickTenantsMax)
	h.ticks.mu.Unlock()
	before := joins.Load()
	failsLeft.Store(1)
	h.Changed(context.Background(), "issues", "9", map[string]any{"project_id": "7"})
	waitFor(t, "the failed join", func() bool { return joins.Load() > before })
	if strings.Contains(got.Text(), `"b":[`) {
		t.Fatalf("the bump went out on a join that failed:\n%s", got.Text())
	}
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(got.Text(), `"b":[`) {
		if time.Now().After(deadline) {
			t.Fatalf("the bump never went out after the join recovered; %d joins ran:\n%s", joins.Load()-before, got.Text())
		}
		time.Sleep(20 * time.Millisecond)
	}
	if n := joins.Load() - before; n != 2 {
		t.Fatalf("%d joins ran, want the failed one and the retry", n)
	}
}
