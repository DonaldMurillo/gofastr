package uihost

import (
	"context"
	"errors"
	"fmt"
	stdhtml "html"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"reflect"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/DonaldMurillo/gofastr/core/i18n"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/runtime"
	"github.com/DonaldMurillo/gofastr/core-ui/seo"
	"github.com/DonaldMurillo/gofastr/core-ui/store"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core-ui/widget/preset"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/framework/dev"
	"github.com/DonaldMurillo/gofastr/internal/devmode"
	"github.com/DonaldMurillo/gofastr/internal/redirecturl"
	"github.com/DonaldMurillo/gofastr/internal/renderdiag"
	"github.com/DonaldMurillo/gofastr/internal/retired"
)

func scrubCtl(s string) string {
	for i := range len(s) {
		if c := s[i]; c < 0x20 || c == 0x7f {
			var b strings.Builder
			b.Grow(len(s))
			for j := range len(s) {
				d := s[j]
				if d < 0x20 || d == 0x7f {
					fmt.Fprintf(&b, "%%%02x", d)
					continue
				}
				b.WriteByte(d)
			}
			return b.String()
		}
	}
	return s
}

func scrubTitleInvisibles(page string) string {
	before, inner, after, ok := cutTitle(page)
	if !ok || !textsafe.ContainsInvisible(inner) {
		return page
	}
	return before + textsafe.StripInvisible(inner) + after
}

// cutTitle splits page around the escaped text of its first <title>.
func cutTitle(page string) (before, inner, after string, ok bool) {
	const openTag = "<title>"
	start := strings.Index(page, openTag)
	if start < 0 {
		return page, "", "", false
	}
	start += len(openTag)
	end := strings.Index(page[start:], "</title>")
	if end < 0 {
		return page, "", "", false
	}
	return page[:start], page[start : start+end], page[start+end:], true
}

// suffixTitle appends " — <app name>" unless the title already ends
// with it.
func suffixTitle(title, appName string) string {
	if suffix := " — " + appName; !strings.HasSuffix(title, suffix) {
		return title + suffix
	}
	return title
}

// ServeHTTP serves the host on a private router of its own, for tests and
// embedded use without a framework.App; production mounts the host instead.
func (ds *UIHost) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ds.standaloneOnce.Do(func() {
		ds.standalone = router.New()
		ds.standalone.Use(middleware.SecurityHeaders(middleware.SecurityHeadersConfig{}))
		ds.standalone.Use(retired.Middleware(dev.Enabled))
		ds.Mount(ds.standalone)
	})
	ds.standalone.ServeHTTP(w, r)
}

func (ds *UIHost) handlePage(w http.ResponseWriter, r *http.Request) {
	if ds.refuseUncleanPath(w, r) {
		return
	}
	ds.dispatchPage(w, r)
}

func (ds *UIHost) dispatchPage(w http.ResponseWriter, r *http.Request) {
	w, r = renderdiag.TestResponse(w, r)
	path := routePath(r)
	ds.observeScreen(r.Context(), path)
	if addr := r.Header.Get("X-Gofastr-Part"); addr != "" {
		ds.handlePartRequest(w, r, path, addr)
		return
	}
	if r.Header.Get("X-Gofastr-Navigate") == "1" {
		ds.handlePartialPage(w, r, path)
		return
	}
	if ds.redirectRegistered(w, r, path) {
		return
	}
	if ds.answerPageMarkdown(w, r) || ds.serveShared(w, r, path) {
		return
	}

	ctx := ds.requestCtx(r.Context(), r)
	ctx = withRouteMatch(ctx, ds.App.Router, path)
	ctx = store.WithValues(ctx)
	ctx, recorded := app.TrackStatus(ctx)
	res, err := ds.App.RenderPageResult(ctx, path)
	if err != nil {
		ds.servePageFailure(w, r, path, err)
		return
	}
	if answerPageDecision(w, r, res) {
		return
	}
	ds.finishPageDocument(w, r, ds.withOutcome(ctx, res), res.HTML, path, res.Component, pageStatus(res, recorded()))
}

// redirectRegistered answers a path registered as a redirect with the 308 to
// its target, the request's query carried over.
func (ds *UIHost) redirectRegistered(w http.ResponseWriter, r *http.Request, path string) bool {
	target, ok := ds.App.ResolveRedirect(path)
	if !ok || !handler.IsSafeRelativePath(target) {
		return false
	}
	http.Redirect(w, r, scrubCtl(escapeRedirectLocation(redirecturl.CarryQuery(target, r.URL.RawQuery))), http.StatusPermanentRedirect)
	return true
}

// answerPageMarkdown answers a page that asks for text/markdown with its
// markdown; otherwise it notes that the answer varies with Accept.
func (ds *UIHost) answerPageMarkdown(w http.ResponseWriter, r *http.Request) bool {
	if !ds.negotiatesMarkdown() {
		return false
	}
	if acceptsMarkdown(r) && ds.serveMarkdownPageFn != nil && ds.serveMarkdownPageFn(w, r) {
		return true
	}
	w.Header().Add("Vary", "Accept")
	return false
}

// answerPageDecision answers a policy redirect or block; it answers nothing
// for a page that renders.
func answerPageDecision(w http.ResponseWriter, r *http.Request, res app.RenderResult) bool {
	switch res.Kind {
	case app.DecisionRedirect:
		if scriptFetch(r) && writeDocumentRedirect(w, res.URL) {
			return true
		}
		http.Redirect(w, r, scrubCtl(escapeRedirectLocation(res.URL)), http.StatusSeeOther)
		return true
	case app.DecisionBlock:
		writeBlock(w, r, res)
		return true
	}
	return false
}

