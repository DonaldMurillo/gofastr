//gofastr:test-reads lifecycle.go

package lifecycle_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/lifecycle"
)

// TestTimeoutRaceShutdownVsSetter asserts that reading lc.timeout during
// Shutdown is synchronised against both ways of setting the timeout. Run
// under `go test -race` to surface the unsynchronised read/write.
func TestTimeoutRaceShutdownVsSetter(t *testing.T) {
	var wg sync.WaitGroup

	// A drainer that blocks briefly so Shutdown's timeout read overlaps
	// with the concurrent setter.
	blocker := lifecycle.DrainFunc(func(ctx context.Context) error {
		select {
		case <-time.After(5 * time.Millisecond):
		case <-ctx.Done():
		}
		return nil
	})

	for range 50 {
		lc := lifecycle.New()
		if err := lc.RegisterDrainer(blocker); err != nil {
			t.Fatalf("RegisterDrainer: %v", err)
		}

		wg.Add(3)
		go func() {
			defer wg.Done()
			lc.SetShutdownTimeout(10 * time.Millisecond)
		}()
		go func() {
			defer wg.Done()
			lifecycle.WithTimeout(20 * time.Millisecond)(lc)
		}()
		go func() {
			defer wg.Done()
			_ = lc.Shutdown(context.Background())
		}()
	}
	wg.Wait()
}

// ---------------------------------------------------------------------------
// Property: drain work runs EXACTLY ONCE per registration, no matter how
// many times Shutdown is called — the idempotent-shutdown contract. A
// re-entrant Shutdown that re-ran drainers would double-close connections
// and double-flush queues during a signal-handling race.
// ---------------------------------------------------------------------------

func TestShutdownDrainsExactlyOnce(t *testing.T) {
	lc := lifecycle.New()
	var first, second atomic.Int32
	lc.RegisterDrainer(lifecycle.DrainFunc(func(context.Context) error {
		first.Add(1)
		return nil
	}))
	lc.RegisterDrainer(lifecycle.DrainFunc(func(context.Context) error {
		second.Add(1)
		return nil
	}))

	if err := lc.Shutdown(context.Background()); err != nil {
		t.Fatalf("first Shutdown: %v", err)
	}
	if err := lc.Shutdown(context.Background()); err != nil {
		t.Fatalf("second Shutdown: %v, want nil no-op", err)
	}
	if n := first.Load(); n != 1 {
		t.Errorf("drainer 1 ran %d times across two Shutdowns, want 1", n)
	}
	if n := second.Load(); n != 1 {
		t.Errorf("drainer 2 ran %d times across two Shutdowns, want 1", n)
	}
}

// ---------------------------------------------------------------------------
// Same property under CONCURRENT Shutdown calls (SIGINT racing SIGTERM, or
// two goroutines both running the shutdown path): exactly one drain.
// ---------------------------------------------------------------------------

func TestConcurrentShutdownDrainsAtMostOnce(t *testing.T) {
	lc := lifecycle.New()
	var drains atomic.Int32
	lc.RegisterDrainer(lifecycle.DrainFunc(func(context.Context) error {
		drains.Add(1)
		return nil
	}))

	const callers = 8
	var wg sync.WaitGroup
	for range callers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = lc.Shutdown(context.Background())
		}()
	}
	wg.Wait()

	if n := drains.Load(); n != 1 {
		t.Errorf("drain ran %d times under %d concurrent Shutdowns, want 1", n, callers)
	}
}

// ---------------------------------------------------------------------------
// Property: PrependDrainer runs BEFORE every previously-registered drainer
// (the documented LIFO encoding app-level stop hooks rely on: last
// registered = first drained).
// ---------------------------------------------------------------------------

func TestPrependDrainerRunsFirst(t *testing.T) {
	lc := lifecycle.New()
	var mu sync.Mutex
	var order []string
	record := func(name string) lifecycle.DrainFunc {
		return func(context.Context) error {
			mu.Lock()
			order = append(order, name)
			mu.Unlock()
			return nil
		}
	}

	if err := lc.RegisterDrainer(record("A")); err != nil {
		t.Fatalf("register A: %v", err)
	}
	if err := lc.PrependDrainer(record("B")); err != nil {
		t.Fatalf("prepend B: %v", err)
	}
	if err := lc.AppendDrainer(record("C")); err != nil {
		t.Fatalf("append C: %v", err)
	}

	if err := lc.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	mu.Lock()
	got := fmt.Sprint(order)
	mu.Unlock()
	if got != "[B A C]" {
		t.Errorf("drain order = %s, want [B A C] (prepended first, appended in order)", got)
	}
}

