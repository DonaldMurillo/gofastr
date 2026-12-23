package uihost

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
	"github.com/DonaldMurillo/gofastr/internal/liveseam"
)

type idleConn struct{}

func (idleConn) Recheck(context.Context, []string, bool) bool { return true }
func (idleConn) AdmittedAs(context.Context) bool              { return true }
func (idleConn) Close()                                       {}

func signedIn(user, tenantID, session string) context.Context {
	ctx := tenant.SetTenantID(context.Background(), tenantID)
	return handler.SetCredential(handler.SetUser(ctx, &testPresenceUser{id: user}), session)
}

// Tabs share a stream under one tag, so any difference in who asks must
// change it, and a sign-in nobody named gets none.
func TestTabTagNamesOneViewer(t *testing.T) {
	ds := newDocRoomHost(t)
	alice := ds.tabTag(signedIn("alice", "t1", "s1"))
	if alice == "" || alice != ds.tabTag(signedIn("alice", "t1", "s1")) {
		t.Fatalf("one viewer's tag = %q, want the same one each time", alice)
	}
	for name, ctx := range map[string]context.Context{
		"another user":            signedIn("bob", "t1", "s1"),
		"another tenant":          signedIn("alice", "t2", "s1"),
		"another sign-in":         signedIn("alice", "t1", "s2"),
		"nobody":                  context.Background(),
		"a user run into another": signedIn("alicet1", "", "s1"),
	} {
		if got := ds.tabTag(ctx); got == "" || got == alice {
			t.Errorf("SECURITY: %s has the tag %q, alice's is %q", name, got, alice)
		}
	}
	if got := ds.tabTag(signedIn("alice", "t1", "")); got != "" {
		t.Errorf("SECURITY: a sign-in without a name shares under %q", got)
	}
	if got := newDocRoomHost(t).tabTag(signedIn("alice", "t1", "s1")); got == alice {
		t.Error("two hosts with their own keys give one tag")
	}

	if addr, _ := loadRoomPage(t, ds, "/", ""); !strings.Contains(addr, "&tab="+ds.tabTag(context.Background())) {
		t.Errorf("the page's stream address %q names no viewer", addr)
	}
	if addr, _ := loadRoomPage(t, ds, "/docs/42", ""); strings.Contains(addr, "tab=") {
		t.Errorf("a page with presence shares its stream: %q", addr)
	}
}

// A partial answer names who asked, so a page rendered for another viewer
// leaves that viewer's stream; an empty name is sent too.
func TestPartialNamesItsViewer(t *testing.T) {
	ds := newDocRoomHost(t)
	_, cookie := loadRoomPage(t, ds, "/", "")
	for name, ctx := range map[string]context.Context{
		"nobody": context.Background(), "alice": signedIn("alice", "t1", "s1"), "a sign-in without a name": signedIn("alice", "t1", ""),
	} {
		req := httptest.NewRequest(http.MethodGet, "/", nil).WithContext(ctx)
		req.Header.Set("X-Gofastr-Navigate", "1")
		req.AddCookie(&http.Cookie{Name: "__Host-gofastr-session", Value: cookie.Value})
		rec := httptest.NewRecorder()
		ds.ServeHTTP(rec, req)
		got := rec.Header().Values("X-Gofastr-Tab")
		if rec.Header().Get("X-Gofastr-Partial") != "true" || len(got) != 1 || got[0] != ds.tabTag(ctx) {
			t.Errorf("SECURITY: %s: status %d, X-Gofastr-Tab = %q, want %q", name, rec.Code, got, ds.tabTag(ctx))
		}
	}
}

// A stream opened after a sign-in under the address of a page rendered
// before it is marked, so the tabs that share it part.
func TestStreamOfAnotherViewerSaysMoved(t *testing.T) {
	ds := newDocRoomHost(t)
	addr, cookie := loadRoomPage(t, ds, "/", "")
	for name, tc := range map[string]struct {
		ctx  context.Context
		url  string
		want bool
	}{
		"the same viewer":   {context.Background(), addr, false},
		"a sign-in since":   {signedIn("alice", "", "s1"), addr, true},
		"a tag made up":     {context.Background(), addr + "x", true},
		"a page of its own": {signedIn("alice", "", "s1"), addr[:strings.Index(addr, "&tab=")], false},
	} {
		islands, ok := liveseam.IslandsOf(ds.Islands)
		if !ok {
			t.Fatal("the island manager takes no live hooks")
		}
		got := make(chan bool, 1)
		islands.SetLiveHooks(&liveseam.Hooks{Admit: func(ctx context.Context, _ url.Values, _ liveseam.Mailbox) (liveseam.Conn, string) {
			got <- liveseam.AsksForAnotherViewersTabs(ctx)
			return idleConn{}, `{"ready":1}`
		}})
		ctx, cancel := context.WithCancel(tc.ctx)
		req := httptest.NewRequest(http.MethodGet, tc.url, nil).WithContext(ctx)
		req.AddCookie(&http.Cookie{Name: "__Host-gofastr-session", Value: cookie.Value})
		done := make(chan struct{})
		go func() { ds.handleSSE(httptest.NewRecorder(), req); close(done) }()
		if moved := <-got; moved != tc.want {
			t.Errorf("%s: moved = %v, want %v", name, moved, tc.want)
		}
		cancel()
		<-done
	}
}
