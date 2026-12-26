package runtime

import "testing"

// TestActiveLinkTrimsHrefEnds: the URL parser trims an href's ends
// before reading it, so " #sec" is a fragment on the page it sits on,
// current nowhere, and " /orders" links /orders. Before the fix the
// sweep read the leading space as a page link: " #sec" resolved to the
// page itself and was marked current there.
func TestActiveLinkTrimsHrefEnds(t *testing.T) {
	t.Parallel()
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

// TestActiveLinkTrimsAsTheURLParser: the URL parser trims an href's
// C0 controls and spaces, and nothing else. "\x1f#sec" is a fragment,
// current nowhere; " #sec" is a link to the path /%C2%A0, current
// there. Before the fix String.trim kept the \x1f, so the sweep read
// the fragment as the page it sits on and marked it current on every
// page, and stripped the no-break space, so the path link was skipped.
func TestActiveLinkTrimsAsTheURLParser(t *testing.T) {
	t.Parallel()
	const page = `<!doctype html><html><head><meta charset="utf-8"><title>activelink trim</title>
  <nav aria-label="Sections">
    <a id="ctl" href="` + "\x1f" + `#sec" data-cui-activelink>control</a>
    <a id="nbsp" href="` + " " + `#sec" data-cui-activelink>no-break space</a>
  </nav>
  <main id="main">ready</main>
  <script src="/__gofastr/runtime.js"></script>
</body></html>`
	got := activelinkMarks(t, page, []string{"ctl", "nbsp"}, []string{"/", "/orders", "/%C2%A0"})
	for p, w := range map[string]string{"/": "- -", "/orders": "- -", "/%C2%A0": "- page"} {
		if got[p] != w {
			t.Errorf("at %s: ctl/nbsp marks = %q, want %q", p, got[p], w)
		}
	}
}
