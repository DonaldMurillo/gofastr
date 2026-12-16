package framework

import (
	"context"
	"crypto/rand"
	"database/sql"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/filter"
	"github.com/DonaldMurillo/gofastr/framework/internal/livehub"
	"github.com/DonaldMurillo/gofastr/framework/live"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

const livePurpose = "gofastr/live/region/v1"

// liveState is the App's live data hub and how it was configured.
type liveState struct {
	hub                  *livehub.Hub
	handle               *live.Live
	minWindow, maxWindow time.Duration
	attach               sync.Once
}

// WithLiveWindow bounds the window over which live stale frames batch: a
// frame goes out at once after a quiet spell, then frames batch over a
// window that grows from min to max under load. The defaults are 100 ms
// and 400 ms. Island updates are never held back by it.
func WithLiveWindow(min, max time.Duration) AppOption {
	return func(a *App) { a.live.minWindow, a.live.maxWindow = min, max }
}

// Live returns the App's live data registry: its regions, fields and
// mutations, and Changed for writes outside the CRUD routes. The sync and
// mutation endpoints and the stream hooks attach on the first
// registration.
func (a *App) Live() *live.Live { return a.live.handle }

// buildLive creates the hub and joins it to the fanout, so a replica that
// registers nothing still sends its writes to the replicas that do.
func (a *App) buildLive() {
	h := livehub.New(livehub.Env{
		Keys:      a.liveKeys(),
		Reader:    a.liveReader,
		KeyColumn: a.liveKeyColumn,
		CheckID:   a.liveCheckID,
		InTx: func(ctx context.Context, fn func(ctx context.Context) error) error {
			return a.InTx(ctx, func(ctx context.Context, _ *sql.Tx) error { return fn(ctx) })
		},
		Activate: a.activateLive,
		Logger:   a.Logger(),
	})
	if a.live.minWindow > 0 {
		h.SetWindow(a.live.minWindow, a.live.maxWindow)
	}
	a.live.hub = h
	a.live.handle = livehub.NewLive(h).(*live.Live)
	if a.fanout != nil {
		stop, err := h.SetFanout(a.fanout)
		if err != nil {
			panic("framework: WithFanout: wiring live data: " + err.Error())
		}
		a.OnStop(func() error {
			stop()
			return nil
		})
	}
}

// activateLive serves the live endpoints and tracks the streams of every
// mounted UI host from the next request on, when every host is mounted.
func (a *App) activateLive() {
	h := a.live.hub
	a.router.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			a.live.attach.Do(a.attachLive)
			next.ServeHTTP(w, r)
		})
	})
	a.router.Post(livehub.SyncPath, http.HandlerFunc(h.ServeSync))
	a.router.Post(livehub.MutationPath("{name}"), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeMutation(w, r, r.PathValue("name"))
	}))
}

// liveKeys signs with the current secret and verifies with the previous
// ones. Without a secret it uses a per-boot key, which is enough for one
// replica: a restart only makes pages resync from scratch.
func (a *App) liveKeys() [][]byte {
	if len(a.secret) == 0 {
		key := make([]byte, 32)
		_, _ = rand.Read(key)
		return [][]byte{key}
	}
	keys := [][]byte{deriveKey(a.secret, livePurpose)}
	for _, p := range a.previousSecrets {
		keys = append(keys, deriveKey(p, livePurpose))
	}
	return keys
}

// attachLive tracks the streams of every mounted UI host.
func (a *App) attachLive() {
	for _, m := range a.mountables {
		if ui, ok := m.(*uihost.UIHost); ok && ui.Islands != nil {
			a.live.hub.Attach(ui.Islands)
		}
	}
}

// liveCheckID refuses an id that is not a value of name's key, as the
// record routes read it: an integer key takes canonical decimal, and
// every typed key column takes only a value its type binds.
func (a *App) liveCheckID(name, id string) error {
	ent, err := a.Registry.Get(name)
	if err != nil {
		return err
	}
	cols := ent.KeyColumns()
	fields := entity.ValueFields(a.Registry, ent)
	if _, err := entity.KeyValues(id, cols, fields); err != nil {
		return err
	}
	parts, err := entity.SplitKey(id, len(cols))
	if err != nil {
		return err
	}
	for i, col := range cols {
		j := slices.IndexFunc(fields, func(f schema.Field) bool { return f.Name == col })
		if j < 0 {
			continue
		}
		f := schema.Field{Name: col, Type: fields[j].Type}
		if _, err := filter.CoerceValue(col, f.Type, parts[i]); err != nil {
			return err
		}
		if f.Type == schema.UUID {
			if err := schema.Validate(f, parts[i]); err != nil {
				return err
			}
		}
	}
	return nil
}

func (a *App) liveKeyColumn(entity string) string {
	ent, err := a.Registry.Get(entity)
	if err != nil {
		return ""
	}
	if keys := ent.KeyColumns(); len(keys) == 1 {
		return keys[0]
	}
	return ""
}