func (ds *UIHost) servePageFailure(w http.ResponseWriter, r *http.Request, path string, err error) {
	if pe, ok := errors.AsType[*app.PageError](err); ok {
		ds.serveResolverError(w, r, path, pe)
		return
	}
	ds.serveRenderError(w, r, path, err)
}

// negotiatesMarkdown reports whether a page answers text/markdown to a
// request that asks for it.
func (ds *UIHost) negotiatesMarkdown() bool {
	return ds.agentReady != nil && ds.agentReady.contentNeg && ds.llmMDPublic
}

type renderAltKey struct{}

type noRouteMetaKey struct{}

func withoutRouteMeta(ctx context.Context) context.Context {
	return context.WithValue(ctx, noRouteMetaKey{}, true)
}

func routeMetaOff(ctx context.Context) bool {
	nf, _ := ctx.Value(noRouteMetaKey{}).(bool)
	return nf
}

// withOutcome carries what the render decided to the head: its resolvers,
// and whether the route's own meta applies.
func (ds *UIHost) withOutcome(ctx context.Context, res app.RenderResult) context.Context {
	if res.NotFoundOutlet {
		ctx = withoutRouteMeta(ctx)
	}
	return withRenderAlt(res.WithResolvers(ctx), res)
}

type pageTitleKey struct{}

// withPageTitle records the text of the document's <title>, for the
// head's og:title.
func withPageTitle(ctx context.Context, title string) context.Context {
	return context.WithValue(ctx, pageTitleKey{}, title)
}

type staticExportKey struct{}

// IsStaticExport reports whether ctx belongs to a static export render
// (RenderStaticPage or RenderStaticNotFoundPage), where no server answers
// a form post or an RPC.
func IsStaticExport(ctx context.Context) bool {
	return ctx != nil && ctx.Value(staticExportKey{}) != nil
}

func withRenderAlt(ctx context.Context, res app.RenderResult) context.Context {
	if res.Kind != app.DecisionRenderAlt {
		return ctx
	}
	return context.WithValue(ctx, renderAltKey{}, true)
}

func screenOwns(ctx context.Context, screen *app.Screen, comp component.Component) bool {
	if alt, _ := ctx.Value(renderAltKey{}).(bool); alt {
		return false
	}
	return comp == nil || reflect.TypeOf(comp) == reflect.TypeOf(screen.Component)
}

// DocStatus returns the status a page document answers from its component's ScreenStatusCode
// and the recorded app.SetStatus value, or 0 for 200; a code outside 100-999 is ignored.
func DocStatus(comp component.Component, recorded int) int {
	return pageStatus(app.RenderResult{Component: comp}, recorded)
}

func pageStatus(res app.RenderResult, recorded int) int {
	if res.NotFoundOutlet {
		return http.StatusNotFound
	}
	if sc, ok := res.Component.(ScreenStatusCode); ok {
		if code := sc.ScreenStatusCode(); code >= 100 && code <= 999 && code != http.StatusOK {
			return code
		}
	}
	if recorded < 100 || recorded > 999 || recorded == http.StatusOK {
		return 0
	}
	return recorded
}

func (ds *UIHost) finishPageDocument(w http.ResponseWriter, r *http.Request, ctx context.Context, html render.HTML, path string, comp component.Component, status int) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Add("Vary", "Cookie")
	who := documentViewer{sessionID: ds.documentSession(w, r, ctx), presence: boundedPresenceParam(r)}
	ds.writeDocument(w, r, ctx, html, path, who, comp, status)
}

// documentSession returns the id of the session r's cookie holds, or of a fresh one it sets, or ""
// where ctx refuses to mint.
func (ds *UIHost) documentSession(w http.ResponseWriter, r *http.Request, ctx context.Context) string {
	id, live := ds.verifySessionToken(readSessionCookieWith(r, ds.trustedFor(r)))
	switch {
	case live:
		return id
	case mintRefused(ctx):
		return ""
	}
	sess := ds.CreateSession()
	setSessionCookieWith(w, r, sess.Token, ds.trustedFor(r))
	return sess.ID
}

type documentViewer struct {
	sessionID, presence string
	shared              bool // the document is one copy for every visitor
}

