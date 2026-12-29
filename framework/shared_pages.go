package framework

import (
	"context"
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
	StartPageCDN()
	StopPageCDN(ctx context.Context) error
}

type pageSink struct {
	hosts  atomic.Pointer[map[string][]sharedPageHost] // by entity, replaced whole
	refuse sync.Once
}

func (s *pageSink) changed(a *App, ctx context.Context, entity, id string) {
	hosts := s.hosts.Load()
	if hosts == nil {
		return
	}
	for _, h := range (*hosts)[entity] {
		if err := h.BustPages(ctx, entity+":"+id); err != nil {
			s.refuse.Do(func() {
				a.Logger().Error("framework: a CRUD write dropped no shared page; they stay until their MaxAge", "entity", entity, "err", err)
			})
		}
	}
}

// writeSink tells live data and shared pages about every CRUD write.
type writeSink struct {
	live lazyLiveSink
	app  *App
}

var _ changesink.Sink = writeSink{}

func (s writeSink) Active() bool { return s.live.Active() || s.app.pages.hosts.Load() != nil }

func (s writeSink) ByColumns(entity string) []string { return s.live.ByColumns(entity) }

func (s writeSink) Changed(ctx context.Context, entity, id string, values map[string]any) {
	s.live.Changed(ctx, entity, id, values)
	s.app.pages.changed(s.app, ctx, entity, id)
}

func (a *App) wireMountSharedPages(m Mountable) {
	h, ok := m.(sharedPageHost)
	if !ok {
		return
	}
	h.AddSharedContext(a.sharedContext)
	entities := h.SharedEntities()
	if len(entities) > 0 {
		a.pages.add(h, entities)
	}
	a.OnStart(func(context.Context) error {
		if err := a.checkSharedEntities(entities); err != nil {
			return err
		}
		if a.role != RoleWorker {
			h.StartPageCDN()
		}
		return nil
	})
	a.lc.PrependDrainer(lifecycle.DrainFunc(h.StopPageCDN))
}

// sharedContext puts on ctx what the default middleware gives every request alike.
func (a *App) sharedContext(ctx context.Context) context.Context {
	a.flagMu.Lock()
	defer a.flagMu.Unlock()
	return featureflag.WithEvaluator(WithDBContext(ctx, a.DB), a.flagEval)
}

func (s *pageSink) add(h sharedPageHost, entities []string) {
	next := map[string][]sharedPageHost{}
	if held := s.hosts.Load(); held != nil {
		next = maps.Clone(*held)
	}
	for _, name := range entities {
		next[name] = append(slices.Clone(next[name]), h)
	}
	s.hosts.Store(&next)
}

func (a *App) checkSharedEntities(entities []string) error {
	for _, name := range entities {
		if _, err := a.Registry.Get(name); err != nil {
			return fmt.Errorf("framework: an app.Shared screen lists the entity %q, which is not registered, so no write would drop its page; list what is not an entity under Tags", name)
		}
	}
	return nil
}
