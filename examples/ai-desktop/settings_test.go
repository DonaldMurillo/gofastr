package main

import (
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