func (ds *UIHost) writeDocument(w http.ResponseWriter, r *http.Request, ctx context.Context, html render.HTML, path string, who documentViewer, comp component.Component, status int) {
	page := scrubTitleInvisibles(string(html))
	tplCtx := render.WithIDScopeFrom(ctx, context.Background())
	open := ssrOpenWidgets(r)
	widgets, toastSheets := widgetSSRHTMLCtx(tplCtx, open)
	confirmTpl := string(preset.ConfirmTemplateHTML(tplCtx))
	if strings.Contains(page, "data-cui-dictate") {
		page = injectDictateTemplate(tplCtx, page)
	} else if strings.Contains(widgets, "data-cui-dictate") {
		confirmTpl += string(preset.DictateButtonTemplateHTML(tplCtx))
	}
	inline := &inlineHead{
		allow: func(styles, scripts []string) bool {
			if !allowInlineHashes(w.Header(), styles, scripts) {
				return false
			}
			if rec, ok := w.(*sharedRecorder); ok {
				rec.styles, rec.scripts = styles, scripts
			}
			return true
		},
		markup:     widgets,
		sheets:     toastSheets,
		confirmTpl: confirmTpl,
		idle:       slices.ContainsFunc(open, closesItself),
	}
	parts := ds.buildChromeParts(ctx, page, path, who.sessionID, who.presence, true, comp, inline, status)
	if who.shared {
		if parts.lazyMode != app.LazyNever {
			ds.writeVisitorChrome(parts, confirmTpl+widgets)
		} else if hasNativePostForm(parts.page, widgets) {
			ds.writeVisitorCSRFOnly(parts)
		}
	}
	headData := headDataBlock(ctx, parts.page, parts.headOpenInsert, parts.headMeta.String(), parts.headAfterComp.String(), confirmTpl, widgets)

	if ds.writeAgentLinksFn != nil {
		ds.writeAgentLinksFn(ctx, w, r)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if status != 0 && status != http.StatusOK {
		w.WriteHeader(status)
	}
	writeDocumentStream(w, parts, headData, confirmTpl, widgets)
	parts.release()
	if devmode.ProductionRuntime() {
		ds.firstRenderFreeOnce.Do(func() {
			time.AfterFunc(150*time.Millisecond, func() {
				styleDeflaters.EvictNow()
				debug.FreeOSMemory()
			})
		})
	}
}

func writeDocumentStream(w io.Writer, parts chromeParts, headData, confirmTpl, widgets string) {
	p := parts.page
	headOpen := strings.Index(p, "<head>")
	headClose := strings.Index(p, "</head>")
	if headOpen < 0 || headClose < 0 || headClose < headOpen {
		// Fallback to exact marker-by-marker behavior for unusual layouts.
		if confirmTpl != "" {
			parts.page = replaceChromeMarker(parts.page, "</body>", confirmTpl+"</body>", "confirm dialog")
		}
		parts.page = coverSafeArea(parts.page)
		out := applyChromeParts(parts)
		if headData != "" {
			if i := strings.LastIndex(out, "</head>"); i >= 0 {
				out = out[:i] + headData + "\n" + out[i:]
			}
		}
		out = injectWidgetSSR(out, widgets)
		_, _ = io.WriteString(w, out)
		return
	}
	// Fast single-pass stream: zero full-document copies, zero 61 KiB CSS builder copies.
	headOpenEnd := headOpen + len("<head>")
	_, _ = io.WriteString(w, p[:headOpenEnd])
	_, _ = io.WriteString(w, parts.headOpenInsert)
	writeHeadInnerSafeArea(w, p[headOpenEnd:headClose])
	_, _ = io.WriteString(w, parts.headMeta.String())
	writeInlinedCompStyleWriter(w, parts.inlined)
	_, _ = io.WriteString(w, parts.headAfterComp.String())
	writeInlinedAppStyleWriter(w, parts.inlined)
	_, _ = io.WriteString(w, parts.headTail.String())
	_, _ = io.WriteString(w, parts.scripts.String())
	if headData != "" {
		_, _ = io.WriteString(w, headData)
		_, _ = io.WriteString(w, "\n")
	}
	writeBodyStream(w, p[headClose:], confirmTpl, widgets)
}

func writeHeadInnerSafeArea(w io.Writer, headInner string) {
	const oldVP = `content="width=device-width, initial-scale=1.0" name="viewport"`
	const newVP = `content="width=device-width, initial-scale=1.0, viewport-fit=cover" name="viewport"`
	if i := strings.Index(headInner, oldVP); i >= 0 {
		_, _ = io.WriteString(w, headInner[:i])
		_, _ = io.WriteString(w, newVP)
		_, _ = io.WriteString(w, headInner[i+len(oldVP):])
		return
	}
	_, _ = io.WriteString(w, headInner)
}

func writeBodyStream(w io.Writer, rest, confirmTpl, widgets string) {
	if confirmTpl == "" && widgets == "" {
		_, _ = io.WriteString(w, rest)
		return
	}
	if bodyClose := strings.Index(rest, "</body>"); bodyClose >= 0 {
		_, _ = io.WriteString(w, rest[:bodyClose])
		if confirmTpl != "" {
			_, _ = io.WriteString(w, confirmTpl)
		}
		if widgets != "" {
			_, _ = io.WriteString(w, widgets)
		}
		_, _ = io.WriteString(w, rest[bodyClose:])
		return
	}
	if confirmTpl != "" {
		slog.Default().Warn("uihost: page is missing a structural marker; chrome not injected",
			"marker", "</body>", "injecting", "confirm dialog",
			"hint", "custom layouts must emit <head>…</head> and …</body> so the host can inject the runtime")
	}
	if widgets != "" {
		slog.Default().Warn("uihost: page is missing a structural marker; chrome not injected",
			"marker", "</body>", "injecting", "widget chrome",
			"hint", "custom layouts must emit <head>…</head> and …</body> so the host can inject the runtime")
	}
	_, _ = io.WriteString(w, rest)
}

type precompressedFlateWriter interface {
	WritePrecompressedDeflate(flateBytes []byte, rawCRC uint32, raw string) (int, error)
}

func writePrecompressedBlock(w io.Writer, flateBytes []byte, rawCRC uint32, raw string) {
	if pw, ok := w.(precompressedFlateWriter); ok && len(flateBytes) > 0 {
		_, _ = pw.WritePrecompressedDeflate(flateBytes, rawCRC, raw)
		return
	}
	_, _ = io.WriteString(w, raw)
}

func writeInlinedCompStyleWriter(w io.Writer, inlined *firstPaintPlan) {
	if inlined == nil || inlined.comp == nil {
		return
	}
	comp := inlined.comp
	if comp.tagHTML != "" {
		writePrecompressedBlock(w, comp.tagFlate, comp.tagCRC, comp.tagHTML)
		return
	}
	tag, _ := buildCompStyleTag(comp.names, comp.href, comp.body)
	_, _ = io.WriteString(w, tag)
}

func writeInlinedAppStyleWriter(w io.Writer, inlined *firstPaintPlan) {
	if inlined == nil || inlined.linkApp {
		return
	}
	if inlined.app.tagHTML != "" {
		writePrecompressedBlock(w, inlined.app.tagFlate, inlined.app.tagCRC, inlined.app.tagHTML)
		return
	}
	tag, _ := buildAppStyleTag(inlined.app.body)
	_, _ = io.WriteString(w, tag)
}

func injectWidgetSSR(page, widgets string) string {
	if widgets == "" {
		return page
	}
	return replaceChromeMarker(page, "</body>", widgets+"</body>", "widget chrome")
}

func ssrOpenWidgets(r *http.Request) []*widget.Definition {
	var out []*widget.Definition
	q := r.URL.Query()
	for _, d := range widget.AvailableOn(r.URL.Path) {
		var open bool
		switch {
		case d.DeepLinkKey != "" && d.DeepLinkValue != "":
			open = q.Get(d.DeepLinkKey) == d.DeepLinkValue
		case !d.Hidden:
			open = true
		default:
			continue
		}
		if open && d.OfferedTo(r) {
			out = append(out, d)
		}
	}
	return out
}

// closesItself reports a widget whose Escape, outside click, focus trap or drag only its module handles.
func closesItself(d *widget.Definition) bool {
	return d.Backdrop || d.CloseOnEscape || d.CloseOnClickOutside || d.DragDismiss
}

func widgetSSRHTMLCtx(ctx context.Context, open []*widget.Definition) (string, []string) {
	b := borrowBuilder()
	defer returnBuilder(b)
	var toastSheets []string
	for _, d := range open {
		chrome := widget.RenderChromeCtx(ctx, d)
		if preset.IsToastStack(d) {
			live, held := registry.ScanSplit(chrome)
			toastSheets = append(append(toastSheets, live...), held...)
		}
		b.WriteString(chrome)
	}
	return b.String(), toastSheets
}

func replaceChromeMarker(page, marker, replacement, what string) string {
	if !strings.Contains(page, marker) {
		slog.Default().Warn("uihost: page is missing a structural marker; chrome not injected",
			"marker", marker, "injecting", what,
			"hint", "custom layouts must emit <head>…</head> and …</body> so the host can inject the runtime")
		return page
	}
	return strings.Replace(page, marker, replacement, 1)
}

type resolvedOwnHead struct {
	head       string
	hasOwnDesc bool
	descText   string
	socialKeys map[string]bool
}

// screenHeadHTML is the head a client navigation swaps: the page's own
// tags plus the site description and site social tags it does not set.
// The site's social tags are the typed options', then WithHeadHTML's.
func mergeShareTag(head, tag, key string, own bool, defaults *[2]string, nDefaults *int) (newHead, extraKey string) {
	if tag == "" {
		return head, ""
	}
	if !own {
		defaults[*nDefaults] = tag
		*nDefaults++
		return head, ""
	}
	if head == "" {
		return tag, key
	}
	return head + "\n" + tag, key
}

func appendHeadLine(b *strings.Builder, s string) {
	if s == "" {
		return
	}
	if b.Len() > 0 {
		b.WriteByte('\n')
	}
	b.WriteString(s)
}

func (ds *UIHost) screenHeadHTML(ctx context.Context, pagePath string, comp component.Component) string {
	own := ds.screenOwnHeadParts(ctx, pagePath, comp)
	host := ds.parsedHost()

	title, _ := ctx.Value(pageTitleKey{}).(string)
	titled := title != ds.appTitle()
	titleTag, titleKey := shareTagWithKey("title", title, titled, own.socialKeys, host.siteSocialKeys, host.hasOG, host.hasTwitter)

	siteDesc, descText := "", own.descText
	if !own.hasOwnDesc {
		siteDesc, descText = host.siteDescTag, host.siteDescText
	}
	descTag, descKey := shareTagWithKey("description", descText, own.hasOwnDesc, own.socialKeys, host.siteSocialKeys, host.hasOG, host.hasTwitter)

	var defaults [2]string
	nDefaults := 0
	head, extraKey1 := mergeShareTag(own.head, titleTag, titleKey, titled, &defaults, &nDefaults)
	head, extraKey2 := mergeShareTag(head, descTag, descKey, own.hasOwnDesc, &defaults, &nDefaults)

	b := borrowBuilder()
	defer returnBuilder(b)
	appendHeadLine(b, siteDesc)
	appendHeadLine(b, strings.TrimSpace(head))
	for _, st := range host.siteSocial {
		if !siteTagOverridden(st.keys, own.socialKeys, extraKey1, extraKey2) {
			appendHeadLine(b, st.html)
		}
	}
	for i := range nDefaults {
		appendHeadLine(b, defaults[i])
	}
	return b.String()
}

func (ds *UIHost) screenOwnHeadParts(ctx context.Context, pagePath string, comp component.Component) resolvedOwnHead {
	if ds.App == nil || pagePath == "" || routeMetaOff(ctx) {
		return resolvedOwnHead{}
	}
	screen, _, ok := ds.App.Router.Resolve(pagePath)
	if !ok {
		return resolvedOwnHead{}
	}
	resolved := ds.localizeSEO(ctx, pagePath, resolveScreenSEOFor(ctx, screen, comp))
	var keys map[string]bool
	if resolved.OG != nil || resolved.Twitter != nil {
		keys = make(map[string]bool, 8)
	}
	parts := seoTagsWithKeys(resolved, keys)
	out := resolvedOwnHead{socialKeys: keys}
	if resolved.Description != "" {
		out.hasOwnDesc = true
		out.descText = strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(resolved.Description, "\r\n", "\n"), "\r", "\n"))
	}
	if s, ok := screenSource(screen, comp).(SEOScreen); ok {
		parts = mergeRawHeadParts(&out, parts, s.HeadHTML(), keys)
	}
	out.head = strings.Join(parts, "\n")
	return out
}

