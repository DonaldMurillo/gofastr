package harness

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/DonaldMurillo/gofastr/core/textsafe"

	xcontext "github.com/DonaldMurillo/gofastr/framework/experimental/harness/context"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control/multiplex"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control/resources"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/engine"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/hook"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/ids"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/logging"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/memory"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/profile"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/provider"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/provider/credstore"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/provider/helper"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/provider/openrouter"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/provider/zai"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/session"
	sqlitesession "github.com/DonaldMurillo/gofastr/framework/experimental/harness/session/sqlite"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/skill"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/tool"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/tool/builtins"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/tool/permission"
)

// Config is the input to New.
type Config struct {
	// Profile is required.
	Profile *profile.Profile
	// WorkingDir is where project context and project skills are read from.
	WorkingDir string
	// XDGConfig holds credentials, the salt, permissions.json and user skills; XDGState holds sessions.db and memory.
	XDGConfig string
	XDGState  string
	// SkillSearchPaths replaces the default user and project skill directories when set.
	SkillSearchPaths []string
	// Logger defaults to info level on stderr.
	Logger *logging.Logger
	// AllowProjectHooks lets hooks with Source "project" register.
	AllowProjectHooks bool
	// CredstorePass derives the credstore key when MachineKey is not a 32-byte key.
	CredstorePass string
	// MachineKey is used as the credstore key as-is when it is 32 bytes.
	MachineKey []byte
}

// Harness holds the subsystems New wires together.
type Harness struct {
	Config Config
	Logger *logging.Logger

	Providers []provider.Provider
	Tools     *tool.Registry
	Skills    *skill.Registry
	Memory    *memory.Store
	Hooks     *hook.Runner
	Sessions  session.Store
	Creds     credstore.Store
	Helper    helper.Helper
	Perms     *permission.Engine
	Context   *xcontext.Reader

	Mux     *multiplex.Mux
	Catalog *resources.Catalog

	sessionMu   sync.Mutex
	sessionRuns []sessionRun
	shutdown    bool
}

// ErrShutdown is CreateSession's error once Shutdown has begun.
var ErrShutdown = errors.New("harness: shut down")

var shutdownDrainTimeout = 10 * time.Second

type (
	sessionRun struct {
		id      ids.SessionID
		bus     *engine.Bus
		cancel  context.CancelFunc
		persist *persistRun
	}
	persistRun struct {
		done     chan struct{}
		mu       sync.Mutex
		failed   int
		firstErr error
	}
)

func (p *persistRun) err(session ids.SessionID) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.failed == 0 {
		return nil
	}
	return fmt.Errorf("harness: session %s: %d event(s) not persisted: %w", session, p.failed, p.firstErr)
}

// New builds every subsystem from cfg and returns a Harness ready for CreateSession; it errors when no Profile is given or no credstore key can be derived.
func New(cfg Config) (*Harness, error) {
	if cfg.Profile == nil {
		return nil, errors.New("harness: Profile required")
	}
	if cfg.Logger == nil {
		cfg.Logger = logging.New(os.Stderr, logging.LevelInfo)
	}
	h := &Harness{
		Config: cfg, Logger: cfg.Logger, Mux: multiplex.New(), Catalog: resources.NewCatalog(),
		Context: &xcontext.Reader{WorkingDir: cfg.WorkingDir, Sources: cfg.Profile.ContextSources},
		Tools:   tool.NewRegistry(), Hooks: hook.New(), Perms: permission.New(nil),
	}
	h.Hooks.AllowProjectHooks = cfg.AllowProjectHooks
	h.initSkillsAndPerms(cfg)
	if err := h.Tools.Register(context.Background(), builtins.Source{EnabledPacks: cfg.Profile.ToolPacks}); err != nil {
		return nil, fmt.Errorf("harness: register built-in tools: %w", err)
	}
	if err := h.initStores(cfg); err != nil {
		return nil, err
	}
	h.Catalog.Tools, h.Catalog.Providers, h.Catalog.Skills = h.Tools, h.Providers, h.Skills.Tier1Catalog
	return h, nil
}

func (h *Harness) initSkillsAndPerms(cfg Config) {
	paths := cfg.SkillSearchPaths
	if len(paths) == 0 {
		paths = []string{filepath.Join(cfg.XDGConfig, "skills"), filepath.Join(cfg.WorkingDir, ".gofastr", "harness", "skills")}
	}
	h.Skills = skill.NewRegistry(paths...)
	if err := h.Skills.Load(); err != nil {
		h.Logger.Warn("skill load partial failure", "err", err.Error())
	}
	h.Perms.PersistencePath = filepath.Join(cfg.XDGConfig, "permissions.json")
	if wd, err := os.Getwd(); err == nil {
		h.Perms.WorkingDir = wd
	}
	if err := h.Perms.LoadPersistentRules(); err != nil {
		h.Logger.Warn("permission persistence: load failed", "err", err)
	}
}

