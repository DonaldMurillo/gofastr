package main

import (
	"context"
	"testing"

	"github.com/chromedp/chromedp"
)

// labDo runs actions on ctx and stops the test on an error, naming
// the step that failed.
func labDo(t *testing.T, ctx context.Context, step string, actions ...chromedp.Action[chromedp.Void]) {
	t.Helper()
	if err := chromedp.Do(ctx, actions...); err != nil {
		t.Fatalf("%s: %v", step, err)
	}
}
