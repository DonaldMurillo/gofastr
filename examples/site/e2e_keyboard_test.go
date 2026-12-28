package main

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/png"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	cdplog "github.com/chromedp/cdproto/log"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"

	"github.com/DonaldMurillo/gofastr/assets/brand"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	uiruntime "github.com/DonaldMurillo/gofastr/core-ui/runtime"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/examples/site/sitefooter"
	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

const kbgateSetupJS = `(() => {
  const NS = window.__kbgate = window.__kbgate || {};
  const TAB_SEL = ['a[href]', 'area[href]', 'button:not([disabled]):not([aria-disabled="true"])', 'input:not([disabled])', 'select:not([disabled])', 'textarea:not([disabled])', 'summary', '[tabindex]', 'iframe', 'audio[controls]', 'video[controls]'].map(s => s + ':not([tabindex="-1"])').join(', ');
  const HIDDEN_VIS = { hidden: true, collapse: true };
  NS._snap = el => {
    const cs = getComputedStyle(el);
    return { outlineStyle: cs.outlineStyle, outlineWidth: parseFloat(cs.outlineWidth) || 0, boxShadow: cs.boxShadow, borderTopColor: cs.borderTopColor, borderTopWidth: parseFloat(cs.borderTopWidth) || 0, backgroundColor: cs.backgroundColor, textDecoration: cs.textDecorationLine || cs.textDecoration || '' };
  };
  NS._oklabToRGB = (L, a, b) => {
    const l_ = L + 0.3963377774*a + 0.2158037573*b, m_ = L - 0.1055613458*a - 0.0638541728*b, s_ = L - 0.0894841775*a - 1.2914855480*b;
    const l = l_*l_*l_, mm = m_*m_*m_, ss = s_*s_*s_;
    const gam = c => c <= 0.0031308 ? 12.92*c : 1.055*Math.pow(Math.max(0,c), 1/2.4) - 0.055;
    return { r: Math.round(Math.min(255, Math.max(0, gam(4.0767416621*l - 3.3077115913*mm + 0.2309699292*ss) * 255))), g: Math.round(Math.min(255, Math.max(0, gam(-1.2684380046*l + 2.6097574011*mm - 0.3413193965*ss) * 255))), b: Math.round(Math.min(255, Math.max(0, gam(-0.0041960863*l - 0.7034186147*mm + 1.7076147010*ss) * 255))) };
  };
  NS._parseColor = s => {
    if (!s || typeof s !== 'string') return null;
    s = s.trim();
    if (!s || s === 'none') return null;
    if (s === 'transparent') return { r: 0, g: 0, b: 0, a: 0 };
    let m = s.match(/rgba?\(\s*([\d.]+)\s*,?\s*([\d.]+)\s*,?\s*([\d.]+)\s*(?:[,/]\s*([\d.]+)\s*)?\)/i);
    if (m) return { r: +m[1], g: +m[2], b: +m[3], a: m[4] !== undefined ? +m[4] : 1 };
    m = s.match(/^#([0-9a-f]{6})([0-9a-f]{2})?$/i);
    if (m) return { r: parseInt(m[1].slice(0,2),16), g: parseInt(m[1].slice(2,4),16), b: parseInt(m[1].slice(4,6),16), a: m[2] ? parseInt(m[2],16)/255 : 1 };
    m = s.match(/oklch\(\s*([\d.]+)(?:deg)?\s+([\d.]+)\s+([\d.]+)(?:deg)?\s*(?:\/\s*([\d.%]+)\s*)?\)/i);
    if (m) { const hr = +m[3] * Math.PI / 180, rgb = NS._oklabToRGB(+m[1], +m[2]*Math.cos(hr), +m[2]*Math.sin(hr)); rgb.a = m[4] !== undefined ? (m[4].endsWith('%') ? +m[4].slice(0,-1)/100 : +m[4]) : 1; return rgb; }
    m = s.match(/oklab\(\s*([\d.-]+)\s+([\d.-]+)\s+([\d.-]+)\s*(?:\/\s*([\d.%]+)\s*)?\)/i);
    if (m) { const rgb = NS._oklabToRGB(+m[1], +m[2], +m[3]); rgb.a = m[4] !== undefined ? (m[4].endsWith('%') ? +m[4].slice(0,-1)/100 : +m[4]) : 1; return rgb; }
    return null;
  };
  NS._colorDelta = (a, b) => {
    const ca = NS._parseColor(a), cb = NS._parseColor(b);
    if (!ca || !cb) return a !== b;
    if (Math.abs(ca.a - cb.a) > 0.1) return true;
    const dr = ca.r - cb.r, dg = ca.g - cb.g, db = ca.b - cb.b;
    return Math.sqrt(dr*dr + dg*dg + db*db) > 20;
  };
  NS._shadowIsVisible = val => {
    if (!val || val === 'none') return false;
    const colorRe = /(?:oklch|oklab|hsla?|rgba?)\([^)]*\)|#[0-9a-fA-F]{3,8}/gi;
    const colors = val.match(colorRe) || [], layers = val.replace(colorRe, '').split(',');
    for (let i = 0; i < layers.length; i++) {
      const nums = layers[i].match(/-?[\d.]+/g) || [];
      const blur = nums.length >= 3 ? parseFloat(nums[2]) || 0 : 0, spread = nums.length >= 4 ? parseFloat(nums[3]) || 0 : 0;
      if ((blur + spread) <= 0) continue;
      const color = i < colors.length ? NS._parseColor(colors[i]) : null;
      if (color && color.a > 0.1) return true;
    }
    return false;
  };
  NS._hasIndicator = (focused, blurred) => {
    if (focused.outlineStyle !== 'none' && focused.outlineWidth >= 1) return 'outline ' + focused.outlineWidth + 'px';
    if (NS._shadowIsVisible(focused.boxShadow)) return 'box-shadow';
    if (blurred) {
      if (NS._colorDelta(focused.backgroundColor, blurred.backgroundColor)) return 'bg change';
      if (NS._colorDelta(focused.borderTopColor, blurred.borderTopColor)) return 'border-color change';
      if (Math.abs(focused.borderTopWidth - blurred.borderTopWidth) > 0.1) return 'border-width change';
      if (focused.textDecoration !== blurred.textDecoration) return 'text-decoration change';
    }
    return '';
  };
  NS._sig = el => {
    const parts = []; let cur = el, depth = 0;
    while (cur && cur.nodeType === 1 && depth < 6) {
      let part = cur.tagName.toLowerCase();
      if (cur.id) part += '#' + cur.id;
      const cls = (cur.getAttribute('class') || '').trim().split(/\s+/).filter(Boolean).slice(0, 2).join('.');
      if (cls) part += '.' + cls;
      if (cur.dataset?.cuiComp) part += '[fui=' + cur.dataset.cuiComp + ']';
      if (cur.dataset?.cuiOpen) part += '[open=' + cur.dataset.cuiOpen + ']';
      parts.unshift(part); cur = cur.parentElement; depth++;
    }
    return parts.join('>') || el.tagName.toLowerCase();
  };
  NS._isRendered = el => {
    if (!el || !el.isConnected) return false;
    if (typeof el.checkVisibility === 'function') return el.checkVisibility();
    const cs = getComputedStyle(el);
    if (cs.position === 'fixed') { const r = el.getBoundingClientRect(); return r.width > 0 || r.height > 0; }
    return el.offsetParent !== null;
  };
  NS.reset = () => {
    document.querySelectorAll('[data-kbgate-i]').forEach(el => el.removeAttribute('data-kbgate-i'));
    NS.tabbables = []; NS.visits = []; NS._next = 0;
  };
  NS.enumerate = () => {
    NS.reset();
    if (document.activeElement && document.activeElement !== document.body && document.activeElement.blur) document.activeElement.blur();
    const items = [], radioRep = {}, all = Array.from(document.querySelectorAll(TAB_SEL));
    all.forEach(el => {
      if (el.tagName === 'INPUT' && el.type === 'radio' && el.name) {
        if (!(el.name in radioRep) || el.checked) radioRep[el.name] = el;
      }
    });
    all.forEach(el => {
      if (!NS._isRendered(el) || HIDDEN_VIS[getComputedStyle(el).visibility]) return;
      if (el.tagName === 'INPUT' && el.type === 'radio' && el.name && radioRep[el.name] !== el) return;
      el.setAttribute('data-kbgate-i', String(items.length));
      items.push({ i: items.length, tag: el.tagName.toLowerCase(), id: el.id || '', cls: (el.getAttribute('class') || '').slice(0, 90), sel: NS._sig(el), blurred: NS._snap(el) });
    });
    NS.tabbables = items; NS._next = items.length; NS.visits = [];
    return { count: items.length, items };
  };
  NS.recordFocus = () => {
    const el = document.activeElement;
    const out = { idx: -1, cycled: false, visible: false, inViewport: false, w: 0, h: 0, hasIndicator: false, indicatorReason: '', newEl: false, tag: '', id: '', cls: '', sig: '' };
    if (!el || el === document.body || el === document.documentElement) {
      out.cycled = NS.visits.length > 0; out.sig = !el ? 'none' : (el === document.body ? 'body' : 'html');
      NS.visits.push(-1); return out;
    }
    let a = el.getAttribute('data-kbgate-i');
    if (a === null || a === '') { a = String(NS._next++); el.setAttribute('data-kbgate-i', a); out.newEl = true; }
    const idx = parseInt(a, 10);
    out.idx = idx; out.tag = el.tagName.toLowerCase(); out.id = el.id || '';
    out.cls = (el.getAttribute('class') || '').slice(0, 90); out.sig = NS._sig(el);
    const reason = NS._hasIndicator(NS._snap(el), (!out.newEl && NS.tabbables[idx]) ? NS.tabbables[idx].blurred : null);
    out.hasIndicator = reason !== ''; out.indicatorReason = reason;
    const r = el.getBoundingClientRect(), cs = getComputedStyle(el);
    out.w = Math.round(r.width); out.h = Math.round(r.height);
    out.inViewport = r.bottom > 0 && r.right > 0 && r.top < (window.innerHeight || document.documentElement.clientHeight) && r.left < (window.innerWidth || document.documentElement.clientWidth);
    out.visible = cs.display !== 'none' && !HIDDEN_VIS[cs.visibility] && r.width > 0 && r.height > 0 && out.inViewport;
    if (NS.visits.length > 0 && idx === NS.visits[0]) out.cycled = true;
    NS.visits.push(idx);
    return out;
  };
  return { ok: true };
})();`

