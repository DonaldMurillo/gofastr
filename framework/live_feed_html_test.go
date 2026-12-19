package framework

import (
	"fmt"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/store"
	"github.com/DonaldMurillo/gofastr/framework/live"
)

// recoverStore runs fn and returns what it panicked with, "" when it did
// not panic.
func recoverStore(fn func()) (msg string) {
	defer func() {
		if r := recover(); r != nil {
			msg = fmt.Sprint(r)
		}
	}()
	fn()
	return ""
}

// A slice live.Feed fills holds a value other people wrote: rendering it
// with BindHTML panics on the page, in either order, so the value never
// reaches the first paint as markup; Bind escapes it.
func TestLiveFeedSliceRefusesBindHTML(t *testing.T) {
	a := NewApp()
	const bad = `<img src=x onerror=alert(1)>`
	ch := feedChannel(a, map[string]any{"s": bad})
	s := store.New(fmt.Sprintf("feedhtml%d", feedSeq.Add(1))).String("s", "")
	ctx := store.WithValues(liveAs("u1"))
	if _, err := live.Feed(ctx, ch, live.Params{"x": "1"}, "s", s); err != nil {
		t.Fatal(err)
	}
	if msg := recoverStore(func() { _ = s.BindHTML(ctx, "div", nil) }); !strings.Contains(msg, s.Name()) {
		t.Fatalf("BindHTML of a fed slice: recovered %q, want a panic naming %s", msg, s.Name())
	}
	if got := string(s.Bind(ctx, "span", nil)); strings.Contains(got, "<img") {
		t.Fatalf("Bind of a fed slice rendered markup: %s", got)
	}
	other := store.WithValues(liveAs("u1"))
	_ = s.BindHTML(other, "div", nil)
	if msg := recoverStore(func() { _, _ = live.Feed(other, ch, live.Params{"x": "1"}, "s", s) }); !strings.Contains(msg, s.Name()) {
		t.Fatalf("Feed into a slice BindHTML rendered: recovered %q, want a panic naming %s", msg, s.Name())
	}
}
