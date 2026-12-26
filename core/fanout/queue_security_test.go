package fanout

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/reexectest"
	"github.com/DonaldMurillo/gofastr/internal/scrubtest"
)

type stalledFanout struct {
	release chan struct{}
	mu      sync.Mutex
	got     [][]byte
}

func newStalledFanout() *stalledFanout { return &stalledFanout{release: make(chan struct{})} }

func (s *stalledFanout) Publish(ctx context.Context, _ string, payload []byte) error {
	select {
	case <-s.release:
	case <-ctx.Done():
		return ctx.Err()
	}
	s.mu.Lock()
	s.got = append(s.got, append([]byte(nil), payload...))
	s.mu.Unlock()
	return nil
}

func (s *stalledFanout) Subscribe(string, func([]byte)) (func(), error) { return func() {}, nil }

func (s *stalledFanout) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.got)
}

type errFanout struct{ calls sync.WaitGroup }

func (e *errFanout) Publish(context.Context, string, []byte) error {
	e.calls.Done()
	return errors.New("boom")
}
func (e *errFanout) Subscribe(string, func([]byte)) (func(), error) { return func() {}, nil }

type firstHeld struct {
	entered chan struct{}
	release chan struct{}
	starts  atomic.Int32
}

func (f *firstHeld) Publish(context.Context, string, []byte) error {
	if f.starts.Add(1) == 1 {
		close(f.entered)
		<-f.release
	}
	return nil
}
func (f *firstHeld) Subscribe(string, func([]byte)) (func(), error) { return func() {}, nil }

type panicFanout struct {
	calls     atomic.Int32
	published chan struct{}
}

func (p *panicFanout) Publish(context.Context, string, []byte) error {
	if p.calls.Add(1) == 1 {
		panic("backend bug\x1b[31m")
	}
	p.published <- struct{}{}
	return nil
}
func (p *panicFanout) Subscribe(string, func([]byte)) (func(), error) { return func() {}, nil }

type deadlineFanout struct {
	got chan time.Duration
	buf chan []byte
}

func (d *deadlineFanout) Publish(ctx context.Context, _ string, p []byte) error {
	if dl, ok := ctx.Deadline(); !ok {
		d.got <- -1
	} else {
		d.got <- time.Until(dl)
	}
	d.buf <- p
	return nil
}
func (d *deadlineFanout) Subscribe(string, func([]byte)) (func(), error) { return func() {}, nil }

func TestPublishQueueSendNeverBlocks(t *testing.T) {
	f := newStalledFanout()
	send, stop := PublishQueue(f, "t", 4)
	defer func() { close(f.release); stop() }()
	done := make(chan struct{})
	go func() {
		for range 100 {
			send([]byte("x"))
		}
		close(done)
	}()
	waitChan(t, done, 2*time.Second, "send blocked on stalled backend")
}

func TestPublishQueueDelivers(t *testing.T) {
	f := newStalledFanout()
	close(f.release)
	send, stop := PublishQueue(f, "t", 8)
	defer stop()
	send([]byte("a"))
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if f.count() == 1 {
			return
		}
	}
	t.Fatal("queued payload never published")
}

func TestPublishQueueSurvivesErrors(t *testing.T) {
	f := &errFanout{}
	f.calls.Add(3)
	send, stop := PublishQueue(f, "t", 8)
	defer stop()
	send([]byte("1"))
	send([]byte("2"))
	send([]byte("3"))
	done := make(chan struct{})
	go func() { f.calls.Wait(); close(done) }()
	waitChan(t, done, 2*time.Second, "publish attempts stopped after error")
}

func TestStopWaitsForInflightPublish(t *testing.T) {
	f := newStalledFanout()
	send, stop := PublishQueue(f, "t", 4)
	send([]byte("roster"))
	time.Sleep(50 * time.Millisecond)
	stopped := make(chan struct{})
	go func() { stop(); close(stopped) }()
	select {
	case <-stopped:
		t.Fatal("stop returned while publish was in flight")
	case <-time.After(100 * time.Millisecond):
	}
	close(f.release)
	waitChan(t, stopped, 2*time.Second, "stop did not return after publish finished")
	if f.count() != 1 {
		t.Fatalf("published %d, want 1", f.count())
	}
	send([]byte("late"))
	time.Sleep(50 * time.Millisecond)
	if f.count() != 1 {
		t.Fatalf("send after stop published (%d)", f.count())
	}
}

func TestNoPublishStartsAfterStop(t *testing.T) {
	for range 200 {
		f := &firstHeld{entered: make(chan struct{}), release: make(chan struct{})}
		send, stop := PublishQueue(f, "t", 8)
		for range 6 {
			send([]byte("x"))
		}
		<-f.entered
		stopped := make(chan struct{})
		go func() { stop(); close(stopped) }()
		close(f.release)
		<-stopped
		n := f.starts.Load()
		time.Sleep(time.Millisecond)
		if got := f.starts.Load(); got != n {
			t.Fatalf("%d publishes started after stop", got-n)
		}
	}
}

