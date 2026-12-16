package runtime

import "testing"

// TestActiveLinkTrimsHrefEnds: the URL parser trims an href's ends
// before reading it, so " #sec" is a fragment on the page it sits on,
// current nowhere, and " /orders" links /orders. Before the fix the
// sweep read the leading space as a page link: " #sec" resolved to the
// page itself and was marked current there.
func TestActiveLinkTrimsHrefEnds(t *testing.T) {
	const page = `<!doctype html><html><head><title>activelink ends</title>
  <nav aria-label="Sections">
    <a id="sec" href=" #sec" data-cui-activelink>section</a>
    <a id="orders" href=" /orders" data-cui-activelink>orders</a>
  </nav>
  <main id="main">ready</main>
  <script src="/__gofastr/runtime.js"></script>
</body></html>`
	got := activelinkMarks(t, page, []string{"sec", "orders"}, []string{"/", "/orders"})
	for p, w := range map[string]string{"/": "- -", "/orders": "- page"} {
		if got[p] != w {
			t.Errorf("at %s: sec/orders marks = %q, want %q", p, got[p], w)
		}
	}
}
