package uihost

import (
	"context"
	"fmt"
	"net/http"
	"net/url"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/store"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
)

// ScreenResponse is the status and cache policy of [UIHost.RenderScreen].
// The zero value renders a 200.
type ScreenResponse struct {
	// Status is the HTTP status. Zero takes the component's
	// [ScreenStatusCode], else what its render set through app.SetStatus,
	// else 200; a code outside 100-999 is sent as 500.
	Status int

	// CacheControl replaces "private, no-store" on the partial (client
	// navigation) answer. The full document always answers no-store with
	// Vary: Cookie.
	CacheControl string
}

const screenCacheControlDefault = "private, no-store"

// RenderScreen writes comp as a page in the default layout with the
// status and cache policy resp names, so middleware can answer a guarded
// route with a branded recovery screen. It authorizes nothing. A client
// navigation gets the bare body, title and signal seed under the same
// status and mints no session; a document load gets the full page.
//
//	if m, ok := app.MatchFromContext(r.Context()); ok && expired(m.Param("id")) {
//		host.RenderScreen(w, r, goneScreen, uihost.ScreenResponse{Status: http.StatusGone})
//		return
//	}
func (ds *UIHost) RenderScreen(w http.ResponseWriter, r *http.Request, comp component.Component, resp ScreenResponse) {
	app.RefuseRetiredScreenMethods("RenderScreen", comp)
	status, cacheControl := screenResponseConfig(comp, resp)
	if status < 100 || status > 999 {
		status = http.StatusInternalServerError
	}

	if comp == nil {
		w.Header().Set("Cache-Control", cacheControl)
		i18n.HTTPError(w, r, status, i18n.StatusPhrase(status))
		return
	}

	ctx, recorded := app.TrackStatus(store.WithValues(ds.requestCtx(r.Context(), r)))
	body, err := component.SafeRenderCtx(ctx, comp)
	if err != nil {
		w.Header().Set("Cache-Control", cacheControl)
		i18n.HTTPError(w, r, http.StatusInternalServerError, i18n.StatusPhrase(http.StatusInternalServerError))
		return
	}
	if resp.Status == 0 && status == http.StatusOK {
		if code := recorded(); code != 0 {
			status = code
		}
	}
	if status >= 400 {
		ctx = withoutRouteMeta(ctx)
	}

	w.Header().Set("Cache-Control", cacheControl)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")

	title := textsafe.StripInvisible(ds.screenTitle(ctx, comp, status))
	ctx = withPageTitle(ctx, title)
	path := routePath(r)
	lang := app.ScreenLanguage(comp, ds.LangFor(ctx, path))
	if r.Header.Get("X-Gofastr-Navigate") == "1" {
		ds.writeRenderScreenPartial(w, r, ctx, path, lang, title, comp, body, status)
		return
	}

	if ds.App != nil && ds.App.Router != nil {
		if layout := ds.App.Router.GetDefaultLayout(); layout != nil {
			body = layout.WrapCtx(ctx, body)
		}
	}
	ds.finishPageDocument(w, r, ctx,
		render.HTML(ds.documentShellLang(ctx, path, lang, title, string(body))), r.URL.Path, comp, status)
}

func screenResponseConfig(comp component.Component, resp ScreenResponse) (int, string) {
	status := resp.Status
	if status == 0 {
		if sc, ok := comp.(ScreenStatusCode); ok {
			status = sc.ScreenStatusCode()
		}
	}
	if status == 0 {
		status = http.StatusOK
	}
	cacheControl := resp.CacheControl
	if cacheControl == "" {
		cacheControl = screenCacheControlDefault
	}
	return status, cacheControl
}

func (ds *UIHost) screenTitle(ctx context.Context, comp component.Component, status int) string {
	appName := "GoFastr"
	if ds.App != nil && ds.App.Name != "" {
		appName = ds.App.Name
	}
	title := fmt.Sprintf("%d: %s", status, appName)
	if status == http.StatusOK {
		title = appName
	}
	if t, ok := comp.(app.ScreenTitler); ok {
		if name := app.SafeScreenTitle(ctx, t); name != "" {
			title = suffixTitle(name, appName)
		}
	}
	return title
}

func (ds *UIHost) writeRenderScreenPartial(w http.ResponseWriter, r *http.Request, ctx context.Context, path, lang, title string, comp component.Component, body render.HTML, status int) {
	if staleMarkupClient(r) {
		w.Header().Del("Cache-Control")
		writeStaleMarkupReload(w, r, path, "")
		return
	}
	w.Header().Set("X-Gofastr-Partial", "true")
	w.Header().Set("X-Gofastr-Title", url.PathEscape(title))
	body = appendDictateTemplate(render.WithIDScopeFrom(ctx, context.Background()), body)
	if ds.App != nil {
		body = render.Join(body, ds.partialHead(ctx, path, lang, comp))
	}
	w.WriteHeader(status)
	fmt.Fprint(w, partialSeedIsland(ctx, string(body))+string(body))
}