// ---------------------------------------------------------------------------
// Property: EVERY registration surface refuses once Shutdown has begun
// (late registrations dropped, snapshot deterministic) — asserted across
// all four surfaces, not just the two the existing test covers.
// ---------------------------------------------------------------------------

func TestAllRegisterSurfacesRefuseAfterShutdown(t *testing.T) {
	lc := lifecycle.New()
	if err := lc.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	surfaces := []struct {
		name string
		call func() error
	}{
		{"RegisterDrainer", func() error {
			return lc.RegisterDrainer(lifecycle.DrainFunc(func(context.Context) error { return nil }))
		}},
		{"AppendDrainer", func() error {
			return lc.AppendDrainer(lifecycle.DrainFunc(func(context.Context) error { return nil }))
		}},
		{"PrependDrainer", func() error {
			return lc.PrependDrainer(lifecycle.DrainFunc(func(context.Context) error { return nil }))
		}},
		{"RegisterHealthChecker", func() error {
			return lc.RegisterHealthChecker(&stubHealthChecker{})
		}},
	}
	for _, s := range surfaces {
		t.Run(s.name, func(t *testing.T) {
			if err := s.call(); !errors.Is(err, lifecycle.ErrShuttingDown) {
				t.Errorf("SECURITY: [lifecycle] %s after Shutdown = %v, want ErrShuttingDown (late registration must be dropped, not queued)", s.name, err)
			}
		})
	}
}

// stubHealthChecker is a minimal always-healthy HealthChecker.
type stubHealthChecker struct{}

func (*stubHealthChecker) IsHealthy() bool { return true }

func TestShutdownWithNoDrainers(t *testing.T) {
	lc := lifecycle.New()
	if err := lc.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown with no drainers: %v", err)
	}
}

func TestDrainCalled(t *testing.T) {
	lc := lifecycle.New()
	var called atomic.Bool

	lc.RegisterDrainer(lifecycle.DrainFunc(func(ctx context.Context) error {
		called.Store(true)
		return nil
	}))

	if err := lc.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}

	if !called.Load() {
		t.Error("drainer was not called")
	}
}

func TestMultipleDrainersCalled(t *testing.T) {
	lc := lifecycle.New()
	var count atomic.Int32

	for range 5 {
		lc.RegisterDrainer(lifecycle.DrainFunc(func(ctx context.Context) error {
			count.Add(1)
			return nil
		}))
	}

	if err := lc.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}

	if got := count.Load(); got != 5 {
		t.Errorf("drainers called = %d, want 5", got)
	}
}

func TestDrainTimesOut(t *testing.T) {
	cases := []struct {
		name     string
		timeout  time.Duration // SetShutdownTimeout
		wait     time.Duration // how long the drainer stalls if not interrupted
		maxPause time.Duration // Shutdown must return within this
	}{
		// The drainer stalls past the deadline and Shutdown returns a
		// timeout error instead of waiting the drainer out.
		{"drain timeout", 50 * time.Millisecond, 5 * time.Second, 200 * time.Millisecond},
		// A drainer only just slower than the deadline is interrupted, not
		// waited for: Shutdown returns well before the drainer would.
		{"slow drainer interrupted", 10 * time.Millisecond, 50 * time.Millisecond, 40 * time.Millisecond},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			lc := lifecycle.New()
			lc.SetShutdownTimeout(tc.timeout)

			lc.RegisterDrainer(lifecycle.DrainFunc(func(ctx context.Context) error {
				select {
				case <-time.After(tc.wait):
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			}))

			start := time.Now()
			err := lc.Shutdown(context.Background())
			elapsed := time.Since(start)
			if err == nil {
				t.Fatal("expected timeout error")
			}
			if elapsed > tc.maxPause {
				t.Errorf("Shutdown elapsed %v, expected under %v", elapsed, tc.maxPause)
			}
		})
	}
}

