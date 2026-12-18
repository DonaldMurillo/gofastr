package store

import (
	"context"
	"strings"
	"testing"
)

// mustPanicNaming runs fn and fails unless it panics with a message
// naming name.
func mustPanicNaming(t *testing.T, name, what string, fn func()) {
	t.Helper()
	defer func() {
		r := recover()
		msg, _ := r.(string)
		if r == nil || !strings.Contains(msg, name) {
			t.Errorf("%s: want a panic naming %s, got %v", what, name, r)
		}
	}()
	fn()
}

// A slice a live feed fills on this page holds a value other people
// wrote, so it renders as text only: BindHTML panics, whether it runs
// after the claim or before it, while Bind keeps working and another
// request without the claim may still bind it as HTML.
func TestClaimedSliceRefusesBindHTML(t *testing.T) {
	sl := New("claimhtml").String("note", "<b>x</b>")
	ctx := WithValues(context.Background())
	if !Claim(ctx, sl.Name(), "doc/1") {
		t.Fatal("the first claim was refused")
	}
	mustPanicNaming(t, sl.Name(), "BindHTML after the claim", func() { _ = sl.BindHTML(ctx, "div", nil) })
	if got := string(sl.Bind(ctx, "span", nil)); !strings.Contains(got, "&lt;b&gt;") {
		t.Errorf("Bind of the claimed slice = %s, want the value escaped", got)
	}
	other := WithValues(context.Background())
	if got := string(sl.BindHTML(other, "div", nil)); !strings.Contains(got, "<b>x</b>") {
		t.Errorf("BindHTML on a page without the claim = %s", got)
	}
	mustPanicNaming(t, sl.Name(), "a claim after BindHTML", func() { Claim(other, sl.Name(), "doc/1") })
}