func mergeRawHeadParts(out *resolvedOwnHead, parts []string, rawHTML string, typedKeys map[string]bool) []string {
	raw, rawDescTag, rawKeys := ownHeadHTMLParts(rawHTML, typedKeys, out.hasOwnDesc)
	if raw != "" {
		parts = append(parts, raw)
	}
	if !out.hasOwnDesc && rawDescTag != "" {
		out.hasOwnDesc = true
		out.descText = metaContent(rawDescTag)
	}
	if len(rawKeys) == 0 {
		return parts
	}
	if out.socialKeys == nil {
		out.socialKeys = rawKeys
	} else {
		maps.Copy(out.socialKeys, rawKeys)
	}
	return parts
}

// ownHeadHTMLParts scrubs a screen's raw HeadHTML, removing any social tags
// already set by typed SEO fields and any extra meta description. A raw
// og:image:alt stays beside a typed og:image: both are the page's.
func ownHeadHTMLParts(rawHTML string, typedKeys map[string]bool, described bool) (htmlOut, firstDesc string, keptSocialKeys map[string]bool) {
	h := stripInlineScripts(rawHTML)
	if h == "" {
		return "", "", nil
	}
	if described {
		h, _ = scanDescriptions(h, 0)
	} else {
		h, firstDesc = scanDescriptions(h, 1)
	}
	rest, social := splitSocialTags(h)
	if len(social) > 0 {
		rawKeys := socialKeys(strings.Join(social, "\n"))
		if len(typedKeys) > 0 {
			set := maps.Clone(typedKeys)
			maps.DeleteFunc(set, func(k string, _ bool) bool { return !rawKeys[k] })
			social = tagsWithout(social, set)
			if len(social) > 0 {
				keptSocialKeys = socialKeys(strings.Join(social, "\n"))
			}
		} else {
			keptSocialKeys = rawKeys
		}
	}
	return strings.TrimSpace(rest + "\n" + strings.Join(social, "\n")), firstDesc, keptSocialKeys
}

