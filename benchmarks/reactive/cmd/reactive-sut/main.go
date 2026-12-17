// Command reactive-sut serves the reactive benchmark's system under test on
// loopback. It prints "LISTEN <addr> PID <pid>" once it serves; the load
// generator starts it, so its environment (GOMAXPROCS, GOMEMLIMIT) and
// memory cap come from there.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/pprof"
	"os"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/benchmarks/reactive/internal/sut"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:0", "loopback address to listen on")
	dbPath := flag.String("db", "reactive.db", "SQLite file, created and seeded when empty")
	delivery := flag.String("delivery", "baseline", "delivery path: "+strings.Join(sut.Deliveries(), ", "))
	conns := flag.Int("max-open-conns", 4, "database/sql pool size")
	pprofAddr := flag.String("pprof", "", "serve net/http/pprof on this loopback address, apart from the app")
	windowMin := flag.Duration("live-window-min", 0, "live batch window minimum (framework.WithLiveWindow); 0 keeps the default")
	windowMax := flag.Duration("live-window-max", 0, "live batch window maximum")
	flag.Parse()
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn})))

	dsn := "file:" + *dbPath + "?_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)"
	s, err := sut.New(context.Background(), sut.Config{DSN: dsn, Delivery: *delivery, MaxOpenConns: *conns,
		LiveWindowMin: *windowMin, LiveWindowMax: *windowMax})
	if err != nil {
		fmt.Fprintln(os.Stderr, "reactive-sut:", err)
		os.Exit(1)
	}
	if *pprofAddr != "" {
		servePprof(*pprofAddr)
	}
	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		fmt.Fprintln(os.Stderr, "reactive-sut:", err)
		os.Exit(1)
	}
	s.App.OnReady(func(bound string) {
		fmt.Printf("LISTEN %s PID %d\n", bound, sut.PID())
	})
	if err := s.Serve(ln); err != nil {
		fmt.Fprintln(os.Stderr, "reactive-sut:", err)
		os.Exit(1)
	}
}

// servePprof serves the profiling handlers on their own listener, so the
// app's mux and HTTP counters never see them. It prints "PPROF <addr>"
// before the app's LISTEN line.
func servePprof(addr string) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		fmt.Fprintln(os.Stderr, "reactive-sut: pprof:", err)
		os.Exit(1)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/debug/pprof/", pprof.Index)
	mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	fmt.Println("PPROF", ln.Addr())
	go func() {
		srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
		_ = srv.Serve(ln)
	}()
}
