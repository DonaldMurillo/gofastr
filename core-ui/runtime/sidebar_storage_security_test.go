package runtime

import (
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// Pins the attribute-borne storage-key namespace, found by the 2026-09-04
// red-probe round; fixed in sidebar.js (setCollapsed/setup) and
// widgethelpers.js (wirePersist) by writing and reading a literal-prefixed,
// component-encoded key ("gofastr.sidebar-collapse."/"gofastr.persist." +
// encodeURIComponent(key), the banner.js dismissKey shape) with a one-time
// migration of the legacy raw entry.
//
// Property: a storage key the runtime writes that comes from a data-cui-*
// attribute must not let injected markup write outside the namespace the
// feature owns (banner.js already encodes; this is the parity decision).
// Surfaces: core-ui/runtime/src/sidebar.js::setCollapsed/setup (localStorage
// keyed by data-cui-sidebar-storage) and
// core-ui/runtime/src/widgethelpers.js::wirePersist (localStorage keyed by
// data-cui-persist-storage); contrast surface src/banner.js::dismissKey
// which encodes. The sibling pin
// sidebar_server_state_e2e_test.go::TestSidebarGroupToggleAndAutoLabelRestore
// covers the same namespace through a server-served page (including the
// legacy migration on the /auto restore path).

// The sidebar storage-key encoding contract moved with the module:
// framework/headless TestE2E_SidebarStorageKeyIsEncoded owns it now
// (the spellings are data-hui-sidebar-*, the module headless-sidebar).
// TestPersistStorageKeyIsEncoded: an injected input whose
// data-cui-persist-storage names another feature's key must not be able to
// write that key — and the draft must still persist, inside the persist
// namespace.
func TestPersistStorageKeyIsEncoded(t *testing.T) {
	chromedptest.Parallel(t)
	g := startGadgetServer(t, `[]`, `<div id="host"></div>`)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

	var foreign, namespaced string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(g.Srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`ready`)),
		// widgethelpers is demand-loaded by widget mounts, and this page
		// carries none: load it directly, then inject the field. The
		// runtime's rescan loop wires nodes added after module load exactly
		// as an island swap would.
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.loadModule('widgethelpers'); true`),
		chromedp.Poll[chromedp.Void](`!!(window.__gofastr.loadedModules && window.__gofastr.loadedModules.widgethelpers)`,
			chromedp.WithPollingTimeout(8*time.Second), chromedp.WithPollingInterval(50*time.Millisecond)),
		// Post-boot injection, same reachable shape as the sidebar probe.
		// The field arrives inside a wrapper subtree: boot's observer hands
		// module scanners the added NODE, and widgethelpers' scan wires
		// descendants of it — exactly how an island swap delivers the field.
		chromedp.Evaluate[chromedp.Void](`document.getElementById('host').innerHTML =
			'<div id="wrap"><textarea id="draft" data-cui-persist-storage="kiln-input-draft"></textarea></div>'; true`),
		chromedp.Sleep(150*time.Millisecond),
		// Typing in the injected field persists the draft.
		chromedp.Evaluate[chromedp.Void](`document.getElementById('draft').value = 'planted draft';`+
			`document.getElementById('draft').dispatchEvent(new Event('input', { bubbles: true })); true`),
		chromedp.Sleep(150*time.Millisecond),
		chromedptest.EvalInto(`String(localStorage.getItem('kiln-input-draft'))`, &foreign),
		chromedptest.EvalInto(`String(localStorage.getItem('gofastr.persist.' + encodeURIComponent('kiln-input-draft')))`, &namespaced),
	); err != nil {
		t.Fatal(err)
	}
	if foreign != "null" && foreign != "" {
		t.Errorf("SECURITY: an attribute-borne data-cui-persist-storage value wrote "+
			"localStorage['kiln-input-draft']=%q — the key must be namespaced and encoded "+
			"so injected markup cannot clobber any localStorage key on the origin", foreign)
	}
	if namespaced != "planted draft" {
		t.Errorf("the draft must still persist inside the persist namespace: "+
			"localStorage['gofastr.persist.kiln-input-draft']=%q, want \"planted draft\"", namespaced)
	}
}
