package event

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"
)

type subscribingFanout struct {
	subscribe func() error
}

func (f subscribingFanout) Subscribe(string, func([]byte)) (func(), error) {
	return nil, f.subscribe()
}

func (subscribingFanout) Publish(context.Context, string, []byte) error { return nil }

func TestFailedFanoutSubscriptionDoesNotInstallTap(t *testing.T) {
	bus := NewEventBus()
	failure := errors.New("subscription failed")
	_, err := AttachFanout(bus, subscribingFanout{subscribe: func() error {
		bus.mu.RLock()
		tapped := bus.tap != nil
		bus.mu.RUnlock()
		if tapped {
			t.Error("local emissions can reach the publisher before subscription succeeds")
		}
		return failure
	}})
	if !errors.Is(err, failure) {
		t.Fatalf("AttachFanout error = %v, want %v", err, failure)
	}
}

func TestObserverSeesEveryEmission(t *testing.T) {
	t.Cleanup(func() { SetObserver(nil) })
	var mu sync.Mutex
	var seen []Emission
	SetObserver(func(e Emission) {
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, e)
	})

	bus := NewEventBus()
	bus.On("order.placed", func(ctx context.Context, e Event) error { return nil })

	if err := bus.Emit(context.Background(), Event{Type: "order.placed"}); err != nil {
		t.Fatal(err)
	}
	// An event with no subscribers is still an emission. Coverage cares
	// that the type was published; the subscriber count is the extra
	// signal for "published, and nothing listening".
	if err := bus.Emit(context.Background(), Event{Type: "order.ignored"}); err != nil {
		t.Fatal(err)
	}
	if err := bus.EmitStrict(context.Background(), Event{Type: "order.placed"}); err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 3 {
		t.Fatalf("emissions = %+v, want 3 (Emit, Emit, EmitStrict)", seen)
	}
	if seen[0].Type != "order.placed" || seen[0].Subscribers != 1 {
		t.Errorf("first emission = %+v", seen[0])
	}
	if seen[1].Type != "order.ignored" || seen[1].Subscribers != 0 {
		t.Errorf("unsubscribed emission = %+v", seen[1])
	}
	if seen[2].Type != "order.placed" {
		t.Errorf("EmitStrict emission = %+v", seen[2])
	}
}

func TestObserverDoesNotDisturbTheInternalTap(t *testing.T) {
	// setTap is a single slot the outbox/fanout bridge owns. Coverage
	// recording must ride alongside it, not compete for it.
	t.Cleanup(func() { SetObserver(nil) })
	observed := 0
	SetObserver(func(Emission) { observed++ })

	bus := NewEventBus()
	tapped := 0
	clear := bus.setTap(func(context.Context, Event) { tapped++ })
	defer clear()

	if err := bus.Emit(context.Background(), Event{Type: "x"}); err != nil {
		t.Fatal(err)
	}
	if tapped != 1 {
		t.Errorf("tap fired %d times", tapped)
	}
	if observed != 1 {
		t.Errorf("observer fired %d times", observed)
	}
}

func TestClearedObserverIsNotCalled(t *testing.T) {
	called := false
	SetObserver(func(Emission) { called = true })
	SetObserver(nil)

	bus := NewEventBus()
	if err := bus.Emit(context.Background(), Event{Type: "x"}); err != nil {
		t.Fatal(err)
	}
	if called {
		t.Error("observer fired after being cleared")
	}
}

func TestEmitIsConcurrencySafeWithAnObserver(t *testing.T) {
	t.Cleanup(func() { SetObserver(nil) })
	var mu sync.Mutex
	count := 0
	SetObserver(func(Emission) {
		mu.Lock()
		count++
		mu.Unlock()
	})

	bus := NewEventBus()
	bus.On("tick", func(ctx context.Context, e Event) error { return nil })

	var wg sync.WaitGroup
	for range 32 {
		wg.Go(func() {
			if err := bus.Emit(context.Background(), Event{Type: "tick"}); err != nil {
				t.Errorf("emit: %v", err)
			}
		})
	}
	wg.Wait()

	mu.Lock()
	defer mu.Unlock()
	if count != 32 {
		t.Errorf("observed %d emissions, want 32", count)
	}
}

