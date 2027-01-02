package localfirst

import (
	"context"
	"crypto/rand"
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
	answerHeader   = "X-Gofastr-Answer"
	tellHeader     = "X-Gofastr-Tell"
	answeredHeader = "X-Gofastr-Answered"
	csrfHeader     = "X-Gofastr-Csrf"
	pageHeader     = "X-Gofastr-Page"
	keepHeader     = "X-Gofastr-Localfirst-Keep"

	toldPath     = Path + "/told"
	askTimeout   = 10 * time.Second
	maxAsks      = 3
	pageLifetime = 30 * 24 * time.Hour
	settleDelay  = 50 * time.Millisecond
	maxFormBytes = 64 << 10
)

type device struct {
	app      *framework.App
	host     *uihost.UIHost
	cfg      Config
	entities []*replicated

	token   string // of the copy's own session, with the copy's name after it
	session atomic.Pointer[session]
	csrf    atomic.Pointer[string]
	problem atomic.Pointer[error]     // how the last sync ended
	synced  atomic.Pointer[time.Time] // when one last succeeded, nil for never
	queued  atomic.Bool
	tried   atomic.Int64  // the last change a sync tried to send
	left    atomic.Bool   // the server has just signed the person out, see logOut
	ended   atomic.Bool   // and that is known for sure
	leaving sync.Mutex    // see saving
	gate    gate          // of the requests this copy answers
	sqlGate gate          // of the statements and transactions a person's work runs
	turn    chan struct{} // held by the sync that runs
	asking  chan struct{} // held by whoever settles or changes whose copy this is
	pages   sync.Map      // ids of the open pages this copy rendered

	statusChanged *live.Channel
	statusLine    *live.Region

	client   *http.Client
	server   string // "" in a browser, where a path is enough
	timeout  time.Duration
	patience time.Duration // the longest that somebody waits for the server
	delay    time.Duration // from a write to the sync it starts

	running context.Context
	stop    context.CancelFunc
}

func newDevice(app *framework.App, host *uihost.UIHost, cfg Config, entities []*replicated) *device {
	d := &device{app: app, host: host, cfg: cfg, entities: entities, token: rand.Text(), turn: make(chan struct{}, 1), asking: make(chan struct{}, 1),
		client: http.DefaultClient, timeout: callTimeout, patience: askTimeout, delay: settleDelay}
	d.session.Store(&session{})
	d.running, d.stop = context.WithCancel(context.Background())
	return d
}

func (d *device) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { d.serve(w, r, next) })
}

func (d *device) entity(name string) *replicated { return entityNamed(d.entities, name) }

func unsafeMethod(r *http.Request) bool {
	return r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions
}

func isNavigation(r *http.Request) bool { return r.Header.Get("Sec-Fetch-Mode") == "navigate" }

func opensPage(r *http.Request) bool {
	return isNavigation(r) || r.Header.Get("X-Gofastr-Navigate") != ""
}

func isStream(r *http.Request) bool { return r.Header.Get("Accept") == "text/event-stream" }

// inLocale is path in the language r's own has.
func inLocale(r *http.Request, path string) string {
	set, tag, ok := i18n.PathLocale(r.Context())
	if !ok {
		return path
	}
	if own, _ := set.Split(path); own != "" {
		return path
	}
	return set.Path(tag, path)
}

// isPart reports a request for a style, a script or what the runtime reads to
// start, which name nobody.
func isPart(r *http.Request) bool {
	switch r.Header.Get("Sec-Fetch-Dest") {
	case "style", "script", "font", "image":
		return true
	}
	path := routedPath(r)
	return r.Method == http.MethodGet && strings.HasPrefix(path, "/__gofastr/") && path != Path && !strings.HasPrefix(path, Path+"/") && !isStream(r)
}

func (d *device) loggingOut() bool { return d.now().LogOut && !d.left.Load() }

func (d *device) retrySignOutTruncate(w http.ResponseWriter, r *http.Request, leaving bool) bool {
	if !leaving || !d.now().TruncateDue {
		return true
	}
	if err := d.finishTruncate(r.Context()); err != nil {
		d.fail(w, r, err)
		return false
	}
	return true
}

