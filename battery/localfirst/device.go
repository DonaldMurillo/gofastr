package localfirst

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/live"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

const (
	answerHeader = "X-Gofastr-Answer"
	pageHeader   = "X-Gofastr-Page"
	keepHeader   = "X-Gofastr-Localfirst-Keep"

	askTimeout   = 10 * time.Second
	pageLifetime = 30 * 24 * time.Hour
	settleDelay  = 50 * time.Millisecond
	maxFormBytes = 64 << 10
)

// device is the copy in a visitor's browser.
type device struct {
	app      *framework.App
	host     *uihost.UIHost
	cfg      Config
	entities []*replicated

	session atomic.Pointer[session]
	csrf    atomic.Pointer[string]
	problem atomic.Pointer[error] // how the last sync ended
	synced  atomic.Int64          // when one last succeeded, in Unix nanoseconds
	queued  atomic.Bool
	tried   atomic.Int64  // the last change a sync tried to send
	left    atomic.Bool   // the server has just signed the person out, see logOut
	turn    chan struct{} // held by the sync that runs
	asking  chan struct{} // held by whoever settles or changes whose copy this is
	pages   sync.Map      // ids of the open pages this copy rendered

	statusChanged *live.Channel
	statusLine    *live.Region

	client  *http.Client
	server  string // "" in a browser, where a path is enough
	timeout time.Duration

	running context.Context
	stop    context.CancelFunc
}

func newDevice(app *framework.App, host *uihost.UIHost, cfg Config, entities []*replicated) *device {
	d := &device{app: app, host: host, cfg: cfg, entities: entities, turn: make(chan struct{}, 1), asking: make(chan struct{}, 1),
		client: http.DefaultClient, timeout: callTimeout}
	d.session.Store(&session{})
	d.running, d.stop = context.WithCancel(context.Background())
	return d
}

func (d *device) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { d.serve(w, r, next) })
}

func unsafeMethod(r *http.Request) bool {
	return r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions
}

func isNavigation(r *http.Request) bool { return r.Header.Get("Sec-Fetch-Mode") == "navigate" }

// isPart reports a request for a style, a script or what the runtime reads to
// start, which name nobody.
func isPart(r *http.Request) bool {
	switch r.Header.Get("Sec-Fetch-Dest") {
	case "style", "script", "font", "image":
		return true
	}
	path := r.URL.Path
	return r.Method == http.MethodGet && strings.HasPrefix(path, "/__gofastr/") && path != Path && !strings.HasPrefix(path, Path+"/") &&
		r.Header.Get("Accept") != "text/event-stream"
}

func (d *device) loggingOut() bool { return d.now().LogOut && !d.left.Load() }

func (d *device) serve(w http.ResponseWriter, r *http.Request, next http.Handler) {
	path := r.URL.Path
	if path == Path+"/sync" && r.Method == http.MethodPost {
		d.serveSync(w, r)
		return
	}
	if d.loggingOut() && !isPart(r) {
		if d.ask(r.Context()); d.loggingOut() {
			d.say(w, r, http.StatusServiceUnavailable, signedOutScreen{}, phraseSignedOutBody)
			return
		}
	}
	if d.left.Load() {
		d.serveLeft(w, r, next)
		return
	}
	s, leaving := d.now(), path == d.cfg.SignOutPath && unsafeMethod(r)
	switch {
	case isPart(r) && (s.LogOut || s.Other != nil):
		d.pass(w, r, next)
	case leaving && !s.Ready:
		d.mark(w, r, next, func(s *session) { s.Check, s.Leaving = time.Now().UnixNano(), true })
	case !leaving && d.isOnline(path):
		d.serveOnline(w, r, next)
	case !leaving && (!s.Ready || !d.fromOurPage(r)):
		d.pass(w, r, next)
	default:
		d.serveHere(w, r, next, leaving)
	}
}

func (d *device) serveOnline(w http.ResponseWriter, r *http.Request, next http.Handler) {
	if unsafeMethod(r) || isNavigation(r) {
		d.mark(w, r, next, func(s *session) { s.Check = time.Now().UnixNano() })
		return
	}
	d.pass(w, r, next)
}