// Cancelling a subscription leaves no handler reachable from the bus:
// the vacated slot is cleared, and an event type with no handlers left
// drops its map entry (2026-10-27 S16).
func TestUnsubscribeReleasesHandler(t *testing.T) {
	eb := NewEventBus()
	noop := func(context.Context, Event) error { return nil }
	cancelA := eb.Subscribe("e", noop)
	cancelB := eb.Subscribe("e", noop)

	cancelA()
	entries := eb.handlers["e"]
	if len(entries) != 1 {
		t.Fatalf("%d handlers left, want 1", len(entries))
	}
	for i, e := range entries[len(entries):cap(entries)] {
		if e.handler != nil {
			t.Fatalf("vacated slot %d still holds a handler", i)
		}
	}

	cancelB()
	if _, ok := eb.handlers["e"]; ok {
		t.Fatal("an event type with no handlers keeps its map entry")
	}
	cancelB() // a second cancel stays a no-op
}

// A panicking subscriber must not veto the write (Emit returns nil), but
// the panic must be LOGGED, a silently no-op'd "send welcome email"
// handler is otherwise undebuggable.
func TestEmitLogsSubscriberPanic(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelError})))
	defer slog.SetDefault(prev)

	eb := NewEventBus()
	eb.On(EntityCreated, func(context.Context, Event) error {
		panic("subscriber boom")
	})

	if err := eb.Emit(context.Background(), Event{Type: EntityCreated}); err != nil {
		t.Fatalf("a panicking subscriber must not fail Emit (would roll back the write), got: %v", err)
	}
	out := buf.String()
	if !strings.Contains(out, "panicked") || !strings.Contains(out, "subscriber boom") {
		t.Fatalf("subscriber panic was not logged: %q", out)
	}
}

// #669 (was #657): observeEmission ran the installed observer inline
// with no recover, so a panicking observer tore down the goroutine that
// published the event — including the request path when the bus is
// wired into an AfterCreate hook. The observer is host-installed code;
// a fault in it must not take the emission with it. Subscribers still
// run.
func TestPanickingObserverDoesNotKillEmission(t *testing.T) {
	SetObserver(func(Emission) { panic("observer boom") })
	defer SetObserver(nil)

	eb := NewEventBus()
	got := make(chan struct{}, 1)
	eb.Subscribe("posts.created", func(ctx context.Context, e Event) error {
		got <- struct{}{}
		return nil
	})
	// A panic in the observer would cross this call and fail the test.
	if err := eb.Emit(context.Background(), Event{Type: "posts.created"}); err != nil {
		t.Fatalf("Emit returned the observer's fault: %v", err)
	}
	select {
	case <-got:
	default:
		t.Fatal("the subscriber did not run after the observer panicked")
	}
}

type asyncCtxKey struct{}

// CRUD emits on the request's context, and the handler returns before an
// async subscriber gets to run. The webhook bridge's ListSubscribers query
// then failed with "context canceled" and the committed write lost its
// webhook (2026-10-27 B25). An async subscriber now runs on a context the
// caller's cancel does not reach, keeps its values, and is bounded by
// AsyncHandlerTimeout so a stuck subscriber does not run forever.
func TestEmitAsyncOutlivesCallerCtx(t *testing.T) {
	bus := NewEventBus()
	release := make(chan struct{})
	type seen struct {
		err         error
		val         any
		deadline    time.Time
		hasDeadline bool
	}
	got := make(chan seen, 3)
	handler := func(ctx context.Context, _ Event) error {
		<-release
		d, ok := ctx.Deadline()
		got <- seen{ctx.Err(), ctx.Value(asyncCtxKey{}), d, ok}
		return nil
	}
	bus.Subscribe("order.created", handler)
	bus.Subscribe("order.created", handler)
	// The fanout tap publishes to other replicas on the same context.
	bus.setTap(func(ctx context.Context, e Event) { _ = handler(ctx, e) })

	ctx, cancel := context.WithCancel(context.WithValue(context.Background(), asyncCtxKey{}, "req-1"))
	start := time.Now()
	bus.EmitAsync(ctx, Event{Type: "order.created"})
	cancel()
	close(release)

	for range 3 {
		select {
		case s := <-got:
			if s.err != nil {
				t.Errorf("async subscriber saw %v after the caller returned, want a live context", s.err)
			}
			if s.val != "req-1" {
				t.Errorf("async subscriber lost the caller's values: got %v", s.val)
			}
			if !s.hasDeadline || s.deadline.After(start.Add(AsyncHandlerTimeout+time.Second)) {
				t.Errorf("async subscriber has no bound: deadline %v (set %v)", s.deadline, s.hasDeadline)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("async subscriber never ran")
		}
	}
}
