package framework

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/store"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/internal/livehub"
	"github.com/DonaldMurillo/gofastr/framework/live"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
)

// headerAuth is root middleware that sets the request's user and tenant
// from test headers, as an app's session and tenant middleware would.
func headerAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		if uid := r.Header.Get("X-Test-User"); uid != "" {
			ctx = handler.SetUser(ctx, &liveUser{uid})
		}
		if tnt := r.Header.Get("X-Test-Tenant"); tnt != "" {
			ctx = tenant.SetTenantID(ctx, tnt)
		}
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// memberInT1 admits only u1 in tenant t1.
func memberInT1(ctx context.Context, _ live.Params) (live.Audience, error) {
	if u, ok := handler.GetUser(ctx); !ok || u.(*liveUser).id != "u1" || tenant.GetTenantID(ctx) != "t1" {
		return live.Deny, nil
	}
	return "member", nil
}

// The receipt reads the writer and tenant the handler commits under, so
// root auth and tenant middleware added with App.Use before or after the
// first live registration both reach it. The writer opens no stream: the
// receipt is the only copy it gets.
func TestLiveReceiptRunsInsideAuthAndTenant(t *testing.T) {
	for _, authFirst := range []bool{true, false} {
		t.Run(fmt.Sprintf("auth first %v", authFirst), func(t *testing.T) {
			a := receiptApp(authFirst)
			req := httptest.NewRequest(http.MethodPost, "/rcpt-write", nil)
			req.Header.Set("X-Test-User", "u1")
			req.Header.Set("X-Test-Tenant", "t1")
			req.Header.Set(livehub.WantHeader, livehub.EncodeJoin([]string{"rcpt/1"}))
			rec := httptest.NewRecorder()
			a.router.ServeHTTP(rec, req)
			if rec.Code != http.StatusNoContent {
				t.Fatalf("write answered %d %s", rec.Code, rec.Body)
			}
			var receipt struct {
				B []struct {
					K string `json:"k"`
					X string `json:"x"`
				} `json:"b"`
			}
			raw := rec.Header().Get(livehub.ChangesHeader)
			if err := json.Unmarshal([]byte(raw), &receipt); err != nil || len(receipt.B) != 1 || receipt.B[0].K != "rcpt/1" || receipt.B[0].X == "" {
				t.Fatalf("receipt %q: %v, want the write's bump of rcpt/1", raw, err)
			}
		})
	}
}

// receiptApp is an App whose channel rcpt/{x} admits u1 in t1 and whose
// POST /rcpt-write bumps rcpt/1 for that audience, with headerAuth added
// with App.Use before or after the channel's registration.
func receiptApp(authFirst bool) *App {
	a := NewApp()
	if authFirst {
		a.Use(headerAuth)
	}
	ch := a.Live().Channel("rcpt/{x}", memberInT1)
	if !authFirst {
		a.Use(headerAuth)
	}
	a.router.Post("/rcpt-write", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := ch.NotifyTo(r.Context(), live.Params{"x": "1"}, "member"); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	return a
}

// One page load runs each address's join once, however many regions on
// the page follow it.
func TestLiveRegionJoinRunsOncePerPageLoad(t *testing.T) {
	a := NewApp()
	var joins atomic.Int32
	ch := a.Live().Channel("once/{x}", func(context.Context, live.Params) (live.Audience, error) {
		joins.Add(1)
		return "member", nil
	})
	region := a.Live().Region("oncebox", func(context.Context, live.Params) (render.HTML, error) { return "box", nil }, ch)
	a.router.Get("/once", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := live.Params{"x": "1"}
		_, _ = w.Write([]byte(region.Render(r.Context(), p) + region.Render(r.Context(), p)))
	}))
	for range 2 {
		rec := httptest.NewRecorder()
		a.router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/once", nil).WithContext(liveAs("u1")))
		if strings.Count(rec.Body.String(), "box") != 2 {
			t.Fatalf("page: %d %s", rec.Code, rec.Body)
		}
	}
	if joins.Load() != 2 {
		t.Fatalf("two page loads of two regions on one address ran %d joins, want 2", joins.Load())
	}
}

