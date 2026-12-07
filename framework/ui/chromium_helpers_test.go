//go:build chromium

package ui

import (
	"context"
	"testing"

	"github.com/chromedp/chromedp"
)

// run runs actions on ctx and fails the test on the first error.
func run(t *testing.T, ctx context.Context, actions ...chromedp.Action[chromedp.Void]) {
	t.Helper()
	if err := chromedp.Do(ctx, actions...); err != nil {
		t.Fatal(err)
	}
}

// runf runs actions on ctx and fails the test on the first error,
// prefixed with what the actions were doing.
func runf(t *testing.T, ctx context.Context, what string, actions ...chromedp.Action[chromedp.Void]) {
	t.Helper()
	if err := chromedp.Do(ctx, actions...); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}
