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
	"os"
	"strings"

	"github.com/DonaldMurillo/gofastr/benchmarks/reactive/internal/sut"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:0", "loopback address to listen on")
	dbPath := flag.String("db", "reactive.db", "SQLite file, created and seeded when empty")
	delivery := flag.String("delivery", "baseline", "delivery path: "+strings.Join(sut.Deliveries(), ", "))
	conns := flag.Int("max-open-conns", 4, "database/sql pool size")
	flag.Parse()
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn})))

	dsn := "file:" + *dbPath + "?_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)"
	s, err := sut.New(context.Background(), sut.Config{DSN: dsn, Delivery: *delivery, MaxOpenConns: *conns})
	if err != nil {
		fmt.Fprintln(os.Stderr, "reactive-sut:", err)
		os.Exit(1)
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