func TestIsHealthyNoCheckers(t *testing.T) {
	lc := lifecycle.New()
	if !lc.IsHealthy() {
		t.Error("should be healthy with no checkers")
	}
}

func TestIsHealthyWithCheckers(t *testing.T) {
	lc := lifecycle.New()

	healthy := &mockHealthChecker{healthy: true}
	lc.RegisterHealthChecker(healthy)

	if !lc.IsHealthy() {
		t.Error("should be healthy")
	}

	healthy.healthy = false
	if lc.IsHealthy() {
		t.Error("should be unhealthy")
	}
}

type mockHealthChecker struct {
	healthy bool
}

func (m *mockHealthChecker) IsHealthy() bool { return m.healthy }

type healthCheckFunc func() bool

func (f healthCheckFunc) IsHealthy() bool { return f() }

func TestReadinessChangesWhileACheckRuns(t *testing.T) {
	lc := lifecycle.New()
	started, release := make(chan struct{}), make(chan struct{})
	if err := lc.RegisterHealthChecker(healthCheckFunc(func() bool {
		close(started)
		<-release
		return true
	})); err != nil {
		t.Fatal(err)
	}
	healthy := make(chan bool, 1)
	go func() { healthy <- lc.IsHealthy() }()
	<-started
	err := lc.Shutdown(t.Context())
	close(release)
	if err != nil {
		t.Fatal(err)
	}
	if <-healthy {
		t.Fatal("reported ready after shutdown started")
	}
}

func TestRunWithSignalsTermsOnSIGTERM(t *testing.T) {
	requireSIGTERMForTest(t)
	lc := lifecycle.New()
	var drained atomic.Bool
	lc.RegisterDrainer(lifecycle.DrainFunc(func(ctx context.Context) error {
		drained.Store(true)
		return nil
	}))

	done := make(chan error, 1)
	go func() {
		done <- lc.RunWithSignals(context.Background())
	}()

	// Give the goroutine time to install the signal handler.
	time.Sleep(20 * time.Millisecond)
	sendSIGTERMForTest(t)

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("RunWithSignals: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("RunWithSignals did not return after SIGTERM")
	}
	if !drained.Load() {
		t.Error("drainer was not called after SIGTERM")
	}
}

func TestRegisterAfterShutdownRejected(t *testing.T) {
	lc := lifecycle.New()
	lc.SetShutdownTimeout(200 * time.Millisecond)

	gate := make(chan struct{})
	release := make(chan struct{})
	lc.RegisterDrainer(lifecycle.DrainFunc(func(ctx context.Context) error {
		close(gate)
		<-release
		return nil
	}))

	done := make(chan error, 1)
	go func() { done <- lc.Shutdown(context.Background()) }()

	<-gate
	if err := lc.RegisterDrainer(lifecycle.DrainFunc(func(ctx context.Context) error { return nil })); err == nil {
		t.Error("RegisterDrainer after Shutdown should error")
	}
	if err := lc.RegisterHealthChecker(&mockHealthChecker{healthy: true}); err == nil {
		t.Error("RegisterHealthChecker after Shutdown should error")
	}
	close(release)
	<-done
}

func TestDrainerPanicIsolated(t *testing.T) {
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	lc := lifecycle.New()
	var secondCalled atomic.Bool

	lc.RegisterDrainer(lifecycle.DrainFunc(func(ctx context.Context) error {
		panic("boom")
	}))
	lc.RegisterDrainer(lifecycle.DrainFunc(func(ctx context.Context) error {
		time.Sleep(5 * time.Millisecond)
		secondCalled.Store(true)
		return nil
	}))

	err := lc.Shutdown(context.Background())
	if err == nil {
		t.Fatal("expected error from panicking drainer")
	}
	if !secondCalled.Load() {
		t.Error("second drainer not called after first panicked")
	}
	// The returned error carries only the panic's Go type, never the payload;
	// the scrubbed diagnostic and stack go to the operator log.
	if strings.Contains(err.Error(), "boom") {
		t.Errorf("SECURITY: error %q leaked panic value 'boom'", err.Error())
	}
	if !strings.Contains(err.Error(), "(string)") {
		t.Errorf("error %q missing panic type '(string)'", err.Error())
	}
	if !strings.Contains(logs.String(), "boom") || !strings.Contains(logs.String(), "panic_type=string") {
		t.Errorf("operator log missing scrubbed panic value or type:\n%s", logs.String())
	}
}