func TestPublishQueueAckedReportsSuccessAndFailure(t *testing.T) {
	send, stop := PublishQueueAcked(NewInProcess(), "t", 0)
	defer stop()
	done := make(chan error, 1)
	send([]byte("x"), func(err error) { done <- err })
	if err := waitChan(t, done, 5*time.Second, "done never ran"); err != nil {
		t.Fatalf("published payload reported %v", err)
	}
	bad := &errFanout{}
	bad.calls.Add(1)
	sendBad, stopBad := PublishQueueAcked(bad, "t", 0)
	defer stopBad()
	sendBad([]byte("x"), func(err error) { done <- err })
	if err := waitChan(t, done, 5*time.Second, "done never ran"); err == nil || err.Error() != "boom" {
		t.Fatalf("refused payload reported %v", err)
	}
}

func TestPublishQueueReportsFailure(t *testing.T) {
	f := &errFanout{}
	f.calls.Add(1)
	send, stop := PublishQueueReporting(f, "t", 8)
	defer stop()
	got := make(chan error, 1)
	send([]byte("x"), func(err error) { got <- err })
	if err := waitChan(t, got, 2*time.Second, "failed publish not reported"); err == nil || err.Error() != "boom" {
		t.Fatalf("got %v, want boom", err)
	}
}

func TestPublishFailureCallbackCanStopQueue(t *testing.T) {
	f := &errFanout{}
	f.calls.Add(1)
	send, stop := PublishQueueReporting(f, "t", 1)
	stopped := make(chan struct{})
	send([]byte("x"), func(error) { stop(); close(stopped) })
	waitChan(t, stopped, 2*time.Second, "stop deadlocked inside failure callback")
}

func TestPublishQueueReportsOverflow(t *testing.T) {
	f := newStalledFanout()
	send, stop := PublishQueueReporting(f, "t", 2)
	defer func() { close(f.release); stop() }()
	got := make(chan error, 8)
	for range 5 {
		send([]byte("x"), func(err error) { got <- err })
	}
	if err := waitChan(t, got, 2*time.Second, "overflow not reported"); !errors.Is(err, ErrPublishDropped) {
		t.Fatalf("got %v, want ErrPublishDropped", err)
	}
}

func TestPublishQueueQuietOnSuccess(t *testing.T) {
	f := newStalledFanout()
	close(f.release)
	send, stop := PublishQueueReporting(f, "t", 8)
	defer stop()
	called := make(chan struct{}, 1)
	send([]byte("a"), func(error) { called <- struct{}{} })
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline) && f.count() < 1; time.Sleep(5 * time.Millisecond) {
	}
	select {
	case <-called:
		t.Fatal("callback ran on success")
	case <-time.After(50 * time.Millisecond):
	}
}

func TestPublishQueueCallbackPanicContained(t *testing.T) {
	f := &errFanout{}
	f.calls.Add(2)
	send, stop := PublishQueueReporting(f, "t", 8)
	defer stop()
	send([]byte("1"), func(error) { panic("host bug") })
	got := make(chan error, 1)
	send([]byte("2"), func(err error) { got <- err })
	waitChan(t, got, 2*time.Second, "drainer stopped after callback panic")
}

const (
	panicChildEnv        = "GOFASTR_TEST_FANOUT_PANIC_CHILD"
	publishPanicChildEnv = "GOFASTR_TEST_FANOUT_PUBLISH_PANIC_CHILD"
)

func TestPublishPanicDoesNotKillProcess(t *testing.T) {
	if os.Getenv(publishPanicChildEnv) == "1" {
		f := &panicFanout{published: make(chan struct{}, 1)}
		send, stop := PublishQueueReporting(f, "t", 8)
		defer stop()
		failed := make(chan error, 1)
		send([]byte("a"), func(err error) { failed <- err })
		select {
		case err := <-failed:
			if err == nil || errors.Is(err, ErrPublishDropped) {
				os.Exit(20)
			}
		case <-time.After(5 * time.Second):
			os.Exit(21)
		}
		send([]byte("b"), nil)
		select {
		case <-f.published:
			os.Exit(0)
		case <-time.After(5 * time.Second):
			os.Exit(22)
		}
	}
	reexectest.RunChild(t, "TestPublishPanicDoesNotKillProcess", publishPanicChildEnv, "[fanout-publish-panic]", "[fanout-publish-panic] panicking Publish killed process")
}

func TestSubscriberPanicDoesNotKillProcess(t *testing.T) {
	if os.Getenv(panicChildEnv) == "1" {
		var hits atomic.Int32
		delivered := make(chan struct{}, 1)
		f := NewInProcess()
		cancel, err := f.Subscribe("orders", func([]byte) {
			if hits.Add(1) == 1 {
				panic("subscriber bug on first payload")
			}
			delivered <- struct{}{}
		})
		if err != nil {
			os.Exit(10)
		}
		defer cancel()
		if f.Publish(context.Background(), "orders", []byte(`{"a":1}`)) != nil {
			os.Exit(11)
		}
		if f.Publish(context.Background(), "orders", []byte(`{"a":2}`)) != nil {
			os.Exit(12)
		}
		select {
		case <-delivered:
			os.Exit(0)
		case <-time.After(5 * time.Second):
			os.Exit(13)
		}
	}
	reexectest.RunChild(t, "TestSubscriberPanicDoesNotKillProcess", panicChildEnv, "[subscriber-panic]", "[subscriber-panic] panicking subscriber killed process")
}

