package handler_test

import (
	"context"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/handler"
)

func TestTrackUserObservesDownstreamSetUser(t *testing.T) {
	ctx, read := handler.TrackUser(context.Background())
	if got := read(); got != nil {
		t.Fatalf("before SetUser = %v, want nil", got)
	}
	// Downstream middleware derives a child context when attaching the user.
	child := handler.SetUser(ctx, "user-42")
	if got, ok := handler.GetUser(child); !ok || got != "user-42" {
		t.Fatalf("GetUser(child) = (%v, %v), want (user-42, true)", got, ok)
	}
	if got := read(); got != "user-42" {
		t.Fatalf("read() after downstream SetUser = %v, want user-42", got)
	}
	// Updating the user in a deeper context updates the slot.
	_ = handler.SetUser(child, "user-99")
	if got := read(); got != "user-99" {
		t.Fatalf("read() after second SetUser = %v, want user-99", got)
	}
}
