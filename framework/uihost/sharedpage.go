package uihost

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/store"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	corestatic "github.com/DonaldMurillo/gofastr/core/static"
	fembed "github.com/DonaldMurillo/gofastr/framework/embed"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
	"github.com/DonaldMurillo/gofastr/internal/clientip"
	"github.com/DonaldMurillo/gofastr/internal/renderdiag"
)

const (
	sharedRenderTimeout = 30 * time.Second
	sharedTries         = 3
)

type sharedPages struct {
	store  sharedStore
	bus    bustBus
	cdn    *cdnPurger
	edge   time.Duration
	lists  atomic.Pointer[sharedLists]
	warned sync.Map
	adds   []func(context.Context) context.Context
}

type sharedLists struct {
	names    map[string]bool // every entity and tag
	entities []string
}

func (p *sharedPages) listed() *sharedLists {
	if l := p.lists.Load(); l != nil {
		return l
	}
	return &sharedLists{}
}

func (p *sharedPages) warnOnce(key, msg string, args ...any) {
	if _, dup := p.warned.LoadOrStore(key, true); !dup {
		slog.Default().Warn(msg, args...)
	}
}

func (ds *UIHost) collectShared() *sharedLists {
	ds.App.Router.ValidateShared()
	l := &sharedLists{names: map[string]bool{}}
	for _, p := range ds.sharedDecls() {
		for _, name := range p.Names() {
			l.names[name] = true
		}
		l.entities = append(l.entities, p.Entities...)
	}
	slices.Sort(l.entities)
	l.entities = slices.Compact(l.entities)
	ds.shared.lists.Store(l)
	return l
}

func (ds *UIHost) readyShared() {
	ds.collectShared()
	if err := ds.joinPageBusts(); err != nil {
		panic(err.Error())
	}
}

func (ds *UIHost) sharedDecls() []*app.SharedPage {
	var out []*app.SharedPage
	for _, pattern := range ds.App.Router.Paths() {
		if scr, ok := ds.App.Router.ScreenByPattern(pattern); ok && scr.Shared != nil {
			out = append(out, scr.Shared)
		}
	}
	return out
}

// AddSharedContext adds to the context every shared page renders under, which holds nothing a
// middleware put on the request. add gives it only what is the same for every visitor. Call it
// before the app starts.
func (ds *UIHost) AddSharedContext(add func(context.Context) context.Context) {
	ds.shared.adds = append(ds.shared.adds, add)
}

// SharedEntities returns the entities the shared screens registered so far list, sorted.
func (ds *UIHost) SharedEntities() []string { return slices.Clone(ds.collectShared().entities) }

// sharedScreen returns the shared screen r's page shows, false when r is answered per visitor.
func (ds *UIHost) sharedScreen(r *http.Request, path string) (*app.Screen, bool) {
	scr, _, ok := ds.App.Router.Resolve(path)
	if !ok || scr.Shared == nil {
		return nil, false
	}
	ctx := r.Context()
	if tenant.GetTenantID(ctx) != "" || mintRefused(ctx) || r.Header.Get(fembed.GrantHeader) != "" {
		return nil, false
	}
	return scr, true
}

// pageCtx is the context a part or another form of path's page renders under: one that knows no
// visitor when the page itself is shared, else the request's own.
func (ds *UIHost) pageCtx(w http.ResponseWriter, r *http.Request, path string) context.Context {
	scr, e := ds.sharedCopy(w.Header(), r, path)
	if e == nil {
		return ds.requestCtx(r.Context(), r)
	}
	middleware.NoteRoute(r.Context(), scr.Path)
	ctx := middleware.WithToken(ds.viewerless(r, scr), middleware.TokenFromContext(r.Context()))
	return valuesOf{Context: r.Context(), values: ctx}
}

type valuesOf struct {
	context.Context
	values context.Context
}