func TestShutdownMarksUnhealthy(t *testing.T) {
	lc := lifecycle.New()
	lc.SetShutdownTimeout(500 * time.Millisecond)

	// Drainer blocks long enough for us to observe IsHealthy during drain.
	gate := make(chan struct{})
	released := make(chan struct{})
	lc.RegisterDrainer(lifecycle.DrainFunc(func(ctx context.Context) error {
		close(gate)
		<-released
		return nil
	}))

	done := make(chan error, 1)
	go func() {
		done <- lc.Shutdown(context.Background())
	}()

	<-gate
	if lc.IsHealthy() {
		t.Error("IsHealthy returned true during Shutdown drain phase")
	}
	close(released)
	if err := <-done; err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
}

func TestShutdownDocNamesDrainOrder(t *testing.T) {
	source, err := os.ReadFile("lifecycle.go")
	if err != nil {
		t.Fatal(err)
	}
	_, description, _ := strings.Cut(string(source), "// Shutdown executes")
	description, _, _ = strings.Cut(description, "func (lc *Lifecycle) Shutdown")
	if strings.Contains(description, "concurrently") || !strings.Contains(description, "registration order") || !strings.Contains(description, "one shared timeout") {
		t.Fatal("Shutdown must document sequential drainers in registration order under one shared timeout")
	}
}

func TestDefaultDrainTimeoutIsFifteenSeconds(t *testing.T) {
	lc := lifecycle.New()
	var left time.Duration
	lc.RegisterDrainer(lifecycle.DrainFunc(func(ctx context.Context) error {
		d, _ := ctx.Deadline()
		left = time.Until(d)
		return nil
	}))
	_ = lc.Shutdown(context.Background())
	if left < 14*time.Second || left > 15*time.Second {
		t.Fatalf("drain deadline %v away, want fifteen seconds", left)
	}
}

func TestShutdownReturnsTheFirstDrainError(t *testing.T) {
	lc := lifecycle.New()
	first, second := errors.New("first"), errors.New("second")
	lc.RegisterDrainer(lifecycle.DrainFunc(func(context.Context) error { return first }))
	lc.RegisterDrainer(lifecycle.DrainFunc(func(context.Context) error { return second }))
	if err := lc.Shutdown(context.Background()); !errors.Is(err, first) || errors.Is(err, second) {
		t.Fatalf("Shutdown = %v, want only the first drainer's error", err)
	}
}

func TestRunWithSignalsReturnsNilWhenContextEnds(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	called := false
	err := lifecycle.New().RunWithSignalsUsing(ctx, func(context.Context) error { called = true; return nil })
	if err != nil || called {
		t.Fatalf("RunWithSignalsUsing on an ended ctx = %v (shutdown called %v), want nil without a shutdown", err, called)
	}
}

// SetShutdownTimeout(0) and WithTimeout(0) stored the zero, and Shutdown
// then built its drain context with context.WithTimeout(ctx, 0): every
// drainer was handed a context that had already expired, so nothing got
// to drain. A negative timeout did the same. A non-positive timeout now
// keeps the current one (30s by default).
func TestNonPositiveShutdownTimeoutKeepsDefault(t *testing.T) {
	for _, d := range []time.Duration{0, -time.Second} {
		for name, set := range map[string]func(*lifecycle.Lifecycle){
			"SetShutdownTimeout": func(lc *lifecycle.Lifecycle) { lc.SetShutdownTimeout(d) },
			"WithTimeout":        func(lc *lifecycle.Lifecycle) { lifecycle.WithTimeout(d)(lc) },
		} {
			lc := lifecycle.New()
			set(lc)
			var drainErr error
			lc.RegisterDrainer(lifecycle.DrainFunc(func(ctx context.Context) error {
				drainErr = ctx.Err()
				return nil
			}))
			if err := lc.Shutdown(context.Background()); err != nil {
				t.Errorf("%s(%s): Shutdown: %v", name, d, err)
			}
			if drainErr != nil {
				t.Errorf("%s(%s): drainer got an expired context: %v", name, d, drainErr)
			}
		}
	}
}