// seoTagsWithKeys renders the head tags of a page's typed SEO values and records emitted social keys in keys.
func seoTagsWithKeys(resolved SEO, keys map[string]bool) []string {
	parts := appendMetaPairs(nil, "name", [][2]string{{"description", resolved.Description}, {"robots", resolved.Robots}})
	if resolved.Canonical != "" && isSafeHeadURL(resolved.Canonical) {
		parts = append(parts, fmt.Sprintf(`<link rel="canonical" href="%s">`, stdhtml.EscapeString(resolved.Canonical)))
	}
	for _, link := range resolved.Hreflangs {
		if link.Lang != "" && link.URL != "" && isSafeHeadURL(link.URL) {
			parts = append(parts, fmt.Sprintf(`<link rel="alternate" hreflang="%s" href="%s">`,
				stdhtml.EscapeString(link.Lang), stdhtml.EscapeString(link.URL)))
		}
	}
	if resolved.OG != nil {
		parts = append(parts, ogTagsWithKeys(*resolved.OG, keys)...)
	}
	if resolved.Twitter != nil {
		parts = append(parts, twitterTagsWithKeys(*resolved.Twitter, keys)...)
	}
	if len(resolved.Schema) > 0 {
		parts = append(parts, string(seo.Render(resolved.Schema...)))
	}
	return parts
}

func (ds *UIHost) injectChromeMode(ctx context.Context, page, pagePath, sessionID, presenceTopic string, bundle bool) string {
	return ds.injectChromeModeFor(ctx, page, pagePath, sessionID, presenceTopic, bundle, nil)
}

func (ds *UIHost) injectChromeModeFor(ctx context.Context, page, pagePath, sessionID, presenceTopic string, bundle bool, comp component.Component) string {
	parts := ds.buildChromeParts(ctx, page, pagePath, sessionID, presenceTopic, bundle, comp, nil, 0)
	defer parts.release()
	b := borrowBuilder()
	defer returnBuilder(b)
	b.Grow(len(parts.page) + len(parts.headOpenInsert) + parts.headMeta.Len() + parts.headAfterComp.Len() + parts.headTail.Len() + parts.scripts.Len() + 32)
	writeDocumentStream(b, parts, "", "", "")
	return b.String()
}

func (ds *UIHost) injectSearchHeadMeta(ctx context.Context, page, pagePath string, comp component.Component) string {
	if ds.App == nil || pagePath == "" || routeMetaOff(ctx) {
		return page
	}
	screen, _, ok := ds.App.Router.Resolve(pagePath)
	if !ok {
		return page
	}
	var headParts []string
	if resolved := resolveScreenSEOFor(ctx, screen, comp); resolved.Robots != "" {
		headParts = append(headParts, fmt.Sprintf(
			`<meta name="robots" content="%s" data-cui-page-meta="">`,
			stdhtml.EscapeString(resolved.Robots),
		))
	}
	if src, ok := screenSource(screen, comp).(SEOScreen); ok {
		raw := src.HeadHTML()
		if lower := strings.ToLower(raw); strings.Contains(lower, "robots") || strings.Contains(lower, "<title") {
			if h := stripInlineScripts(raw); h != "" {
				headParts = append(headParts, markScreenHead(h))
			}
		}
	}
	if len(headParts) == 0 {
		return page
	}
	return replaceChromeMarker(page, "</head>", strings.Join(headParts, "\n")+"\n</head>", "head chrome (SEO/CSS/scripts)")
}

func coverSafeArea(page string) string {
	const oldVP = `content="width=device-width, initial-scale=1.0" name="viewport"`
	const newVP = `content="width=device-width, initial-scale=1.0, viewport-fit=cover" name="viewport"`
	head, body, ok := strings.Cut(page, "</head>")
	if !ok || !strings.Contains(head, oldVP) {
		return page
	}
	return strings.Replace(head, oldVP, newVP, 1) + "</head>" + body
}

type inlineHead struct {
	allow      func(styles, scripts []string) bool
	markup     string
	sheets     []string
	confirmTpl string
	idle       bool // markup holds an open widget that cannot wait for a press
}