// Value reads the values context, so nothing the request carries shows through.
func (c valuesOf) Value(key any) any { return c.values.Value(key) }

// viewerless builds the context of a render that knows no visitor: what AddSharedContext added, r's
// locale and origin, its path, and the query parameters scr lists.
func (ds *UIHost) viewerless(r *http.Request, scr *app.Screen) context.Context {
	from, ctx := r.Context(), context.Background()
	for _, add := range ds.shared.adds {
		ctx = add(ctx)
	}
	ctx = i18n.WithContext(ctx, i18n.FromContext(from))
	if tr := i18n.TranslatorFrom(from); tr != nil {
		ctx = i18n.WithTranslator(ctx, tr)
	}
	if set, tag, ok := i18n.PathLocale(from); ok {
		ctx = i18n.WithPathLocale(ctx, set, tag)
	}
	if i18n.PathLocaleStripped(from) {
		ctx = i18n.WithPathLocaleStripped(ctx)
	}
	ctx = i18n.WithHourCycle(ctx, i18n.HourCycleFor(from))
	u := url.URL{Path: r.URL.Path, RawPath: r.URL.RawPath, RawQuery: sharedQuery(scr, r.URL.Query())}
	req := (&http.Request{
		Method: http.MethodGet, URL: &u, Host: r.Host, Header: http.Header{},
		Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1, RequestURI: u.RequestURI(),
	}).WithContext(ctx)
	if scheme, _ := clientip.Scheme(r, ds.trustedFor(r)); scheme == "https" {
		req.TLS = &tls.ConnectionState{}
	}
	return app.WithRequest(ctx, req)
}

func sharedQuery(scr *app.Screen, q url.Values) string {
	kept := url.Values{}
	for _, name := range scr.Shared.Query {
		if v, ok := q[name]; ok {
			kept[name] = v
		}
	}
	return kept.Encode()
}

func (ds *UIHost) sharedKey(r *http.Request, scr *app.Screen) string {
	ctx := r.Context()
	scheme, _ := clientip.Scheme(r, ds.trustedFor(r))
	q := ""
	if len(scr.Shared.Query) > 0 && r.URL.RawQuery != "" {
		q = sharedQuery(scr, r.URL.Query())
	}
	return strings.Join([]string{
		scheme, r.Host, r.URL.EscapedPath(), q,
		i18n.PathPrefix(ctx), i18n.FromContext(ctx).Tag, fmt.Sprint(i18n.HourCycleFor(ctx)),
	}, "\x00")
}

// serveShared answers r with the kept copy of a shared screen, rendering it when there is none. It
// reports false, having written nothing, when the page has to be rendered for this visitor.
func (ds *UIHost) serveShared(w http.ResponseWriter, r *http.Request, path string) bool {
	scr, e := ds.sharedCopy(w.Header(), r, path)
	return e != nil && ds.writeShared(w, r, scr, e)
}

// sharedCopy returns the shared screen r's page shows and the copy of it everyone gets, or nil when
// the page is made for each visitor. A page, its parts and its markdown all ask it, so they agree. A
// render that a change overtook is answered to nobody: it is done again, and given
// up after sharedTries.
func (ds *UIHost) sharedCopy(outer http.Header, r *http.Request, path string) (*app.Screen, *sharedEntry) {
	scr, ok := ds.sharedScreen(r, path)
	if !ok || r.Method != http.MethodGet && r.Method != http.MethodHead || opensWidget(r) {
		return nil, nil
	}
	key := ds.sharedKey(r, scr)
	for range sharedTries {
		e, overtaken := ds.shared.store.get(key, time.Now()), false
		if e == nil {
			e, overtaken = ds.shared.store.build(key, func() *sharedEntry { return ds.renderShared(outer, r, scr, path, key) })
		}
		switch {
		case overtaken:
			continue
		case e == nil || e.why != "":
			return nil, nil
		}
		return scr, e
	}
	return nil, nil
}

