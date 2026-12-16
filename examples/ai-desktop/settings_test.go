package main

import (
	"context"
	"testing"

	"github.com/DonaldMurillo/gofastr/battery/ai/chatgpt"
	"github.com/DonaldMurillo/gofastr/battery/desktop"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/framework/localapp"
)

func TestSelectionBoundary(t *testing.T) {
	h := harness(t)
	h.Answer(desktop.DecisionAllow)
	for _, id := range []string{"", "api", "plan", "other"} {
		if h.Call("tickets", "connect", selection{Provider: id}).OK {
			t.Fatal("unconfigured", id)
		}
	}
	h.Call("tickets", "connect", selection{Provider: "demo"}).AssertOK(t)
	for _, input := range []any{
		selection{Provider: "api", Model: "demo", Tickets: []int{1}},
		map[string]any{"provider": "demo", "model": "demo", "tickets": []int{1}, "prompt": "arbitrary"},
		map[string]any{"provider": "demo", "model": "demo", "tickets": []int{1}, "url": "https://example.org"},
	} {
		if h.Call("tickets", "summarize", input).OK {
			t.Fatal("unapproved operation")
		}
	}
}

func TestOwnerAndRecovery(t *testing.T) {
	a := assistant{owner: func() string { return "local" }}
	ctx := handler.SetUser(t.Context(), localapp.ForID("other"))
	for _, m := range a.capability().Methods {
		if _, err := m.Handler(ctx, []byte(`{"provider":"demo"}`)); err == nil {
			t.Fatal(m.Name)
		}
	}
	h := harness(t)
	h.Answer(desktop.DecisionAllowOnce, desktop.DecisionDeny)
	demo := selection{Provider: "demo", Model: "demo"}
	h.Call("tickets", "connect", demo).AssertOK(t)
	h.Call("tickets", "summarize", demo).AssertCode(t, "denied")
	h.Call("tickets", "cancel", nil).AssertOK(t)
	h.Call("tickets", "disconnect", demo).AssertOK(t)
}

type localSlot struct{ locked bool }

func (*localSlot) HostID() string                            { return "test" }
func (*localSlot) Read() ([]byte, error)                     { return nil, nil }
func (*localSlot) OpenBrowser(context.Context, string) error { return denied }
func (s *localSlot) Write([]byte) error {
	if s.locked {
		return denied
	}
	return nil
}

func TestBlockedPlanRecovery(t *testing.T) {
	slot := &localSlot{}
	session, err := chatgpt.New("Test", slot)
	if err != nil {
		t.Fatal(err)
	}
	// A failed protected write blocks the session, just as during consent.
	slot.locked = true
	ctx := t.Context()
	if session.Disconnect(ctx) == nil {
		t.Fatal("write succeeded while locked")
	}
	a := assistant{options: options{plan: true}, planSession: session}
	input := []byte(`{"provider":"plan"}`)
	result, err := a.call(ctx, "connect", input)
	if err != nil || result.(connection).Problem != "storage" || a.provider != nil {
		t.Fatal("expected recovery without inference access")
	}
	if _, err = a.call(ctx, "disconnect", input); err == nil {
		t.Fatal("cannot clear locked storage")
	}
	slot.locked = false
	if _, err = a.call(ctx, "disconnect", input); err != nil {
		t.Fatal(err)
	}
	if status, err := session.Status(ctx); err != nil || status.Connected {
		t.Fatal("session did not recover")
	}
	if _, err = a.connect(ctx, "demo"); err != nil {
		t.Fatal(err)
	}
}
