package main

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/battery/desktop"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/framework/localapp"
)

func TestWrongOwner(t *testing.T) {
	a := assistant{owner: func() string { return "local" }}
	ctx := handler.SetUser(t.Context(), localapp.ForID("other"))
	for _, m := range a.capability().Methods {
		if _, err := m.Handler(ctx, []byte(`{"provider":"demo"}`)); err == nil {
			t.Fatal(m.Name)
		}
	}
}

func newDemo(t *testing.T) *assistant {
	t.Helper()
	a := &assistant{options: options{project: testProject(t)}}
	if _, err := a.call(t.Context(), "connect", []byte(`{"provider":"demo"}`)); err != nil {
		t.Fatal(err)
	}
	return a
}

const summaryInput = `{"provider":"demo","model":"demo","tickets":[1],"operation":"current"}`

func TestLateCancelAndConcurrentStart(t *testing.T) {
	a := newDemo(t)
	a.emit = func(string) error {
		if _, err := a.call(t.Context(), "connect", []byte(`{"provider":"demo"}`)); err == nil {
			t.Fatal("overlapping operation accepted")
		}
		if _, err := a.call(t.Context(), "cancel", []byte(`{"operation":"previous"}`)); err != nil {
			t.Fatal(err)
		}
		return nil
	}
	got, err := a.call(t.Context(), "summarize", []byte(summaryInput))
	if err != nil || !strings.Contains(got.(string), "duplicates") {
		t.Fatal("a stale cancel interrupted the new summary")
	}
}

func TestCancelDuringLastUpdate(t *testing.T) {
	a := newDemo(t)
	cancelled := false
	a.emit = func(text string) error {
		if strings.Contains(text, "repeated imports.") {
			cancelled = true
			_, err := a.call(t.Context(), "cancel", []byte(`{"operation":"current"}`))
			return err
		}
		return nil
	}
	result, err := a.call(t.Context(), "summarize", []byte(summaryInput))
	if !cancelled || err != desktop.ErrCancelled || result != nil {
		t.Fatal("cancel lost during final update")
	}
}

func TestFailedUpdate(t *testing.T) {
	a := newDemo(t)
	emitted := false
	a.emit = func(string) error { emitted = true; return denied }
	if _, err := a.call(t.Context(), "summarize", []byte(summaryInput)); !emitted || err == nil {
		t.Fatal("failed update accepted")
	}
}