// opensWidget reports whether r's query opens a deep-linked widget, which its page inlines.
func opensWidget(r *http.Request) bool {
	if r.URL.RawQuery == "" {
		return false
	}
	q := r.URL.Query()
	return slices.ContainsFunc(widget.AvailableOn(r.URL.Path), func(d *widget.Definition) bool {
		return d.DeepLinkKey != "" && d.DeepLinkValue != "" && q.Get(d.DeepLinkKey) == d.DeepLinkValue
	})
}

type sharedRecorder struct {
	header          http.Header
	buf             bytes.Buffer
	styles, scripts []string
}

func (rec *sharedRecorder) Header() http.Header         { return rec.header }
func (rec *sharedRecorder) Write(p []byte) (int, error) { return rec.buf.Write(p) }
func (rec *sharedRecorder) WriteString(s string) (int, error) {
	return rec.buf.WriteString(s)
}
func (rec *sharedRecorder) WriteHeader(int) {}

var cspHeaders = []string{"Content-Security-Policy", "Content-Security-Policy-Report-Only"}

// renderShared renders scr for no visitor. It returns nil when the render failed, and an entry that
// only says why when the outcome is not one page for everyone.
func (ds *UIHost) renderShared(outer http.Header, r *http.Request, scr *app.Screen, path, key string) *sharedEntry {
	ctx, cancel := context.WithTimeout(ds.viewerless(r, scr), sharedRenderTimeout)
	defer cancel()
	var failed atomic.Bool
	ctx = renderdiag.WithObserver(ctx, func(string) { failed.Store(true) })
	ctx = store.WithValues(withRouteMatch(ctx, ds.App.Router, path))
	ctx, status := app.TrackStatus(ctx)
	ctx, tagged := app.TrackPageTags(ctx)
	e := &sharedEntry{key: key, expires: time.Now().Add(scr.Shared.MaxAge)}

	res, err := ds.App.RenderPageResult(ctx, path)
	var unlisted string
	e.tags, unlisted = sharedTags(scr.Shared, tagged())
	switch { // each entry that only says why is dropped by the tags so far
	case errors.Is(err, app.ErrNotFound):
		e.why = whyNotOK
		return e
	case err != nil:
		ds.shared.warnOnce("failed "+scr.Path, "uihost: a shared screen failed to render without a visitor, so each visitor gets a page of their own; its context holds what AddSharedContext adds and nothing a middleware put on the request", "screen", scr.Path, "err", err)
		return nil
	case len(res.FillFailures) > 0:
		return nil
	case res.Kind != app.DecisionAllow || pageStatus(res, status()) != 0:
		e.why = whyNotOK
		return e
	}
	rec := &sharedRecorder{header: http.Header{}}
	for _, name := range cspHeaders {
		rec.header[name] = slices.Clone(outer.Values(name))
	}
	ctx = ds.withOutcome(ctx, res)
	ds.writeDocument(rec, app.RequestFromContext(ctx).WithContext(ctx), ctx, res.HTML, path, documentViewer{shared: true}, res.Component, 0)
	if failed.Load() {
		return nil
	}
	e.tags, unlisted = sharedTags(scr.Shared, tagged()) // again: the head may read more records
	if e.why = perVisitor(rec.buf.String(), unlisted, declaredTopics(ctx, res.Component)); e.why != "" {
		ds.shared.warnOnce("page "+scr.Path, "uihost: a shared screen is rendered for each visitor", "screen", scr.Path, "because", e.why)
		return e
	}
	rec.keep(e)
	return e
}

// whyNotOK is a redirect, a refusal or a status other than 200, each answered per visitor.
const whyNotOK = "it does not answer 200"