type kbgateTabbable struct {
	I   int    `json:"i"`
	Sel string `json:"sel"`
}

type kbgateEnum struct {
	Count int              `json:"count"`
	Items []kbgateTabbable `json:"items"`
}

type kbgateFocus struct {
	Idx          int  `json:"idx"`
	Cycled       bool `json:"cycled"`
	Visible      bool `json:"visible"`
	InViewport   bool `json:"inViewport"`
	W, H         int
	HasIndicator bool   `json:"hasIndicator"`
	NewEl        bool   `json:"newEl"`
	Sig          string `json:"sig"`
}

type kbgateReport struct {
	Page                                         string
	Count, Presses                               int
	Cycled, Trap                                 bool
	FailVisible, FailIndicator, Missing, Dynamic []string
}

func kbgateWalk(t *testing.T, ctx context.Context) (kbgateEnum, []kbgateFocus) {
	t.Helper()
	var enum kbgateEnum
	mustDo(t, ctx, evalVoid(kbgateSetupJS), chromedptest.EvalInto(`window.__kbgate.enumerate()`, &enum))
	var visits []kbgateFocus
	for range enum.Count + 2 {
		var f kbgateFocus
		mustDo(t, ctx, chromedp.KeyEvent(kb.Tab), chromedp.Sleep(25*time.Millisecond), chromedptest.EvalInto(`window.__kbgate.recordFocus()`, &f))
		visits = append(visits, f)
		if f.Cycled {
			break
		}
	}
	return enum, visits
}

