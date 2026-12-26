package fanout

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type recv struct {
	mu  sync.Mutex
	got [][]byte
}

func (r *recv) add(p []byte) {
	r.mu.Lock()
	r.got = append(r.got, append([]byte(nil), p...))
	r.mu.Unlock()
}

func (r *recv) snapshot() [][]byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([][]byte, len(r.got))
	copy(out, r.got)
	return out
}

func (r *recv) waitN(t *testing.T, n int, msg string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if len(r.snapshot()) >= n {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("%s: wanted %d payloads, got %d", msg, n, len(r.snapshot()))
}

func waitChan[T any](t *testing.T, ch <-chan T, d time.Duration, msg string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(d):
		t.Fatal(msg)
		var zero T
		return zero
	}
}

func TestNewNodeID(t *testing.T) {
	t.Parallel()
	if a, b := NewNodeID(), NewNodeID(); len(a) != 32 || a == b {
		t.Fatalf("bad node ids: %q %q", a, b)
	}
}

func TestWrapUnwrapRoundTrip(t *testing.T) {
	t.Parallel()
	body := []byte(`{"hello":"world"}`)
	wrapped := Wrap("node-A", body)
	if bytes.Equal(wrapped, body) {
		t.Fatal("Wrap returned body unchanged")
	}
	nodeID, got, err := Unwrap(wrapped)
	if err != nil || nodeID != "node-A" || !bytes.Equal(got, body) {
		t.Fatalf("Unwrap = (%q, %q, %v)", nodeID, got, err)
	}
}

func TestUnwrapInvalid(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{"not json", `{}`} {
		if _, _, err := Unwrap([]byte(raw)); err == nil {
			t.Fatalf("Unwrap accepted %q", raw)
		}
	}
}

func TestWrapIsJSON(t *testing.T) {
	t.Parallel()
	if wrapped := string(Wrap("n1", []byte("payload"))); !strings.Contains(wrapped, `"n"`) || !strings.Contains(wrapped, `"b"`) {
		t.Fatalf("envelope missing keys: %s", wrapped)
	}
}

func TestUnwrapHostileEnvelopeShapes(t *testing.T) {
	for _, raw := range []string{
		"", "not json", "null", "[]", `["node-a","body"]`, `"node-a"`, "123", "true",
		`{}`, `{"b":"body"}`, `{"n":"","b":"body"}`, `{"n":"a","b":"x"}trailing`, `{"n":"a","b":"x","n":""}`,
	} {
		if _, _, err := Unwrap([]byte(raw)); err == nil {
			t.Errorf("SECURITY: [fanout] Unwrap accepted %q", raw)
		}
	}
}

func TestWrapUnwrapBinaryRoundTrip(t *testing.T) {
	for name, body := range map[string][]byte{
		"quote and markup": []byte(`quote" angle<> amp& back\\ slash`),
		"control bytes":    []byte("nl\n tab\t nul\x00 del\x7f cr\r"),
		"invalid utf-8":    []byte("prefix\xff\xffsuffix"),
	} {
		if node, got, err := Unwrap(Wrap("node-A", body)); err != nil || node != "node-A" || !bytes.Equal(got, body) {
			t.Errorf("SECURITY: [fanout] %s: (%q, %x, %v) want %x", name, node, got, err, body)
		}
	}
	if env := Wrap("node-A", []byte("a\nb")); bytes.IndexByte(env, '\n') >= 0 {
		t.Errorf("SECURITY: [fanout] envelope contains raw newline")
	}
}

func TestSweepFanoutUnwrapForeignDropsOwnAndMalformed(t *testing.T) {
	if _, _, ok := UnwrapForeign("me", Wrap("me", []byte("x"))); ok {
		t.Fatal("UnwrapForeign accepted own envelope")
	}
	if _, _, ok := UnwrapForeign("me", []byte(`{"b":"x"}`)); ok {
		t.Fatal("UnwrapForeign accepted envelope without node id")
	}
	if origin, body, ok := UnwrapForeign("me", Wrap("peer", []byte("x"))); !ok || origin != "peer" || string(body) != "x" {
		t.Fatalf("UnwrapForeign(peer) = %q, %q, %v", origin, body, ok)
	}
}

func TestInProcessSubscribePublish(t *testing.T) {
	t.Parallel()
	f, r := NewInProcess(), &recv{}
	cancel, err := f.Subscribe("t", r.add)
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	defer cancel()
	if err := f.Publish(context.Background(), "t", []byte("hello")); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	r.waitN(t, 1, "single deliver")
}

func TestInProcessTwoSubscribers(t *testing.T) {
	t.Parallel()
	f, a, b := NewInProcess(), &recv{}, &recv{}
	ca, _ := f.Subscribe("t", a.add)
	defer ca()
	cb, _ := f.Subscribe("t", b.add)
	defer cb()
	if err := f.Publish(context.Background(), "t", []byte("m1")); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	a.waitN(t, 1, "a deliver")
	b.waitN(t, 1, "b deliver")
}

func TestInProcessTopicIsolation(t *testing.T) {
	t.Parallel()
	f, other := NewInProcess(), &recv{}
	_, _ = f.Subscribe("other", other.add)
	got := make(chan []byte, 4)
	cancel, _ := f.Subscribe("mine", func(p []byte) { got <- p })
	defer cancel()
	_ = f.Publish(context.Background(), "other", []byte("nope"))
	_ = f.Publish(context.Background(), "mine", []byte("yes"))
	if p := waitChan(t, got, time.Second, "timed out waiting for mine"); string(p) != "yes" {
		t.Fatalf("got %q, want yes", p)
	}
}

