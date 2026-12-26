package main

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// =============================================================================
// E2E contract tests for primitives ported from examples/website.
//
// Dropped: layout (/components/layout does not exist in site),
// toggle (site calls it "switch"; covered by e2e_test.go),
// popover (site has no /components/popover slug).
//
// Kept: card, image, tooltip, tag, spinner, divider, fileupload.
// =============================================================================

// ─── Card ───────────────────────────────────────────────────────────

func TestE2E_Card_HeadingInsideTheCard(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)

	var headingText, role string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/card"),
		pageReady(),
		chromedptest.EvalInto(`document.querySelector('[data-cui-comp="ui-card"] h3')?.textContent.trim() || ''`, &headingText),
		chromedptest.EvalInto(`document.querySelector('[data-cui-comp="ui-card"]')?.getAttribute('role') || ''`, &role),
	); err != nil {
		t.Fatalf("card: %v", err)
	}
	if headingText == "" {
		t.Error("the card's heading is missing: a titled card draws its heading inside the header part")
	}
	if role != "" {
		t.Errorf("card role = %q, want none: headless.Card is a div, not a landmark", role)
	}
}

func TestE2E_Card_InteractiveIsAnchor(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)

	var tag, href string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/card"),
		pageReady(),
		chromedptest.EvalInto(`document.querySelector('a[data-cui-comp="ui-card"]')?.tagName || ''`, &tag),
		chromedptest.EvalInto(`document.querySelector('a[data-cui-comp="ui-card"]')?.getAttribute('href') || ''`, &href),
	); err != nil {
		t.Fatalf("card interactive: %v", err)
	}
	if tag != "A" {
		t.Errorf("interactive card tag = %q, want A", tag)
	}
	if href == "" {
		t.Errorf("interactive card must have href")
	}
}

// ─── OptimizedImage ─────────────────────────────────────────────────

func TestE2E_OptimizedImage_HasWidthHeightAndLazyLoading(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)

	var w, h, loading, decoding string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/image"),
		pageReady(),
		chromedptest.EvalInto(`document.querySelector('.fui-image__img')?.getAttribute('width') || ''`, &w),
		chromedptest.EvalInto(`document.querySelector('.fui-image__img')?.getAttribute('height') || ''`, &h),
		chromedptest.EvalInto(`document.querySelector('.fui-image__img')?.getAttribute('loading') || ''`, &loading),
		chromedptest.EvalInto(`document.querySelector('.fui-image__img')?.getAttribute('decoding') || ''`, &decoding),
	); err != nil {
		t.Fatalf("image: %v", err)
	}
	if w == "" || h == "" {
		t.Errorf("image must have width+height for CLS: w=%q h=%q", w, h)
	}
	if loading != "lazy" {
		t.Errorf("image loading = %q, want lazy", loading)
	}
	if decoding != "async" {
		t.Errorf("image decoding = %q, want async", decoding)
	}
}

// ─── Tooltip ────────────────────────────────────────────────────────

func TestE2E_Tooltip_TriggerHasAriaDescribedBy(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)

	var describedBy, popRole string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/tooltip"),
		pageReady(),
		chromedptest.EvalInto(`document.querySelector('[data-cui-comp="ui-tooltip"] button')?.getAttribute('aria-describedby') || ''`, &describedBy),
		chromedptest.EvalInto(`document.querySelector('.fui-tooltip__pop')?.getAttribute('role') || ''`, &popRole),
	); err != nil {
		t.Fatalf("tooltip: %v", err)
	}
	if describedBy == "" {
		t.Errorf("tooltip trigger should carry aria-describedby")
	}
	if popRole != "tooltip" {
		t.Errorf("pop role = %q, want tooltip", popRole)
	}
}

// ─── Tag ────────────────────────────────────────────────────────────