func kbgateLabel(enum kbgateEnum, idx int, fallback string) string {
	if idx >= 0 && idx < len(enum.Items) {
		return "#" + strconv.Itoa(idx) + " " + enum.Items[idx].Sel
	}
	if fallback != "" {
		return "#" + strconv.Itoa(idx) + " " + fallback
	}
	return "#" + strconv.Itoa(idx)
}

func kbgateRecordVisit(enum kbgateEnum, f kbgateFocus, visited, seenFail map[int]bool, r *kbgateReport) {
	if f.Idx >= 0 {
		visited[f.Idx] = true
	}
	if f.Cycled {
		r.Cycled = true
	}
	if f.NewEl && f.Idx >= enum.Count {
		r.Dynamic = append(r.Dynamic, f.Sig)
	}
	if f.Idx < 0 || seenFail[f.Idx] {
		return
	}
	seenFail[f.Idx] = true
	lbl := kbgateLabel(enum, f.Idx, f.Sig)
	if !f.Visible {
		r.FailVisible = append(r.FailVisible, fmt.Sprintf("%s (w=%d,h=%d,inVP=%v)", lbl, f.W, f.H, f.InViewport))
	}
	if !f.HasIndicator && !f.NewEl {
		r.FailIndicator = append(r.FailIndicator, lbl+" — no visible focus indicator")
	}
}

