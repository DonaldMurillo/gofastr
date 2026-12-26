package headless

// The two toggle buttons follow the APG toggle-button pattern: one
// accessible name that never changes, and aria-pressed carrying the
// state. Read from the browser's own accessibility tree, the name a
// screen reader announces, not from an attribute the name might ignore.

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/cdproto/accessibility"
	"github.com/chromedp/chromedp"
)

// axNameOf returns the computed accessible name of the first element
// matching sel.
func axNameOf(t *testing.T, ctx context.Context, sel string) string {
	t.Helper()
	var nodes []*chromedp.Node
	if err := chromedp.Do(ctx, chromedptest.Into(&nodes, chromedp.Nodes(chromedp.CSS(sel)))); err != nil {
		t.Fatalf("finding %s: %v", sel, err)
	}
	var name string
	if err := chromedp.Do(ctx, chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
		ax, err := chromedp.Call(ctx, accessibility.GetPartialAXTree, accessibility.GetPartialAXTreeParams{BackendNodeID: nodes[0].BackendNodeID, FetchRelatives: new(false)})
		if err != nil {
			return err
		}
		if len(ax.Nodes) == 0 || ax.Nodes[0].Name == nil {
			return nil
		}
		return json.Unmarshal(ax.Nodes[0].Name.Value, &name)
	})); err != nil {
		t.Fatalf("reading the accessible name of %s: %v", sel, err)
	}
	return name
}

func TestE2E_ToggleButtonsKeepOneAccessibleName(t *testing.T) {
	t.Parallel()
	toggle := ToggleAction(ToggleActionProps{
		Endpoint: "/__hui/ok", IdleLabel: "Watch", CommittedLabel: "Watching", AllowUntoggle: true,
	}, nil)
	b := startBehaviorServer(t, string(toggle))
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, moduleLoadedExpr) {
		t.Fatal("the module never loaded")
	}

	const btn = `[data-hui-action]`
	if got := axNameOf(t, ctx, btn); got != "Watch" {
		t.Fatalf("idle toggle is named %q, want Watch", got)
	}
	if err := chromedp.Do(ctx, chromedp.Click(chromedp.CSS(btn))); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, `document.querySelector('[data-hui-action]').getAttribute('data-state') === 'committed'`) {
		t.Fatal("the toggle never committed")
	}
	if got := evalString(t, ctx, `document.querySelector('[data-hui-action]').getAttribute('aria-pressed')`); got != "true" {
		t.Fatalf("committed toggle has aria-pressed=%q, want true", got)
	}
	if got := axNameOf(t, ctx, btn); got != "Watch" {
		t.Fatalf("committed toggle is named %q, want Watch: the name stays and aria-pressed says it is on", got)
	}
	if got := evalString(t, ctx, `String(document.querySelector('[data-hui-action-done]').hidden)`); got != "false" {
		t.Fatal("the committed label is not shown: the visible label still flips")
	}
	if err := chromedp.Do(ctx, chromedp.Click(chromedp.CSS(btn))); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, `document.querySelector('[data-hui-action]').getAttribute('data-state') === 'idle'`) {
		t.Fatal("the toggle never untoggled")
	}
	if got := axNameOf(t, ctx, btn); got != "Watch" {
		t.Fatalf("untoggled toggle is named %q, want Watch", got)
	}
}

func TestE2E_PasswordRevealSwapsAccessibleName(t *testing.T) {
	t.Parallel()
	pw := Password(PasswordProps{Name: "pw", ID: "pw"}, nil)
	b := startBehaviorServer(t, string(pw))
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, moduleLoadedExpr) {
		t.Fatal("the module never loaded")
	}

	const reveal = `[data-hui-reveal]`
	if got := axNameOf(t, ctx, reveal); got != "Show password" {
		t.Fatalf("masked reveal button is named %q, want Show password", got)
	}
	if err := chromedp.Do(ctx, chromedp.Click(chromedp.CSS(reveal))); err != nil {
		t.Fatal(err)
	}
	if got := evalString(t, ctx, `String(document.querySelector('[data-hui-reveal]').hasAttribute('aria-pressed'))`); got != "false" {
		t.Fatalf("revealed password's button must not set aria-pressed, got hasAttribute=%q", got)
	}
	if got := axNameOf(t, ctx, reveal); got != "Hide password" {
		t.Fatalf("revealed password button is named %q, want Hide password", got)
	}
	if got := evalString(t, ctx, `document.querySelector('[data-hui-reveal]').textContent`); got != "Hide" {
		t.Fatalf("revealed password button text = %q, want Hide", got)
	}
	if err := chromedp.Do(ctx, chromedp.Click(chromedp.CSS(reveal))); err != nil {
		t.Fatal(err)
	}
	if got := axNameOf(t, ctx, reveal); got != "Show password" {
		t.Fatalf("re-masked password button is named %q, want Show password", got)
	}
	if got := evalString(t, ctx, `document.querySelector('[data-hui-reveal]').textContent`); got != "Show" {
		t.Fatalf("re-masked password button text = %q, want Show", got)
	}
}