func (d *device) serve(w http.ResponseWriter, r *http.Request, next http.Handler) {
	path := routedPath(r)
	switch {
	case r.Method != http.MethodPost:
	case path == Path+"/sync":
		d.serveSync(w, r)
		return
	case path == toldPath:
		d.serveTold(w, r)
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
	d.learnToken(r)
	leaving := path == d.cfg.SignOutPath && unsafeMethod(r)
	if !d.retrySignOutTruncate(w, r, leaving) {
		return
	}
	s := d.now()
	switch {
	case !s.Ready, isPart(r) && (s.Unsure || s.Other != nil), !leaving && (d.isOnline(path) || otherSignIn(r) || formOfServer(r, s) || !d.fromOurPage(r)):
		d.pass(w, r, next)
	default:
		d.serveHere(w, r, next, leaving)
	}
}

func (d *device) serveHere(w http.ResponseWriter, r *http.Request, next http.Handler, leaving bool) {
	for {
		d.settleWho(r.Context())
		s := d.now()
		switch {
		case !s.Ready, handler.IsForgedCrossSiteWrite(r):
			d.pass(w, r, next)
		case s.Other != nil:
			d.serveBlocked(w, r, s)
		case leaving:
			d.serveSignOut(w, r)
		case s.Unsure:
			d.say(w, r, http.StatusServiceUnavailable, unsureScreen{}, phraseUnsureBody)
		case !d.answer(w, r, next, s):
			continue
		}
		return
	}
}

func (d *device) settleWho(ctx context.Context) {
	for range maxAsks {
		if !d.now().Unsure || !d.ask(ctx) {
			return
		}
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
		ids, err := scan(ctx, tx, scanText, `SELECT id FROM _localfirst_pages`)
		for _, id := range ids {
			d.pages.Store(id, true)
		}
		return err
	})
}

// answer serves r from this copy, and reports false when it is no longer the one s tells of.
func (d *device) answer(w http.ResponseWriter, r *http.Request, next http.Handler, s session) (served bool) {
	outside, leave := r.Context(), func() {}
	if !isStream(r) {
		ctx, end, err := d.gate.enter(outside)
		if err != nil {
			return true // the browser no longer waits
		}
		leave = end
		defer leave()
		if now := d.now(); now.Copy != s.Copy || now.Unsure || now.Other != nil {
			return false
		}
		r = r.WithContext(ctx)
	}
	if !d.rememberPage(w, r) {
		return true
	}
	r = withOwnToken(d.asPerson(r, s), next, s.CSRF)
	if routedPath(r) == Path+"/changes" && r.Method == http.MethodPost {
		if d.serveChange(w, r) {
			leave()
			d.syncSoonEnough(outside)
			d.goOn(w, r, d.cfg.ChangesPath)
		}
		return true
	}
	next.ServeHTTP(w, r)
	if unsafeMethod(r) && d.wrote(outside) {
		d.soon()
	}
	return true
}

func (d *device) wrote(ctx context.Context) bool {
	last, err := lastChange(context.WithoutCancel(ctx), d.app.DB)
	if err != nil {
		d.app.Logger().Warn("localfirst: look for changes to send", "err", err)
	}
	return last > d.tried.Load()
}

func (d *device) pass(w http.ResponseWriter, r *http.Request, next http.Handler) {
	w.Header().Set(answerHeader, "network")
	if isPart(r) {
		next.ServeHTTP(w, r)
		return
	}
	if path := routedPath(r); unsafeMethod(r) || opensPage(r) && d.isOnline(path) {
		if !d.reachable(w, r, next) {
			w.Header().Del(answerHeader)
			d.sayOffline(w, r)
			return
		}
		id := rand.Text()
		if err := d.note(r.Context(), func(s *session) {
			s.pass(id)
			s.Leaving = s.Leaving || path == d.cfg.SignOutPath && unsafeMethod(r) && !handler.IsForgedCrossSiteWrite(r)
		}); err != nil {
			w.Header().Del(answerHeader)
			d.fail(w, r, err)
			return
		}
		w.Header().Set(tellHeader, toldPath+"?id="+id)
	}
	d.sayOffline(w, r)
}

