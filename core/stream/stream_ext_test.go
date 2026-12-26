package stream_test

import (
	"bufio"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/fanout"
	"github.com/DonaldMurillo/gofastr/core/stream"
)

func connectSSE(t *testing.T, srv *httptest.Server) *http.Response {
	t.Helper()
	resp, err := http.Get(srv.URL)
	if err != nil {
		t.Fatalf("GET %s: %v", srv.URL, err)
	}
	return resp
}

func firstSSEData(resp *http.Response, ch chan<- string) {
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		if after, ok := strings.CutPrefix(sc.Text(), "data: "); ok {
			ch <- after
			return
		}
	}
	_ = sc.Err()
	close(ch)
}

func streamLines(resp *http.Response, ch chan<- string) {
	go func() {
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			ch <- sc.Text()
		}
		_ = sc.Err()
		close(ch)
	}()
}

func openStreamLines(t *testing.T, b *stream.SSEBroker) (chan string, func()) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(b.Subscribe))
	resp := connectSSE(t, srv)
	lines := make(chan string, 64)
	streamLines(resp, lines)
	time.Sleep(100 * time.Millisecond)
	return lines, func() { resp.Body.Close(); srv.Close() }
}

func TestSSEBrokerFanoutCrossDelivery(t *testing.T) {
	f := fanout.NewInProcess()
	brokerA := stream.NewSSEBroker(stream.SSEBrokerConfig{Topic: "t", Fanout: f})
	brokerB := stream.NewSSEBroker(stream.SSEBrokerConfig{Topic: "t", Fanout: f})
	defer brokerA.Close()
	defer brokerB.Close()
	srvB := httptest.NewServer(http.HandlerFunc(brokerB.Subscribe))
	defer srvB.Close()
	resp := connectSSE(t, srvB)
	defer resp.Body.Close()
	time.Sleep(100 * time.Millisecond)
	brokerA.Publish("msg", "hello-remote")
	dataCh := make(chan string, 1)
	go firstSSEData(resp, dataCh)
	select {
	case d := <-dataCh:
		if !strings.Contains(d, "hello-remote") {
			t.Errorf("data = %q, want hello-remote", d)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for cross-replica delivery")
	}
}

func TestSSEBrokerFanoutOwnNodeNoDup(t *testing.T) {
	f := fanout.NewInProcess()
	brokerA := stream.NewSSEBroker(stream.SSEBrokerConfig{Topic: "t", Fanout: f})
	defer brokerA.Close()
	srvA := httptest.NewServer(http.HandlerFunc(brokerA.Subscribe))
	defer srvA.Close()
	resp := connectSSE(t, srvA)
	defer resp.Body.Close()
	time.Sleep(100 * time.Millisecond)
	brokerA.Publish("msg", "solo-event")
	dataCh := make(chan string, 2)
	go firstSSEData(resp, dataCh)
	select {
	case d := <-dataCh:
		if !strings.Contains(d, "solo-event") {
			t.Errorf("data = %q, want solo-event", d)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for local delivery")
	}
	select {
	case extra := <-dataCh:
		t.Fatalf("duplicate SSE event: %q", extra)
	case <-time.After(150 * time.Millisecond):
	}
}

func TestSSEBrokerFanoutNoFanoutStillWorks(t *testing.T) {
	broker := stream.NewSSEBroker(stream.SSEBrokerConfig{Topic: "t"})
	srv := httptest.NewServer(http.HandlerFunc(broker.Subscribe))
	defer srv.Close()
	resp := connectSSE(t, srv)
	defer resp.Body.Close()
	time.Sleep(100 * time.Millisecond)
	broker.Publish("msg", "local-only")
	dataCh := make(chan string, 1)
	go firstSSEData(resp, dataCh)
	select {
	case d := <-dataCh:
		if !strings.Contains(d, "local-only") {
			t.Errorf("data = %q, want local-only", d)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("local delivery failed without fanout")
	}
	broker.Close()
}

func TestSSEBrokerFanoutStopDetaches(t *testing.T) {
	f := fanout.NewInProcess()
	brokerA := stream.NewSSEBroker(stream.SSEBrokerConfig{Topic: "t", Fanout: f})
	brokerB := stream.NewSSEBroker(stream.SSEBrokerConfig{Topic: "t", Fanout: f})
	defer brokerB.Close()
	srvB := httptest.NewServer(http.HandlerFunc(brokerB.Subscribe))
	defer srvB.Close()
	resp := connectSSE(t, srvB)
	defer resp.Body.Close()
	time.Sleep(100 * time.Millisecond)
	brokerA.Publish("msg", "first")
	dataCh := make(chan string, 1)
	go firstSSEData(resp, dataCh)
	select {
	case <-dataCh:
	case <-time.After(2 * time.Second):
		t.Fatal("pre-close delivery missed")
	}
	brokerA.Close()
	brokerA.Publish("msg", "second")
	dataCh2 := make(chan string, 1)
	go firstSSEData(resp, dataCh2)
	select {
	case extra := <-dataCh2:
		t.Fatalf("B received event after A.Close(): %q", extra)
	case <-time.After(150 * time.Millisecond):
	}
}

type stalledFanout struct{}

func (stalledFanout) Publish(ctx context.Context, _ string, _ []byte) error {
	<-ctx.Done()
	return ctx.Err()
}
func (stalledFanout) Subscribe(string, func([]byte)) (func(), error) { return func() {}, nil }

func TestSSEBrokerPublishNonBlockingOnStall(t *testing.T) {
	b := stream.NewSSEBroker(stream.SSEBrokerConfig{Topic: "t", Fanout: stalledFanout{}})
	defer b.Close()
	done := make(chan struct{})
	go func() {
		for range 50 {
			b.Publish("ev", "data")
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Publish blocked on stalled fanout")
	}
}

func TestSSEFanoutTopicIsolation(t *testing.T) {
	f := fanout.NewInProcess()
	alpha := stream.NewSSEBroker(stream.SSEBrokerConfig{Topic: "alpha", Fanout: f})
	beta := stream.NewSSEBroker(stream.SSEBrokerConfig{Topic: "beta", Fanout: f})
	defer alpha.Close()
	defer beta.Close()
	lines, cleanup := openStreamLines(t, beta)
	defer cleanup()
	alpha.Publish("msg", "alpha-secret")
	select {
	case line, ok := <-lines:
		if !ok {
			t.Fatal("stream ended during isolation window")
		}
		if strings.Contains(line, "alpha-secret") {
			t.Fatalf("cross-topic leak: %q", line)
		}
	case <-time.After(300 * time.Millisecond):
	}
	beta.Publish("msg", "beta-hello")
	for {
		select {
		case line, ok := <-lines:
			if !ok {
				t.Fatal("stream ended before control event")
			}
			if strings.Contains(line, "beta-hello") {
				return
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for control event")
		}
	}
}

func TestSSEFanoutPreservesNameAndID(t *testing.T) {
	f := fanout.NewInProcess()
	origin := stream.NewSSEBroker(stream.SSEBrokerConfig{Topic: "t", Fanout: f})
	peer := stream.NewSSEBroker(stream.SSEBrokerConfig{Topic: "t", Fanout: f})
	defer origin.Close()
	defer peer.Close()
	lines, cleanup := openStreamLines(t, peer)
	defer cleanup()
	origin.Publish("tick", "cross-body", "evt-77")
	want := map[string]bool{"event: tick": false, "id: evt-77": false, "data: cross-body": false}
	timeout := time.After(2 * time.Second)
	for {
		complete := true
		for _, seen := range want {
			complete = complete && seen
		}
		if complete {
			return
		}
		select {
		case line, ok := <-lines:
			if !ok {
				t.Fatalf("stream ended early: %v", want)
			}
			if _, tracked := want[line]; tracked {
				want[line] = true
			}
		case <-timeout:
			t.Fatalf("timed out waiting for envelope: %v", want)
		}
	}
}

func collectHostileSSE(t *testing.T, lines <-chan string) []string {
	t.Helper()
	var got []string
	timeout := time.After(2 * time.Second)
	for {
		select {
		case line, ok := <-lines:
			if !ok {
				t.Fatalf("stream ended early; got %q", got)
			}
			got = append(got, line)
			if line == "data: retry: 999" {
				return got
			}
		case <-timeout:
			t.Fatalf("timed out; got %q", got)
		}
	}
}

func assertCleanHostileSSE(t *testing.T, got []string) {
	t.Helper()
	hasEvent, hasID := false, false
	for _, line := range got {
		if strings.HasPrefix(line, "retry:") || line == "event: forged" || line == "data: forged" {
			t.Fatalf("forged SSE field reached stream: %q", line)
		}
		hasEvent = hasEvent || line == "event: evt"
		hasID = hasID || line == "id: 42"
	}
	if !hasEvent || !hasID {
		t.Fatalf("sanitized envelope lost fields: %q", got)
	}
}

func TestSSEHostileEnvelopeSanitized(t *testing.T) {
	publish := func(b *stream.SSEBroker) {
		b.Publish("evt\ndata: forged", "body\r\nretry: 999", "42\nretry: 0")
	}
	t.Run("local publish lane", func(t *testing.T) {
		broker := stream.NewSSEBroker(stream.SSEBrokerConfig{Topic: "t"})
		defer broker.Close()
		lines, cleanup := openStreamLines(t, broker)
		defer cleanup()
		publish(broker)
		assertCleanHostileSSE(t, collectHostileSSE(t, lines))
	})
	t.Run("cross-replica lane", func(t *testing.T) {
		f := fanout.NewInProcess()
		origin := stream.NewSSEBroker(stream.SSEBrokerConfig{Topic: "t", Fanout: f})
		peer := stream.NewSSEBroker(stream.SSEBrokerConfig{Topic: "t", Fanout: f})
		defer origin.Close()
		defer peer.Close()
		lines, cleanup := openStreamLines(t, peer)
		defer cleanup()
		publish(origin)
		assertCleanHostileSSE(t, collectHostileSSE(t, lines))
	})
}
