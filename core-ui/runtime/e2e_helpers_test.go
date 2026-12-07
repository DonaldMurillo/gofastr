package runtime

import (
	"context"
	"testing"

	"github.com/chromedp/chromedp"
)

// mustDo runs actions in ctx and fails the test with the error.
func mustDo(t testing.TB, ctx context.Context, actions ...chromedp.Action[chromedp.Void]) {
	t.Helper()
	if err := chromedp.Do(ctx, actions...); err != nil {
		t.Fatal(err)
	}
}

// mustDof runs actions in ctx and fails the test with msg and the error.
func mustDof(t testing.TB, ctx context.Context, msg string, actions ...chromedp.Action[chromedp.Void]) {
	t.Helper()
	if err := chromedp.Do(ctx, actions...); err != nil {
		t.Fatalf("%s: %v", msg, err)
	}
}
