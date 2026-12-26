package framework

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/devpreview"
	"github.com/DonaldMurillo/gofastr/internal/sdlisten"
)

// httpHost is the built-in HTTP host behind Start and Serve.
// It deliberately holds no *App field so converting *httpHost to the Host
// interface does not mark *App as UsedInIface in binaries that link reflect
// MethodByName (e.g. via text/template or battery/email).
type httpHost struct {
	addr    string
	network string
	ln      net.Listener
	srv     *http.Server // guarded by app.serverMu
	stopFn  func(context.Context) error
}

func (a *App) newHTTPHost(addr string, ln net.Listener) *httpHost {
	h := &httpHost{addr: addr, ln: ln}
	h.stopFn = func(ctx context.Context) error {
		return h.stop(a, ctx)
	}
	return h
}

func (h *httpHost) preflight(a *App) error {
	if err := a.checkRequestWriteTimeouts(); err != nil {
		return err
	}
	h.network = "tcp"
	if h.ln == nil {
		platform, err := a.platformListener()
		if err != nil {
			return fmt.Errorf("listen and serve: %w", err)
		}
		h.ln = platform
	}
	if h.ln == nil {
		passed, err := sdlisten.Inherited()
		if err != nil {
			return fmt.Errorf("listen and serve: %w", err)
		}
		if passed != nil {
			h.ln = &onceCloseListener{Listener: passed}
		}
	}
	if h.ln != nil {
		h.addr, h.network = h.ln.Addr().String(), h.ln.Addr().Network()
		return nil
	}
	return a.resolveListenAddr(&h.addr)
}

func (h *httpHost) prepare(a *App) {
	a.guardDevMCPBind(listenAddrFor(h.addr), h.network)
	a.guardDevLiveReloadBind(listenAddrFor(h.addr), h.network)
}

func (h *httpHost) Run(_ context.Context, s *Session) error {
	a := s.app
	name := a.Config.Name
	if name == "" {
		name = "gofastr"
	}
	srv, err := h.newServer(s)
	if err != nil {
		return err
	}
	ln, stopped := h.claimServer(a, srv)
	if stopped {
		return nil
	}
	if ln == nil {
		bound, err := net.Listen("tcp", listenAddrFor(h.addr))
		if err != nil {
			return fmt.Errorf("listen and serve: %w", err)
		}
		ln = bound
	}
	defer func() { _ = ln.Close() }()
	a.recordBound(ln.Addr())
	if !a.Config.DisableSignalHandling {
		defer a.drainOnSignal()()
	}
	defer a.registerLocalRun(ln.Addr().String())()

	var setupURL string
	if s.setupInteractive {
		setupURL = a.setup.SetupURL(a.urlScheme(), ln.Addr().String())
	}
	a.printStartupBanner(ln.Addr().String(), ln.Addr().Network(), name, s.hasAPI, s.hasLLMMD, setupURL)
	if err := a.runReadyHooks(ln.Addr().String()); err != nil {
		return err
	}
	return serveListener(srv, ln)
}

func (h *httpHost) newServer(s *Session) (*http.Server, error) {
	a := s.app
	srv := &http.Server{
		Addr:              h.addr,
		Handler:           h.handler(s),
		ConnState:         a.trackConnState,
		ReadHeaderTimeout: defaultServerReadHeaderTimeout,
		ReadTimeout:       defaultServerReadTimeout,
		WriteTimeout:      defaultServerWriteTimeout,
		IdleTimeout:       defaultServerIdleTimeout,
	}
	srv.RegisterOnShutdown(a.closeNewConns)
	a.applyServerTimeouts(srv)
	if p := a.Config.HTTPProtocols; p != nil {
		protos := *p
		srv.Protocols = &protos
	}
	tlsCfg, err := a.serverTLSConfig()
	if err != nil {
		return nil, err
	}
	srv.TLSConfig = tlsCfg
	return srv, nil
}

func (a *App) applyServerTimeouts(srv *http.Server) {
	to := a.Config.HTTPServerTimeouts
	setDuration(&srv.ReadHeaderTimeout, to.ReadHeaderTimeout)
	setDuration(&srv.ReadTimeout, to.ReadTimeout)
	setDuration(&srv.WriteTimeout, to.WriteTimeout)
	setDuration(&srv.IdleTimeout, to.IdleTimeout)
	if a.Config.DisableRequestTimeout {
		if to.ReadTimeout == nil {
			srv.ReadTimeout = 0
		}
		if to.WriteTimeout == nil {
			srv.WriteTimeout = 0
		}
	}
	if budget := a.requestBudget(); budget > 0 && to.WriteTimeout == nil && srv.WriteTimeout <= budget {
		srv.WriteTimeout = budget + requestTimeoutWriteSlack
	}
}

