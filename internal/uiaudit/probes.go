package uiaudit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	cdpruntime "github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/framework/testkit/axetest"
	"github.com/DonaldMurillo/gofastr/internal/devstate"
)

// ProbeOptions controls the headless Chrome probe execution.
type ProbeOptions struct {
	BaseURL        string
	Viewports      []ViewportSpec
	Schemes        []string // default: ["light"]
	Email          string
	Password       string
	DevCookie      *devstate.Session
	IncludeA11y    bool
	ProbeMutations bool // if true, also tests valid form submissions in addition to invalid/GET probes
	ScreenshotDir  string
	PerPageTimeout time.Duration
	CustomRules    []DeclarativeRule
	DisableTaste   bool
}

// ProbeSession holds one reusable headless Chromium context for auditing pages.
type ProbeSession struct {
	ctx    context.Context
	cancel context.CancelFunc
	opts   ProbeOptions
}

// NewProbeSession launches headless Chrome via axetest.NewBrowserContextWith.
func NewProbeSession(parent context.Context, opts ProbeOptions) (*ProbeSession, error) {
	if len(opts.Viewports) == 0 {
		opts.Viewports = DefaultViewports()
	}
	if len(opts.Schemes) == 0 {
		opts.Schemes = []string{"light"}
	}
	if opts.PerPageTimeout <= 0 {
		opts.PerPageTimeout = 20 * time.Second
	}
	browserCtx, cancel, err := axetest.NewBrowserContextWith(parent)
	if err != nil {
		return nil, fmt.Errorf("launch browser: %w", err)
	}
	s := &ProbeSession{ctx: browserCtx, cancel: cancel, opts: opts}

	// Authenticate once if credentials or dev session cookie were provided.
	if opts.DevCookie != nil {
		if err := s.applyDevCookie(opts.DevCookie); err != nil {
			cancel()
			return nil, fmt.Errorf("apply dev session cookie: %w", err)
		}
	} else if opts.Email != "" && opts.Password != "" {
		if err := s.loginWithForm(opts.Email, opts.Password); err != nil {
			cancel()
			return nil, fmt.Errorf("login: %w", err)
		}
	}
	return s, nil
}

// Close shuts down the browser session cleanly.
func (s *ProbeSession) Close() {
	if s != nil && s.cancel != nil {
		s.cancel()
	}
}

func (s *ProbeSession) applyDevCookie(c *devstate.Session) error {
	ctx, cancel := axetest.NewTabContext(s.ctx, 10*time.Second)
	defer cancel()
	if _, err := chromedp.Call(ctx, network.ClearBrowserCookies, cdp.Empty{}); err != nil {
		return err
	}
	_, err := chromedp.Call(ctx, network.SetCookie, network.SetCookieParams{
		Name:     c.Name,
		Value:    c.Value,
		URL:      s.opts.BaseURL,
		Path:     "/",
		HTTPOnly: new(true),
		Secure:   new(c.Secure),
	})
	return err
}

func (s *ProbeSession) loginWithForm(email, password string) error {
	ctx, cancel := axetest.NewTabContext(s.ctx, 15*time.Second)
	defer cancel()
	loginURL := strings.TrimRight(s.opts.BaseURL, "/") + "/login"
	if err := chromedp.Do(ctx,
		chromedp.Navigate(loginURL),
		axetest.WaitReady(),
		chromedp.WaitVisible(chromedp.CSS(`input[type="email"], input[name="email"]`)),
		chromedp.SetValue(chromedp.CSS(`input[type="email"], input[name="email"]`), email),
		chromedp.SetValue(chromedp.CSS(`input[type="password"], input[name="password"]`), password),
		chromedp.Click(chromedp.CSS(`button[type="submit"], input[type="submit"]`)),
		chromedp.Sleep(750*time.Millisecond),
	); err != nil {
		return err
	}
	loc, err := chromedp.Run(ctx, chromedp.Location())
	if err != nil {
		return err
	}
	if u, err := url.Parse(loc); err == nil && strings.TrimRight(u.Path, "/") == "/login" {
		return errors.New("login stayed on /login — check credentials")
	}
	return nil
}

// ProbePage visits one page under one viewport and color scheme, running all Tier 0
// composable geometry and interaction probes.
func (s *ProbeSession) ProbePage(pctx PageContext, vp ViewportSpec, scheme string) (*PageSnapshot, []axetest.Violation, error) {
	ctx, cancel := axetest.NewTabContext(s.ctx, s.opts.PerPageTimeout)
	defer cancel()

	targetURL := strings.TrimRight(s.opts.BaseURL, "/") + normalizeRoutePath(pctx.Path)
	var vpOpts []chromedp.EmulateViewportOption
	if vp.Mobile {
		vpOpts = append(vpOpts, chromedp.EmulateMobile, chromedp.EmulateTouch)
	}

	if err := chromedp.Do(ctx, chromedp.EmulateViewport(int64(vp.Width), int64(vp.Height), vpOpts...)); err != nil {
		return nil, nil, fmt.Errorf("configure viewport %s: %w", vp.Name, err)
	}
	if _, err := chromedp.Call(ctx, emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{
		Features: []*emulation.MediaFeature{{Name: "prefers-color-scheme", Value: scheme}},
	}); err != nil {
		return nil, nil, fmt.Errorf("configure scheme %s: %w", scheme, err)
	}

	resp, err := chromedp.RunResponse(ctx, chromedp.Navigate(targetURL))
	if err != nil {
		return nil, nil, fmt.Errorf("navigate %s: %w", pctx.Path, err)
	}
	if err := chromedp.Do(ctx, axetest.WaitReady(), chromedp.Sleep(150*time.Millisecond)); err != nil {
		return nil, nil, fmt.Errorf("settle %s: %w", pctx.Path, err)
	}

	finalURL, err := chromedp.Run(ctx, chromedp.Location())
	if err != nil {
		return nil, nil, err
	}
	status := 200
	if resp != nil {
		status = int(resp.Status)
	}
	// Guard against silent login redirects just like audit a11y.
	if fu, err := url.Parse(finalURL); err == nil {
		wantPath := strings.TrimRight(normalizeRoutePath(pctx.Path), "/")
		gotPath := strings.TrimRight(normalizeRoutePath(fu.Path), "/")
		if wantPath != gotPath {
			if (s.opts.Email != "" || s.opts.DevCookie != nil) && isGuestAuthRoute(wantPath) {
				// Authenticated sessions intentionally bounce guest-only auth routes to the app.
				return nil, nil, errSkipGuestRoute
			}
			return &PageSnapshot{
				Context:  pctx,
				FinalURL: finalURL,
				Status:   status,
				Viewport: vp,
				Scheme:   scheme,
			}, nil, fmt.Errorf("redirected from %s to %s", pctx.Path, fu.Path)
		}
	}

	// Capture initial geometry, overflow, and hierarchy telemetry.
	rawJSON, err := evalString(ctx, jsCollectLayoutSnapshot, false)
	if err != nil {
		return nil, nil, fmt.Errorf("collect layout snapshot: %w", err)
	}
	var payload jsSnapshotPayload
	if err := json.Unmarshal([]byte(rawJSON), &payload); err != nil {
		return nil, nil, fmt.Errorf("decode layout snapshot: %w", err)
	}

	snap := &PageSnapshot{
		Context:    pctx,
		FinalURL:   finalURL,
		Status:     status,
		Viewport:   vp,
		Scheme:     scheme,
		Nodes:      payload.Nodes,
		Overflow:   payload.Overflow,
		Hierarchy:  payload.Hierarchy,
		CapturedAt: time.Now().UTC(),
	}
	if snap.Context.Title == "" && payload.Title != "" {
		snap.Context.Title = payload.Title
	}

	// Probe 1b: User-defined custom CSS selector measurements (sandboxed JSON data, no JS eval).
	if sels := collectCustomSelectors(s.opts.CustomRules, pctx.Path, vp.Name, scheme); len(sels) > 0 {
		if jsExpr, jerr := jsProbeCustomSelectors(sels); jerr == nil {
			if rawCustom, cerr := evalString(ctx, jsExpr, false); cerr == nil && rawCustom != "" {
				var customMap map[string]CustomSelectorProbeResult
				if uerr := json.Unmarshal([]byte(rawCustom), &customMap); uerr == nil {
					snap.CustomSelectors = customMap
				}
			}
		}
	}

	// Probe 2: Sidebar scroll-out check (when a visible sidebar exists and viewport isn't mobile collapsed).
	if !vp.Mobile {
		sbRaw, err := evalString(ctx, jsProbeSidebarScroll, false)
		if err == nil && sbRaw != "" {
			var sb SidebarMeasurement
			if err := json.Unmarshal([]byte(sbRaw), &sb); err == nil {
				sb.NodeIdx = findNodeIndexBySelector(snap.Nodes, sb.Selector)
				snap.Sidebar = sb
			}
		}
		// Reset scroll to top before subsequent probes / screenshot.
		_, _ = evalString(ctx, `window.scrollTo(0, 0); "ok"`, false)
	}

	// Capture initial settled viewport PNG BEFORE interactive form submit probes so
	// screenshots are never canceled mid-navigation or polluted by post-SPA focus rings.
	if buf, err := captureViewportPNG(ctx); err == nil && len(buf) > 0 {
		snap.ScreenshotPNG = buf
		if s.opts.ScreenshotDir != "" {
			if err := os.MkdirAll(s.opts.ScreenshotDir, 0o755); err == nil {
				fname := sanitizeFilename(pctx.Path) + "_" + vp.Name + "_" + scheme + ".png"
				full := filepath.Join(s.opts.ScreenshotDir, fname)
				if err := os.WriteFile(full, buf, 0o644); err == nil {
					snap.ScreenshotPath = full
				}
			}
		}
	}

	// Probe 2b: Tier 0.5 deterministic taste telemetry (DOM styles + OKLab/APCA + downsampled PNG pixels).
	if !s.opts.DisableTaste {
		tasteRaw, _ := evalString(ctx, jsCollectTasteTelemetry, false)
		snap.Taste = buildTasteVector(tasteRaw, snap.ScreenshotPNG, vp.Width, vp.Height, scheme)
	}

	// Probe 3: Layout shift on validation/feedback (async JS waits ~280ms after click).
	shiftRaw, err := evalString(ctx, jsProbeFeedbackShift(s.opts.ProbeMutations), true)
	if err == nil && shiftRaw != "" {
		var shifts []ShiftMeasurement
		if err := json.Unmarshal([]byte(shiftRaw), &shifts); err == nil {
			for i := range shifts {
				shifts[i].TriggerNodeIdx = findNodeIndexBySelector(snap.Nodes, shifts[i].TriggerSelector)
				shifts[i].ShiftedNodeIdx = findNodeIndexBySelector(snap.Nodes, shifts[i].ShiftedSelector)
			}
			snap.Shifts = shifts
		}
	}

	// Optional axe-core pass on the same settled page.
	var axeViolations []axetest.Violation
	if s.opts.IncludeA11y {
		if err := chromedp.Do(ctx, axetest.Prepare(scheme)); err == nil {
			if viols, err := axetest.Scan(ctx, scheme, nil); err == nil {
				axeViolations = viols
			}
		}
	}

	return snap, axeViolations, nil
}

