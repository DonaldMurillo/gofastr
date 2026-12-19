package live

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"sync"

	"github.com/DonaldMurillo/gofastr/core/mediatype"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/core/openapi"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework"
	kilndb "github.com/DonaldMurillo/gofastr/kiln/db"
	"github.com/DonaldMurillo/gofastr/kiln/journal"
	kilnrender "github.com/DonaldMurillo/gofastr/kiln/render"
	"github.com/DonaldMurillo/gofastr/kiln/world"
)

// AppFactory builds a fresh framework.App on each rebuild.
type AppFactory func() *framework.App

// Live coordinates the session, journal, rebuilt framework.App, and SSE bus.
type Live struct {
	mu           sync.RWMutex
	journal      journal.Journal
	sess         *journal.Session
	factory      AppFactory
	app          *framework.App
	stamp        string
	bus          *Broadcaster
	aux          *router.Router
	sseSeats     sseSeatRegistry
	fallbackHTML string
	fallbackFunc func(*http.Request) string
}

// SetFallbackHTML installs a static HTML fallback for unclaimed HTML requests.
func (l *Live) SetFallbackHTML(html string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.fallbackHTML = html
	l.fallbackFunc = nil
}

// SetFallbackFunc installs a per-request HTML fallback renderer.
func (l *Live) SetFallbackFunc(fn func(*http.Request) string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.fallbackFunc = fn
	l.fallbackHTML = ""
}

// New replays j, builds the initial framework.App, and re-derives the session database.
func New(j journal.Journal, factory AppFactory) (*Live, error) {
	if j == nil {
		return nil, fmt.Errorf("kiln/live: nil journal")
	}
	if factory == nil {
		return nil, fmt.Errorf("kiln/live: nil factory")
	}
	sess, err := journal.Replay(j)
	if err != nil {
		return nil, fmt.Errorf("kiln/live: replay: %w", err)
	}
	l := &Live{
		journal: j,
		sess:    sess,
		factory: factory,
		bus:     NewBroadcaster(),
		aux:     router.New(),
	}
	l.aux.NotFound(http.HandlerFunc(l.serveApp))
	if err := l.rebuild(); err != nil {
		return nil, err
	}
	if err := l.rederiveDB(); err != nil {
		return nil, err
	}
	return l, nil
}

// Aux returns the auxiliary router that survives world rebuilds.
func (l *Live) Aux() *router.Router { return l.aux }

// Apply applies e to the session, rebuilds and runs DB side effects, then persists and broadcasts it.
func (l *Live) Apply(e journal.Entry) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	dropTable := l.deleteTargetTable(e)
	cut := l.columnCut(e)
	e = l.stampSeed(e)
	if err := journal.Apply(l.sess, e); err != nil {
		l.restoreFromJournal()
		return fmt.Errorf("kiln/live: apply to session: %w", err)
	}
	if err := l.rebuild(); err != nil {
		l.restoreFromJournal()
		return fmt.Errorf("kiln/live: rebuild: %w", err)
	}
	if err := l.applySideEffects(e, dropTable, cut); err != nil {
		l.restoreFromJournal()
		var dbErr error
		if e.Op != journal.OpAddSeed && !errors.Is(err, kilndb.ErrTableRestored) {
			dbErr = l.rederiveDB()
		}
		return errors.Join(fmt.Errorf("kiln/live: side-effects: %w", err), dbErr)
	}
	if _, err := l.journal.Append(e); err != nil {
		l.restoreFromJournal()
		return errors.Join(fmt.Errorf("kiln/live: append to journal: %w", err), l.rederiveDB())
	}
	l.bus.Send(Event{
		EntryID: e.ID,
		Kind:    string(e.Kind),
		Op:      string(e.Op),
		Summary: summarizeEntry(e),
	})
	return nil
}

func (l *Live) deleteTargetTable(e journal.Entry) string {
	if e.Kind != journal.KindWorldEdit || e.Op != journal.OpDeleteEntity || l.app == nil {
		return ""
	}
	var p journal.DeleteEntityPayload
	if err := e.Decode(&p); err != nil {
		return ""
	}
	for _, ent := range l.app.Registry.All() {
		if ent.GetName() == p.Name {
			return ent.GetTable()
		}
	}
	return ""
}

func (l *Live) stampSeed(e journal.Entry) journal.Entry {
	if e.Kind != journal.KindWorldEdit || e.Op != journal.OpAddSeed {
		return e
	}
	var p journal.AddSeedPayload
	if err := e.Decode(&p); err != nil || p.Seed == nil {
		return e
	}
	stamped, err := kilnrender.StampSeed(l.sess.World.Entities, p.Seed)
	if err != nil || stamped == p.Seed {
		return e
	}
	p.Seed = stamped
	raw, err := json.Marshal(p)
	if err != nil {
		return e
	}
	e.Payload = raw
	return e
}