func kbgateAnalyze(page string, enum kbgateEnum, visits []kbgateFocus) kbgateReport {
	r := kbgateReport{Page: page, Count: enum.Count, Presses: len(visits)}
	visited, seenFail := map[int]bool{}, map[int]bool{}
	for _, f := range visits {
		kbgateRecordVisit(enum, f, visited, seenFail, &r)
	}
	for i := range enum.Count {
		if !visited[i] {
			r.Missing = append(r.Missing, kbgateLabel(enum, i, ""))
		}
	}
	r.Trap = !r.Cycled && len(r.Missing) > 0
	return r
}

func reportGate(t *testing.T, r kbgateReport) {
	t.Helper()
	if r.Count == 0 {
		t.Errorf("[%s] no tabbable elements found — keyboard access is impossible", r.Page)
		return
	}
	if !r.Cycled {
		t.Errorf("[%s] TERMINATION: focus did not cycle back to start within %d presses", r.Page, r.Presses)
	}
	if r.Trap {
		t.Errorf("[%s] FOCUS TRAP: %d tabbable element(s) never reached: %s", r.Page, len(r.Missing), strings.Join(r.Missing, ", "))
	}
	if r.Cycled {
		for _, m := range r.Missing {
			t.Errorf("[%s] COMPLETENESS: reachable-in-DOM but never focused via Tab: %s", r.Page, m)
		}
	}
	for _, v := range r.FailVisible {
		t.Errorf("[%s] VISIBILITY: focused element not visible: %s", r.Page, v)
	}
	for _, ind := range r.FailIndicator {
		t.Errorf("[%s] FOCUS-INDICATOR: %s", r.Page, ind)
	}
}

func kbgatePage(t *testing.T, path string) {
	t.Helper()
	skipShort(t)
	ctx, _ := e2eVisit(t, path)
	enum, visits := kbgateWalk(t, ctx)
	reportGate(t, kbgateAnalyze(path, enum, visits))
}

func TestKeyboardWalkHome(t *testing.T) {
	chromedptest.Parallel(t)
	kbgatePage(t, "/")
}
func TestKeyboardWalkGetStarted(t *testing.T) {
	chromedptest.Parallel(t)
	kbgatePage(t, "/get-started")
}
func TestKeyboardWalkDatatable(t *testing.T) {
	chromedptest.Parallel(t)
	kbgatePage(t, "/components/datatable")
}

func TestKeyboardSkipDocsNavigation(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	ctx, _ := e2eVisit(t, "/get-started")
	for range 10 {
		var onSkip bool
		mustDo(t, ctx, chromedp.KeyEvent(kb.Tab), chromedptest.EvalInto(`document.activeElement.getAttribute('href') === '#docs-article'`, &onSkip))
		if onSkip {
			mustDo(t, ctx, chromedptest.PressEnter(), waitFor(`document.activeElement.matches('article#docs-article')`))
			return
		}
	}
	t.Fatal("no keyboard shortcut past the docs sidebar in the first ten Tab presses")
}