func (rec *sharedRecorder) keep(e *sharedEntry) {
	for _, name := range append(slices.Clone(cspHeaders), "Content-Type") {
		rec.header.Del(name)
	}
	e.body, e.header, e.styles, e.scripts = rec.buf.String(), rec.header, rec.styles, rec.scripts
	e.flate, e.crc = deflateSyncBlock(e.body)
	e.etag = `"` + hashStrings(e.body) + `"`
}

// perVisitor names what on a rendered page belongs to one visitor, or returns "".
func perVisitor(html, unlisted string, topics []string) string {
	switch {
	case unlisted != "":
		return "it tags " + unlisted + ", which its SharedPage does not list"
	case len(topics) > 0:
		return "it declares presence topics, which name the visitor"
	case strings.Contains(html, " data-cui-live"):
		return "it holds live data, which is signed for one visitor"
	case strings.Contains(html, ` data-hui-carry="new"`):
		return "it holds a form value that is made anew for each render"
	}
	return ""
}

// maxPageTags is how many tags one copy is kept under before any write to its names drops it.
const maxPageTags = 1000

// sharedTags is what drops a copy: each name p lists, or for a name whose records the render
// tagged, those records and the tag every record page of the name has.
func sharedTags(p *app.SharedPage, tagged []string) (tags []string, unlisted string) {
	names := p.Names()
	records := map[string][]string{}
	for _, t := range tagged {
		name, id, _ := strings.Cut(t, ":")
		if !slices.Contains(names, name) {
			return names, t
		}
		if id != "" {
			records[name] = append(records[name], t)
		}
	}
	for _, name := range names {
		whole := len(records[name]) == 0 || slices.ContainsFunc(tagged, func(t string) bool {
			return strings.TrimSuffix(t, ":") == name
		})
		if whole {
			tags = append(tags, name)
			continue
		}
		tags = append(append(tags, name+":"), records[name]...)
	}
	if len(tags) > maxPageTags {
		return names, ""
	}
	return tags, ""
}

// dropTags is what a change named by tag drops: the pages that show all of its name, and the page of
// the one record it names or every record's.
func dropTags(tag string) []string {
	name, id, _ := strings.Cut(tag, ":")
	if id == "" {
		return []string{name, name + ":"}
	}
	return []string{name, tag}
}

func (ds *UIHost) writeShared(w http.ResponseWriter, r *http.Request, scr *app.Screen, e *sharedEntry) bool {
	h := w.Header()
	if !allowInlineHashes(h, e.styles, e.scripts) {
		ds.shared.warnOnce("csp "+scr.Path, "uihost: a shared screen is rendered for each visitor", "screen", scr.Path,
			"because", "its Content-Security-Policy takes no hash for the styles the page inlines")
		return false
	}
	middleware.NoteRoute(r.Context(), scr.Path)
	dropCSRFCookie(h, middleware.TokenFromContext(r.Context()))
	for name, vals := range e.header {
		for _, v := range vals {
			h.Add(name, v)
		}
	}
	h.Set("ETag", e.etag)
	ds.setSharedCacheHeaders(h, scr, e)
	if corestatic.IfNoneMatch(r, e.etag) {
		w.WriteHeader(http.StatusNotModified)
		return true
	}
	h.Set("Content-Type", "text/html; charset=utf-8")
	writePrecompressedBlock(w, e.flate, e.crc, e.body)
	return true
}

// dropCSRFCookie takes back the token cookie the CSRF middleware set on this answer. The visitor
// script gets one of its own from the visitor endpoint.
func dropCSRFCookie(h http.Header, token string) {
	if token == "" {
		return
	}
	kept := slices.DeleteFunc(slices.Clone(h.Values("Set-Cookie")), func(line string) bool {
		pair, _, _ := strings.Cut(line, ";")
		_, value, _ := strings.Cut(pair, "=")
		return value == token
	})
	h.Del("Set-Cookie")
	for _, line := range kept {
		h.Add("Set-Cookie", line)
	}
}

func seconds(d time.Duration) string { return strconv.FormatInt(int64(d/time.Second), 10) }