// reachable asks the server who is signed in before it gets r, a script's
// request or one of a page of this copy whose token the app's own check takes. That
// page is s.User's, so only their session, or nobody's, is given the server's.
func (d *device) reachable(w http.ResponseWriter, r *http.Request, next http.Handler) bool {
	s, script := d.now(), !isNavigation(r)
	if !s.Ready {
		return true
	}
	ours := unsafeMethod(r) && !handler.IsCrossSiteRequest(r) && d.fromOurPage(r) && d.signed(r, next, s)
	if !ours && (s.Unsure || !script) {
		return true
	}
	h, err := d.whoIs(r.Context())
	if err == nil && ours && (h.User == nil || s.isOf(session{User: h.User, Tenant: h.Tenant})) && h.CSRF != "" {
		w.Header().Set(csrfHeader, h.CSRF)
	}
	return s.Unsure || !script || !errors.Is(err, errOffline)
}

// serveTold hears how a request that went to the server ended.
func (d *device) serveTold(w http.ResponseWriter, r *http.Request) {
	id, ended := r.URL.Query().Get("id"), r.Header.Get(answeredHeader)
	if ended == "" {
		handler.WriteError(w, r, handler.Fail(http.StatusForbidden, handler.ReasonCrossSiteRefused))
		return
	}
	answered := ended != "no"
	if err := d.note(context.WithoutCancel(r.Context()), func(s *session) { s.told(id, answered) }); err != nil {
		d.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// note saves what a request tells of who is signed in, which it need not after a sign-out.
func (d *device) note(ctx context.Context, edit func(*session)) error {
	if err := d.change(ctx, edit); !errors.Is(err, errSignedOut) {
		return err
	}
	return nil
}

func (d *device) sayOffline(w http.ResponseWriter, r *http.Request) {
	d.say(w, r, http.StatusServiceUnavailable, offlineScreen{home: d.now().Ready}, phraseOfflineBody)
}

func (d *device) say(w http.ResponseWriter, r *http.Request, status int, page component.Component, line i18n.Phrase) {
	if opensPage(r) {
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

// alone runs fn, which may change whose copy this is, unless the person was just signed out.
func (d *device) alone(ctx context.Context, fn func(context.Context) error) error {
	select {
	case d.asking <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-d.asking }()
	if d.left.Load() {
		return errSignedOut
	}
	return fn(ctx)
}

func (d *device) ask(ctx context.Context) bool { return d.askFor(ctx, d.meet) }

func (d *device) askFor(ctx context.Context, meet func(context.Context) error) bool {
	ctx, cancel := context.WithTimeout(ctx, d.patience)
	defer cancel()
	err := d.alone(ctx, meet)
	if err != nil && !expected(err) {
		d.app.Logger().Warn("localfirst: could not ask the server who is signed in", "err", err)
	}
	return err == nil || errors.Is(err, errSignedOut) || errors.Is(err, errOther)
}

func expected(err error) bool {
	return errors.Is(err, errOffline) || errors.Is(err, errSignedOut) || errors.Is(err, errOther) || errors.Is(err, context.Canceled)
}

func (d *device) soon() {
	if !d.queued.CompareAndSwap(false, true) {
		return
	}
	go func() {
		select {
		case <-time.After(d.delay):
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

// syncSoonEnough is syncNow for somebody who waits for a page.
func (d *device) syncSoonEnough(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, d.patience)
	defer cancel()
	d.syncNow(ctx)
}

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
	// Since reads the clock that nobody sets back.
	if last := d.synced.Load(); waiting > 0 || !d.now().Ready || last == nil || time.Since(*last) > d.cfg.Every/2 {
		d.syncNow(r.Context())
	}
	w.WriteHeader(http.StatusNoContent)
}

func (d *device) serveSignOut(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	r.Body = http.MaxBytesReader(w, r.Body, maxFormBytes)
	next, discard := handler.SafeRelativePathOr(r.FormValue("next"), "/"), r.FormValue("discard")
	if discard == "" {
		d.syncSoonEnough(ctx)
		if s := d.now(); s.Other != nil {
			d.serveBlocked(w, r, s)
			return
		}
	}
	err := d.alone(ctx, func(ctx context.Context) error {
		s := d.now()
		id := s.LogOutID // of a sign-out that waits already
		if s.User != nil && !s.Unsure {
			id = s.User.ID
		}
		return d.forget(ctx, discard, func(s *session) { s.LogOut, s.LogOutID = true, id })
	})
	if unsent, ok := errors.AsType[*unsentError](err); ok {
		if d.rememberPage(w, r) {
			d.say(w, r, http.StatusConflict, unsentScreen{path: d.cfg.SignOutPath, next: next, unsentError: *unsent}, phraseUnsentLine)
		}
		return
	}
	switch {
	case errors.Is(err, errSignedOut): // another request has just done it
	case err != nil:
		d.fail(w, r, err)
		return
	default:
		d.finish(ctx)
		d.ask(ctx)
	}
	d.goOn(w, r, next)
}

func (d *device) finish(ctx context.Context) {
	if err := d.finishForget(ctx); err != nil {
		d.app.Logger().Error("localfirst: a person's data is not all deleted yet", "err", err)
	}
}

func (d *device) serveLeft(w http.ResponseWriter, r *http.Request, next http.Handler) {
	if r.Method == http.MethodGet && isNavigation(r) {
		d.left.Store(false)
		http.Redirect(w, r, handler.SafeRelativePathOr(r.URL.RequestURI(), "/"), http.StatusSeeOther)
		return
	}
	if unsafeMethod(r) && d.finishLeaving(r.Context()) != nil {
		d.sayOffline(w, r)
		return
	}
	d.pass(w, r, next)
}

func (d *device) goOn(w http.ResponseWriter, r *http.Request, to string) {
	if isNavigation(r) {
		http.Redirect(w, r, inLocale(r, to), http.StatusSeeOther)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (d *device) serveBlocked(w http.ResponseWriter, r *http.Request, s session) {
	if r.Method == http.MethodPost {
		switch routedPath(r) {
		case Path + "/forget":
			d.serveForget(w, r)
			return
		case Path + "/return", d.cfg.SignOutPath:
			d.serveReturn(w, r)
			return
		}
	}
	unsent, err := findUnsent(r.Context(), d.app.DB)
	if err != nil {
		d.fail(w, r, err)
		return
	}
	d.sayBlocked(w, r, s, *unsent)
}

func (d *device) sayBlocked(w http.ResponseWriter, r *http.Request, s session, unsent unsentError) {
	d.say(w, r, http.StatusConflict, blockedScreen{s: s, signIn: d.cfg.SignInPath, unsentError: unsent}, phraseBlockedLine)
}

func (d *device) serveForget(w http.ResponseWriter, r *http.Request) {
	ctx, s := r.Context(), d.now()
	r.Body = http.MaxBytesReader(w, r.Body, maxFormBytes)
	discard := r.FormValue("discard")
	err := d.alone(ctx, func(ctx context.Context) error { return d.forget(ctx, discard, func(*session) {}) })
	if unsent, ok := errors.AsType[*unsentError](err); ok {
		d.sayBlocked(w, r, s, *unsent)
		return
	}
	if err != nil {
		d.fail(w, r, err)
		return
	}
	d.finish(ctx)
	d.goOn(w, r, "/")
}

// serveReturn signs the person on the server out and keeps the changes here.
func (d *device) serveReturn(w http.ResponseWriter, r *http.Request) {
	err := d.alone(r.Context(), func(ctx context.Context) error {
		if _, err := d.logOut(ctx, "", "1"); err != nil {
			return err
		}
		return d.change(ctx, func(s *session) { s.Other = &person{} })
	})
	switch {
	case errors.Is(err, errOffline):
		d.sayOffline(w, r)
	case err != nil:
		d.fail(w, r, err)
	default:
		d.goOn(w, r, d.cfg.SignInPath)
	}
}
