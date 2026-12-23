package uihost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	stdhtml "html"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/DonaldMurillo/gofastr/core/i18n"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/runtime"
	"github.com/DonaldMurillo/gofastr/core-ui/store"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core-ui/widget/preset"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/framework/uihost/internal/sessiontoken"
	"github.com/DonaldMurillo/gofastr/internal/redirecturl"
)

func (ds *UIHost) handlePartRequest(w http.ResponseWriter, r *http.Request, path, addr string) {
	w.Header().Set("Cache-Control", "no-store")
	if staleMarkupClient(r) {
		ds.writePartReset(w, partResetAny)
		return
	}
	if _, live := ds.verifySessionToken(readSessionCookieWith(r, ds.trustedFor(r))); !live {
		ds.writePartReset(w, partResetSession)
		return
	}
	ctx := ds.requestCtx(r.Context(), r)
	ctx = store.WithValues(ctx)
	ctx = withRouteMatch(ctx, ds.App.Router, path)
	fill, outcome := ds.App.RenderPartResult(ctx, path, addr)
	if outcome == app.PartReset {
		ds.writePartReset(w, partResetAny)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	var b strings.Builder
	sent := map[string]string{}
	for _, k := range store.RouteNames() {
		if v, ok := store.ResolveSeed(ctx, []string{k})[k]; ok {
			if j, err := json.Marshal(v); err == nil {
				sent["p:"+k] = string(j)
			}
		}
	}
	fill.HTML = appendDictateTemplate(render.WithIDScopeFrom(ctx, context.Background()), fill.HTML)
	if seed := partialSeedIslandDelta(ctx, string(fill.HTML), sent); seed != "" {
		b.WriteString(seed)
	}
	fmt.Fprintf(&b, `<template data-cui-fill="%s">%s</template>`, stdhtml.EscapeString(addr), fill.HTML)
	fmt.Fprint(w, b.String())
}

const (
	partResetAny     = "1"
	partResetSession = "session"
)

func (ds *UIHost) writePartReset(w http.ResponseWriter, reason string) {
	w.Header().Set("X-Gofastr-Part-Reset", reason)
	w.WriteHeader(http.StatusConflict)
}

// partialSession is a client navigation's session step: a prefetch with
// a dead session answers 204 (done), any other request with one gets a
// fresh session, and a prefetch with a live one reports when it was
// minted.
func (ds *UIHost) partialSession(w http.ResponseWriter, r *http.Request) (minted time.Time, done bool) {
	w.Header().Set("Cache-Control", "no-store")
	if !ds.noLiveChannel {
		w.Header().Set("X-Gofastr-Tab", ds.tabTag(r.Context())) // the page's own may name an earlier viewer
	}
	token := readSessionCookieWith(r, ds.trustedFor(r))
	if _, live := ds.verifySessionToken(token); !live {
		if r.Header.Get("X-Gofastr-Prefetch") == "1" {
			w.WriteHeader(http.StatusNoContent)
			return time.Time{}, true
		}
		if sess := ds.CreateSession(); sess.Token != "" {
			setSessionCookieWith(w, r, sess.Token, ds.trustedFor(r))
			w.Header().Set("X-Gofastr-Session", sess.ID)
		}
	} else if r.Header.Get("X-Gofastr-Prefetch") == "1" {
		minted, _ = sessiontoken.MintedAt(token)
	}
	return minted, false
}

func (ds *UIHost) handlePartialPage(w http.ResponseWriter, r *http.Request, path string) {
	sessionMinted, done := ds.partialSession(w, r)
	if done {
		return
	}
	if target, ok := ds.App.ResolveRedirect(path); ok && handler.IsSafeRelativePath(target) {
		w.Header().Set("X-Gofastr-Location", scrubCtl(escapeRedirectLocation(redirecturl.CarryQuery(target, r.URL.RawQuery))))
		w.WriteHeader(http.StatusOK)
		return
	}
	ctx := ds.requestCtx(r.Context(), r)
	ctx = store.WithValues(ctx)
	ctx, recorded := app.TrackStatus(ctx)
	ctx = withRouteMatch(ctx, ds.App.Router, path)

	var overlay *app.Intercept
	if r.Header.Get("X-Gofastr-Intercept") == "1" {
		overlay, _ = ds.App.Router.InterceptFor(path, fromPath(r))
	}

	res, err := ds.renderPartialFor(ctx, r, path, overlay)
	if err != nil {
		var pe *app.PageError
		if errors.As(err, &pe) {
			ds.serveResolverError(w, r, path, pe)
			return
		}
		ds.serveRenderError(w, r, path, err)
		return
	}
	if ds.writePartialDecision(w, r, res) {
		return
	}

	if !sessionMinted.IsZero() {
		left := max(time.Until(sessionMinted.Add(sessionMaxAge)), 0)
		w.Header().Set("X-Gofastr-Session-Expires-In", strconv.FormatInt(int64(left/time.Second), 10))
	}
	ds.writePartialResult(w, r, ds.withOutcome(ctx, res), path, res, overlay, pageStatus(res, recorded()))
}

func (ds *UIHost) renderPartialFor(ctx context.Context, r *http.Request, path string, overlay *app.Intercept) (app.RenderResult, error) {
	if overlay != nil {
		return ds.App.RenderOverlayResult(ctx, path, fromPath(r), overlay.As)
	}
	if from := fromPath(r); from != "" {
		if r.Header.Get("X-Gofastr-Defer") == "1" {
			return ds.App.RenderPartialFromResultDefer(ctx, path, from)
		}
		return ds.App.RenderPartialFromResult(ctx, path, from)
	}
	return ds.App.RenderPartialResult(ctx, path)
}

func (ds *UIHost) writePartialDecision(w http.ResponseWriter, r *http.Request, res app.RenderResult) bool {
	switch res.Kind {
	case app.DecisionRedirect:
		location := scrubCtl(escapeRedirectLocation(res.URL))
		if handler.IsSafeRelativePath(res.URL) {
			w.Header().Set("X-Gofastr-Location", location)
			w.WriteHeader(http.StatusOK)
			return true
		}
		if writeDocumentRedirect(w, res.URL) {
			return true
		}
		http.Redirect(w, r, location, http.StatusSeeOther)
		return true
	case app.DecisionBlock:
		writeBlock(w, r, res)
		return true
	}
	return false
}

func (ds *UIHost) partialHead(ctx context.Context, path, lang string, comp component.Component) render.HTML {
	head := map[string]string{"data-cui-page-head": markScreenHead(ds.screenHeadHTML(ctx, path, comp)), "data-cui-lang": lang, "data-cui-dir": i18n.Dir(lang), "data-cui-skip-label": ds.App.SkipLabelFor(ctx, path)}
	if strs := runtime.StringsJSON(ctx); strs != nil {
		head["data-cui-strings"] = string(strs)
	}
	return render.Tag("template", head)
}

func appendDictateTemplate(ctx context.Context, body render.HTML) render.HTML {
	if !strings.Contains(string(body), "data-cui-dictate") {
		return body
	}
	return render.Join(body, preset.DictateButtonTemplateHTML(ctx))
}

func (ds *UIHost) writePartialResult(w http.ResponseWriter, r *http.Request, ctx context.Context, path string, res app.RenderResult, overlay *app.Intercept, status int) {
	if staleMarkupClient(r) {
		writeStaleMarkupReload(w, r, path, res.SwapLayer)
		return
	}
	title := ds.resolvePartialTitle(path, res)
	ds.writePartialMetaHeaders(w, r, title, res, overlay)
	headCarrier := ds.partialHead(withPageTitle(withRenderAlt(ctx, res), title), path, res.DocumentLanguage, res.Component)
	if r.Header.Get("X-Gofastr-Fills") == "2" && len(res.Fills) > 0 {
		ds.writePartialEnvelope(w, r, ctx, res, headCarrier, status)
		return
	}
	res.HTML = render.Join(appendDictateTemplate(render.WithIDScopeFrom(ctx, context.Background()), res.HTML), headCarrier)
	htmlStr := string(res.HTML)
	cssPrefix := ds.writePartialCSSHeader(w, r, htmlStr)
	if status != 0 {
		w.WriteHeader(status)
	}
	fmt.Fprint(w, cssPrefix+partialSeedIsland(ctx, htmlStr)+htmlStr)
}

func (ds *UIHost) writePartialMetaHeaders(w http.ResponseWriter, r *http.Request, title string, res app.RenderResult, overlay *app.Intercept) {
	if title != "" {
		w.Header().Set("X-Gofastr-Title", url.PathEscape(title))
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("X-Gofastr-Partial", "true")
	if res.SwapLayer != "" {
		swap := res.SwapLayer
		if r.Header.Get("X-Gofastr-Fills") != "2" && len(res.Fills) > 0 {
			swap = "!reload"
		}
		w.Header().Set("X-Gofastr-Swap", escapeLayerKey(swap))
	}
	if res.Transition != "" {
		w.Header().Set("X-Gofastr-Transition", res.Transition)
	}
	if overlay != nil {
		w.Header().Set("X-Gofastr-Overlay", overlay.As.String())
	}
	w.Header().Set("Cache-Control", "no-store")
}

// resolvePartialTitle is the <title> of what the route rendered; an
// alternative render never takes the route's.
func (ds *UIHost) resolvePartialTitle(path string, res app.RenderResult) string {
	title := res.Title
	if title == "" && res.Kind != app.DecisionRenderAlt {
		if scr, _, ok := ds.App.Router.Resolve(path); ok {
			title = scr.Title
		}
	}
	if title == "" {
		return textsafe.StripInvisible(ds.App.Name)
	}
	return textsafe.StripInvisible(suffixTitle(title, ds.App.Name))
}

func (ds *UIHost) writePartialEnvelope(w http.ResponseWriter, r *http.Request, ctx context.Context, res app.RenderResult, headCarrier render.HTML, status int) {
	w.Header().Set("X-Gofastr-Envelope", "2")
	scanned := string(res.HTML)
	for _, f := range res.Fills {
		scanned += string(f.HTML)
	}
	if strings.Contains(scanned, "data-cui-dictate") {
		tpl := preset.DictateButtonTemplateHTML(render.WithIDScopeFrom(ctx, context.Background()))
		res.HTML = render.Join(res.HTML, tpl)
		scanned += string(tpl)
	}
	res.HTML = render.Join(res.HTML, headCarrier)
	scanned += string(headCarrier)
	cssPrefix := ds.writePartialCSSHeader(w, r, scanned)
	var b strings.Builder
	b.WriteString(cssPrefix)
	if seed := partialSeedIsland(ctx, scanned); seed != "" {
		b.WriteString(seed)
	}
	fmt.Fprintf(&b, `<template data-cui-fill="%s">%s</template>`, stdhtml.EscapeString(res.SwapLayer), res.HTML)
	for _, f := range res.Fills {
		fmt.Fprintf(&b, `<template data-cui-fill="%s">%s</template>`, stdhtml.EscapeString(f.Addr), f.HTML)
	}
	if status != 0 {
		w.WriteHeader(status)
	}
	fmt.Fprint(w, b.String())
}

const (
	maxPartialStylesHeaderBytes = 8192
	maxPartialStylesHeaderNames = 512
)

// writePartialCSSHeader computes the missing, adoption-safe component CSS for a
// partial response when the client opted in with X-Gofastr-Styles. It is the
// sole writer of the X-Gofastr-CSS framing header (enforced statically): only
// frozen, layered (!IsUnlayered), relative-URL-free registry stylesheets are
// included, and the header carries the exact UTF-16 code-unit length of the
// returned CSS prefix so the browser slices it strictly before HTML parsing.
func (ds *UIHost) writePartialCSSHeader(w http.ResponseWriter, r *http.Request, scanned string) string {
	have, ok := parseClientStylesHeader(r)
	if !ok {
		return ""
	}
	needed := registry.Scan(scanned)
	if len(needed) == 0 {
		return ""
	}
	theme, th := ds.partialThemeHash(r)
	var included, bodies []string
	for _, name := range needed {
		if have[name] {
			continue
		}
		e, found := registry.Lookup(name)
		if !found || e.IsUnlayered() {
			continue
		}
		css := e.ServedCSSForHash(theme, th)
		if strings.TrimSpace(css) == "" || !utf8.ValidString(css) || cssHasRelativeRef(css) {
			continue
		}
		included = append(included, name)
		bodies = append(bodies, css)
	}
	prefix := strings.Join(bodies, "\n")
	if len(included) == 0 || len(prefix) == 0 {
		return ""
	}
	w.Header().Set("X-Gofastr-CSS", strconv.Itoa(utf16Len(prefix))+"; names="+strings.Join(included, ","))
	return prefix
}

func parseClientStylesHeader(r *http.Request) (map[string]bool, bool) {
	vals, optedIn := r.Header["X-Gofastr-Styles"]
	if !optedIn || len(vals) == 0 {
		return nil, false
	}
	raw := strings.Join(vals, ",")
	if len(raw) > maxPartialStylesHeaderBytes {
		return nil, false
	}
	have := make(map[string]bool)
	count := 0
	for _, tok := range strings.Split(raw, ",") {
		tok = strings.TrimSpace(tok)
		if tok == "" || tok == "-" {
			continue
		}
		count++
		if count > maxPartialStylesHeaderNames {
			return nil, false
		}
		if validNameRe.MatchString(tok) {
			have[tok] = true
		}
	}
	return have, true
}

func (ds *UIHost) partialThemeHash(r *http.Request) (style.Theme, string) {
	if key := r.URL.Query().Get("t"); key != "" {
		if t, ok := ds.themeVariant(key); ok {
			return t, style.ThemeHash(t)
		}
	}
	return ds.activeThemeHash()
}

func utf16Len(s string) int {
	n := 0
	for _, r := range s {
		if r > 0xFFFF {
			n += 2
		} else {
			n++
		}
	}
	return n
}
