package treegate

import (
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/check"
	"github.com/DonaldMurillo/gofastr/core-ui/runtime/minify"
)

// TestRegisteredBehaviorSizeBudgets holds every registered behaviour's
// source to the per-module gzip goal core-ui/runtime's
// TestRuntimeModuleSizeBudgets holds its embedded modules to. Never add
// or raise an override to silence a regression: split or shrink the
// module instead.
//
//gofastr:test-reads importers:github.com/DonaldMurillo/gofastr/core-ui/registry
func TestRegisteredBehaviorSizeBudgets(t *testing.T) {
	// Registered behaviours (core-ui/ARCHITECTURE.md) are modules
	// from the host down, so the per-module budget holds them too.
	// ModuleNames() cannot: it sees only the registrations linked into
	// THIS test binary, and the packages that register (framework/ui,
	// framework/headless, the examples) live above core-ui/runtime. The
	// budget therefore discovers their sources through the walk every
	// clean-tree gate uses — check.RegisteredBehaviorSources follows the
	// //go:embed beside each RegisterBehavior call in the tree — and
	// holds each FILE to the same goal, using the production minifier
	// regardless of the serving mode. A registration that escapes the
	// inventory fails rather than skirting the budget: check's own
	// TestRegisteredBehaviorSources_RefusesWhatItCannotRead pins that
	// a source the walk cannot follow is an error (asserted below by
	// failing the test on err), and its
	// TestRegisteredBehaviorSources_FindsTheTreesModules pins the
	// tree's registrations by path, so a new module cannot land without
	// the walk seeing it.
	// A registered behaviour over the goal carries its own row, keyed
	// by its repo path, with the reason it is one unit. Only a module
	// outside core qualifies: it ships in a binary only when its
	// package is imported, and on a page only when asked for.
	behaviorOverrides := map[string]int{
		// Live data is niche, and the owner said not to chase its bytes:
		// telling the page what is stale (data-cui-live-stale,
		// liveStatus, gofastr:live-status), with failures counted per
		// region, value and record, took live from 2992 to about 3450. A
		// separate module would lose a stale frame that came before it
		// loaded (decision runtime.live/stale-signal-without-ui).
		"core-ui/live/live.js": 3500,
		// TestIslandToastReturnsFocus: focused-row detach observation and
		// origin recovery share the toast lifecycle; a toast action
		// refuses a non-string label or endpoint and copies only string
		// RPC hooks (+32). TestToastStackRisesIntoTheTopLayer and
		// TestToastHeldWhileAModalIsOpen (#706): the stack's widget is a
		// manual popover while it holds a row, raised again for a new row
		// and armed by a row swapped inside it, and a toast raised behind
		// a modal waits for it to close; all are the toast lifecycle's
		// (+512). 3688 measured + 2.
		// TestToastStackTheBrowserWillNotRaiseStillDraws (#706): the raise
		// drops the popover attribute when the browser refuses, inline so a
		// toast shown before widgets.js loads still rises (+11). 3701
		// measured + 2. The row that says no answer came to a submit leaves
		// when a later one is answered (+15). 3716 measured.
		"framework/headless/feedback.js": 3716,
		// framework/headless's disclosure, at the walk's line before the
		// 2026-11-05 IME Escape fix: an Escape handler ignores a
		// composition event (`isComposing` or keyCode 229, Safari's), so
		// the key that ends composition never closes a disclosure. The
		// trap also skips negative-tabindex controls
		// (TestTrapSkipsNegativeControls): 3094 measured with both, plus
		// 2. It is one module loaded only on a page carrying that
		// pattern.
		// TestTrapKeepsNestedTabOrder retains nested stops: 3174 + 2.
		// TestE2E_TrapHiddenByBreakpointLetsGo: a trap disclosure its
		// sheet stops drawing while open (the phone menu past its
		// breakpoint) closes and lets the page go, watched by a
		// ResizeObserver per armed trap and asked again at each Tab:
		// 3255 measured + 2. The trap and its release are one posture.
		// TestDropdownPanelEscapesAClippingBox (#706): a panel the sheet
		// anchors opens as a manual popover in the top layer and leaves
		// it on close, the other half of keeping a popup on screen, and
		// a popup open on arrival is raised the same way (+95). 3352
		// measured + 2.
		// TestPopupPanelHidesWhileItsTriggerIsClippedOut (#949): a panel
		// floated without anchor positioning hides while its trigger is
		// scrolled out of view or out of a box that clips it, unless it
		// holds focus, as a tooltip and an anchored popover do; the test
		// reuses the float's own clip walk (+82). It sits in the float's
		// placement, which runs on every scroll. 3434 measured + 2.
		// TestPopupPanelHidesWhileItsTriggerIsOffThePage: the check also
		// covers a trigger scrolled off the viewport sideways, walks the
		// trigger's own ancestors, and a focusout re-checks a panel that
		// held focus (+42). 3476 measured + 2.
		// TestPopupPanelChecksOnlyTheAxesABoxClips and
		// TestPopupPanelHidesInAnEmptyClippingBox: the trigger check
		// counts only the axes a box clips, and an empty box as showing
		// nothing (+29). 3505 measured + 2.
		"framework/headless/disclosure.js": 3507,
		// core-ui/localdb's on-request API module, 3637 measured (2
		// clearance). 3420 at landing; the second review round added
		// the late-body rejection in tx, closing a connection a failed
		// re-check would leak, broadcasting bulk transactions in
		// slices, and hearing a newer deploy's mixed messages (3577);
		// PR #479's review added coding synchronous request refusals
		// and retrying a failed manifest read. Not in core-ui/runtime and never
		// marker-loaded: only an app that imports core-ui/localdb
		// carries it, and only a page that calls
		// __gofastr.loadModule('localdb') (an app script, or
		// framework/localentity's behaviours through Requires)
		// downloads it. It is one unit because every caller needs all
		// of it on first open: the additive schema reconciler (drift +
		// upgrade + the version race), the transaction wrapper that
		// resolves on COMMIT, the cursor reader, the cross-tab channel
		// with its forged-message guard, and the monotonic UUIDv7
		// minter. Shrunk from 4211 by folding the single-op methods
		// into one loop and dropping the error class; the loop wrote
		// Handle.prototype, and declaring the seven methods in the
		// class body over one _one helper put back 28 bytes (3609 to
		// 3637).
		"core-ui/localdb/localdb.js": 3639,
		// framework/localentity's form module, 3317 measured (2
		// clearance). Reading a number typed in a text control in the
		// page's language (the decimal and group marks and the group
		// sizes from Intl.NumberFormat, so "12,34,567.8" reads on an
		// Indian English page, and filling an edit with the same
		// decimal mark) took it past the goal. It is one unit: coerce
		// and fill share the marks, and the module is loaded only on a
		// page with a local form. 3295 at landing; #630 and #631 each
		// fit alone and merged to 3328. Marking a form that arrives as
		// the swapped root itself (scan reads the root as well as its
		// descendants) added 22, and R7-072 (only a text control the
		// reader types into is read and filled the local way; a range,
		// select, radio or hidden input stays dot-decimal) added 28,
		// paid back by trims inside the module and a shorter scan.
		// Reading the form's controls and reset through the prototype,
		// so a field named elements or reset cannot shadow them, added
		// 44 (2026-11-26, the formclobber lint in core-ui/check).
		"framework/localentity/localform.js": 3363,
	}
	sources, err := check.RegisteredBehaviorSources(repoRoot)
	if err != nil {
		t.Fatalf("registered behaviours: %v", err)
	}
	if len(sources) == 0 {
		t.Fatal("no registered behaviour sources found under the repo root: the walk is broken, not the tree empty")
	}
	for _, f := range sources {
		rel, _ := filepath.Rel(repoRoot, f)
		rel = filepath.ToSlash(rel)
		t.Run(rel, func(t *testing.T) {
			raw, err := os.ReadFile(f)
			if err != nil {
				t.Fatalf("read %s: %v", f, err)
			}
			src := minify.Minify(string(raw))
			budget := ModuleGoalGZ
			if o, ok := behaviorOverrides[rel]; ok {
				budget = o
			}
			if got := gzipSize(t, src); got > budget {
				t.Errorf("gzip = %d bytes — exceeds %d byte budget (goal %d): split or shrink the module", got, budget, ModuleGoalGZ)
			}
		})
	}
}

// gzipSize is src's size at the compression level browsers receive.
func gzipSize(t *testing.T, s string) int {
	t.Helper()
	var buf bytes.Buffer
	w, err := gzip.NewWriterLevel(&buf, gzip.DefaultCompression)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte(s)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Len()
}
