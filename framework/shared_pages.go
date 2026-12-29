package framework

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/DonaldMurillo/gofastr/core/featureflag"
	"github.com/DonaldMurillo/gofastr/framework/internal/changesink"
	"github.com/DonaldMurillo/gofastr/framework/lifecycle"
)

// sharedPageHost is what the App needs of a mounted host with app.Shared screens.
type sharedPageHost interface {
	SharedEntities() []string
	AddSharedContext(func(context.Context) context.Context)
	BustPages(ctx context.Context, tags ...string) error
	BustAllPages(ctx context.Context) error
	StartPageCDN()
	StopSharedPagesLast() (stop func(context.Context) error)
}

type pageSink struct {
	mu      sync.Mutex
	mounted []sharedPageHost
	hosts   atomic.Pointer[map[string][]sharedPageHost] // by entity, replaced whole
}

func (s *pageSink) changed(ctx context.Context, entity, id string) error {
	hosts := s.hosts.Load()
	if hosts == nil {
		return nil
	}
	tag := entity
	if id != "" {
		tag += ":" + id
	}
	for _, h := range (*hosts)[entity] {
		if err := h.BustPages(ctx, tag); err != nil {
			return fmt.Errorf("framework: shared pages show %s, so this write must drop them: %w", entity, err)
		}
	}
	return nil
}

func (s *pageSink) mount(h sharedPageHost) {
	s.mu.Lock()
	s.mounted = append(s.mounted, h)
	s.mu.Unlock()
}

func (s *pageSink) sync() (entities []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := map[string][]sharedPageHost{}
	for _, h := range s.mounted {
		for _, name := range h.SharedEntities() {
			next[name] = append(next[name], h)
		}
	}
	if len(next) == 0 {
		s.hosts.Store(nil)
		return nil
	}
	s.hosts.Store(&next)
	return slices.Sorted(maps.Keys(next))
}

func (s *pageSink) bustAll(ctx context.Context) error {
	s.mu.Lock()
	mounted := slices.Clone(s.mounted)
	s.mu.Unlock()
	var errs []error
	for _, h := range mounted {
		errs = append(errs, h.BustAllPages(ctx))
	}
	return errors.Join(errs...)
}

// writeSink tells live data and shared pages about every CRUD write.
type writeSink struct {
	live lazyLiveSink
	app  *App
}

var _ changesink.Sink = writeSink{}

func (s writeSink) Active() bool { return s.live.Active() || s.app.pages.hosts.Load() != nil }

func (s writeSink) ByColumns(entity string) []string { return s.live.ByColumns(entity) }

func (s writeSink) Changed(ctx context.Context, entity, id string, values map[string]any) error {
	if err := s.app.pages.changed(ctx, entity, id); err != nil {
		return err
	}
	s.live.Changed(ctx, entity, id, values)
	return nil
}

func (a *App) wireMountSharedPages(m Mountable) {
	h, ok := m.(sharedPageHost)
	if !ok {
		return
	}
	h.AddSharedContext(a.sharedContext)
	a.pages.mount(h)
	a.pages.sync()
	a.OnStart(func(context.Context) error {
		if err := a.syncSharedEntities(); err != nil {
			return err
		}
		if a.role != RoleWorker {
			h.StartPageCDN()
		}
		return nil
	})
	// Appended: every queue, cron and relay is prepended, and their last jobs still write.
	stop := h.StopSharedPagesLast()
	a.lc.AppendDrainer(lifecycle.DrainFunc(func(ctx context.Context) error {
		return a.drainWithDeadline(ctx, "shared pages stop", func() error { return stop(ctx) },
			"shared pages stop abandoned after the drain deadline")
	}))
}

// sharedContext puts on ctx what the default middleware gives every request alike.
func (a *App) sharedContext(ctx context.Context) context.Context {
	a.flagMu.Lock()
	defer a.flagMu.Unlock()
	return featureflag.WithEvaluator(WithDBContext(ctx, a.DB), a.flagEval)
}

func (a *App) syncSharedEntities() error {
	for _, name := range a.pages.sync() {
		if _, err := a.Registry.Get(name); err != nil {
			return fmt.Errorf("framework: an app.Shared screen lists the entity %q, which is not registered, so no write would drop its page; list what is not an entity under Tags", name)
		}
	}
	return nil
}