var feedSeq atomic.Int64

// feedChannel registers a channel admitting everyone whose value is obj.
func feedChannel(a *App, obj map[string]any) *live.Channel {
	return a.Live().Channel(fmt.Sprintf("feed%d/{x}", feedSeq.Add(1)), func(context.Context, live.Params) (live.Audience, error) {
		return "member", nil
	}).Values(func(context.Context, live.Params, live.Audience) (uint64, map[string]any, error) {
		return 3, obj, nil
	})
}

// A seed whose value under key does not decode into the slice's type is
// an error, and seeds nothing.
func TestLiveFeedRefusesASeedThatDoesNotDecode(t *testing.T) {
	a := NewApp()
	ch := feedChannel(a, map[string]any{"n": "twelve"})
	n := store.New(fmt.Sprintf("feedbad%d", feedSeq.Add(1))).Int("n", 5)
	ctx := store.WithValues(liveAs("u1"))
	out, err := live.Feed(ctx, ch, live.Params{"x": "1"}, "n", n)
	if err == nil || out != "" {
		t.Fatalf("Feed of a string into an int slice answered %q, %v; want an error", out, err)
	}
	if v := n.Value(ctx); v != 5 {
		t.Fatalf("a refused Feed seeded %d", v)
	}
	// A key the value lacks seeds the zero value.
	out, err = live.Feed(ctx, feedChannel(a, map[string]any{}), live.Params{"x": "1"}, "n", n)
	if err != nil || out == "" || n.Value(ctx) != 0 {
		t.Fatalf("Feed of a missing key: %q, %v, value %d", out, err, n.Value(ctx))
	}
}

// A key names a field of the channel's value, so a channel with no
// Values cannot feed one.
func TestLiveFeedRefusesAKeyWithoutValues(t *testing.T) {
	a := NewApp()
	ch := a.Live().Channel("novalues/{x}", func(context.Context, live.Params) (live.Audience, error) { return "member", nil })
	s := store.New(fmt.Sprintf("feedkey%d", feedSeq.Add(1))).String("s", "")
	out, err := live.Feed(store.WithValues(liveAs("u1")), ch, live.Params{"x": "1"}, "s", s)
	if err == nil || out != "" || !strings.Contains(err.Error(), "Values") {
		t.Fatalf("Feed of key s on a channel with no Values answered %q, %v", out, err)
	}
}

func TestLiveValuesNilPanics(t *testing.T) {
	a := NewApp()
	ch := a.Live().Channel("nilvalues/{x}", func(context.Context, live.Params) (live.Audience, error) { return "member", nil })
	assertLivePanic(t, "Values(nil)", func() { ch.Values(nil) })
}

// A writer learns of a Notify on an address only when its own join, run
// after the commit, admits it: u2 in t1 writes rcpt/1 but memberInT1
// refuses u2, so its answer carries no receipt.
func TestLiveReceiptNeedsTheWritersJoin(t *testing.T) {
	a := NewApp()
	a.Use(headerAuth)
	ch := a.Live().Channel("rcptjoin/{x}", memberInT1)
	a.router.Post("/rcpt-notify", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := ch.Notify(r.Context(), live.Params{"x": "1"}); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	for uid, want := range map[string]bool{"u1": true, "u2": false} {
		req := httptest.NewRequest(http.MethodPost, "/rcpt-notify", nil)
		req.Header.Set("X-Test-User", uid)
		req.Header.Set("X-Test-Tenant", "t1")
		req.Header.Set(livehub.WantHeader, livehub.EncodeJoin([]string{"rcptjoin/1"}))
		rec := httptest.NewRecorder()
		a.router.ServeHTTP(rec, req)
		raw := rec.Header().Get(livehub.ChangesHeader)
		if rec.Code != http.StatusNoContent || (raw != "") != want {
			t.Errorf("%s: write answered %d with receipt %q, want a receipt %v", uid, rec.Code, raw, want)
		}
	}
}