type chromeParts struct {
	page           string
	headOpenInsert string
	headMeta       *strings.Builder
	inlined        *firstPaintPlan
	headAfterComp  *strings.Builder
	headTail       *strings.Builder
	scripts        *strings.Builder
	lazyMode       string
}

func (c chromeParts) release() {
	for _, b := range []*strings.Builder{c.headMeta, c.headAfterComp, c.headTail, c.scripts} {
		if b != nil {
			returnBuilder(b)
		}
	}
}

func applyChromeParts(parts chromeParts) string {
	page := replaceChromeMarker(parts.page, "<head>", "<head>"+parts.headOpenInsert, "color-scheme bootstrap")
	b := borrowBuilder()
	defer returnBuilder(b)
	b.WriteString(parts.headMeta.String())
	writeInlinedCompStyleWriter(b, parts.inlined)
	b.WriteString(parts.headAfterComp.String())
	writeInlinedAppStyleWriter(b, parts.inlined)
	b.WriteString(parts.headTail.String())
	b.WriteString(parts.scripts.String())
	return replaceChromeMarker(page, "</head>", b.String()+"</head>", "head chrome (SEO/CSS/scripts)")
}

func (ds *UIHost) injectChromeDoc(ctx context.Context, page, pagePath, sessionID, presenceTopic string, bundle bool, comp component.Component, inline *inlineHead, status int) string {
	parts := ds.buildChromeParts(ctx, page, pagePath, sessionID, presenceTopic, bundle, comp, inline, status)
	defer parts.release()
	return applyChromeParts(parts)
}

func (ds *UIHost) screenLazyJS(pagePath string) string {
	if ds.App == nil || ds.App.Router == nil || pagePath == "" {
		return ""
	}
	scr, _, ok := ds.App.Router.Resolve(pagePath)
	if !ok || scr == nil {
		return ""
	}
	return scr.LazyJS
}

func hasOfflineFormMarkers(html string) bool {
	return strings.Contains(html, "data-cui-spa") || strings.Contains(html, "data-cui-confirm") || strings.Contains(html, "data-hui-leave-guard")
}

func (ds *UIHost) effectiveLazyJS(page, pagePath string, inline *inlineHead) (mode string, offlineForms bool) {
	mode = ds.screenLazyJS(pagePath)
	if mode == "" {
		return "", false
	}
	if src, ok := ds.hasRuntimeExtraScripts(pagePath); ok {
		scopeKey := ds.extraScriptScopeKey(pagePath)
		if _, seen := ds.lazyExtraScriptWarned.LoadOrStore(scopeKey, struct{}{}); !seen {
			slog.Warn("uihost: screen LazyJS disabled because registered external/document scripts require eager runtime ordering",
				"path", pagePath, "lazy_js", mode, "script", src)
		}
		return "", false
	}
	idle := false
	if inline != nil {
		page, idle = page+inline.markup, inline.idle
	}
	offlineForms = hasOfflineFormMarkers(page)
	if mode == app.LazyNever && !offlineForms {
		return mode, false
	}
	switch class := runtime.LazyClassOf(page); {
	case class == registry.LazyEager:
		return "", false
	case offlineForms || idle || class == registry.LazyIdle:
		return app.LazyIdle, offlineForms
	}
	return mode, false
}

func (ds *UIHost) buildChromeParts(ctx context.Context, page, pagePath, sessionID, presenceTopic string, bundle bool, comp component.Component, inline *inlineHead, status int) chromeParts {
	ds.markServingBegun()
	page = ds.injectPageLoading(page)
	if _, title, _, ok := cutTitle(page); ok {
		ctx = withPageTitle(ctx, stdhtml.UnescapeString(title))
	}
	headMeta := borrowBuilder()
	headAfterComp := borrowBuilder()
	headTail := borrowBuilder()
	scripts := borrowBuilder()
	lazyMode, offlineForms := ds.effectiveLazyJS(page, pagePath, inline)

	ds.writeChromeMeta(ctx, headMeta, pagePath, sessionID, presenceTopic, bundle, comp, status, lazyMode)
	inlined := ds.writeChromeStyles(ctx, headAfterComp, headTail, page, bundle, inline)
	ds.writeChromeDataAndPreloads(ctx, headTail, page, bundle, inline, lazyMode, offlineForms)
	ds.writeChromeScripts(ctx, scripts, page, pagePath, bundle, lazyMode)

	return chromeParts{
		page:           page,
		headOpenInsert: colorSchemeHeadInsert(inlined, bundle),
		headMeta:       headMeta,
		inlined:        inlined,
		headAfterComp:  headAfterComp,
		headTail:       headTail,
		scripts:        scripts,
		lazyMode:       lazyMode,
	}
}

func (ds *UIHost) injectPageLoading(page string) string {
	if ds.pageLoading == nil {
		return page
	}
	c, _ := component.SafeRenderCtx(context.Background(), ds.pageLoading)
	if c == "" {
		return page
	}
	return replaceChromeMarker(page, "<body>",
		"<body>"+`<div data-fui-page-loading>`+string(c)+"</div>", "page loading")
}

func (ds *UIHost) streamURL(ctx context.Context, sessionID, presenceTopic string, comp component.Component, status int) string {
	base := "/__gofastr/sse?session=" + sessionID
	presence := ""
	if presenceTopic != "" {
		presence = "&presence=" + url.QueryEscape(presenceTopic)
	}
	if status == 0 || (status >= 200 && status < 300) {
		presence += ds.declaredPresenceQuery(ctx, comp)
	}
	if presence != "" {
		return base + presence // presence counts the page's own stream, so such a page shares none
	}
	if tag := ds.tabTag(ctx); tag != "" {
		return base + "&" + tabParam + "=" + tag
	}
	return base
}

