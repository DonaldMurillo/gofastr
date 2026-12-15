package main

import (
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/framework/localapp"
	"testing"

	"github.com/DonaldMurillo/gofastr/battery/desktop"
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
