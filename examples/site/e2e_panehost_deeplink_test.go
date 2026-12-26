package main

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// The contract PaneHost deep-linking promises is that a URL carrying
// ?pane= renders the pane open FROM THE SERVER. Asserting that in a
// browser would not distinguish "server rendered it open" from "the
// runtime opened it after hydration", which is the whole difference,
// the second is a flash of closed pane on every shared link. So this
// half runs over plain HTTP with no JavaScript at all.
// paneHostOpenClass reports whether the workspace's pane host root
// carries the open modifier as a WHOLE class token, so a doubled
// prefix (ffui-pane-host--…) cannot satisfy the check by substring.
func paneHostOpenClass(html string) bool {
	i := strings.Index(html, `data-hui-panehost`)
	if i < 0 {
		return false
	}
	// The whole opening tag: attributes render in sorted order, so the
	// class attribute may sit BEFORE the marker.
	start := strings.LastIndex(html[:i], "<")
	end := strings.Index(html[i:], ">")
	if start < 0 || end < 0 {
		return false
	}
	tag := html[start : i+end]
	k := strings.Index(tag, `class="`)
	if k < 0 {
		return false
	}
	val := tag[k+len(`class="`):]
	if j := strings.Index(val, `"`); j >= 0 {
		val = val[:j]
	}
	for _, tok := range strings.Fields(val) {
		if tok == "fui-pane-host--secondary-open" {
			return true
		}
	}
	return false
}

func TestWorkspaceDeepLinkRendersServerSide(t *testing.T) {
	t.Parallel()
	base := siteE2EServer(t)

	get := func(t *testing.T, path string) string {
		t.Helper()
		resp, err := http.Get(base + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		return string(body)
	}

	t.Run("open and filled", func(t *testing.T) {
		html := get(t, "/examples/workspace?pane=secondary:4021")
		if !paneHostOpenClass(html) {
			t.Error("deep-linked pane did not render open")
		}
		// Content, not just the column: the ticket body has to be in the
		// first response or the link still flashes empty.
		if !strings.Contains(html, "SSO login") {
			t.Error("deep-linked pane rendered open but empty")
		}
		if !strings.Contains(html, `data-hui-pane-deeplink="pane"`) {
			t.Error("host is missing the deep-link marker the runtime keys off")
		}
	})

	t.Run("no param renders closed", func(t *testing.T) {
		html := get(t, "/examples/workspace")
		if paneHostOpenClass(html) {
			t.Error("pane rendered open without a deep link")
		}
		if !strings.Contains(html, "Select a ticket") {
			t.Error("expected the empty state")
		}
	})

	// An edited or stale URL must degrade to the ordinary page, never
	// error and never echo the key back into the document.
	t.Run("unknown ticket degrades", func(t *testing.T) {
		html := get(t, "/examples/workspace?pane=secondary:not-a-ticket")
		if paneHostOpenClass(html) {
			t.Error("unknown key should not open the pane")
		}
		if strings.Contains(html, "not-a-ticket") {
			t.Error("unresolved key was reflected into the page")
		}
	})

	t.Run("bogus slot degrades", func(t *testing.T) {
		html := get(t, "/examples/workspace?pane=primary:4021")
		if paneHostOpenClass(html) {
			t.Error("primary is not an openable pane and must not deep-link")
		}
	})
}

// The browser half: opening writes the URL, Back closes, Forward
// restores both the pane AND its content (the replayed trigger re-runs
// the RPC). The tertiary pane is deliberately unkeyed, so opening it
// must leave the URL alone.
func TestWorkspaceDeepLinkRoundTrip(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)

	const row = `document.querySelector('button[data-hui-pane-key="4021"]')`
	const paneParam = `new URL(location.href).searchParams.get('pane')`
	const secOpen = `document.querySelector('[data-hui-pane="secondary"]').hasAttribute('hidden') === false`
	const terOpen = `document.querySelector('[data-hui-pane="tertiary"]').hasAttribute('hidden') === false`
	const detail = `document.querySelector('[data-cui-signal="ws-ticket"]').textContent`

	var afterOpen, afterBack, afterFwd string
	var openState, backState, fwdState bool
	var detailAfterFwd, paramAfterTertiary string

	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/examples/workspace"),
		pageReady(),
		chromedp.WaitVisible(`button[data-hui-pane-key="4021"]`),

		// Open: pane shows and the URL records which one. The row's RPC
		// fills the detail region; it lands before the next step so it
		// cannot race the Back below.
		chromedp.Evaluate[chromedp.Void](row+`.click()`),
		waitFor(paneParam+` === 'secondary:4021' && `+secOpen+` && `+detail+`.includes('SSO login')`),
		pageReady(),
		chromedptest.EvalInto(paneParam, &afterOpen),
		chromedptest.EvalInto(secOpen, &openState),

		// The customer pane carries no key, so it must not disturb the
		// ticket's deep link.
		chromedp.Evaluate[chromedp.Void](`document.querySelector('[data-hui-pane-open-control="tertiary"]').click()`),
		// The URL write happens synchronously inside the open, so once
		// the tertiary pane shows, any URL change it made is visible.
		waitFor(terOpen),
		pageReady(),
		chromedptest.EvalInto(paneParam, &paramAfterTertiary),

		// Back closes.
		chromedp.Evaluate[chromedp.Void](`history.back()`),
		waitFor(`!`+paneParam+` && !(`+secOpen+`)`),
		pageReady(),
		chromedptest.EvalInto(paneParam, &afterBack),
		chromedptest.EvalInto(secOpen, &backState),

		// Forward reopens, and refills, which is the part a naive
		// implementation gets wrong (column back, content blank).
		chromedp.Evaluate[chromedp.Void](`history.forward()`),
		waitFor(paneParam+` === 'secondary:4021' && `+secOpen+` && `+detail+`.includes('SSO login')`),
		pageReady(),
		chromedptest.EvalInto(paneParam, &afterFwd),
		chromedptest.EvalInto(secOpen, &fwdState),
		chromedptest.EvalInto(detail, &detailAfterFwd),
	); err != nil {
		t.Fatal(err)
	}

	if afterOpen != "secondary:4021" {
		t.Errorf("open did not record the pane: pane=%q", afterOpen)
	}
	if !openState {
		t.Error("secondary pane is not open after the row click")
	}
	if paramAfterTertiary != "secondary:4021" {
		t.Errorf("unkeyed tertiary trigger changed the URL: pane=%q", paramAfterTertiary)
	}
	if afterBack != "" {
		t.Errorf("Back left the pane in the URL: pane=%q", afterBack)
	}
	if backState {
		t.Error("Back did not close the pane")
	}
	if afterFwd != "secondary:4021" {
		t.Errorf("Forward did not restore the URL: pane=%q", afterFwd)
	}
	if !fwdState {
		t.Error("Forward did not reopen the pane")
	}
	if !strings.Contains(detailAfterFwd, "SSO login") {
		t.Errorf("Forward reopened an empty pane — content was not replayed: %q", detailAfterFwd)
	}
}