func (ds *UIHost) writeChromeMeta(ctx context.Context, headClose *strings.Builder, pagePath, sessionID, presenceTopic string, bundle bool, comp component.Component, status int, lazyMode string) {
	if sessionID != "" && !ds.noLiveChannel && lazyMode != app.LazyNever {
		headClose.WriteString(`<meta name="gofastr-sse" content="`)
		headClose.WriteString(ds.streamURL(ctx, sessionID, presenceTopic, comp, status))
		headClose.WriteString("\">\n")
	}
	if tok := middleware.MaskCSRFToken(middleware.TokenFromContext(ctx)); tok != "" {
		headClose.WriteString(`<meta name="csrf-token" content="`)
		headClose.WriteString(stdhtml.EscapeString(tok))
		headClose.WriteString("\">\n")
	}

	var headParts []string
	screenHead := ds.screenHeadHTML(ctx, pagePath, comp)
	if screenHead != "" {
		headParts = append(headParts, markScreenHead(screenHead))
	}
	if host := ds.parsedHost().rest; host != "" {
		headParts = append(headParts, host)
	}
	if ds.pwaOps != nil {
		headParts = append(headParts, ds.pwaOps.manifestLink(ctx))
	}
	headParts = append(headParts, ds.headTags...)
	headParts = append(headParts, ds.ardHeadLinks()...)
	if ld := ds.organizationJSONLD(); ld != "" {
		headParts = append(headParts, ld)
	}
	if len(headParts) > 0 {
		headClose.WriteString(strings.Join(headParts, "\n"))
		headClose.WriteByte('\n')
	}
	if !bundle && lazyMode != app.LazyNever {
		writeLineIf(headClose, routesJSONScript(ctx, ds))
		writeLineIf(headClose, ds.localesJSONScript())
	}
}

func (ds *UIHost) writeChromeStyles(ctx context.Context, headAfterComp, headTail *strings.Builder, page string, bundle bool, inline *inlineHead) *firstPaintPlan {
	var inlined *firstPaintPlan
	if bundle && inline != nil && !ds.noInlineFirstPaint {
		names, held := pageSheetNamesWithTemplate(page, inline.confirmTpl, inline.sheets...)
		if p, ok := ds.planFirstPaint(names, page, inline.markup, inline.confirmTpl); ok && inline.allow(p.styleHashes(), p.scriptHashes()) {
			inlined = p
			theme, th := ds.activeThemeHash()
			writeLineIf(headAfterComp, prefetchLinks(held, setOf(names), theme, th))
		}
	}
	if inlined == nil {
		var always []string
		var confirmTpl string
		if inline != nil {
			always = inline.sheets
			confirmTpl = inline.confirmTpl
		}
		writeLineIf(headAfterComp, ds.componentCSSTagsWithTemplate(page, confirmTpl, bundle, always...))
	}
	ds.writeAppCSSTag(headTail, inlined, bundle)
	return inlined
}

func (ds *UIHost) writeAppCSSTag(b *strings.Builder, inlined *firstPaintPlan, bundle bool) {
	if inlined != nil && !inlined.linkApp {
		return
	}
	if ds.App == nil {
		return
	}
	b.WriteString(`<link rel="stylesheet" href="/__gofastr/app.css`)
	if bundle {
		_, cssHash := ds.appCSSCached()
		b.WriteString("?v=")
		b.WriteString(cssHash)
	}
	b.WriteString("\" id=\"cui-app-css\">\n")
}

func (ds *UIHost) writeChromeDataAndPreloads(ctx context.Context, headTail *strings.Builder, page string, bundle bool, inline *inlineHead, lazyMode string, offlineForms bool) {
	if lazyMode == app.LazyNever {
		return
	}
	if bundle {
		writeLineIf(headTail, widget.ComputeManifestScript())
		writeLineIf(headTail, registry.DataBlocksHTML())
		if lazyMode != "" {
			writeLineIf(headTail, widget.BehaviorsManifestScript())
		}
	} else {
		writeLineIf(headTail, catalogJSONScript(ds))
		writeLineIf(headTail, runtimeModuleManifestScript())
	}
	if lazyMode != "" && !offlineForms {
		return
	}
	skip := ""
	if IsStaticExport(ctx) {
		skip = "rpc"
	}
	confirmTpl := ""
	if inline != nil {
		confirmTpl = inline.confirmTpl
	}
	writeLineIf(headTail, runtimeModulePreloadLinksExtra(page, confirmTpl, skip))
}

func (ds *UIHost) writeChromeScripts(ctx context.Context, scripts *strings.Builder, page, pagePath string, bundle bool, lazyMode string) {
	if lazyMode == app.LazyNever {
		ds.writeExtraScriptTags(scripts, pagePath)
		return
	}
	if lazyMode != "" {
		ds.writeLazyChromeScripts(ctx, scripts, page, pagePath, bundle, lazyMode)
		ds.writeExtraScriptTags(scripts, pagePath)
		return
	}
	runtimeSrc := "/__gofastr/runtime.js"
	if bundle {
		_, mHash := ds.manifestJS(ctx)
		scripts.WriteString(`<script defer src="/__gofastr/manifest.js?v=`)
		scripts.WriteString(mHash)
		scripts.WriteString("\"></script>\n")
		runtimeSrc += "?v=" + widget.RuntimeHash()
	}
	scripts.WriteString(`<script defer src="`)
	scripts.WriteString(runtimeSrc)
	scripts.WriteString("\"></script>\n")
	if bundle {
		for _, tag := range ds.actionScriptTags(page) {
			scripts.WriteString(tag)
			scripts.WriteByte('\n')
		}
	} else if ds.HasActions() {
		scripts.WriteString("<script defer src=\"/__gofastr/actions.js\"></script>\n")
	}
	ds.writeExtraScriptTags(scripts, pagePath)
}

