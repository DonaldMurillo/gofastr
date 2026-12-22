package uihost

import (
	"context"
	"sync/atomic"

	"github.com/DonaldMurillo/gofastr/core/textsafe"
)

var observer atomic.Pointer[func(pattern string)]

// SetObserver installs fn to run inline with the route pattern of every page
// or embed request that matches a screen, before the screen's policy, so a
// refused request counts too; nil clears it. For test tooling. It is
// process-wide: fn sees every host's requests, from any goroutine. A panic
// in fn is recovered and logged.
func SetObserver(fn func(pattern string)) {
	if fn == nil {
		observer.Store(nil)
		return
	}
	observer.Store(&fn)
}

func (ds *UIHost) observeScreen(ctx context.Context, path string) {
	fn := observer.Load()
	if fn == nil {
		return
	}
	screen, _, ok := ds.App.Router.Resolve(path)
	if !ok {
		return
	}
	defer textsafe.LogPanic(ctx, "uihost: observer panicked; ignored")
	(*fn)(screen.Path)
}