func (l *Live) restoreFromJournal() {
	if sess, err := journal.Replay(l.journal); err == nil {
		l.sess = sess
		_ = l.rebuild()
	}
}

// Notify broadcasts a non-journaled lifecycle Event to SSE subscribers.
func (l *Live) Notify(kind, summary string) {
	l.bus.Send(Event{Kind: kind, Summary: summary})
}

func (l *Live) applySideEffects(e journal.Entry, dropTable string, cut *columnCut) error {
	if e.Kind != journal.KindWorldEdit {
		return nil
	}
	if l.app == nil || l.app.DB == nil {
		return nil
	}
	switch e.Op {
	case journal.OpAddSeed:
		var p journal.AddSeedPayload
		if err := e.Decode(&p); err != nil {
			return err
		}
		if p.Seed == nil {
			return nil
		}
		w := &world.World{Entities: l.sess.World.Entities, Seeds: []*world.Seed{p.Seed}}
		return kilnrender.ApplySeeds(l.app.DB, w)
	case journal.OpDeleteEntity:
		if dropTable == "" {
			return nil
		}
		return kilndb.DropTable(l.app.DB, dropTable)
	case journal.OpDeleteField, journal.OpUpdateEntity:
		return l.convergeColumns(cut)
	}
	return nil
}

type columnCut struct {
	entity string
	before []world.Field
}

func (l *Live) columnCut(e journal.Entry) *columnCut {
	if e.Kind != journal.KindWorldEdit {
		return nil
	}
	var name string
	switch e.Op {
	case journal.OpDeleteField:
		var p journal.DeleteFieldPayload
		if e.Decode(&p) != nil {
			return nil
		}
		name = p.Entity
	case journal.OpUpdateEntity:
		var p journal.UpdateEntityPayload
		if e.Decode(&p) != nil || p.Entity == nil {
			return nil
		}
		name = p.Entity.Name
	default:
		return nil
	}
	ent, ok := l.sess.World.Entities[name]
	if !ok || ent == nil {
		return nil
	}
	return &columnCut{entity: name, before: slices.Clone(ent.Fields)}
}

func (l *Live) convergeColumns(cut *columnCut) error {
	if cut == nil {
		return nil
	}
	after, ok := l.sess.World.Entities[cut.entity]
	if !ok || after == nil {
		return nil
	}
	table := ""
	for _, ent := range l.app.Registry.All() {
		if ent.GetName() == cut.entity {
			table = ent.GetTable()
			break
		}
	}
	if table == "" {
		return nil
	}
	var drop []string
	relaxed := false
	for _, f := range cut.before {
		i := slices.IndexFunc(after.Fields, func(g world.Field) bool { return g.Name == f.Name })
		if i < 0 {
			drop = append(drop, f.Name)
			continue
		}
		g := after.Fields[i]
		if (f.Required && !g.Required) || (f.Unique && !g.Unique) {
			relaxed = true
		}
	}
	if relaxed {
		return kilndb.RebuildTable(l.app.DB, l.app.Registry, table)
	}
	return kilndb.DropColumns(l.app.DB, l.app.Registry, table, drop)
}

func (l *Live) rederiveDB() error {
	if l.app == nil || l.app.DB == nil {
		return nil
	}
	db := l.app.DB
	if err := kilndb.DropAllTables(db); err != nil {
		return fmt.Errorf("kiln/live: re-derive: %w", err)
	}
	if err := kilndb.Migrate(db, l.app.Registry); err != nil {
		return fmt.Errorf("kiln/live: re-derive: migrate: %w", err)
	}
	for i, s := range l.sess.World.Seeds {
		if s == nil {
			continue
		}
		w := &world.World{Entities: l.sess.World.Entities, Seeds: []*world.Seed{s}}
		if err := kilnrender.ApplySeeds(db, w); err != nil {
			slog.Warn("kiln/live: re-derive skipped a seed the world refuses",
				"seed", i, "entity", s.Entity, "err", err)
		}
	}
	return nil
}

// Reload replays the journal, rebuilds the app, and re-derives the database.
func (l *Live) Reload() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.reloadBody()
}

// ErrNothingToUndo is returned by UndoLast when the journal holds no world edit.
var ErrNothingToUndo = errors.New("kiln/live: nothing to undo")

// TruncateAndReload truncates the journal after offset n and reloads under l.mu.
func (l *Live) TruncateAndReload(n int) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.journal.TruncateAfter(n); err != nil {
		return err
	}
	return l.reloadBody()
}