func setDuration(dst *time.Duration, v *time.Duration) {
	if v != nil {
		*dst = *v
	}
}

func (h *httpHost) claimServer(a *App, srv *http.Server) (ln net.Listener, stopped bool) {
	a.serverMu.Lock()
	defer a.serverMu.Unlock()
	if a.stopRequestedLocked() {
		return nil, true
	}
	a.server = srv
	h.srv = srv
	return h.ln, false
}

func (a *App) recordBound(addr net.Addr) {
	a.serverMu.Lock()
	defer a.serverMu.Unlock()
	network := addr.Network()
	if host, _, splitErr := net.SplitHostPort(addr.String()); splitErr == nil && tcpNetwork(network) {
		a.boundHost = host
	}
	a.boundInProcess = inProcessNetwork(network)
}

func (a *App) drainOnSignal() func() {
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	sigQuit := make(chan struct{})
	sigDone := make(chan struct{})
	go func() {
		defer close(sigDone)
		defer signal.Stop(sigCh)
		select {
		case sig := <-sigCh:
			timeout := a.signalShutdownTimeout()
			a.Logger().Info("shutdown signal received; draining",
				"signal", sig.String(), "timeout", timeout.String())
			ctx, cancel := context.WithTimeout(context.Background(), timeout)
			defer cancel()
			if err := a.Shutdown(ctx); err != nil {
				a.Logger().Error("graceful shutdown incomplete", "error", err)
			}
		case <-sigQuit:
		}
	}()
	return func() {
		close(sigQuit)
		<-sigDone
	}
}

func (a *App) runReadyHooks(addr string) error {
	for _, fn := range a.readyHooks {
		if a.stopRequestedNow() {
			return nil
		}
		if err := a.runReadyHookSafe(fn, addr); err != nil {
			return err
		}
	}
	return nil
}

func serveListener(srv *http.Server, ln net.Listener) error {
	serve := srv.Serve
	if srv.TLSConfig != nil {
		serve = func(ln net.Listener) error { return srv.ServeTLS(ln, "", "") }
	}
	if err := serve(ln); err != nil && err != http.ErrServerClosed {
		return fmt.Errorf("listen and serve: %w", err)
	}
	return nil
}

func (h *httpHost) handler(s *Session) http.Handler {
	a := s.app
	realHandler := a.roleHandler()
	serveHandler := realHandler
	var setupPending atomic.Bool
	if s.setupInteractive {
		setupPending.Store(true)
		var swapOnce sync.Once
		swap := func() {
			swapOnce.Do(func() {
				a.handlerCell.Store(&servingHandler{h: realHandler})
				setupPending.Store(false)
				a.startDeferred()
			})
		}
		liveness, readiness := a.healthHandlers()
		a.handlerCell.Store(&servingHandler{h: a.setup.Handler(swap, liveness, readiness)})
		serveHandler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if cell := a.handlerCell.Load(); cell != nil {
				cell.h.ServeHTTP(w, r)
			} else {
				realHandler.ServeHTTP(w, r)
			}
		})
	}
	a.serverMu.Lock()
	a.serverWrapped = true
	wrappers := slices.Clone(a.serverWrappers)
	a.serverMu.Unlock()
	for i := len(wrappers) - 1; i >= 0; i-- {
		serveHandler = wrappers[i](serveHandler)
	}
	serveHandler = a.serveLocale(serveHandler)
	serveHandler = a.endStreamsOnShutdown(serveHandler)
	if tcpNetwork(h.network) && bindIsLoopback(h.addr) {
		serveHandler = devpreview.Origin(serveHandler, setupPending.Load)
	}
	return a.stampTrustedProxies(serveHandler)
}

func (h *httpHost) Stop(ctx context.Context) error {
	if h.stopFn == nil {
		return nil
	}
	return h.stopFn(ctx)
}

func (h *httpHost) stop(a *App, ctx context.Context) error {
	a.serverMu.Lock()
	srv, ln := h.srv, h.ln
	a.serverMu.Unlock()
	if srv == nil {
		if ln != nil {
			_ = ln.Close()
		}
		return nil
	}
	a.streams.endAll(ctx)
	if err := srv.Shutdown(ctx); err != nil {
		_ = srv.Close()
		return fmt.Errorf("draining http server: %w", err)
	}
	return nil
}
