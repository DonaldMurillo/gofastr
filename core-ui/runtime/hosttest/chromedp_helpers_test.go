package hosttest

import (
	"context"
	"fmt"
	"testing"

	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

// activeElementExpr names the focused element by id, or by tag name when
// it has none.
const activeElementExpr = `document.activeElement.id || document.activeElement.tagName`

// run runs actions on ctx and fails the test on the first error.
func run(t *testing.T, ctx context.Context, actions ...chromedp.Action[chromedp.Void]) {
	t.Helper()
	if err := chromedp.Do(ctx, actions...); err != nil {
		t.Fatal(err)
	}
}

// tab presses Tab, with Shift held when reverse.
func tab(reverse bool) chromedp.Action[chromedp.Void] {
	modifiers := chromedp.ModifierNone
	if reverse {
		modifiers = chromedp.ModifierShift
	}
	return chromedp.KeyEvent(kb.Tab, chromedp.KeyModifiers(modifiers))
}

// focusAndTab focuses the element with id start, then presses Tab, with
// Shift held when reverse.
func focusAndTab(start string, reverse bool) chromedp.Action[chromedp.Void] {
	return chromedp.Steps(
		chromedp.Evaluate[chromedp.Void](fmt.Sprintf(`document.getElementById(%q).focus()`, start)),
		tab(reverse),
	)
}