func (d *device) serveHere(w http.ResponseWriter, r *http.Request, next http.Handler, leaving bool) {
	if d.now().unsure() {
		d.ask(r.Context())
	}
	s := d.now()
	switch {
	case !s.Ready, handler.IsForgedCrossSiteWrite(r):
		d.pass(w, r, next)
	case s.Other != nil:
		d.serveBlocked(w, r, s)
	case leaving:
		d.serveSignOut(w, r)
	default:
		d.answer(w, r, next, s)
	}
}

func (d *device) isOnline(path string) bool {
	for _, p := range d.cfg.Online {
		if root, tree := strings.CutSuffix(p, "/"); path == p || tree && strings.HasPrefix(path, root+"/") {
			return true
		}
	}
	return path == Path
}

// fromOurPage reports a visit, or a request from a page this copy rendered.
func (d *device) fromOurPage(r *http.Request) bool {
	id := r.Header.Get(pageHeader)
	if id == "" || isNavigation(r) {
		return true
	}
	_, ours := d.pages.Load(id)
	return ours
}

// rememberPage notes that this copy draws the page r opens, if any. It answers
// r and reports false when it cannot.
func (d *device) rememberPage(w http.ResponseWriter, r *http.Request) bool {
	id := r.Header.Get(pageHeader)
	if id == "" || !textsafe.Storable(id) || !isNavigation(r) {
		return true
	}
	if _, known := d.pages.LoadOrStore(id, true); known {
		return true
	}
	_, err := d.app.DB.ExecContext(r.Context(), `INSERT OR IGNORE INTO _localfirst_pages (id, at) VALUES ($1, $2)`, id, time.Now().Unix())
	if err != nil {
		d.pages.Delete(id)
		d.fail(w, r, err)
	}
	return err == nil
}