// UndoLast reverts the last world edit (and its preceding tool_call envelope), reloads, and broadcasts EventUndo.
func (l *Live) UndoLast() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	entries, err := l.journal.Read()
	if err != nil {
		return err
	}
	cut := undoCut(entries)
	if cut < 0 {
		return ErrNothingToUndo
	}
	var undone journal.Op
	for _, e := range entries[cut:] {
		if e.Kind == journal.KindWorldEdit {
			undone = e.Op
		}
	}
	if err := l.journal.TruncateAfter(cut); err != nil {
		return err
	}
	if err := l.reloadBody(); err != nil {
		return err
	}
	l.bus.Send(Event{Kind: EventUndo, Op: string(undone)})
	return nil
}

// EventUndo is the SSE event kind emitted by UndoLast.
const EventUndo = "undo"

func undoCut(entries []journal.Entry) int {
	for i := len(entries) - 1; i >= 0; i-- {
		if entries[i].Kind != journal.KindWorldEdit {
			continue
		}
		if i > 0 && entries[i-1].Kind == journal.KindToolCall {
			return i - 1
		}
		return i
	}
	return -1
}

func (l *Live) reloadBody() error {
	sess, err := journal.Replay(l.journal)
	if err != nil {
		return fmt.Errorf("kiln/live: reload replay: %w", err)
	}
	l.sess = sess
	if err := l.rebuild(); err != nil {
		return err
	}
	return l.rederiveDB()
}

func (l *Live) rebuild() (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("rebuild panicked: %v", r)
		}
	}()
	app := l.factory()
	if err := kilnrender.Apply(app, l.sess.World); err != nil {
		return err
	}
	if app.DB != nil && len(app.Registry.All()) > 0 {
		if err := kilndb.Migrate(app.DB, app.Registry); err != nil {
			return fmt.Errorf("auto-migrate: %w", err)
		}
	}
	if len(app.Registry.All()) > 0 {
		appName := app.Config.Name
		if appName == "" {
			appName = "Kiln"
		}
		spec := app.OpenAPISpec(appName)
		app.Router().Get("/openapi.json", openapi.PublicHandler(spec))
		app.Router().Get("/api/docs/", openapi.DocsHandler(spec, "/api/docs", true))
	}
	app.MountLLMMDAndDebugRoutes()
	l.app = app
	l.stamp = kilnrender.WorldStamp(l.sess.World)
	return nil
}

// Session returns the current read-only session pointer; concurrent readers should use ReadSession.
func (l *Live) Session() *journal.Session {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.sess
}

// ReadSession invokes fn with the current session under l.mu's read lock.
func (l *Live) ReadSession(fn func(*journal.Session)) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	fn(l.sess)
}

// App returns the latest rebuilt framework.App.
func (l *Live) App() *framework.App {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.app
}

// Journal returns the underlying journal.
func (l *Live) Journal() journal.Journal { return l.journal }

// Subscribe returns a channel of events and an unsubscribe function.
func (l *Live) Subscribe() (<-chan Event, func()) {
	return l.bus.Subscribe()
}

var securityHeaders = middleware.SecurityHeaders(middleware.SecurityHeadersConfig{
	ContentSecurityPolicy: "default-src 'self'; style-src 'self' 'unsafe-inline'; " +
		"img-src 'self' data:; object-src 'none'; form-action 'self'; " +
		"frame-ancestors 'none'; base-uri 'self'",
})

// ServeHTTP serves aux routes and falls through to the rebuilt app behind securityHeaders.
func (l *Live) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Kiln-Server", "kiln")
	securityHeaders(http.Handler(l.aux)).ServeHTTP(w, r)
}

func (l *Live) serveApp(w http.ResponseWriter, r *http.Request) {
	l.mu.RLock()
	app := l.app
	fallback := l.fallbackHTML
	fallbackFn := l.fallbackFunc
	l.mu.RUnlock()

	if fallbackFn != nil && fallback == "" {
		fallback = fallbackFn(r)
	}

	if fallback != "" && wantsHTML(r) {
		headers := w.Header().Clone()
		fw := &fallbackWriter{ResponseWriter: w}
		app.Router().ServeHTTP(fw, r)
		if fw.code == http.StatusNotFound {
			h := w.Header()
			clear(h)
			maps.Copy(h, headers)
			h.Set("Content-Type", "text/html; charset=utf-8")
			h.Set("Cache-Control", "no-store")
			fmt.Fprint(w, fallback)
		}
		return
	}
	app.Router().ServeHTTP(w, r)
}

func wantsHTML(r *http.Request) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	matches, present := mediatype.AcceptsAnyHeader(r.Header, "text/html", "*/*")
	return matches || !present
}