func evalString(ctx context.Context, expr string, awaitPromise bool) (string, error) {
	res, err := chromedp.Call(ctx, cdpruntime.Evaluate, cdpruntime.EvaluateParams{
		Expression:    expr,
		ReturnByValue: new(true),
		AwaitPromise:  new(awaitPromise),
		UserGesture:   new(true),
	})
	if err != nil {
		return "", err
	}
	if res.ExceptionDetails != nil {
		return "", &chromedp.ExceptionError{ExceptionDetails: res.ExceptionDetails}
	}
	var out string
	if len(res.Result.Value) > 0 {
		if err := json.Unmarshal(res.Result.Value, &out); err != nil {
			return "", err
		}
	}
	return out, nil
}

func captureViewportPNG(ctx context.Context) ([]byte, error) {
	shot, err := chromedp.Call(ctx, page.CaptureScreenshot, page.CaptureScreenshotParams{
		Format:      page.CaptureScreenshotFormatPng,
		FromSurface: new(true),
	})
	if err != nil {
		return nil, err
	}
	return shot.Data, nil
}

func findNodeIndexBySelector(nodes []LayoutNode, selector string) int {
	if selector == "" {
		return -1
	}
	for i, n := range nodes {
		if n.Selector == selector {
			return i
		}
	}
	return -1
}

var errSkipGuestRoute = errors.New("guest-only route redirected while authenticated")

func isGuestAuthRoute(path string) bool {
	switch strings.ToLower(strings.TrimRight(path, "/")) {
	case "/login", "/signup", "/register", "/forgot-password", "/reset-password":
		return true
	default:
		return false
	}
}