func TestInProcessOrderedDelivery(t *testing.T) {
	t.Parallel()
	f := NewInProcess()
	var (
		mu  sync.Mutex
		got []int
	)
	cancel, _ := f.Subscribe("ord", func(p []byte) {
		mu.Lock()
		got = append(got, int(p[0]))
		mu.Unlock()
	})
	defer cancel()
	for i := range 20 {
		if err := f.Publish(context.Background(), "ord", []byte{byte(i)}); err != nil {
			t.Fatalf("Publish %d: %v", i, err)
		}
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(got)
		mu.Unlock()
		if n >= 20 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 20 {
		t.Fatalf("got %d messages, want 20", len(got))
	}
	for i, v := range got {
		if v != i {
			t.Fatalf("out of order at %d: got %d (%v)", i, v, got)
		}
	}
}

func TestInProcessCancelStopsDelivery(t *testing.T) {
	t.Parallel()
	f := NewInProcess()
	var n atomic.Int64
	cancel, _ := f.Subscribe("t", func([]byte) { n.Add(1) })
	cancel()
	if err := f.Publish(context.Background(), "t", []byte("x")); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	time.Sleep(50 * time.Millisecond)
	if n.Load() != 0 {
		t.Fatalf("received after cancel: %d", n.Load())
	}
}

func TestInProcessOverflowDropOldest(t *testing.T) {
	t.Parallel()
	f := NewInProcess(WithInProcessQueue(2))
	cancel, _ := f.Subscribe("t", func([]byte) { time.Sleep(time.Hour) })
	defer cancel()
	done := make(chan struct{})
	go func() {
		for i := range 50 {
			_ = f.Publish(context.Background(), "t", []byte{byte(i)})
		}
		close(done)
	}()
	waitChan(t, done, 2*time.Second, "Publish blocked on full subscriber queue")
}

func TestInProcessDiscardsEmptyTopic(t *testing.T) {
	ip := NewInProcess()
	first, err := ip.Subscribe("topic", func([]byte) {})
	if err != nil {
		t.Fatal(err)
	}
	last, err := ip.Subscribe("topic", func([]byte) {})
	if err != nil {
		t.Fatal(err)
	}
	defer last()
	first()
	if len(ip.topics["topic"]) != 1 {
		t.Fatal("cancel removed remaining subscriber")
	}
	last()
	if _, ok := ip.topics["topic"]; ok {
		t.Fatal("cancel retained empty topic")
	}
}

type fakeRedis struct {
	mu         sync.Mutex
	channels   map[string][]func([]byte)
	publishErr error
}

func newFakeRedis() *fakeRedis { return &fakeRedis{channels: map[string][]func([]byte){}} }

func (r *fakeRedis) Publish(_ context.Context, channel string, payload []byte) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.publishErr != nil {
		return r.publishErr
	}
	for _, fn := range r.channels[channel] {
		fn(append([]byte(nil), payload...))
	}
	return nil
}

func (r *fakeRedis) Subscribe(_ context.Context, channel string, fn func([]byte)) (func(), error) {
	r.mu.Lock()
	r.channels[channel] = append(r.channels[channel], fn)
	idx := len(r.channels[channel]) - 1
	r.mu.Unlock()
	return func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.channels[channel][idx] = nil
	}, nil
}

type redisCancelCounter struct {
	*fakeRedis
	cancels int
}

func (r *redisCancelCounter) Subscribe(context.Context, string, func([]byte)) (func(), error) {
	return func() { r.cancels++ }, nil
}

func TestRedisAdapterSubscribePublish(t *testing.T) {
	t.Parallel()
	f, r := NewRedis(newFakeRedis()), &recv{}
	cancel, err := f.Subscribe("t", r.add)
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	defer cancel()
	if err := f.Publish(context.Background(), "t", []byte("hi")); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	r.waitN(t, 1, "redis deliver")
}

func TestRedisAdapterPublishError(t *testing.T) {
	t.Parallel()
	redis, boom := newFakeRedis(), errors.New("redis down")
	redis.publishErr = boom
	if err := NewRedis(redis).Publish(context.Background(), "t", []byte("x")); !errors.Is(err, boom) {
		t.Fatalf("Publish err = %v, want %v", err, boom)
	}
}

func TestRedisAdapterSlowSubDoesNotStallOthers(t *testing.T) {
	t.Parallel()
	f := NewRedis(newFakeRedis())
	block := make(chan struct{})
	t.Cleanup(func() { close(block) })
	cancelA, _ := f.Subscribe("t", func([]byte) { <-block })
	defer cancelA()
	got := make(chan []byte, 1)
	cancelB, _ := f.Subscribe("t", func(p []byte) {
		select {
		case got <- p:
		default:
		}
	})
	defer cancelB()
	go func() { _ = f.Publish(context.Background(), "t", []byte("ping")) }()
	if p := waitChan(t, got, 2*time.Second, "subscriber B stalled"); string(p) != "ping" {
		t.Fatalf("got %q, want ping", p)
	}
}

func TestRedisCancelCallsUpstreamOnce(t *testing.T) {
	r := &redisCancelCounter{}
	cancel, err := NewRedis(r).Subscribe("topic", func([]byte) {})
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	cancel()
	if r.cancels != 1 {
		t.Fatalf("upstream canceled %d times, want 1", r.cancels)
	}
}
