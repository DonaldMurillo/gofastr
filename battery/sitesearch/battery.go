package sitesearch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	coreapp "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/static"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"github.com/DonaldMurillo/gofastr/internal/devmode"
	"github.com/DonaldMurillo/gofastr/internal/searchmode"
)

// Config configures the battery.
type Config struct {
	// Groups label results by URL prefix ("/docs/" → "Docs"), on whole path
	// segments ("/doc" never labels "/docs"); the longest matching prefix
	// wins.
	Groups []Group
	// Exclude keeps pages out of the index by path: "/lab" covers "/lab" and
	// every page under it, never "/labs".
	Exclude []string
	// Sources add pages no route renders (records from a database, an
	// external changelog).
	Sources []Source
	// MaxAge is how old the live index may get: a query that finds it older
	// starts one rebuild in the background and is answered from the old index
	// meanwhile.
	MaxAge time.Duration
}

// Group labels results under one URL prefix.
type Group struct {
	Prefix, Label string
}

// Source returns pages to index beside the rendered routes.
type Source func(ctx context.Context) ([]Page, error)

const (
	maxQueryBytes = 256
	defaultLimit  = 8
	maxLimit      = 20
)

const buildRetry = 30 * time.Second

// Battery serves a full-text index of the app's rendered pages.
type Battery struct {
	cfg Config
	app atomic.Pointer[framework.App]

	building   chan struct{}
	mu         sync.Mutex
	idx        *Index
	files      map[string][]byte
	builtAt    time.Time
	failed     error
	failedAt   time.Time
	rebuilding bool

	exportPages []Page

	life        sync.Mutex
	warm        chan struct{}
	rebuilt     chan struct{}
	stopRebuild context.CancelFunc
	stopped     bool
}

// New returns a site search battery.
func New(cfg Config) *Battery {
	if cfg.MaxAge < 0 {
		panic("sitesearch: negative Config.MaxAge")
	}
	return &Battery{cfg: cfg, building: make(chan struct{}, 1)}
}

// Indexing reports whether ctx belongs to an in-process site search index
// crawl. Pages may use it to skip building subtrees already marked with
// IgnoreAttr or omitted from extraction without changing indexed text.
func Indexing(ctx context.Context) bool { return searchmode.ContentOnly(ctx) }