func (d *device) loadPages(ctx context.Context) error {
	return d.app.InTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM _localfirst_pages WHERE at < $1`, time.Now().Add(-pageLifetime).Unix()); err != nil {
			return err
		}
		ids, err := scan(ctx, tx, func(rs *sql.Rows) (id string, err error) { err = rs.Scan(&id); return }, `SELECT id FROM _localfirst_pages`)
		for _, id := range ids {
			d.pages.Store(id, true)
		}
		return err
	})
}

// answer serves r from this copy, as its person.
func (d *device) answer(w http.ResponseWriter, r *http.Request, next http.Handler, s session) {
	if !d.rememberPage(w, r) {
		return
	}
	if s.Tenant != "" {
		r = r.WithContext(handler.SetTenantID(r.Context(), s.Tenant))
	}
	r = framework.LocalUserRequest(r, s.User)
	r = r.WithContext(handler.AddPrincipalCheck(r.Context(), func(ctx context.Context) (context.Context, bool) {
		now := d.now()
		return ctx, now.Ready && now.Other == nil && now.User != nil && now.User.ID == s.User.ID
	}))
	if r.URL.Path == Path+"/changes" && r.Method == http.MethodPost {
		d.serveChange(w, r)
		return
	}
	next.ServeHTTP(w, r)
	if unsafeMethod(r) && d.wrote(r.Context()) {
		d.soon()
	}
}

// wrote reports a change no sync has tried to send.
func (d *device) wrote(ctx context.Context) bool {
	last, err := lastChange(context.WithoutCancel(ctx), d.app.DB)
	if err != nil {
		d.app.Logger().Warn("localfirst: look for changes to send", "err", err)
	}
	return last > d.tried.Load()
}

// pass sends r to the server; what it writes is the answer without a connection.
func (d *device) pass(w http.ResponseWriter, r *http.Request, next http.Handler) {
	w.Header().Set(answerHeader, "network")
	if isPart(r) {
		next.ServeHTTP(w, r)
		return
	}
	d.sayOffline(w, r)
}

func (d *device) mark(w http.ResponseWriter, r *http.Request, next http.Handler, edit func(*session)) {
	if err := d.change(r.Context(), edit); err != nil {
		d.fail(w, r, err)
		return
	}
	d.pass(w, r, next)
}

func (d *device) sayOffline(w http.ResponseWriter, r *http.Request) {
	d.say(w, r, http.StatusServiceUnavailable, offlineScreen{home: d.now().Ready}, phraseOfflineBody)
}

func (d *device) say(w http.ResponseWriter, r *http.Request, status int, page component.Component, line i18n.Phrase) {
	if isNavigation(r) || r.Header.Get("X-Gofastr-Navigate") != "" {
		d.host.RenderScreen(w, r, page, uihost.ScreenResponse{Status: status})
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	handler.WriteError(w, r, handler.Fail(status, line))
}

func (d *device) fail(w http.ResponseWriter, r *http.Request, err error) {
	d.app.Logger().ErrorContext(r.Context(), "localfirst: request failed", "path", textsafe.ScrubControlBytes(r.URL.Path), "err", err)
	handler.WriteError(w, r, handler.Fail(http.StatusInternalServerError, i18n.StatusPhrase(http.StatusInternalServerError)))
}

// alone runs fn while nobody else settles or changes whose copy this is.
func (d *device) alone(ctx context.Context, fn func(context.Context) error) error {
	select {
	case d.asking <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-d.asking }()
	return fn(ctx)
}

// ask settles who is signed in, for a request that is waiting.
func (d *device) ask(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, askTimeout)
	defer cancel()
	err := d.alone(ctx, d.meet)
	if err != nil && !expected(err) {
		d.app.Logger().Warn("localfirst: could not ask the server who is signed in", "err", err)
	}
}

func expected(err error) bool {
	return errors.Is(err, errOffline) || errors.Is(err, errSignedOut) || errors.Is(err, errOther) || errors.Is(err, context.Canceled)
}

// soon syncs shortly, once for a burst of writes.
func (d *device) soon() {
	if !d.queued.CompareAndSwap(false, true) {
		return
	}
	go func() {
		select {
		case <-time.After(settleDelay):
		case <-d.running.Done():
		}
		d.queued.Store(false)
		d.syncNow(d.running)
	}()
}

func (d *device) syncNow(ctx context.Context) {
	if err := d.sync(ctx); err != nil && !expected(err) {
		d.app.Logger().Warn("localfirst: sync failed; the next one tries again", "err", err)
	}
}

// serveSync answers a page asking for a sync once it is done.
func (d *device) serveSync(w http.ResponseWriter, r *http.Request) {
	if handler.IsForgedCrossSiteWrite(r) {
		handler.WriteError(w, r, handler.Fail(http.StatusForbidden, handler.ReasonCrossSiteRefused))
		return
	}
	waiting, _, err := d.unsent(r.Context())
	if err != nil {
		d.fail(w, r, err)
		return
	}
	if waiting > 0 || time.Since(time.Unix(0, d.synced.Load())) > d.cfg.Every/2 {
		d.syncNow(r.Context())
	}
	w.WriteHeader(http.StatusNoContent)
}

func (d *device) serveSignOut(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	r.Body = http.MaxBytesReader(w, r.Body, maxFormBytes)
	next := handler.SafeRelativePathOr(r.FormValue("next"), "/")
	if r.FormValue("discard") == "" {
		short, cancel := context.WithTimeout(ctx, askTimeout)
		d.syncNow(short)
		cancel()
		waiting, refused, err := d.unsent(ctx)
		if err != nil {
			d.fail(w, r, err)
			return
		}
		if waiting+refused > 0 {
			if !d.rememberPage(w, r) {
				return
			}
			d.say(w, r, http.StatusConflict, unsentScreen{path: d.cfg.SignOutPath, next: next, count: waiting + refused}, phraseUnsentLine)
			return
		}
	}
	if err := d.alone(ctx, func(ctx context.Context) error { return d.forget(ctx, func(s *session) { s.LogOut = true }) }); err != nil {
		d.fail(w, r, err)
		return
	}
	d.ask(ctx)
	d.goOn(w, r, next)
}

// serveLeft answers once the server has signed the person out.
func (d *device) serveLeft(w http.ResponseWriter, r *http.Request, next http.Handler) {
	if r.Method == http.MethodGet && isNavigation(r) {
		d.left.Store(false)
		http.Redirect(w, r, handler.SafeRelativePathOr(r.URL.RequestURI(), "/"), http.StatusSeeOther)
		return
	}
	d.pass(w, r, next)
}

func (d *device) goOn(w http.ResponseWriter, r *http.Request, to string) {
	if isNavigation(r) {
		http.Redirect(w, r, to, http.StatusSeeOther)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// serveBlocked answers while the unsent changes here are another person's.
func (d *device) serveBlocked(w http.ResponseWriter, r *http.Request, s session) {
	ctx := r.Context()
	if r.Method == http.MethodPost {
		switch r.URL.Path {
		case Path + "/forget":
			if err := d.alone(ctx, func(ctx context.Context) error { return d.forget(ctx, func(*session) {}) }); err != nil {
				d.fail(w, r, err)
				return
			}
			d.goOn(w, r, "/")
			return
		case Path + "/return", d.cfg.SignOutPath:
			err := d.alone(ctx, func(ctx context.Context) error { _, err := d.logOut(ctx, "1"); return err })
			if err != nil {
				d.sayOffline(w, r)
				return
			}
			if err := d.change(ctx, func(s *session) { s.Other = &person{} }); err != nil {
				d.fail(w, r, err)
				return
			}
			d.goOn(w, r, d.cfg.SignInPath)
			return
		}
	}
	waiting, refused, err := d.unsent(ctx)
	if err != nil {
		d.fail(w, r, err)
		return
	}
	d.say(w, r, http.StatusConflict, blockedScreen{s: s, signIn: d.cfg.SignInPath, count: waiting + refused}, phraseBlockedLine)
}

func (d *device) serveChange(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	r.Body = http.MaxBytesReader(w, r.Body, maxFormBytes)
	entity, id := r.FormValue("entity"), r.FormValue("id")
	if !textsafe.Storable(entity) || !textsafe.Storable(id) {
		handler.WriteError(w, r, handler.Fail(http.StatusBadRequest, i18n.StatusPhrase(http.StatusBadRequest)))
		return
	}
	k := key{entity, id}
	var err error
	if r.FormValue("do") == "undo" {
		err = d.undo(ctx, k)
	} else {
		_, err = d.app.DB.ExecContext(ctx, `DELETE FROM _localfirst_refused WHERE entity = $1 AND id = $2`, k.entity, k.id)
	}
	if err != nil {
		d.fail(w, r, err)
		return
	}
	d.syncNow(ctx)
	d.goOn(w, r, d.cfg.ChangesPath)
}

func (d *device) undo(ctx context.Context, k key) error {
	e := d.entity(k.entity)
	if e == nil {
		return nil
	}
	return d.quiet(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if refused, err := isRefused(ctx, tx, k); err != nil || !refused {
			return err
		}
		return e.restore(ctx, tx, k)
	})
}

// restore puts a row back as the server last confirmed it.
func (e *replicated) restore(ctx context.Context, tx *sql.Tx, k key) error {
	base, err := readBase(ctx, tx, k)
	if err != nil {
		return err
	}
	if base == nil {
		if err := e.ch.Copy().Delete(ctx, k.id); err != nil {
			return err
		}
		return forgetRow(ctx, tx, k)
	}
	if err := e.putFields(ctx, base.row); err != nil {
		return err
	}
	if err := forgetRow(ctx, tx, k); err != nil {
		return err
	}
	return writeBase(ctx, tx, k, *base)
}

func isRefused(ctx context.Context, tx *sql.Tx, k key) (bool, error) {
	var n int
	err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM _localfirst_refused WHERE entity = $1 AND id = $2`, k.entity, k.id).Scan(&n)
	return n > 0, err
}