func (ds *UIHost) writeLazyChromeScripts(ctx context.Context, scripts *strings.Builder, page, _ string, bundle bool, lazyMode string) {
	var deferred []string
	lazySrc := "/__gofastr/lazy.js"
	if bundle {
		_, mHash := ds.manifestJS(ctx)
		deferred = append(deferred, "/__gofastr/manifest.js?v="+mHash, "/__gofastr/runtime.js?v="+widget.RuntimeHash())
		deferred = append(deferred, ds.actionScriptURLs(page)...)
		lazySrc += "?v=" + widget.LazyHash()
	} else {
		deferred = append(deferred, "/__gofastr/runtime.js")
		if ds.HasActions() {
			deferred = append(deferred, "/__gofastr/actions.js")
		}
	}
	fmt.Fprintf(scripts, `<script defer src="%s" data-cui-lazy="%s" data-cui-lazy-scripts="%s"></script>`+"\n",
		lazySrc, stdhtml.EscapeString(lazyMode), stdhtml.EscapeString(strings.Join(deferred, " ")))
}

func (ds *UIHost) extraScriptScopeKey(pagePath string) string {
	if ds.App != nil && ds.App.Router != nil {
		if screen, _, ok := ds.App.Router.Resolve(pagePath); ok && screen != nil {
			return screen.Path
		}
	}
	return pagePath
}

func (ds *UIHost) hasRuntimeExtraScripts(pagePath string) (string, bool) {
	if len(ds.extraScripts) == 0 {
		return "", false
	}
	scopeKey := ds.extraScriptScopeKey(pagePath)
	for _, s := range ds.extraScripts {
		if s.standalone {
			continue
		}
		if s.scope == nil || s.scope(scopeKey) {
			return s.src, true
		}
	}
	return "", false
}

func (ds *UIHost) writeExtraScriptTags(scripts *strings.Builder, pagePath string) {
	if len(ds.extraScripts) == 0 {
		return
	}
	scopeKey := ds.extraScriptScopeKey(pagePath)
	for _, s := range ds.extraScripts {
		if s.scope != nil && !s.scope(scopeKey) {
			continue // document-lifetime script out of scope on this page
		}
		docAttr := ""
		if s.scope != nil {
			docAttr = " data-cui-doc"
		}
		//gofastr:allow(GOFASTR1412) src passed samepath.Valid at registration: a same-origin path, no scheme or host.
		fmt.Fprintf(scripts, `<script defer src="%s"%s></script>`+"\n", stdhtml.EscapeString(s.src), docAttr)
	}
}

var (
	bundledColorSchemeHeadInsertOnce sync.Once
	bundledColorSchemeHeadInsertVal  string
)

const plainColorSchemeHeadInsert = colorSchemeMeta + `<script src="/__gofastr/color-scheme.js"></script>`

func bundledColorSchemeHeadInsert() string {
	bundledColorSchemeHeadInsertOnce.Do(func() {
		bundledColorSchemeHeadInsertVal = colorSchemeMeta + `<script src="/__gofastr/color-scheme.js?v=` + colorSchemeHash() + `"></script>`
	})
	return bundledColorSchemeHeadInsertVal
}

func colorSchemeHeadInsert(inlined *firstPaintPlan, bundle bool) string {
	switch {
	case inlined != nil:
		if inlined.scheme.tagHTML != "" {
			return inlined.scheme.tagHTML
		}
		//gofastr:allow(GOFASTR1805) hashed first-paint script: the CSP carries its sha256
		return colorSchemeMeta + "<script>" + inlined.scheme.body + "</script>"
	case bundle:
		return bundledColorSchemeHeadInsert()
	default:
		return plainColorSchemeHeadInsert
	}
}

func writeLineIf(b *strings.Builder, s string) {
	if s != "" {
		b.WriteString(s)
		b.WriteByte('\n')
	}
}

func (ds *UIHost) documentShell(ctx context.Context, path, title, body string) string {
	return ds.documentShellLang(ctx, path, "", title, body)
}

func (ds *UIHost) documentShellLang(ctx context.Context, path, lang, title, body string) string {
	if lang == "" {
		lang = ds.LangFor(ctx, path)
	}
	return fmt.Sprintf(
		`<!DOCTYPE html><html dir="%s" lang="%s"><head><meta charset="UTF-8"><meta name="viewport" content="width=device-width, viewport-fit=cover, initial-scale=1.0"><meta name="text-scale" content="scale"><title>%s</title></head><body>%s</body></html>`,
		i18n.Dir(lang), stdhtml.EscapeString(lang), stdhtml.EscapeString(title), body)
}

func markScreenHead(head string) string {
	var b strings.Builder
	last := 0
	for i := 0; i+5 <= len(head); i++ {
		if head[i] != '<' {
			continue
		}
		tag := head[i+1 : i+5]
		if !strings.EqualFold(tag, "meta") && !strings.EqualFold(tag, "link") {
			continue
		}
		if i+5 < len(head) && isASCIIWordByte(head[i+5]) {
			continue
		}
		if b.Cap() == 0 {
			b.Grow(len(head) + 64)
		}
		b.WriteString(head[last : i+5])
		b.WriteString(` data-cui-page-meta=""`)
		last = i + 5
		i += 4
	}
	if last == 0 {
		return head
	}
	b.WriteString(head[last:])
	return b.String()
}

func isASCIIWordByte(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_'
}

func withRouteMatch(ctx context.Context, router *app.Router, path string) context.Context {
	m, ok := app.MatchFromContext(ctx)
	if !ok {
		if m, ok = router.MatchFor(path); !ok {
			return ctx
		}
		ctx = app.WithMatch(ctx, m)
	}
	middleware.NoteRoute(ctx, m.ScreenID())
	return ctx
}