func (b *Battery) lockBuild(ctx context.Context) error {
	select {
	case b.building <- struct{}{}:
		return nil
	default:
	}
	select {
	case b.building <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (b *Battery) unlockBuild() { <-b.building }

// Name implements framework.Battery.
func (b *Battery) Name() string { return "sitesearch" }

// Init implements framework.Battery: it registers the query endpoint and
// the index files.
func (b *Battery) Init(app *framework.App) error {
	b.app.Store(app)
	r := app.Router()
	r.Get(Root+"query", http.HandlerFunc(b.serveQuery))
	r.Get(Root+"{file}", http.HandlerFunc(b.serveFile))
	return nil
}

// OnStart implements framework.BatteryLifecycle: it builds the index in
// the background, so the first query does not wait for every page to
// render.
func (b *Battery) OnStart(ctx context.Context) error {
	done := make(chan struct{})
	b.life.Lock()
	b.warm = done
	b.life.Unlock()
	app := b.app.Load()
	go func() {
		defer close(done)
		defer func() {
			if r := recover(); r != nil {
				app.Logger().Error("sitesearch: index build panicked", "panic", textsafe.Recovered(r))
			}
		}()
		if _, err := b.Index(ctx); err != nil && ctx.Err() == nil {
			app.Logger().Warn("sitesearch: index build failed; the next query retries", "err", err)
		} else if err == nil && devmode.ProductionRuntime() {
			runtime.GC()
			debug.FreeOSMemory()
		}
	}()
	return nil
}

// OnStop implements framework.BatteryLifecycle: it waits for the build
// OnStart began, so shutdown does not close what the build renders with,
// and ends a background rebuild and waits for it.
func (b *Battery) OnStop(ctx context.Context) error {
	b.life.Lock()
	b.stopped = true
	warm, rebuilt := b.warm, b.rebuilt
	if b.stopRebuild != nil {
		b.stopRebuild()
	}
	b.life.Unlock()
	for _, done := range []chan struct{}{warm, rebuilt} {
		if done == nil {
			continue
		}
		select {
		case <-done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

// Refresh rebuilds the live index from the current pages; a content
// change that does not restart the server calls it.
func (b *Battery) Refresh(ctx context.Context) error {
	if err := b.lockBuild(ctx); err != nil {
		return err
	}
	defer b.unlockBuild()
	_, err := b.renderAndSettle(ctx)
	return err
}

// Index returns the live index, building it on first use.
func (b *Battery) Index(ctx context.Context) (*Index, error) {
	return b.currentIndex(ctx)
}

func (b *Battery) currentIndex(ctx context.Context) (*Index, error) {
	b.mu.Lock()
	if idx := b.idx; idx != nil {
		if b.expired() {
			b.rebuild()
		}
		b.mu.Unlock()
		return idx, nil
	}
	b.mu.Unlock()

	if err := b.lockBuild(ctx); err != nil {
		return nil, err
	}
	defer b.unlockBuild()
	b.mu.Lock()
	idx, failed := b.idx, b.failed
	retry := failed != nil && time.Since(b.failedAt) < buildRetry
	b.mu.Unlock()
	if idx != nil {
		return idx, nil
	}
	if retry {
		return nil, failed
	}
	return b.renderAndSettle(ctx)
}

func (b *Battery) currentFiles(ctx context.Context) (map[string][]byte, error) {
	idx, err := b.currentIndex(ctx)
	if err != nil {
		return nil, err
	}
	b.mu.Lock()
	if b.idx == idx && b.files != nil {
		files := b.files
		b.mu.Unlock()
		return files, nil
	}
	b.mu.Unlock()

	files, err := idx.Files()
	if err != nil {
		return nil, err
	}
	b.mu.Lock()
	if b.idx == idx && b.files == nil {
		b.files = files
	} else if b.idx == idx {
		files = b.files
	}
	b.mu.Unlock()
	return files, nil
}

var errBuildPanicked = errors.New("sitesearch: index build panicked")

func (b *Battery) renderAndSettle(ctx context.Context) (idx *Index, err error) {
	err = errBuildPanicked
	defer func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		b.settle(ctx, idx, err)
	}()
	return b.render(ctx)
}

func (b *Battery) settle(ctx context.Context, idx *Index, err error) {
	if err != nil {
		if ctx.Err() == nil {
			b.failed, b.failedAt = err, time.Now()
		}
		return
	}
	b.idx, b.files, b.builtAt, b.failed = idx, nil, time.Now(), nil
}

func (b *Battery) expired() bool {
	return b.cfg.MaxAge > 0 && time.Since(b.builtAt) >= b.cfg.MaxAge && !b.rebuilding &&
		(b.failed == nil || time.Since(b.failedAt) >= buildRetry)
}

func (b *Battery) rebuild() {
	b.life.Lock()
	defer b.life.Unlock()
	if b.stopped {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	b.rebuilt, b.stopRebuild, b.rebuilding = done, cancel, true
	app := b.app.Load()
	go func() {
		defer close(done)
		defer cancel()
		defer func() {
			if r := recover(); r != nil {
				app.Logger().Error("sitesearch: index rebuild panicked", "panic", textsafe.Recovered(r))
			}
			b.mu.Lock()
			b.rebuilding = false
			b.mu.Unlock()
		}()
		if b.lockBuild(ctx) != nil {
			return
		}
		defer b.unlockBuild()
		if _, err := b.renderAndSettle(ctx); err != nil && ctx.Err() == nil {
			app.Logger().Warn("sitesearch: index rebuild failed; serving the old index", "err", err)
		}
	}()
}

func (b *Battery) render(caller context.Context) (*Index, error) {
	app := b.app.Load()
	if app == nil {
		return nil, fmt.Errorf("sitesearch: battery not initialized")
	}
	host := mountedHost(app)
	if host == nil {
		return nil, fmt.Errorf("sitesearch: no mounted uihost.UIHost to render pages from")
	}
	ctx, done := anonymous(caller)
	defer done()
	idx := &Index{}
	ib := newIndexBuilder()
	if err := b.collectPages(ctx, app, host, idx, ib); err != nil {
		return nil, fmt.Errorf("sitesearch: render pages: %w", err)
	}
	if err := b.addSources(ctx, idx, ib); err != nil {
		return nil, err
	}
	ib.finish(idx)
	if caller.Err() != nil {
		return nil, caller.Err()
	}
	return idx, nil
}

func (b *Battery) collectPages(ctx context.Context, app *framework.App, host *uihost.UIHost, idx *Index, ib *indexBuilder) error {
	return static.Walk(searchmode.WithContentOnly(ctx), host, b.excluded, func(path, page string, err error) error {
		if err != nil {
			if ctx.Err() != nil {
				return err
			}
			app.Logger().Warn("sitesearch: page left out of the index", "path", path, "err", textsafe.StripUnsafe(err.Error()))
			return nil
		}
		if !anonymousPageAllowed(ctx, host, path) {
			return nil
		}
		p, ok, err := b.extract(path, page)
		if err != nil {
			return err
		}
		if ok {
			ib.addPage(idx, p)
		}
		return nil
	})
}

func anonymous(ctx context.Context) (context.Context, context.CancelFunc) {
	c, cancel := context.WithCancel(context.Background())
	stop := context.AfterFunc(ctx, cancel)
	return c, func() { stop(); cancel() }
}

func anonymousPageAllowed(ctx context.Context, host *uihost.UIHost, path string) bool {
	if host == nil || host.App == nil {
		return true
	}
	if req, err := http.NewRequestWithContext(ctx, http.MethodGet, coreapp.EscapeRoutePath(path), nil); err == nil {
		ctx = coreapp.WithRequest(ctx, req)
	}
	d, ok, err := host.App.PagePolicy(ctx, path)
	if !ok {
		return true
	}
	if err != nil {
		return false
	}
	return d.Kind == coreapp.DecisionAllow
}

func mountedHost(app *framework.App) *uihost.UIHost {
	for _, m := range app.Mountables() {
		if h, ok := m.(*uihost.UIHost); ok {
			return h
		}
	}
	return nil
}

func (b *Battery) extract(path, page string) (Page, bool, error) {
	p, ok, err := extractHosted(path, strings.NewReader(page))
	if err != nil {
		return Page{}, false, fmt.Errorf("sitesearch: extract %q: %w", path, err)
	}
	if ok && p.Group == "" {
		p.Group = b.group(path)
	}
	return p, ok, nil
}

func (b *Battery) group(path string) string {
	best, label := -1, ""
	for _, g := range b.cfg.Groups {
		if under(path, g.Prefix) && len(g.Prefix) > best {
			best, label = len(g.Prefix), g.Label
		}
	}
	return label
}

func (b *Battery) addSources(ctx context.Context, idx *Index, ib *indexBuilder) error {
	for _, src := range b.cfg.Sources {
		extra, err := src(ctx)
		if err != nil {
			return fmt.Errorf("sitesearch: source: %w", err)
		}
		for _, p := range extra {
			if b.excluded(p.URL) {
				continue
			}
			if p.Group == "" {
				p.Group = b.group(p.URL)
			}
			if len(p.Sections) == 0 {
				p.Sections = []Section{{}}
			}
			ib.addPage(idx, p)
		}
	}
	return nil
}

func (b *Battery) buildIndex(ctx context.Context, pages []Page) (*Index, error) {
	idx := &Index{}
	ib := newIndexBuilder()
	for _, p := range pages {
		ib.addPage(idx, p)
	}
	if err := b.addSources(ctx, idx, ib); err != nil {
		return nil, err
	}
	ib.finish(idx)
	return idx, nil
}

// ExportStart implements static.Contributor: it drops the pages a build
// that failed partway collected.
func (b *Battery) ExportStart(context.Context) error {
	b.mu.Lock()
	b.exportPages = nil
	b.mu.Unlock()
	return nil
}

// ExportPage implements static.Contributor: it indexes one exported page.
func (b *Battery) ExportPage(path, html string) error {
	if b.excluded(path) {
		return nil
	}
	if app := b.app.Load(); app != nil && !anonymousPageAllowed(context.Background(), mountedHost(app), path) {
		return nil
	}
	p, ok, err := b.extract(path, html)
	if err != nil || !ok {
		return err
	}
	b.mu.Lock()
	b.exportPages = append(b.exportPages, p)
	b.mu.Unlock()
	return nil
}

// ExportFiles implements static.Contributor: it returns the index the
// exported pages make, keyed under Root.
func (b *Battery) ExportFiles(ctx context.Context) (map[string][]byte, error) {
	b.mu.Lock()
	pages := b.exportPages
	b.exportPages = nil
	b.mu.Unlock()
	ctx, done := anonymous(ctx)
	defer done()
	idx, err := b.buildIndex(ctx, pages)
	if err != nil {
		return nil, err
	}
	files, err := idx.Files()
	if err != nil {
		return nil, err
	}
	out := make(map[string][]byte, len(files))
	for name, body := range files {
		out[Root+name] = body
	}
	return out, nil
}

func (b *Battery) excluded(path string) bool {
	for _, e := range b.cfg.Exclude {
		if under(path, e) {
			return true
		}
	}
	return false
}

func under(path, prefix string) bool {
	prefix = strings.TrimRight(prefix, "/")
	return path == prefix || strings.HasPrefix(path, prefix+"/")
}

func (b *Battery) serveQuery(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query().Get("q")
	if len(q) > maxQueryBytes {
		i18n.HTTPError(w, r, http.StatusRequestURITooLong, reasonQueryTooLong)
		return
	}
	limit := defaultLimit
	if s := r.URL.Query().Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 {
			i18n.HTTPError(w, r, http.StatusBadRequest, reasonBadLimit)
			return
		}
		limit = min(n, maxLimit)
	}
	idx, err := b.Index(r.Context())
	if err != nil {
		i18n.HTTPError(w, r, http.StatusServiceUnavailable, reasonIndexUnavailable)
		return
	}
	results := idx.Search(q, limit)
	if results == nil {
		results = []Result{}
	}
	var buf bytes.Buffer
	if err := json.NewEncoder(&buf).Encode(map[string]any{"results": results}); err != nil {
		i18n.HTTPError(w, r, http.StatusInternalServerError, i18n.StatusPhrase(http.StatusInternalServerError))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(buf.Bytes())
}

func (b *Battery) serveFile(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("file")
	files, err := b.currentFiles(r.Context())
	body, ok := files[name]
	if err != nil {
		i18n.HTTPError(w, r, http.StatusServiceUnavailable, reasonIndexUnavailable)
		return
	}
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if name == "manifest.json" {
		w.Header().Set("Cache-Control", "no-cache")
	} else {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	}
	_, _ = w.Write(body)
}

var (
	_ framework.Battery  = (*Battery)(nil)
	_ static.Contributor = (*Battery)(nil)
)