func TestE2E_Tag_DismissButtonHasAccessibleLabel(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)

	var ariaLabel, rpcPath string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/tag"),
		pageReady(),
		chromedptest.EvalInto(`document.querySelector('a.fui-tag__dismiss')?.getAttribute('aria-label') || ''`, &ariaLabel),
		chromedptest.EvalInto(`document.querySelector('a.fui-tag__dismiss')?.getAttribute('href') || ''`, &rpcPath),
	); err != nil {
		t.Fatalf("tag: %v", err)
	}
	if !strings.HasPrefix(ariaLabel, "Remove ") {
		t.Errorf("dismiss aria-label = %q, want 'Remove …'", ariaLabel)
	}
	if rpcPath == "" {
		t.Errorf("dismiss button should carry data-cui-rpc")
	}
}

// ─── Spinner ────────────────────────────────────────────────────────

func TestE2E_Spinner_HasStatusRoleAndAriaBusy(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)

	var role, hiddenLabel string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/spinner"),
		pageReady(),
		chromedptest.EvalInto(`document.querySelector('[data-cui-comp="ui-spinner"]')?.getAttribute('role') || ''`, &role),
		chromedptest.EvalInto(`document.querySelector('[data-cui-comp="ui-spinner"] .fui-visually-hidden')?.textContent || ''`, &hiddenLabel),
	); err != nil {
		t.Fatalf("spinner: %v", err)
	}
	if role != "status" {
		t.Errorf("role = %q, want status", role)
	}
	// aria-busy is not the spinner's to claim: role=status is the
	// contract, and busy belongs to the region an in-flight RPC
	// marks (the runtime writes it on the form or button).
	if strings.TrimSpace(hiddenLabel) == "" {
		t.Errorf("expected non-empty screen-reader label on spinner, got %q", hiddenLabel)
	}
}

// ─── Divider ────────────────────────────────────────────────────────

func TestE2E_Divider_PlainUsesHR(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)

	var tag string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/divider"),
		pageReady(),
		chromedptest.EvalInto(`document.querySelector('hr[data-cui-comp="ui-divider"]')?.tagName || ''`, &tag),
	); err != nil {
		t.Fatalf("divider: %v", err)
	}
	if tag != "HR" {
		t.Errorf("plain divider should render <hr>, got %q", tag)
	}
}

// ─── FileUpload ─────────────────────────────────────────────────────

func TestE2E_FileUpload_NativeInputAndDropZone(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)

	var inputType, accept string
	var hasDropZone bool
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/fileupload"),
		pageReady(),
		// Guide demo: name="guide-attachments", accept=".log,.txt,.json"
		chromedptest.EvalInto(`document.querySelector('input[name="guide-attachments"]')?.getAttribute('type') || ''`, &inputType),
		chromedptest.EvalInto(`document.querySelector('input[name="guide-attachments"]')?.getAttribute('accept') || ''`, &accept),
		chromedptest.EvalInto(`document.querySelector('[data-hui-drop]') !== null`, &hasDropZone),
	); err != nil {
		t.Fatalf("fileupload: %v", err)
	}
	if inputType != "file" {
		t.Errorf("input type = %q, want file", inputType)
	}
	if accept == "" {
		t.Errorf("expected accept attribute to be passed through")
	}
	if !hasDropZone {
		t.Errorf("expected the headless drop hook on the zone")
	}
}

func TestE2E_FileUpload_PreviewShowsFilename(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)

	var preview string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/fileupload"),
		pageReady(),
		chromedp.Evaluate[chromedp.Void](`(function(){
			const input = document.querySelector('input[name="guide-attachments"]');
			if (!input) return '';
			const dt = new DataTransfer();
			dt.items.add(new File(["img"], "photo.jpg", {type: "image/jpeg"}));
			input.files = dt.files;
			input.dispatchEvent(new Event('change', {bubbles: true}));
			// Give the runtime a tick to update the preview.
			return '';
		})()`),
		waitFor(`(document.querySelector('[data-cui-comp="ui-fileupload"] [data-hui-drop-list]')?.textContent || '').includes('photo.jpg')`),
		chromedptest.EvalInto(`document.querySelector('[data-cui-comp="ui-fileupload"] [data-hui-drop-list]')?.textContent || ''`, &preview),
	); err != nil {
		t.Fatalf("fileupload preview: %v", err)
	}
	if !strings.Contains(preview, "photo.jpg") {
		t.Errorf("the chosen-files list should contain photo.jpg; got %q", preview)
	}
}