func (h *Harness) initStores(cfg Config) error {
	key, err := credstore.DirKey(cfg.XDGConfig, cfg.MachineKey, cfg.CredstorePass)
	if err != nil {
		return fmt.Errorf("harness: derive credstore key: %w", err)
	}
	store, err := credstore.OpenDir(cfg.XDGConfig, key)
	if err != nil {
		return fmt.Errorf("harness: credstore: %w", err)
	}
	h.Creds, h.Helper = store, helper.NewInProcess(store)
	h.Providers = []provider.Provider{
		&openrouter.Provider{APIKey: providerKey(store, "openrouter", "OPENROUTER_API_KEY")},
		&zai.Provider{APIKey: providerKey(store, "zai", "ZAI_API_KEY"), CodingPlan: os.Getenv("ZAI_CODING_PLAN") == "1" || os.Getenv("ZAI_CODING_PLAN") == "true"},
	}
	if h.Sessions, err = sqlitesession.Open(filepath.Join(cfg.XDGState, "sessions.db")); err != nil {
		return fmt.Errorf("harness: session store: %w", err)
	}
	if h.Memory, err = memory.New(filepath.Join(cfg.XDGState, "memory")); err != nil {
		return fmt.Errorf("harness: memory: %w", err)
	}
	return nil
}

func providerKey(store credstore.Store, prov, envVar string) string {
	if k, err := store.Get(prov, "default"); err == nil {
		return k
	}
	return os.Getenv(envVar)
}

// CreateSession starts an engine for prov and model whose events are persisted, and returns its SessionID; after Shutdown has begun it returns ErrShutdown.
func (h *Harness) CreateSession(prov provider.Provider, model string) (ids.SessionID, error) {
	h.sessionMu.Lock()
	defer h.sessionMu.Unlock()
	if h.shutdown {
		return "", ErrShutdown
	}
	session := ids.NewSessionID()
	bus := engine.NewBus(session)
	disp := engine.NewDispatcher(bus, h.Tools, engine.PermissionMiddleware(bus, h.Perms, h.Mux, session, 0))
	e := engine.NewEngine(session, bus, prov, model, disp)
	e.Middleware, e.Tools = h.buildRequestMiddleware(), h.toolSchemas()
	h.Mux.RegisterEngine(e)
	h.Catalog.RegisterEngine(e)

	ctx, cancel := context.WithCancel(context.Background())
	ch := bus.SubscribeAll(ctx)
	if h.Sessions != nil {
		bus.SetLog(h.Sessions)
	}
	pr := &persistRun{done: make(chan struct{})}
	go func() {
		defer close(pr.done)
		for env := range ch {
			if err := h.appendEventGuarded(ctx, env); err != nil {
				pr.mu.Lock()
				if pr.failed++; pr.firstErr == nil {
					pr.firstErr = err
				}
				pr.mu.Unlock()
			}
		}
	}()
	h.sessionRuns = append(h.sessionRuns, sessionRun{id: session, bus: bus, cancel: cancel, persist: pr})
	return session, nil
}

func (h *Harness) toolSchemas() []provider.ToolSchema {
	if h.Tools == nil {
		return nil
	}
	tools := h.Tools.List()
	out := make([]provider.ToolSchema, len(tools))
	for i, t := range tools {
		out[i] = provider.ToolSchema{Name: t.Name(), Description: t.Description(), InputSchema: t.InputSchema()}
	}
	return out
}

func (h *Harness) buildRequestMiddleware() []engine.RequestMiddleware {
	mws := []engine.RequestMiddleware{engine.SystemPromptMiddleware(h.Config.Profile.PromptHeader)}
	if h.Context != nil {
		mws = append(mws, engine.ContextInjectionMiddleware(func(context.Context) []engine.ContextSection {
			sections, err := h.Context.Read()
			if err != nil {
				return nil
			}
			out := make([]engine.ContextSection, len(sections))
			for i, s := range sections {
				out[i] = engine.ContextSection{Name: s.Source, Content: s.Body}
			}
			return out
		}))
	}
	return mws
}

func (h *Harness) appendEventGuarded(ctx context.Context, env control.EventEnvelope) (err error) {
	defer func() {
		if r := recover(); r != nil {
			slog.Error("harness: session store AppendEvent panicked; event dropped", "session", env.Session, "kind", env.Kind, "panic", textsafe.Recovered(r))
			err = errors.New("session store AppendEvent panicked")
		}
	}()
	return h.Sessions.AppendEvent(ctx, env)
}

// Shutdown closes every session, waits a bounded time for queued events to persist, closes the session store, and returns every append and close error.
func (h *Harness) Shutdown() error {
	h.sessionMu.Lock()
	h.shutdown = true
	runs := h.sessionRuns
	h.sessionRuns = nil
	h.sessionMu.Unlock()

	for _, r := range runs {
		if r.bus != nil {
			r.bus.Close()
		}
	}
	var errs []error
	limit := time.NewTimer(shutdownDrainTimeout)
	defer limit.Stop()
	expired := false
	for _, r := range runs {
		if r.persist != nil {
			errs = append(errs, waitPersist(r, limit.C, &expired))
		}
	}
	for _, r := range runs {
		if r.cancel != nil {
			r.cancel()
		}
		if h.Mux != nil {
			h.Mux.UnregisterEngine(r.id)
		}
		if h.Catalog != nil {
			h.Catalog.UnregisterEngine(r.id)
		}
	}
	if h.Sessions != nil {
		errs = append(errs, h.Sessions.Close())
	}
	return errors.Join(errs...)
}

func waitPersist(r sessionRun, deadline <-chan time.Time, expired *bool) error {
	if !*expired {
		select {
		case <-r.persist.done:
			return r.persist.err(r.id)
		case <-deadline:
			*expired = true
		}
	}
	select {
	case <-r.persist.done:
		return r.persist.err(r.id)
	default:
		return errors.Join(fmt.Errorf("harness: session %s: persist loop still writing after %s; later events not persisted", r.id, shutdownDrainTimeout), r.persist.err(r.id))
	}
}