func TestFanoutRedSubscriberPanicScrub(t *testing.T) {
	sink := &scrubtest.Sink{}
	scrubtest.InstallDefault(t, sink)
	deliver(func([]byte) { panic("boom \x1b]0;pwned \u202e and \u009bCSI") }, []byte("probe"))
	got := sink.Get("panic")
	if got == "" {
		t.Fatalf("subscriber panic never reached slog (attrs=%v)", sink.Attrs())
	}
	for _, bad := range []string{"\x1b", "\u202e", "\u009b"} {
		if strings.Contains(got, bad) {
			t.Errorf("SECURITY: [fanout-panic-log-scrub] raw %q in %q", bad, got)
		}
	}
	if !strings.Contains(got, "boom") || !strings.Contains(got, "pwned") {
		t.Errorf("visible panic text lost: %q", got)
	}
}

func TestSubscriberQueueSendNeverBlocksOnSlowFn(t *testing.T) {
	started, release := make(chan []byte, 1), make(chan struct{})
	send, stop := SubscriberQueue(func(p []byte) { started <- p; <-release }, 2)
	defer stop()
	send([]byte("first"))
	waitChan(t, started, 2*time.Second, "fn never received first payload")
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := range 10 {
			send([]byte{byte('a' + i)})
		}
	}()
	waitChan(t, done, 2*time.Second, "SECURITY: [fanout] send blocked on stuck subscriber")
	close(release)
}

func TestSubscriberQueueDropOldestKeepsNewest(t *testing.T) {
	got, release := make(chan string, 4), make(chan struct{})
	send, stop := SubscriberQueue(func(p []byte) { got <- string(p); <-release }, 1)
	defer stop()
	send([]byte("p1"))
	if first := waitChan(t, got, 2*time.Second, "fn never received p1"); first != "p1" {
		t.Fatalf("first = %q, want p1", first)
	}
	send([]byte("p2"))
	send([]byte("p3"))
	close(release)
	if next := waitChan(t, got, 2*time.Second, "fn never received post-overflow"); next != "p3" {
		t.Errorf("delivered = %q, want p3", next)
	}
}

func TestSubscriberQueueSendAfterStopNeverBlocks(t *testing.T) {
	var hits atomic.Int32
	send, stop := SubscriberQueue(func([]byte) { hits.Add(1) }, 4)
	stop()
	stop()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 100 {
			send([]byte("late"))
		}
	}()
	waitChan(t, done, 2*time.Second, "SECURITY: [fanout] send blocked after stop")
	_ = hits.Load()
}

func TestSubscriberQueueCopiesPayloadOnSend(t *testing.T) {
	got := make(chan []byte, 1)
	send, stop := SubscriberQueue(func(p []byte) { got <- append([]byte(nil), p...) }, 4)
	defer stop()
	buf := []byte("attack")
	send(buf)
	buf[0] = 'X'
	if p := waitChan(t, got, 2*time.Second, "fn never received payload"); string(p) != "attack" {
		t.Errorf("delivered %q, want attack", p)
	}
}

func TestSweepFanoutSendAfterStopDeliversNothing(t *testing.T) {
	for range 50 {
		var hits atomic.Int32
		send, stop := SubscriberQueue(func([]byte) { hits.Add(1) }, 8)
		stop()
		for range 20 {
			send([]byte("late"))
		}
		time.Sleep(time.Millisecond)
		if n := hits.Load(); n != 0 {
			t.Fatalf("send after stop delivered %d times", n)
		}
	}
}

func TestSweepFanoutPublishQueueDeadlineAndCopy(t *testing.T) {
	f := &deadlineFanout{got: make(chan time.Duration, 1), buf: make(chan []byte, 1)}
	send, stop := PublishQueue(f, "t", 4)
	defer stop()
	payload := []byte("hello")
	send(payload)
	copy(payload, "XXXXX")
	if left := <-f.got; left <= 4*time.Second || left > 5*time.Second {
		t.Fatalf("publish deadline = %v, want ~5s", left)
	}
	if got := string(<-f.buf); got != "hello" {
		t.Fatalf("published %q, want hello", got)
	}
}

func TestSweepFanoutStopDropsWithoutReporting(t *testing.T) {
	f := newStalledFanout()
	send, stop := PublishQueueReporting(f, "t", 8)
	var reported atomic.Int32
	failed := func(error) { reported.Add(1) }
	send([]byte("in flight"), failed)
	send([]byte("queued"), failed)
	time.Sleep(20 * time.Millisecond)
	stopped := make(chan struct{})
	go func() { stop(); close(stopped) }()
	time.Sleep(10 * time.Millisecond)
	close(f.release)
	<-stopped
	for range 20 {
		send([]byte("late"), failed)
	}
	time.Sleep(10 * time.Millisecond)
	if n := reported.Load(); n != 0 {
		t.Fatalf("stop drops reported %d failures, want 0", n)
	}
}
