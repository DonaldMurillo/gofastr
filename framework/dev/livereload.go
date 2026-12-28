// Package dev holds the dev-mode-only helpers: livereload, the HTML script
// injector, the layout layer and the dev gates. Nothing here runs in production.
package dev

import (
	_ "embed"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/DonaldMurillo/gofastr/core/config"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/core/stream"
	"github.com/DonaldMurillo/gofastr/internal/devmode"
	"github.com/DonaldMurillo/gofastr/internal/gzembed"
)

// LiveReloadStreamURL is the SSE endpoint the dev client connects to.
// LiveReloadScriptURL is its client script, which swaps a new build into the page.
const (
	LiveReloadStreamURL = "/__livereload"
	LiveReloadScriptURL = "/__livereload.js"
)

//go:generate go run ../../internal/gzembed/cmd/packembed -out livereload.js.gz livereload.js

//go:embed livereload.js.gz
var liveReloadJSGZ []byte

var (
	liveReloadJSOnce sync.Once
	liveReloadJSVal  string
)

func liveReloadJS() string {
	liveReloadJSOnce.Do(func() {
		liveReloadJSVal = gzembed.String(liveReloadJSGZ)
	})
	return liveReloadJSVal
}

// LiveReloadExposeEnv keeps the livereload stream on a non-loopback listener.
const LiveReloadExposeEnv = "GOFASTR_DEV_LIVERELOAD_EXPOSE"

// LiveReloadKept reports whether a listener keeps the livereload stream: always on a loopback bind, elsewhere only with LiveReloadExposeEnv set.
func LiveReloadKept(loopback bool) bool {
	return loopback || config.EnvBool(LiveReloadExposeEnv)
}

var heartbeatInterval = 25 * time.Second

// LiveReloadEnabled reports whether livereload should auto-wire: GOFASTR_DEV
// is truthy, GOFASTR_ENV is not production-like, and GOFASTR_DEV_LIVERELOAD
// is not false.
func LiveReloadEnabled() bool {
	return devFeatureEnabled("GOFASTR_DEV_LIVERELOAD")
}

func devFeatureEnabled(optOutEnv string) bool {
	return Enabled() && !devmode.OptedOut(optOutEnv)
}

func liveReloadScript() string {
	return "(() => {\n" + devmode.FollowJS + liveReloadJS() +
		"liveReload(" + strconv.FormatBool(!devmode.OptedOut("GOFASTR_DEV_SWAP")) + ");\n})();\n"
}

// Enabled reports whether the process runs under `gofastr dev`: GOFASTR_DEV
// is truthy and GOFASTR_ENV is not production-like.
func Enabled() bool {
	return devmode.Enabled()
}

var (
	registeredMu sync.Mutex
	registered   = map[*router.Router]*liveReloadRoute{}
)

type liveReloadRoute struct {
	build     string
	installed bool
	withdrawn atomic.Bool
}

// Withdrawal is what WithdrawLiveReload did.
type Withdrawal int

const (
	// NotRegistered: r has no livereload.
	NotRegistered Withdrawal = iota
	// Withdrawn: the stream on r now answers 404.
	Withdrawn
	// HostOwned: r serves its own livereload, left untouched.
	HostOwned
)

// WithdrawLiveReload makes the livereload stream on r answer 404 from now on.
func WithdrawLiveReload(r *router.Router) Withdrawal {
	registeredMu.Lock()
	defer registeredMu.Unlock()
	route, ok := registered[r]
	switch {
	case !ok:
		return NotRegistered
	case !route.installed:
		return HostOwned
	}
	route.withdrawn.Store(true)
	return Withdrawn
}

// RegisterLiveReload installs the SSE stream and client script on r and
// adds the client to the HTML injector. It is idempotent and installs
// nothing when r already has either route.
func RegisterLiveReload(r *router.Router) {
	route := claimLiveReload(r)
	if route == nil {
		return
	}
	route.build = strconv.FormatInt(time.Now().UnixNano(), 10)
	r.Use(route.nameBuild)
	r.Get(LiveReloadStreamURL, http.HandlerFunc(route.serveStream))
	script := []byte(liveReloadScript())
	r.Get(LiveReloadScriptURL, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(script)
	}))
	addDevScript(r, LiveReloadScriptURL)
}

// claimLiveReload records r and answers its route, or nil when r is recorded
// already or serves a livereload of its own.
func claimLiveReload(r *router.Router) *liveReloadRoute {
	if r == nil {
		return nil
	}
	registeredMu.Lock()
	defer registeredMu.Unlock()
	if registered[r] != nil {
		return nil
	}
	route := &liveReloadRoute{}
	registered[r] = route
	for _, rt := range r.Routes() {
		if rt.Pattern == LiveReloadStreamURL || rt.Pattern == LiveReloadScriptURL {
			return nil
		}
	}
	route.installed = true
	return route
}

func (route *liveReloadRoute) nameBuild(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if !route.withdrawn.Load() {
			w.Header().Add("Server-Timing", `gofastr-build;desc="`+route.build+`"`)
		}
		next.ServeHTTP(w, req)
	})
}

func (route *liveReloadRoute) serveStream(w http.ResponseWriter, req *http.Request) {
	if route.withdrawn.Load() {
		i18n.HTTPError(w, req, http.StatusNotFound, i18n.StatusPhrase(http.StatusNotFound))
		return
	}
	w.Header().Set("Content-Type", "text/event-stream") //gofastr:allow(unseated) dev-mode livereload with no principal to seat; App.Start withdraws it on a non-loopback bind, so only this machine holds it
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	if _, ok := w.(http.Flusher); !ok {
		i18n.HTTPError(w, req, http.StatusInternalServerError, i18n.StatusPhrase(http.StatusInternalServerError))
		return
	}
	sse := stream.NewSSEWriter(w)
	if err := sse.WriteEvent("ready", route.build); err != nil {
		return
	}
	ticker := time.NewTicker(heartbeatInterval)
	defer ticker.Stop()
	for {
		select {
		case <-req.Context().Done():
			return
		case <-ticker.C:
			if err := sse.WriteComment("ping"); err != nil {
				return
			}
		}
	}
}

// MaybeRegisterLiveReload calls RegisterLiveReload when LiveReloadEnabled.
func MaybeRegisterLiveReload(r *router.Router) {
	if LiveReloadEnabled() {
		RegisterLiveReload(r)
	}
}

// SetHeartbeatIntervalForTest swaps the SSE heartbeat interval for a test
// and returns a restore function.
func SetHeartbeatIntervalForTest(_ interface{ Helper() }, d time.Duration) func() {
	prev := heartbeatInterval
	heartbeatInterval = d
	return func() { heartbeatInterval = prev }
}
