package framework

import (
	"context"
	"crypto/rand"
	"database/sql"
	"net/http"
	"sync"

	"github.com/DonaldMurillo/gofastr/framework/internal/livehub"
	"github.com/DonaldMurillo/gofastr/framework/live"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

const livePurpose = "gofastr/live/region/v1"

// liveState is the App's live data hub and how it was configured.
type liveState struct {
	hub    *livehub.Hub
	opts   []live.Option
	attach sync.Once
}

// WithLive configures live data regions and fields, such as
// live.Window. Live data works without it; the option only changes
// defaults.
func WithLive(opts ...live.Option) AppOption {
	return func(a *App) { a.live.opts = append(a.live.opts, opts...) }
}

// buildLive creates the hub, keys its descriptors from the app secret,
// serves its endpoints, puts it on every request and joins it to the
// fanout.
func (a *App) buildLive() {
	h := livehub.New(livehub.Env{
		Keys:      a.liveKeys(),
		Reader:    a.liveReader,
		KeyColumn: a.liveKeyColumn,
		InTx: func(ctx context.Context, fn func(ctx context.Context) error) error {
			return a.InTx(ctx, func(ctx context.Context, _ *sql.Tx) error { return fn(ctx) })
		},
		Logger: a.Logger(),
	})
	for _, opt := range a.live.opts {
		opt(h)
	}
	a.live.hub = h
	a.router.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			a.live.attach.Do(a.attachLive)
			next.ServeHTTP(w, r.WithContext(livehub.WithHub(r.Context(), h)))
		})
	})
	a.router.Post(livehub.SyncPath, http.HandlerFunc(h.ServeSync))
	a.router.Post(livehub.MutationPath("{name}"), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeMutation(w, r, r.PathValue("name"))
	}))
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

func (a *App) withLive(ctx context.Context) context.Context {
	if a.live.hub == nil || livehub.FromContext(ctx) != nil {
		return ctx
	}
	return livehub.WithHub(ctx, a.live.hub)
}

// attachLive tracks the streams of every mounted UI host. It runs once,
// on the first request, when every host is mounted.
func (a *App) attachLive() {
	for _, m := range a.mountables {
		if ui, ok := m.(*uihost.UIHost); ok && ui.Islands != nil {
			a.live.hub.Attach(ui.Islands)
		}
	}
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