func TestSiteFooterLinkTargetsAt390(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	entry, ok := registry.Lookup("docsite-footer")
	if !ok {
		t.Fatal("docsite-footer style not registered")
	}
	th := theme.Default().Extend(sitefooter.Tokens)
	var root strings.Builder
	root.WriteString(":root{")
	tokens := style.ThemeToTokens(th)
	for _, k := range slices.Sorted(maps.Keys(tokens)) {
		if !strings.Contains(k, ".") {
			root.WriteString("--" + k + ":" + tokens[k] + ";")
		}
	}
	root.WriteString("}")
	page := `<!doctype html><html><head><style>` + root.String() + entry.CSSFor(th) + `</style></head><body style="margin:0">` +
		string(sitefooter.Render(sitefooter.Config{
			Version: "dev", Tagline: "hit-area fixture",
			Columns: []sitefooter.Column{
				{Title: "Product", Links: []sitefooter.Link{{Label: "Pricing", Href: "/pricing"}, {Label: "About", Href: "/about"}}},
				{Title: "Legal", Links: []sitefooter.Link{{Label: "Terms", Href: "/terms"}, {Label: "Privacy", Href: "/privacy"}}},
			},
		})) + `</body></html>`
	file := filepath.Join(t.TempDir(), "footer.html")
	if err := os.WriteFile(file, []byte(page), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx := siteBrowserCtx(t)
	mustDo(t, ctx, chromedp.EmulateViewport(390, 844), chromedp.Navigate("file://"+file))
	heights := evalInto[[]float64](t, ctx, `Array.from(document.querySelectorAll("li a"), a => a.getBoundingClientRect().height)`)
	if len(heights) != 4 {
		t.Fatalf("expected 4 links, measured %d", len(heights))
	}
	for i, h := range heights {
		if h < 24 {
			t.Errorf("link %d hit area %.1fpx, below the 24px AA floor", i, h)
		}
	}
}

func TestConsoleGateCatchesModuleWarnings(t *testing.T) {
	chromedptest.Parallel(t)
	javascript, err := uiruntime.RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/__gofastr/runtime.js":
			w.Header().Set("Content-Type", "application/javascript")
			fmt.Fprint(w, javascript)
		case strings.HasPrefix(r.URL.Path, "/__gofastr/runtime/"):
			w.Header().Set("Content-Type", "application/javascript")
			fmt.Fprint(w, `window.__unregisteredModuleRan = true;`)
		default:
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, `<!doctype html><html><head></head><body><button id="invoke" data-cui-rpc="/action">Invoke</button>`+
				`<script>console.warn('vendor advisory');const warn = console.warn;console.warn = (...args) => { window.__runtimeWarningSeen = true;warn(...args); };</script>`+
				`<script src="/__gofastr/runtime.js"></script></body></html>`)
		}
	}))
	t.Cleanup(server.Close)
	ctx := siteBrowserCtx(t)
	sink := &consoleErrSink{}
	sink.listen(ctx)
	mustDo(t, ctx,
		chromedp.Navigate(server.URL), clickCSS(`#invoke`),
		chromedp.Poll[chromedp.Void](`window.__unregisteredModuleRan && window.__runtimeWarningSeen`, chromedp.WithPollingTimeout(3*time.Second)),
		chromedp.Sleep(50*time.Millisecond),
	)
	if entries := sink.errors(); len(entries) != 1 || !strings.Contains(entries[0], "RPC module unavailable") {
		t.Fatalf("module registration failure escaped the console gate: %v", entries)
	}
}

func TestConsoleGateFiltersLogWarnings(t *testing.T) {
	t.Parallel()
	sink := &consoleErrSink{}
	for _, entry := range []cdplog.Entry{
		{Level: cdplog.EntryLevelWarning, Text: "vendor advisory"},
		{Level: cdplog.EntryLevelInfo, Text: "[gofastr] ordinary progress"},
		{Level: cdplog.EntryLevelWarning, Text: "[gofastr] module unavailable"},
		{Level: cdplog.EntryLevelError, Text: "unrelated error"},
	} {
		sink.record(&cdplog.EventEntryAdded{Entry: &entry})
	}
	if entries := sink.errors(); len(entries) != 2 || !strings.Contains(entries[0], "module unavailable") || !strings.Contains(entries[1], "unrelated error") {
		t.Fatalf("log ownership filter: %v", entries)
	}
}

func channelWithin(a, b uint32) bool { return max(a, b)-min(a, b) <= 2*257 }

func assertIconPixelsMatch(t *testing.T, icon, source image.Image, size int) {
	t.Helper()
	for row := range size {
		for col := range size {
			r, g, b, a := icon.At(col, row).RGBA()
			wr, wg, wb, wa := source.At(col, row).RGBA()
			if !channelWithin(r, wr) || !channelWithin(g, wg) || !channelWithin(b, wb) || !channelWithin(a, wa) {
				t.Fatalf("served icon differs at %d,%d: got %v, want %v", col, row, icon.At(col, row), source.At(col, row))
			}
		}
	}
}

func checkServedBrandIcon(t *testing.T, baseURL, path string, size int, source image.Image) {
	t.Helper()
	resp, err := http.Get(baseURL + path)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("icon status: %s", resp.Status)
	}
	icon, err := png.Decode(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if icon.Bounds().Dx() != size || icon.Bounds().Dy() != size {
		t.Fatalf("icon bounds: %v; want %dx%d", icon.Bounds(), size, size)
	}
	if size == 512 {
		assertIconPixelsMatch(t, icon, source, size)
	}
}

func TestSiteServesApprovedBrandIcon(t *testing.T) {
	t.Parallel()
	baseURL := siteE2EServer(t)
	source, err := png.Decode(bytes.NewReader(brand.IconPNG()))
	if err != nil {
		t.Fatal(err)
	}
	for _, size := range []int{32, 180, 192, 512} {
		path := fmt.Sprintf("/__gofastr/icons/icon-%d.png", size)
		if size == 32 {
			path = "/favicon.ico"
		}
		t.Run(path, func(t *testing.T) {
			checkServedBrandIcon(t, baseURL, path, size, source)
		})
	}
}
