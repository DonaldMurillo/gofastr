package handler_test

import (
	"context"
	"errors"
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

func TestContextSlotsKeepWhatWasStored(t *testing.T) {
	bare := context.Background()
	ctx := handler.SetTenantID(handler.SetCredential(bare, "sha256:abc"), "tenant-7")
	if handler.GetTenantID(bare) != "" || handler.GetTenantID(ctx) != "tenant-7" || handler.Credential(ctx) != "sha256:abc" {
		t.Fatalf("tenant id %q, credential %q", handler.GetTenantID(ctx), handler.Credential(ctx))
	}
	signedIn := handler.SetUser(ctx, "user-1")
	if handler.Credential(signedIn) != "" || handler.GetTenantID(signedIn) != "tenant-7" {
		t.Error("SetUser must clear the previous sign-in's credential and nothing else")
	}
	if _, read := handler.TrackUser(signedIn); read() != "user-1" {
		t.Errorf("TrackUser on a signed-in context read %v, want the user already there", read())
	}
	tracked, noted := handler.TrackSessionRefusal(ctx)
	handler.NoteSessionRefusal(bare)
	if noted() {
		t.Fatal("a refusal noted on an untracked context marked this one")
	}
	if handler.NoteSessionRefusal(tracked); !noted() {
		t.Fatal("NoteSessionRefusal did not mark the tracked context")
	}
	refuse := func(ctx context.Context) (context.Context, bool) { return ctx, false }
	guarded := handler.WithPrincipalCheck(bare, refuse)
	if _, ok := handler.RecheckPrincipal(guarded); ok {
		t.Fatal("a refusing principal check passed")
	}
	if _, ok := handler.RecheckPrincipal(handler.WithPrincipalCheck(guarded, nil)); !ok {
		t.Fatal("WithPrincipalCheck(nil) must remove the installed check")
	}
}

func TestSafeRelativePathOrAndTrailingDataDetail(t *testing.T) {
	for target, want := range map[string]string{"/next?x=1": "/next?x=1", "//evil.example": "/home", "https://evil.example/": "/home", "/a/../b": "/home"} {
		if got := handler.SafeRelativePathOr(target, "/home"); got != want {
			t.Errorf("SafeRelativePathOr(%q) = %q, want %q", target, got, want)
		}
	}
	trailing := handler.JSONTrailingData()
	if got := handler.JSONErrorDetail(trailing); got == nil || got.Error() != trailing.Error() {
		t.Errorf("JSONErrorDetail(JSONTrailingData()) = %v, want its own phrase %v", got, trailing)
	}
	if generic := handler.JSONErrorDetail(errors.New("boom")); generic.Error() == trailing.Error() || generic.Error() == "boom" {
		t.Errorf("an unknown decode error read %q", generic)
	}
}
