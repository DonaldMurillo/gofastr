package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/battery/ai"
	"github.com/DonaldMurillo/gofastr/battery/desktop"
	"github.com/DonaldMurillo/gofastr/framework/localapp"
)

func testProject(t *testing.T) localProject {
	t.Helper()
	db, err := localapp.OpenDB(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	p := localProject{db: db, owner: "one"}
	if err := initProject(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestReviewAndConfirm(t *testing.T) {
	h := harness(t)
	h.Answer(desktop.DecisionAllow, desktop.DecisionAllow)
	req := selection{Provider: "demo", Model: "demo", Tickets: []int{1, 2}}
	h.Call("tickets", "connect", req).AssertOK(t)
	var draft review
	h.Call("tickets", "draft", req).MustResult(t, &draft)
	if draft.ID == "" || validate(draft.Draft) != nil {
		t.Fatal("invalid draft")
	}
	if h.Call("tickets", "confirm", req).OK {
		t.Fatal("missing review ID")
	}
	h.Call("tickets", "draft", req).MustResult(t, &draft)
	req.Review = draft.ID
	h.Call("tickets", "confirm", req).AssertOK(t)
	if h.Call("tickets", "confirm", req).OK {
		t.Fatal("replay")
	}
	h.Get("/").AssertContains(t, draft.Draft.Title)
}

func TestUntrustedResult(t *testing.T) {
	p := testProject(t)
	a := assistant{options: options{project: p}, selected: "custom"}
	req := selection{Provider: "custom", Model: "m", Tickets: []int{1}}
	for _, bad := range []string{`{"title":"x","body":"y","owner":"two"}`, `{"title":"","body":"y"}`, `{"title":"x","body":"y"}{}`} {
		a.provider = ai.Fake{Model: ai.Model{ID: "m"}, Chunks: []string{bad}}
		if _, err := a.generate(t.Context(), req, true); err == nil || a.pending != nil {
			t.Fatal("untrusted result")
		}
	}
	other := localProject{db: p.db, owner: "two"}
	if _, err := selected(t.Context(), other, req.Tickets); err == nil {
		t.Fatal("cross owner")
	}
	items, err := p.list(t.Context())
	if err != nil || len(items) != 2 {
		t.Fatal("unexpected write")
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestSharedData(t *testing.T) {
	local := testProject(t)
	key := strings.Repeat("a", 32)
	service := projectHandler(local, key)
	p := sharedProject{key: key, transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != address || r.URL.Path != projectPath || r.Header.Get("Authorization") != "Bearer "+key {
			t.Fatal("unexpected request")
		}
		w := httptest.NewRecorder()
		service.ServeHTTP(w, r)
		return w.Result(), nil
	})}
	ctx := t.Context()
	if err := p.create(ctx, ticket{"One", "Review"}); err != nil {
		t.Fatal(err)
	}
	items, err := p.list(ctx)
	if err != nil || len(items) != 3 {
		t.Fatal("shared tickets", err)
	}
	r := httptest.NewRequest("POST", "http://"+address+projectPath, io.NopCloser(strings.NewReader("{}")))
	w := httptest.NewRecorder()
	service.ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatal(w.Code)
	}
}

type countingProject struct {
	project
	writes int
}

func (p *countingProject) create(context.Context, ticket) error { p.writes++; return nil }

func TestConfirmationConsumedBeforeWrite(t *testing.T) {
	p := &countingProject{}
	a := assistant{options: options{project: p}, pending: &review{ID: "one", Draft: ticket{"Title", "Body"}}}
	if err := a.confirm(t.Context(), "one"); err != nil {
		t.Fatal(err)
	}
	if err := a.confirm(t.Context(), "one"); err == nil || p.writes != 1 {
		t.Fatal("replayed confirmation reached project")
	}
}

func TestDenyCreate(t *testing.T) {
	h := harness(t)
	h.Answer(desktop.DecisionAllow, desktop.DecisionDeny)
	req := selection{Provider: "demo", Model: "demo", Tickets: []int{1}}
	h.Call("tickets", "connect", req).AssertOK(t)
	var draft review
	h.Call("tickets", "draft", req).MustResult(t, &draft)
	req.Review = draft.ID
	h.Call("tickets", "confirm", req).AssertCode(t, "denied")
}

func TestRejectAmbiguousWrite(t *testing.T) {
	p := &countingProject{}
	key := strings.Repeat("x", 32)
	r := httptest.NewRequest("POST", "http://"+address+projectPath, strings.NewReader(`{"title":"one","title":"two","body":"body"}`))
	r.Header.Set("Authorization", "Bearer "+key)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	projectHandler(p, key).ServeHTTP(w, r)
	if w.Code != 400 || p.writes != 0 {
		t.Fatal("ambiguous write")
	}
}