func sanitizeFilename(path string) string {
	s := strings.Trim(path, "/")
	if s == "" {
		return "root"
	}
	var b strings.Builder
	for _, r := range s {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	return b.String()
}

type jsSnapshotPayload struct {
	Title     string               `json:"title"`
	Nodes     []LayoutNode         `json:"nodes"`
	Overflow  OverflowMeasurement  `json:"overflow"`
	Hierarchy HierarchyMeasurement `json:"hierarchy"`
}

// EvaluateTier0Invariants checks deterministic Pass-1 browser-geometry invariants
// with GoFastr's default thresholds.
func EvaluateTier0Invariants(snap *PageSnapshot, mask *NodeMask) []AuditFinding {
	return EvaluateTier0InvariantsWithConfig(snap, mask, AuditThresholds{})
}

// EvaluateTier0InvariantsWithConfig checks deterministic Pass-1 browser-geometry
// invariants using optional project threshold overrides.
func EvaluateTier0InvariantsWithConfig(snap *PageSnapshot, mask *NodeMask, thresholds AuditThresholds) []AuditFinding {
	var out []AuditFinding
	add := func(ruleID string, slot string, sev Severity, summary string) {
		parsed := ParsedAuditOutput{
			Tag: TagIssue,
			Issues: []ParsedIssue{{
				RuleID:   ruleID,
				NodeSlot: nonEmpty(slot, "none"),
				Severity: sev,
				Reason:   summary,
			}},
		}
		if verified, err := verifyParsedOutputWithThresholds(parsed, snap, mask, StageGeometryInvariant, 0.99, thresholds); err == nil {
			out = append(out, verified...)
		}
	}

	// 1. Horizontal overflow (> 1px tolerance for subpixel rounding)
	if snap.Overflow.OverflowPx > 1 {
		slot := mask.IndexToSlot[snap.Overflow.OffenderIdx]
		add(RuleHorizontalOverflow, slot, SeverityHigh,
			fmt.Sprintf("Page overflows horizontally by %.0fpx on %s (%dx%d)",
				math.Round(snap.Overflow.OverflowPx), snap.Viewport.Name, snap.Viewport.Width, snap.Viewport.Height))
	}

	// 2. Sidebar scrolls out of view on desktop dashboards/docs
	if snap.Sidebar.Present && snap.Sidebar.ScrolledOutOfView {
		slot := mask.IndexToSlot[snap.Sidebar.NodeIdx]
		add(RuleSidebarScrollOut, slot, SeverityHigh,
			"Sidebar scrolls out of view when scrolling main content")
	}

	// 3. Unexpected layout shift on form validation / status feedback
	for _, sh := range snap.Shifts {
		if sh.MaxShiftPx >= 8 || sh.CLSScore >= 0.05 {
			slot := mask.IndexToSlot[sh.ShiftedNodeIdx]
			add(RuleLayoutShiftFeedback, slot, SeverityHigh,
				fmt.Sprintf("Feedback after %s shifts page layout by %.0fpx (CLS %.3f)", sh.ActionKind, sh.MaxShiftPx, sh.CLSScore))
			break
		}
	}

	// 4. Severe unambiguous filter/search stacking bloat (Tier 0 hard threshold;
	// borderline 0.28..0.44 / 2..3 bands are intentionally left for S1 / Pass 2!)
	h := snap.Hierarchy
	if snap.Context.PageKind != "form" && h.HasDataDisplay && h.ControlBandsAbove >= 3 && h.ControlsFoldRatio >= thresholds.maxControlsFoldRatio() {
		slot := mask.IndexToSlot[h.FilterContainerIdx]
		add(RuleFilterChromeBloat, slot, SeverityHigh,
			fmt.Sprintf("Search/button/filter controls stack across %d rows and eat %.0f%% of the viewport before content",
				h.ControlBandsAbove, h.ControlsFoldRatio*100))
	}

	// 5. Orphan inline control wrap (search input + button splitting onto 2 lines)
	if h.OrphanWrapCount > 0 {
		slot := mask.IndexToSlot[h.FirstOrphanIdx]
		add(RuleOrphanControlWrap, slot, SeverityMedium,
			"Inline input and action button wrap onto separate lines")
	}

	// 6. Crushed text column (<64px wide vertical ribbon with height > 2.4x width)
	if h.CrushedTextCount > 0 {
		slot := mask.IndexToSlot[h.FirstCrushedTextIdx]
		add(RuleCrushedTextColumn, slot, SeverityHigh,
			fmt.Sprintf("%d text column/cell(s) crushed into a narrow vertical ribbon", h.CrushedTextCount))
	}

	// 7. Element occlusion (overlapping card/header/row siblings or initial stuck-open overlay covering <main>)
	if h.OcclusionCount > 0 || h.OverlayCoverageRatio >= 0.12 {
		slot := mask.IndexToSlot[h.FirstOcclusionIdx]
		msg := fmt.Sprintf("%d visible element pair(s) overlap inside a card, header, or row", h.OcclusionCount)
		if h.OverlayCoverageRatio >= 0.12 {
			msg = fmt.Sprintf("Open popover/overlay covers %.0f%% of <main> on initial load", h.OverlayCoverageRatio*100)
		}
		add(RuleElementOcclusion, slot, SeverityHigh, msg)
	}

	// 8. Squeezed toolbar search/text input (<115px wide beside sibling controls)
	if h.SqueezedInputCount > 0 {
		slot := mask.IndexToSlot[h.FirstSqueezedInputIdx]
		add(RuleSqueezedInput, slot, SeverityMedium,
			"Toolbar text or search input is squeezed below 115px beside sibling controls")
	}

	// 9. Table horizontal clip hiding row actions or overflowing wide wrapper
	tableClipMinVP := thresholds.tableClipMinViewport()
	if snap.Viewport.Width >= tableClipMinVP && h.DesktopTableClipPx >= 24 && (h.DesktopTableClipActs || h.DesktopTableClipPx >= 180) {
		slot := mask.IndexToSlot[h.DesktopTableClipIdx]
		add(RuleDesktopTableClip, slot, SeverityMedium,
			fmt.Sprintf("Table overflows scroll wrapper by %.0fpx on %s (actions_clipped=%t)", h.DesktopTableClipPx, snap.Viewport.Name, h.DesktopTableClipActs))
	}

	// 10. Clipped heading, breadcrumb, or detail value
	if h.TextClipCount > 0 {
		slot := mask.IndexToSlot[h.FirstTextClipIdx]
		add(RuleTextTruncationClip, slot, SeverityLow,
			fmt.Sprintf("%d heading, breadcrumb, or detail value(s) clipped horizontally", h.TextClipCount))
	}

	// 11. Mobile iOS Safari auto-zoom (< 16px input font-size)
	if snap.Viewport.Mobile && h.IOSZoomInputCount > 0 {
		slot := mask.IndexToSlot[h.FirstIOSZoomIdx]
		add(RuleIOSInputZoom, slot, SeverityMedium,
			"Input font-size is below 16px on mobile and triggers iOS Safari auto-zoom")
	}

	// 12. Mobile tiny touch targets (< 32px hard fail on phone)
	if snap.Viewport.Mobile && h.TinyTouchTargetCount > 0 {
		slot := mask.IndexToSlot[h.FirstTinyTargetIdx]
		add(RuleTouchTargetTooSmall, slot, SeverityLow,
			"Interactive control touch target is smaller than 36px on mobile")
	}

	// 13. Header nav link multi-line wrap or narrow top-bar 3+ row bloat
	if h.HeaderWrapCount > 0 {
		slot := mask.IndexToSlot[h.FirstHeaderWrapIdx]
		add(RuleHeaderWrapBloat, slot, SeverityMedium,
			fmt.Sprintf("%d top navigation/header control(s) wrapped onto multiple lines or stacked into >=3 rows", h.HeaderWrapCount))
	}

	// 14. Sibling card grid media vertical stagger (cover art misaligned across row)
	if h.CardMediaStaggerCount > 0 {
		slot := mask.IndexToSlot[h.FirstCardMediaStaggerIdx]
		add(RuleCardMediaMisaligned, slot, SeverityLow,
			fmt.Sprintf("%d card grid row(s) stagger cover/media images vertically by >=14px", h.CardMediaStaggerCount))
	}

	// 15. Broken visible <img> assets (failed to load / naturalWidth === 0)
	if h.BrokenMediaCount > 0 {
		slot := mask.IndexToSlot[h.FirstBrokenMediaIdx]
		add(RuleBrokenMedia, slot, SeverityHigh,
			fmt.Sprintf("%d visible <img> element(s) failed to load", h.BrokenMediaCount))
	}

	return out
}

// Keep unused cdp import cleanly referenced if needed by build tags.
var _ = cdp.NodeID(0)

const jsCollectLayoutSnapshot = `(() => {
  const vw = document.documentElement.clientWidth || window.innerWidth;
  const vh = document.documentElement.clientHeight || window.innerHeight;
  const docScrollW = document.documentElement.scrollWidth;
  const overflowPx = Math.max(0, docScrollW - vw);

  function cssPath(el) {
    if (!el || el.nodeType !== 1) return '';
    if (el.id) return '#' + CSS.escape(el.id);
    const parts = [];
    let cur = el;
    while (cur && cur.nodeType === 1 && parts.length < 4) {
      let seg = cur.tagName.toLowerCase();
      if (cur.getAttribute('data-cui-part')) {
        seg += '[data-cui-part="' + cur.getAttribute('data-cui-part') + '"]';
      } else if (cur.getAttribute('name')) {
        seg += '[name="' + cur.getAttribute('name') + '"]';
      } else if (cur.classList && cur.classList.length > 0) {
        seg += '.' + CSS.escape(cur.classList[0]);
      }
      const parent = cur.parentElement;
      if (parent) {
        const same = Array.from(parent.children).filter(c => c.tagName === cur.tagName);
        if (same.length > 1) {
          seg += ':nth-of-type(' + (same.indexOf(cur) + 1) + ')';
        }
      }
      parts.unshift(seg);
      if (cur.id) break;
      cur = parent;
    }
    return parts.join(' > ');
  }

  function isVisible(el, rect, cs) {
    if (!rect || (rect.width < 1 && rect.height < 1)) return false;
    if (cs.display === 'none' || cs.visibility === 'hidden' || parseFloat(cs.opacity || '1') === 0) return false;
    return true;
  }

  function inScrollStrip(el) {
    let cur = el.parentElement;
    while (cur && cur !== document.body && cur !== document.documentElement) {
      const cs = getComputedStyle(cur);
      if ((cs.overflowX === 'auto' || cs.overflowX === 'scroll') && cur.scrollWidth > cur.clientWidth + 2) {
        return true;
      }
      cur = cur.parentElement;
    }
    return false;
  }

  function classifyNode(el, rect, cs) {
    const tag = el.tagName.toLowerCase();
    const role = (el.getAttribute('role') || '').toLowerCase();
    const cls = (typeof el.className === 'string' ? el.className : '').toLowerCase();
    const cui = Array.from(el.attributes).map(a => a.name).find(n => n.startsWith('data-cui-')) || '';
    if (tag === 'aside' || role === 'complementary' || cls.includes('sidebar') || cui.includes('sidebar')) return 'sidebar';
    if (tag === 'header' || role === 'banner') return 'header';
    if (tag === 'nav' || role === 'navigation') return 'nav';
    if (tag === 'main' || role === 'main') return 'main';
    if (tag === 'table' || role === 'table' || role === 'grid') return 'table';
    if (role === 'search' || (tag === 'input' && (el.type === 'search' || (el.placeholder || '').toLowerCase().includes('search')))) return 'search';
    if (cls.includes('filter') || cls.includes('toolbar') || role === 'toolbar' || el.hasAttribute('data-cui-filter')) return 'filter';
    if (tag === 'form') return 'form';
    if (tag === 'button' || role === 'button' || (tag === 'input' && (el.type === 'submit' || el.type === 'button'))) return 'button';
    if (tag === 'select') return 'select';
    if (tag === 'input' || tag === 'textarea') return 'input';
    if (role === 'alert' || role === 'status' || cls.includes('alert') || cls.includes('error') || cls.includes('banner')) return 'banner';
    if ((tag === 'ul' || tag === 'ol' || role === 'list') && el.children.length >= 3 && rect.height >= 120) return 'list';
    return tag;
  }

  const selectorQuery = 'header, nav, aside, main, form, table, [role="table"], [role="grid"], [role="search"], [role="toolbar"], [role="complementary"], [role="alert"], [role="status"], [data-cui-sidebar], button, input:not([type="hidden"]), select, textarea, a[href], ul, ol, section, [class*="filter"], [class*="toolbar"], [class*="sidebar"]';
  const rawEls = Array.from(document.querySelectorAll(selectorQuery));
  const nodes = [];
  const elToIdx = new Map();

  for (const el of rawEls) {
    const rect = el.getBoundingClientRect();
    const cs = getComputedStyle(el);
    if (!isVisible(el, rect, cs)) continue;
    const kind = classifyNode(el, rect, cs);
    // Keep nodes reasonably bounded while preserving all structural & form controls.
    if (nodes.length >= 160 && !['sidebar','header','nav','main','table','form','search','filter','button','input','select'].includes(kind)) {
      continue;
    }
    const sel = cssPath(el);
    const idx = nodes.length;
    elToIdx.set(el, idx);
    nodes.push({
      selector: sel,
      tag: el.tagName.toLowerCase(),
      role: el.getAttribute('role') || '',
      component: Array.from(el.attributes).map(a => a.name).find(n => n.startsWith('data-cui-')) || '',
      kind,
      label: (el.getAttribute('aria-label') || el.innerText || el.placeholder || el.value || '').trim().slice(0, 48),
      rect: { x: rect.left, y: rect.top, width: rect.width, height: rect.height },
      position: cs.position,
      overflow_x: cs.overflowX,
      overflow_y: cs.overflowY,
      scroll_width: el.scrollWidth,
      client_width: el.clientWidth,
      font_size: parseFloat(cs.fontSize || '0') || 0,
      input_type: el.tagName.toLowerCase() === 'input' ? (el.type || 'text') : '',
      required: !!el.required,
      in_scroll_strip: inScrollStrip(el),
      parent_index: -1
    });
  }

  // Find worst horizontal overflow offender across ALL elements if overflowPx > 1.
  let offenderIdx = -1;
  let offenderSel = '';
  let offenderRight = vw;
  if (overflowPx > 1) {
    let worstEl = null;
    for (const el of document.querySelectorAll('body *')) {
      const r = el.getBoundingClientRect();
      if (r.width < 1 || r.height < 1) continue;
      if (inScrollStrip(el)) continue;
      if (r.right > offenderRight + 1) {
        offenderRight = r.right;
        worstEl = el;
      }
    }
    if (worstEl) {
      offenderSel = cssPath(worstEl);
      if (elToIdx.has(worstEl)) {
        offenderIdx = elToIdx.get(worstEl);
      } else {
        const r = worstEl.getBoundingClientRect();
        const cs = getComputedStyle(worstEl);
        offenderIdx = nodes.length;
        nodes.push({
          selector: offenderSel,
          tag: worstEl.tagName.toLowerCase(),
          kind: classifyNode(worstEl, r, cs),
          rect: { x: r.left, y: r.top, width: r.width, height: r.height },
          position: cs.position,
          overflow_x: cs.overflowX,
          scroll_width: worstEl.scrollWidth,
          client_width: worstEl.clientWidth,
          parent_index: -1
        });
      }
    }
  }

  // Helper to register an extra DOM element into nodes if not already indexed.
  function ensureNodeIdx(el, fallbackKind) {
    if (!el) return -1;
    if (elToIdx.has(el)) return elToIdx.get(el);
    const r = el.getBoundingClientRect();
    const cs = getComputedStyle(el);
    const idx = nodes.length;
    elToIdx.set(el, idx);
    nodes.push({
      selector: cssPath(el),
      tag: el.tagName.toLowerCase(),
      role: el.getAttribute('role') || '',
      component: Array.from(el.attributes).map(a => a.name).find(n => n.startsWith('data-cui-')) || '',
      kind: fallbackKind || classifyNode(el, r, cs),
      label: (el.getAttribute('aria-label') || el.innerText || el.placeholder || el.value || '').trim().slice(0, 48),
      rect: { x: r.left, y: r.top, width: r.width, height: r.height },
      position: cs.position,
      overflow_x: cs.overflowX,
      overflow_y: cs.overflowY,
      scroll_width: el.scrollWidth,
      client_width: el.clientWidth,
      font_size: parseFloat(cs.fontSize || '0') || 0,
      input_type: el.tagName.toLowerCase() === 'input' ? (el.type || 'text') : '',
      required: !!el.required,
      in_scroll_strip: inScrollStrip(el),
      parent_index: -1
    });
    return idx;
  }

  // Hierarchy telemetry: locate primary data display and controls stacked above it.
  let headerHeight = 0;
  let primaryIdx = -1;
  let primaryTop = vh;
  let hasDataDisplay = false;
  let filterContainerIdx = -1;

  for (let i = 0; i < nodes.length; i++) {
    const n = nodes[i];
    if (n.kind === 'header' && n.rect.y < 100 && n.rect.height > headerHeight && n.rect.height < vh * 0.4) {
      headerHeight = n.rect.height;
    }
    if ((n.kind === 'table' && n.rect.height >= 28 || n.kind === 'list' && n.rect.height >= 60) && n.rect.width >= vw * 0.3) {
      if (!hasDataDisplay || n.rect.y < primaryTop) {
        hasDataDisplay = true;
        primaryIdx = i;
        primaryTop = n.rect.y;
      }
    }
  }

  // Also detect repeated card-grid data displays (e.g. product catalogs, course grids, ticket feeds),
  // excluding KPI summary strips (StatStrip / MetricBand) and page layout wrappers (ui.Stack containing toolbar/table).
  const filterToolbarEl = document.querySelector('[data-cui-comp="ui-filter-toolbar"], [role="search"]');
  const filterToolbarBottom = filterToolbarEl ? filterToolbarEl.getBoundingClientRect().bottom : 0;
  const gridCandidates = Array.from(document.querySelectorAll('main div, main section, [data-cui-comp="ui-gallery"], .fui-grid, .fui-gallery'));
  for (const el of gridCandidates) {
    if (el.matches('[data-cui-comp="ui-stat-strip"], [data-cui-comp="ui-metric-band"], [class*="stat-strip"], [class*="metric-band"], [class*="kpi"]') ||
        el.closest('[data-cui-comp="ui-stat-strip"], [data-cui-comp="ui-metric-band"], [class*="stat-strip"], [class*="metric-band"]')) {
      continue;
    }
    // Never treat an outer page wrapper that contains the filter toolbar, a page header, or a table as a card grid.
    if (filterToolbarEl && (el === filterToolbarEl || el.contains(filterToolbarEl))) continue;
    if (el.querySelector('table, [data-cui-comp="ui-data-table"], [data-cui-comp="ui-filter-toolbar"], [data-cui-comp="ui-page-header"], [role="search"]')) continue;
    const r = el.getBoundingClientRect();
    const cs = getComputedStyle(el);
    if (!isVisible(el, r, cs)) continue;
    if (r.width < vw * 0.45 || r.height < 120) continue;
    if (cs.display !== 'grid' && cs.display !== 'flex') continue;
    // Never let a KPI/summary card row sitting above a FilterToolbar steal primaryTop from the real data below it.
    if (filterToolbarBottom > 0 && r.bottom <= filterToolbarBottom + 16) continue;
    const cardKids = Array.from(el.children).filter(c => {
      const cr = c.getBoundingClientRect();
      const ccs = getComputedStyle(c);
      if (!isVisible(c, cr, ccs)) return false;
      const tag = c.tagName.toLowerCase();
      const cls = (typeof c.className === 'string' ? c.className : '').toLowerCase();
      const comp = c.getAttribute('data-cui-comp') || '';
      if (cls.includes('stat-card') || cls.includes('metric-band') || comp === 'ui-stat-card') return false;
      return cr.height >= 60 && cr.width >= 100 && (tag === 'article' || cls.includes('card') || comp === 'ui-card');
    });
    if (cardKids.length >= 3) {
      if (!hasDataDisplay || r.top < primaryTop) {
        hasDataDisplay = true;
        primaryIdx = ensureNodeIdx(el, 'card_grid');
        primaryTop = r.top;
      }
    }
  }

  if (!hasDataDisplay) {
    for (let i = 0; i < nodes.length; i++) {
      const n = nodes[i];
      if (n.kind === 'main' && n.rect.height >= 120) {
        primaryIdx = i;
        primaryTop = n.rect.y;
        break;
      }
    }
  }

  // Collect interactive search/filter/action controls located inside main content flow above primary data display.
  // Exclude nav/header/footer/popovers/charts/POST-forms; allow filter <aside> only when stacked vertically above content on mobile.
  function isExcludedControl(el) {
    if (!el) return true;
    if (el.closest('nav, header, footer, [role="navigation"], [data-cui-sidebar], [role="menu"], [role="dialog"], [aria-hidden="true"], [class*="dropmenu"], [class*="heatmap"], [class*="chart"], svg')) {
      return true;
    }
    const aside = el.closest('aside, [role="complementary"]');
    if (aside) {
      const ar = aside.getBoundingClientRect();
      const isStackedAbove = hasDataDisplay && ar.width >= vw * 0.65 && ar.bottom <= primaryTop + 24 && !aside.querySelector('nav');
      if (!isStackedAbove) return true;
    }
    const postForm = el.closest('form');
    if (postForm) {
      const m = (postForm.getAttribute('method') || 'get').toLowerCase();
      if (m === 'post' && !el.closest('[role="search"], [data-cui-comp="ui-filter-toolbar"]')) {
        return true;
      }
    }
    const pop = el.closest('[popover]');
    if (pop && !pop.matches(':popover-open')) return true;
    return false;
  }

  const idxToEl = new Map();
  for (const [el, idx] of elToIdx.entries()) idxToEl.set(idx, el);

  const controlNodes = [];
  let searchCount = 0;
  let filterCount = 0;
  let formCount = 0;
  for (let i = 0; i < nodes.length; i++) {
    const n = nodes[i];
    const el = idxToEl.get(i);
    if (n.kind === 'form') formCount++;
    if (n.kind === 'search' && !isExcludedControl(el)) searchCount++;
    if (n.kind === 'filter' && !isExcludedControl(el)) {
      filterCount++;
      if (filterContainerIdx === -1) filterContainerIdx = i;
    }
    const isCtrl = ['search', 'input', 'select', 'button'].includes(n.kind);
    if (!isCtrl) continue;
    if (isExcludedControl(el)) continue;
    if (n.rect.y < Math.max(headerHeight - 2, 0)) continue;
    if (hasDataDisplay && n.rect.y + n.rect.height <= primaryTop + 12) {
      controlNodes.push({ idx: i, n });
    }
  }

  // Cluster controls above primary data display into vertical Y bands (12px tolerance).
  const bands = [];
  let minCtrlY = Infinity;
  let maxCtrlBottom = 0;
  for (const item of controlNodes) {
    const y = item.n.rect.y;
    const b = item.n.rect.y + item.n.rect.height;
    if (y < minCtrlY) minCtrlY = y;
    if (b > maxCtrlBottom) maxCtrlBottom = b;
    if (filterContainerIdx === -1) filterContainerIdx = item.idx;
    let placed = false;
    for (const band of bands) {
      if (Math.abs(band.y - y) <= 12) {
        band.items.push(item);
        placed = true;
        break;
      }
    }
    if (!placed) bands.push({ y, items: [item] });
  }
  const controlsHeightPx = maxCtrlBottom > minCtrlY ? (maxCtrlBottom - minCtrlY) : 0;
  const controlsFoldRatio = vh > 0 ? Math.min(1, controlsHeightPx / vh) : 0;

  // Orphan inline wrap detection: input + adjacent submit/button inside the same flex/form row wrapping onto a second line.
  let orphanWrapCount = 0;
  let firstOrphanIdx = -1;
  for (const form of document.querySelectorAll('form, [role="search"], [class*="toolbar"], [class*="search"]')) {
    if (form.closest('[class*="dropmenu"], [role="menu"], [role="dialog"], [aria-hidden="true"]')) continue;
    const cs = getComputedStyle(form);
    if (cs.display !== 'flex' && cs.display !== 'inline-flex') continue;
    if (cs.flexDirection && cs.flexDirection.startsWith('column')) continue;
    const inp = form.querySelector('input:not([type="hidden"]):not([type="checkbox"]):not([type="radio"]):not([type="file"])');
    const btn = form.querySelector('button, input[type="submit"]');
    if (!inp || !btn) continue;
    if (inp.closest('[class*="dropmenu"], [role="menu"], [role="dialog"], [aria-hidden="true"]') ||
        btn.closest('[class*="dropmenu"], [role="menu"], [role="dialog"], [aria-hidden="true"]')) continue;
    const ir = inp.getBoundingClientRect();
    const br = btn.getBoundingClientRect();
    if (ir.width < 40 || br.width < 16) continue;
    if (br.top >= ir.bottom - 2 && Math.abs(br.left - ir.left) < 80) {
      orphanWrapCount++;
      if (firstOrphanIdx === -1) {
        firstOrphanIdx = elToIdx.has(btn) ? elToIdx.get(btn) : (elToIdx.has(form) ? elToIdx.get(form) : -1);
      }
    }
  }

  // Crushed text column detector: horizontal text squeezed into <= 64px vertical ribbon (e.g. D/u/p/l/i/c/a/t/e or Ele/vat/ed).
  let crushedTextCount = 0;
  let firstCrushedTextIdx = -1;
  const crushedEls = [];
  for (const el of document.querySelectorAll('main h1, main h2, main h3, main h4, main p, main td, main th, main a, main .fui-card__heading, nav .fui-card__heading')) {
    if (crushedEls.some(p => p.contains(el))) continue;
    const cs = getComputedStyle(el);
    const r = el.getBoundingClientRect();
    if (!isVisible(el, r, cs)) continue;
    if (cs.writingMode && cs.writingMode !== 'horizontal-tb') continue;
    if (cs.clipPath && cs.clipPath.includes('inset(50%')) continue;
    if (el.closest('[aria-hidden="true"], .fui-visually-hidden, .sr-only')) continue;
    const txt = (el.innerText || '').trim();
    if (txt.length < 12) continue;
    const fontSz = parseFloat(cs.fontSize || '14') || 14;
    if (r.width >= 6 && r.width < 64 && r.height >= 48 && r.height > r.width * 2.4 && (r.width / fontSz) < 4.5) {
      crushedTextCount++;
      crushedEls.push(el);
      if (firstCrushedTextIdx === -1) firstCrushedTextIdx = ensureNodeIdx(el, 'crushed_text');
    }
  }

  // Element occlusion detector:
  // (A) Stuck-open initial popover/dropdown covering >12% of <main> before interaction.
  let occlusionCount = 0;
  let firstOcclusionIdx = -1;
  let overlayCoverageRatio = 0;
  const mainElForOv = document.querySelector('main, [role="main"]');
  if (mainElForOv) {
    const mr = mainElForOv.getBoundingClientRect();
    const mLeft = Math.max(0, mr.left), mTop = Math.max(0, mr.top);
    const mRight = Math.min(vw, mr.right), mBottom = Math.min(vh, mr.bottom);
    const mainVisArea = Math.max(0, mRight - mLeft) * Math.max(0, mBottom - mTop);
    if (mainVisArea > 10000) {
      const overlays = Array.from(document.querySelectorAll('details[open][data-hui-disclosure-dismiss] > :not(summary), details[open][data-hui-menu] > :not(summary), details[open].fui-dropmenu > :not(summary), [popover]:popover-open'));
      for (const panel of overlays) {
        const pr = panel.getBoundingClientRect();
        const pcs = getComputedStyle(panel);
        if (!isVisible(panel, pr, pcs)) continue;
        const ix = Math.max(0, Math.min(mRight, pr.right) - Math.max(mLeft, pr.left));
        const iy = Math.max(0, Math.min(mBottom, pr.bottom) - Math.max(mTop, pr.top));
        const cov = (ix * iy) / mainVisArea;
        if (cov >= 0.12) {
          occlusionCount++;
          if (cov > overlayCoverageRatio) {
            overlayCoverageRatio = cov;
            firstOcclusionIdx = ensureNodeIdx(panel.parentElement || panel, 'overlay');
          }
        }
      }
    }
  }

  // (B) Visible non-ancestor sibling overlap (>20% of smaller box) inside cards, headers, or table rows.
  for (const box of document.querySelectorAll('.fui-card, [data-cui-comp="ui-card"], .fui-page-header')) {
    const br = box.getBoundingClientRect();
    const bcs = getComputedStyle(box);
    if (!isVisible(box, br, bcs)) continue;
    const parts = Array.from(box.querySelectorAll('.fui-card__heading, .fui-card__action, .fui-card__description, .fui-card__body, h1, h2, h3, .fui-badge, button'))
      .filter(el => {
        const r = el.getBoundingClientRect();
        const cs = getComputedStyle(el);
        return isVisible(el, r, cs) && r.width >= 8 && r.height >= 8 && cs.pointerEvents !== 'none';
      });
    let boxHit = false;
    for (let a = 0; a < parts.length && !boxHit; a++) {
      for (let b = a + 1; b < parts.length && !boxHit; b++) {
        const ea = parts[a], eb = parts[b];
        if (ea.contains(eb) || eb.contains(ea)) continue;
        const ra = ea.getBoundingClientRect(), rb = eb.getBoundingClientRect();
        const ix = Math.max(0, Math.min(ra.right, rb.right) - Math.max(ra.left, rb.left));
        const iy = Math.max(0, Math.min(ra.bottom, rb.bottom) - Math.max(ra.top, rb.top));
        if (ix < 6 || iy < 6) continue;
        const minArea = Math.min(ra.width * ra.height, rb.width * rb.height);
        if (minArea > 0 && (ix * iy) / minArea > 0.20) {
          occlusionCount++;
          boxHit = true;
          if (firstOcclusionIdx === -1) firstOcclusionIdx = ensureNodeIdx(eb, 'occlusion');
        }
      }
    }
  }

  // (C) Range-based text-box collision detection inside DetailList rows (dt vs dd) and MetricBand/StatCard items
  // (catches plain text overflowing left onto a label or right into an adjacent grid column at tablet widths).
  function textRangeRect(el) {
    if (!el) return null;
    const range = document.createRange();
    range.selectNodeContents(el);
    const r = range.getBoundingClientRect();
    return (r && r.width > 0 && r.height > 0) ? r : null;
  }
  for (const row of document.querySelectorAll('.fui-detail-list__row')) {
    const dt = row.querySelector('dt, .fui-detail-list__label');
    const dd = row.querySelector('dd, .fui-detail-list__value');
    if (!dt || !dd) continue;
    const dtr = textRangeRect(dt), ddr = textRangeRect(dd);
    if (!dtr || !ddr) continue;
    const ix = Math.min(dtr.right, ddr.right) - Math.max(dtr.left, ddr.left);
    const iy = Math.min(dtr.bottom, ddr.bottom) - Math.max(dtr.top, ddr.top);
    if (ix >= 4 && iy >= 4) {
      occlusionCount++;
      if (firstOcclusionIdx === -1) firstOcclusionIdx = ensureNodeIdx(row, 'occlusion');
    }
  }
  for (const cell of document.querySelectorAll('.fui-metric-band__item, .fui-stat-card')) {
    const cr = cell.getBoundingClientRect();
    const ccs = getComputedStyle(cell);
    if (!isVisible(cell, cr, ccs) || cr.width < 20) continue;
    for (const val of cell.querySelectorAll('.fui-metric-band__value, .fui-stat-card__value')) {
      const vr = textRangeRect(val);
      if (vr && (vr.right > cr.right + 4 || vr.left < cr.left - 4)) {
        occlusionCount++;
        if (firstOcclusionIdx === -1) firstOcclusionIdx = ensureNodeIdx(val, 'occlusion');
        break;
      }
    }
  }

  // Header & top-bar wrap bloat detector:
  // (1) At desktop/tablet (vw >= 768), horizontal nav links or header CTAs must not wrap onto >= 2 lines.
  // (2) At phone/narrow (vw <= 480), top utility bars/headers must not wrap into >= 3 vertical rows (>135px tall).
  let headerWrapCount = 0;
  let firstHeaderWrapIdx = -1;
  if (vw >= 768) {
    for (const el of document.querySelectorAll('header nav a, [role="banner"] nav a, [data-cui-scope*="siteheader"] .links a, [data-cui-scope*="siteheader"] .bar-cta a, [data-cui-scope*="siteheader"] .bar-cta button')) {
      const r = el.getBoundingClientRect();
      const cs = getComputedStyle(el);
      if (!isVisible(el, r, cs) || r.width < 12) continue;
      if (el.closest('details:not([open]), [aria-hidden="true"]')) continue;
      const range = document.createRange();
      range.selectNodeContents(el);
      const rects = Array.from(range.getClientRects()).filter(rr => rr.width > 1 && rr.height > 1);
      const lineTops = [];
      for (const rr of rects) {
        if (!lineTops.some(t => Math.abs(t - rr.top) <= 6)) lineTops.push(rr.top);
      }
      if (lineTops.length >= 2) {
        headerWrapCount++;
        if (firstHeaderWrapIdx === -1) firstHeaderWrapIdx = ensureNodeIdx(el, 'header');
      }
    }
  } else if (vw <= 480) {
    for (const bar of document.querySelectorAll('header, [role="banner"], .fui-content-row__toolbar')) {
      const br = bar.getBoundingClientRect();
      const bcs = getComputedStyle(bar);
      if (!isVisible(bar, br, bcs) || br.height <= 135 || br.top > 120) continue;
      const items = Array.from(bar.querySelectorAll('a, button, summary, [data-cui-comp="ui-status-badge"], [class*="badge"]')).filter(el => {
        if (el.closest('details:not([open]) > :not(summary)')) return false;
        const r = el.getBoundingClientRect();
        return isVisible(el, r, getComputedStyle(el)) && r.width >= 16 && r.height >= 16;
      });
      const rowBands = [];
      for (const it of items) {
        const ty = it.getBoundingClientRect().top;
        if (!rowBands.some(y => Math.abs(y - ty) <= 14)) rowBands.push(ty);
      }
      if (rowBands.length >= 3) {
        headerWrapCount++;
        if (firstHeaderWrapIdx === -1) firstHeaderWrapIdx = ensureNodeIdx(bar, 'header');
      }
    }
  }

  // Squeezed toolbar input detector: text/search input < 115px wide beside sibling controls on the same horizontal row.
  let squeezedInputCount = 0;
  let firstSqueezedInputIdx = -1;
  for (const inp of document.querySelectorAll('form input, [role="search"] input, [class*="toolbar"] input')) {
    const t = (inp.type || 'text').toLowerCase();
    if (!['text', 'search'].includes(t)) continue;
    if (inp.maxLength > 0 && inp.maxLength <= 6) continue;
    if (inp.closest('[class*="dropmenu"], [role="menu"], [role="dialog"], [aria-hidden="true"]')) continue;
    const ir = inp.getBoundingClientRect();
    const ics = getComputedStyle(inp);
    if (!isVisible(inp, ir, ics) || ir.width >= 115 || ir.width <= 0) continue;
    const row = inp.closest('form, [role="search"], [class*="toolbar"], [data-cui-comp="ui-filter-toolbar"]');
    if (!row) continue;
    const siblings = Array.from(row.querySelectorAll('button, summary, select, a.fui-button'));
    const sharesRow = siblings.some(s => {
      if (s.contains(inp) || inp.contains(s)) return false;
      const sr = s.getBoundingClientRect();
      if (sr.width < 16 || sr.height < 16) return false;
      const vOverlap = Math.min(ir.bottom, sr.bottom) - Math.max(ir.top, sr.top);
      return vOverlap > 8;
    });
    if (sharesRow) {
      squeezedInputCount++;
      if (firstSqueezedInputIdx === -1) firstSqueezedInputIdx = ensureNodeIdx(inp, 'search');
    }
  }

  // Table horizontal clip detector (measured at vw >= 640; Go threshold defaults to 1024 and can be lowered to 768).
  let desktopTableClipPx = 0;
  let desktopTableClipIdx = -1;
  let desktopTableClipActs = false;
  if (vw >= 640) {
    for (const tbl of document.querySelectorAll('table')) {
      const tr = tbl.getBoundingClientRect();
      const tcs = getComputedStyle(tbl);
      if (!isVisible(tbl, tr, tcs) || tr.height < 28) continue;
      let wrap = tbl.parentElement;
      while (wrap && wrap !== document.body) {
        const wcs = getComputedStyle(wrap);
        if (wcs.overflowX === 'auto' || wcs.overflowX === 'scroll' || wcs.overflowX === 'hidden' || wcs.overflowX === 'clip') {
          break;
        }
        wrap = wrap.parentElement;
      }
      if (!wrap || wrap === document.body) continue;
      const clipPx = Math.max(0, wrap.scrollWidth - wrap.clientWidth);
      if (clipPx < 24) continue;
      const wr = wrap.getBoundingClientRect();
      const actsClipped = Array.from(tbl.querySelectorAll('tbody button, tbody a[href], tbody select, tbody input[type="submit"]')).some(a => {
        const ar = a.getBoundingClientRect();
        return ar.width > 0 && ar.right > wr.right + 4;
      });
      if (clipPx > desktopTableClipPx || (actsClipped && !desktopTableClipActs)) {
        desktopTableClipPx = clipPx;
        desktopTableClipActs = actsClipped;
        desktopTableClipIdx = ensureNodeIdx(tbl, 'table');
      }
    }
  }

  // Text truncation clip detector for headings, breadcrumbs, and detail values.
  let textClipCount = 0;
  let firstTextClipIdx = -1;
  for (const el of document.querySelectorAll('main h1, main h2, .fui-breadcrumbs a, .fui-breadcrumbs span, .fui-detail-list dd')) {
    if (el.closest('.is-truncate, .fui-json-viewer--ellipsis, code, pre, [aria-hidden="true"]')) continue;
    const r = el.getBoundingClientRect();
    const cs = getComputedStyle(el);
    if (!isVisible(el, r, cs) || el.clientWidth <= 0) continue;
    const clippedStyle = cs.overflowX === 'hidden' || cs.overflowX === 'clip' || cs.textOverflow === 'ellipsis';
    if (clippedStyle && el.scrollWidth > el.clientWidth + 6) {
      textClipCount++;
      if (firstTextClipIdx === -1) firstTextClipIdx = ensureNodeIdx(el, 'clipped_text');
    }
  }

  // Mobile touch target & iOS auto-zoom checks.
  let tinyTouchCount = 0;
  let firstTinyIdx = -1;
  let iosZoomCount = 0;
  let firstIOSZoomIdx = -1;
  for (let i = 0; i < nodes.length; i++) {
    const n = nodes[i];
    const el = idxToEl.get(i);
    if (el && el.closest('[class*="dropmenu"], [aria-hidden="true"]')) continue;
    if (n.kind === 'button' && (n.rect.width < 32 || n.rect.height < 32)) {
      tinyTouchCount++;
      if (firstTinyIdx === -1) firstTinyIdx = i;
    }
    if ((n.tag === 'input' || n.tag === 'select' || n.tag === 'textarea') &&
        !['checkbox', 'radio', 'range', 'color', 'submit', 'button', 'file'].includes(n.input_type)) {
      if (n.font_size > 0 && n.font_size < 16) {
        iosZoomCount++;
        if (firstIOSZoomIdx === -1) firstIOSZoomIdx = i;
      }
    }
  }

  // 14. Sibling card grid media vertical stagger (same horizontal card row, media tops differ by >=14px).
  let cardMediaStaggerCount = 0;
  let firstCardMediaStaggerIdx = -1;
  const cardsByParent = new Map();
  for (const card of Array.from(document.querySelectorAll('[data-cui-comp="ui-card"]'))) {
    const cr = card.getBoundingClientRect();
    if (!isVisible(card, cr, getComputedStyle(card))) continue;
    if (cr.width < 140 || cr.height < 120) continue;
    let mediaEl = null;
    for (const m of Array.from(card.querySelectorAll('img, svg'))) {
      const mr = m.getBoundingClientRect();
      if (!isVisible(m, mr, getComputedStyle(m))) continue;
      if (mr.width >= 80 && mr.height >= 60) {
        mediaEl = m;
        break;
      }
    }
    if (!mediaEl) continue;
    const parent = card.parentElement;
    if (!parent) continue;
    if (!cardsByParent.has(parent)) cardsByParent.set(parent, []);
    cardsByParent.get(parent).push({ card, cr, mr: mediaEl.getBoundingClientRect() });
  }
  for (const items of cardsByParent.values()) {
    if (items.length < 2) continue;
    const flaggedRows = new Set();
    for (let i = 0; i < items.length; i++) {
      for (let j = i + 1; j < items.length; j++) {
        const a = items[i], b = items[j];
        if (Math.abs(a.cr.top - b.cr.top) > 6) continue;
        if (Math.abs(a.cr.left - b.cr.left) < 40) continue;
        if (Math.abs(a.mr.top - b.mr.top) >= 14) {
          const rowKey = Math.round(a.cr.top / 16);
          if (!flaggedRows.has(rowKey)) {
            flaggedRows.add(rowKey);
            cardMediaStaggerCount++;
            if (firstCardMediaStaggerIdx === -1) {
              firstCardMediaStaggerIdx = ensureNodeIdx(a.mr.top > b.mr.top ? a.card : b.card, 'card');
            }
          }
        }
      }
    }
  }

  // 15. Broken visible <img> elements (complete && naturalWidth === 0, excluding intentional lazy off-screen placeholders).
  let brokenMediaCount = 0;
  let firstBrokenMediaIdx = -1;
  for (const img of Array.from(document.querySelectorAll('img'))) {
    const r = img.getBoundingClientRect();
    const cs = getComputedStyle(img);
    if (!isVisible(img, r, cs)) continue;
    if (img.complete && img.naturalWidth === 0) {
      brokenMediaCount++;
      if (firstBrokenMediaIdx === -1) {
        firstBrokenMediaIdx = ensureNodeIdx(img, 'media');
      }
    }
  }

  return JSON.stringify({
    title: document.title || '',
    nodes,
    overflow: {
      doc_scroll_width: docScrollW,
      doc_client_width: vw,
      overflow_px: overflowPx,
      offender_idx: offenderIdx,
      offender_selector: offenderSel,
      offender_right_px: offenderRight
    },
    hierarchy: {
      viewport_height: vh,
      header_height: headerHeight,
      control_bands_above_content: bands.length,
      controls_height_px: controlsHeightPx,
      controls_fold_ratio: controlsFoldRatio,
      primary_content_top: primaryTop,
      primary_content_idx: primaryIdx,
      filter_container_idx: filterContainerIdx,
      orphan_wrap_count: orphanWrapCount,
      first_orphan_idx: firstOrphanIdx,
      search_control_count: searchCount,
      filter_control_count: filterCount,
      form_control_count: formCount,
      has_data_display: hasDataDisplay,
      control_density_above: controlNodes.length,
      tiny_touch_target_count: tinyTouchCount,
      first_tiny_target_idx: firstTinyIdx,
      ios_zoom_input_count: iosZoomCount,
      first_ios_zoom_idx: firstIOSZoomIdx,
      crushed_text_count: crushedTextCount,
      first_crushed_text_idx: firstCrushedTextIdx,
      occlusion_count: occlusionCount,
      first_occlusion_idx: firstOcclusionIdx,
      overlay_coverage_ratio: overlayCoverageRatio,
      squeezed_input_count: squeezedInputCount,
      first_squeezed_input_idx: firstSqueezedInputIdx,
      desktop_table_clip_px: desktopTableClipPx,
      desktop_table_clip_idx: desktopTableClipIdx,
      desktop_table_clip_actions: desktopTableClipActs,
      text_clip_count: textClipCount,
      first_text_clip_idx: firstTextClipIdx,
      header_wrap_count: headerWrapCount,
      first_header_wrap_idx: firstHeaderWrapIdx,
      card_media_stagger_count: cardMediaStaggerCount,
      first_card_media_stagger_idx: firstCardMediaStaggerIdx,
      broken_media_count: brokenMediaCount,
      first_broken_media_idx: firstBrokenMediaIdx
    }
  });
})()`

const jsProbeSidebarScroll = `(() => {
  const vw = document.documentElement.clientWidth || window.innerWidth;
  const vh = document.documentElement.clientHeight || window.innerHeight;
  const maxScroll = Math.max(0, document.documentElement.scrollHeight - vh);

  function cssPath(el) {
    if (!el || el.nodeType !== 1) return '';
    if (el.id) return '#' + CSS.escape(el.id);
    const tag = el.tagName.toLowerCase();
    if (el.classList && el.classList.length > 0) return tag + '.' + CSS.escape(el.classList[0]);
    return tag;
  }

  // Locate a dashboard/app sidebar: aside, [role="complementary"], [data-cui-sidebar], or tall narrow left/right nav.
  const candidates = Array.from(document.querySelectorAll('aside, [role="complementary"], [data-cui-sidebar], nav[class*="sidebar"], div[class*="sidebar"]'));
  let sidebar = null;
  for (const el of candidates) {
    const r = el.getBoundingClientRect();
    const cs = getComputedStyle(el);
    if (cs.display === 'none' || cs.visibility === 'hidden') continue;
    if (r.width >= 140 && r.width <= vw * 0.42 && r.height >= 200 && r.top < vh * 0.4) {
      sidebar = el;
      break;
    }
  }
  if (!sidebar) {
    return JSON.stringify({ present: false, node_idx: -1 });
  }

  const cs = getComputedStyle(sidebar);
  const initRect = sidebar.getBoundingClientRect();
  // Check if main content scrolls independently inside an overflow container rather than window scroll.
  const mainEl = document.querySelector('main, [role="main"]');
  let independentScroller = false;
  if (mainEl) {
    const mcs = getComputedStyle(mainEl);
    if ((mcs.overflowY === 'auto' || mcs.overflowY === 'scroll') && mainEl.scrollHeight > mainEl.clientHeight + 50 && maxScroll < 40) {
      independentScroller = true;
    }
  }

  if (maxScroll < 200 || independentScroller) {
    return JSON.stringify({
      present: true,
      node_idx: -1,
      selector: cssPath(sidebar),
      position: cs.position,
      scroll_delta_y: 0,
      initial_top: initRect.top,
      initial_bottom: initRect.bottom,
      after_scroll_top: initRect.top,
      after_scroll_bottom: initRect.bottom,
      page_scroll_height: document.documentElement.scrollHeight,
      visible_ratio_after: 1.0,
      scrolled_out_of_view: false,
      independent_scroller: independentScroller
    });
  }

  const scrollTarget = Math.min(maxScroll, Math.max(450, Math.round(initRect.height * 0.85)));
  window.scrollTo(0, scrollTarget);
  const afterRect = sidebar.getBoundingClientRect();
  const visibleTop = Math.max(0, afterRect.top);
  const visibleBottom = Math.min(vh, afterRect.bottom);
  const visibleH = Math.max(0, visibleBottom - visibleTop);
  const expectedH = Math.min(vh, Math.max(1, initRect.height));
  const visibleRatio = visibleH / expectedH;
  const movedWithScroll = (initRect.top - afterRect.top) > scrollTarget * 0.65;
  const scrolledOut = movedWithScroll && visibleRatio < 0.45 && cs.position !== 'sticky' && cs.position !== 'fixed';

  return JSON.stringify({
    present: true,
    node_idx: -1,
    selector: cssPath(sidebar),
    position: cs.position,
    scroll_delta_y: scrollTarget,
    initial_top: initRect.top,
    initial_bottom: initRect.bottom,
    after_scroll_top: afterRect.top,
    after_scroll_bottom: afterRect.bottom,
    page_scroll_height: document.documentElement.scrollHeight,
    visible_ratio_after: visibleRatio,
    scrolled_out_of_view: scrolledOut,
    independent_scroller: false
  });
})()`

func jsProbeFeedbackShift(allowMutations bool) string {
	return fmt.Sprintf(`(async () => {
  const allowMutations = %t;
  const results = [];
  const forms = Array.from(document.querySelectorAll('form')).filter(f => {
    const r = f.getBoundingClientRect();
    const cs = getComputedStyle(f);
    return r.width > 40 && r.height > 20 && cs.display !== 'none' && cs.visibility !== 'hidden';
  });
  if (forms.length === 0) return JSON.stringify(results);

  function cssPath(el) {
    if (!el || el.nodeType !== 1) return '';
    if (el.id) return '#' + CSS.escape(el.id);
    const tag = el.tagName.toLowerCase();
    if (el.getAttribute('name')) return tag + '[name="' + el.getAttribute('name') + '"]';
    if (el.classList && el.classList.length > 0) return tag + '.' + CSS.escape(el.classList[0]);
    return tag;
  }

  function hasFixedOrStickyAncestor(el) {
    let cur = el;
    while (cur && cur !== document.body && cur !== document.documentElement) {
      const p = getComputedStyle(cur).position;
      if (p === 'fixed' || p === 'sticky') return true;
      cur = cur.parentElement;
    }
    return false;
  }

  // Scroll-adjusted coordinates (summing window + any inner scrolling ancestors) so
  // browser scroll-to-invalid-input inside app shells never masquerades as layout shift.
  function scrollAdjustedPos(el) {
    const r = el.getBoundingClientRect();
    let sx = window.scrollX || 0;
    let sy = window.scrollY || 0;
    let cur = el.parentElement;
    while (cur && cur !== document.body && cur !== document.documentElement) {
      sx += cur.scrollLeft || 0;
      sy += cur.scrollTop || 0;
      cur = cur.parentElement;
    }
    return { top: r.top + sy, left: r.left + sx, width: r.width, height: r.height };
  }

  function snapshotRects() {
    const tracked = Array.from(document.querySelectorAll('main, form, table, button, h1, h2, input:not([type="hidden"]), select, footer'));
    const map = new Map();
    for (const el of tracked) {
      if (hasFixedOrStickyAncestor(el)) continue;
      if (el.closest('header, aside, nav, [role="navigation"], [role="complementary"], [data-cui-sidebar], [role="dialog"], [popover]')) continue;
      const p = scrollAdjustedPos(el);
      if (p.width > 0 && p.height > 0) {
        map.set(el, p);
      }
    }
    return map;
  }

  function countFeedbackNodes() {
    return Array.from(document.querySelectorAll('[role="alert"], [role="status"], [aria-invalid="true"], .error, .alert, .toast, [data-cui-error], [data-cui-flash], .fui-alert, .fui-field__error'))
      .filter(el => {
        const r = el.getBoundingClientRect();
        const cs = getComputedStyle(el);
        return r.height > 0 && cs.display !== 'none' && cs.visibility !== 'hidden' && (el.innerText || '').trim().length > 0;
      });
  }

  // Test up to 2 forms safely without navigating away from the document.
  for (const form of forms.slice(0, 2)) {
    const method = (form.getAttribute('method') || 'get').toLowerCase();
    const submitBtn = form.querySelector('button[type="submit"], input[type="submit"], button:not([type="button"]):not([type="reset"])');
    if (!submitBtn) continue;
    // Never submit non-GET (POST/PUT/PATCH/DELETE) forms unless the caller
    // explicitly opted into mutation probing (--probe-mutations / ProbeMutations=true).
    if (method !== 'get' && !allowMutations) continue;
    const requiredInputs = Array.from(form.querySelectorAll('input[required], textarea[required], select[required]'));

    let clsTotal = 0;
    let obs = null;
    try {
      obs = new PerformanceObserver((list) => {
        for (const entry of list.getEntries()) {
          if (!entry.hadRecentInput) clsTotal += entry.value;
        }
      });
      obs.observe({ type: 'layout-shift', buffered: false });
    } catch (_) {}

    const beforeRects = snapshotRects();
    const beforeFeedback = countFeedbackNodes().length;
    const beforeHref = location.href;

    for (const inp of requiredInputs) {
      if (inp.tagName.toLowerCase() === 'input' && !['checkbox','radio','hidden','submit','file'].includes(inp.type)) {
        inp.value = '';
      } else if (inp.tagName.toLowerCase() === 'textarea') {
        inp.value = '';
      }
    }
    // When ProbeMutations is explicitly enabled, temporarily bypass native HTML5
    // constraint tooltips on GoFastr POST forms so server-side 422 validation
    // feedback layout shifts are exercised and measured.
    const prevNoValidate = form.noValidate;
    const bypassNative = allowMutations && method === 'post' && requiredInputs.length > 0 && (form.hasAttribute('data-cui-action') || form.hasAttribute('data-cui-island') || form.hasAttribute('data-cui-nav'));
    if (bypassNative) form.noValidate = true;
    submitBtn.click();
    await new Promise(r => setTimeout(r, 320));
    if (bypassNative) form.noValidate = prevNoValidate;

    if (obs) {
      try { obs.disconnect(); } catch (_) {}
    }
    if (location.href !== beforeHref) break;

    const afterFeedbackNodes = countFeedbackNodes();
    const feedbackAppeared = afterFeedbackNodes.length > beforeFeedback;
    const feedbackText = feedbackAppeared ? (afterFeedbackNodes[afterFeedbackNodes.length - 1].innerText || '').trim().slice(0, 80) : '';

    let maxShift = 0;
    let shiftedEl = null;
    for (const [el, prev] of beforeRects.entries()) {
      if (!document.contains(el)) continue;
      const cur = scrollAdjustedPos(el);
      const dy = Math.abs(cur.top - prev.top);
      const dx = Math.abs(cur.left - prev.left);
      const delta = Math.max(dy, dx);
      if (delta > maxShift) {
        maxShift = delta;
        shiftedEl = el;
      }
    }

    if (maxShift >= 4 || clsTotal >= 0.02 || feedbackAppeared) {
      results.push({
        action_kind: 'invalid_submit',
        trigger_selector: cssPath(submitBtn),
        trigger_node_idx: -1,
        cls_score: clsTotal,
        max_shift_px: maxShift,
        shifted_selector: shiftedEl ? cssPath(shiftedEl) : '',
        shifted_node_idx: -1,
        feedback_appeared: feedbackAppeared,
        feedback_text: feedbackText,
        shifted_element_tag: shiftedEl ? shiftedEl.tagName.toLowerCase() : ''
      });
    }
  }
  return JSON.stringify(results);
})()`, allowMutations)
}
