package log

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestWebhookBatchesAndPosts(t *testing.T) {
	var (
		mu       sync.Mutex
		captured [][]json.RawMessage
		hits     atomic.Int32
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		var body struct {
			Entries []json.RawMessage `json:"entries"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode: %v", err)
		}
		mu.Lock()
		captured = append(captured, body.Entries)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	s := WebhookSink(srv.URL, WebhookOpts{
		BatchSize:     3,
		BatchInterval: time.Hour, // size-triggered only
	})
	want := []string{`{"i":0}`, `{"i":1}`, `{"i":2}`}
	var entry []byte
	for _, line := range want {
		entry = append(entry[:0], line...)
		if err := s.Write(entry); err != nil {
			t.Fatal(err)
		}
	}
	// Wait for the batch to flush.
	deadline := time.Now().Add(2 * time.Second)
	for hits.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	if got := hits.Load(); got != 1 {
		t.Fatalf("hits = %d, want 1", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(captured) != 1 || len(captured[0]) != len(want) {
		t.Fatalf("got batches=%v", captured)
	}
	for i, line := range want {
		if got := string(captured[0][i]); got != line {
			t.Errorf("entry %d after buffer reuse = %s, want %s", i, got, line)
		}
	}
}

func TestWebhookFlushesOnInterval(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	s := WebhookSink(srv.URL, WebhookOpts{
		BatchSize:     1000, // never triggered
		BatchInterval: 100 * time.Millisecond,
	})
	_ = s.Write([]byte(`{"k":1}`))

	deadline := time.Now().Add(2 * time.Second)
	for hits.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	_ = s.Close()
	if hits.Load() == 0 {
		t.Fatal("expected interval flush")
	}
}

func TestWebhookCloseFlushesPending(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	s := WebhookSink(srv.URL, WebhookOpts{
		BatchSize:     1000,
		BatchInterval: time.Hour,
	})
	for range 5 {
		_ = s.Write([]byte(`{"k":1}`))
	}
	_ = s.Close()
	if hits.Load() != 1 {
		t.Fatalf("close should flush pending; hits=%d", hits.Load())
	}
}

// TestWebhookCloseIsRaceSafe pins that two concurrent callers can both
// invoke Close without panicking on "close of closed channel".
func TestWebhookCloseIsRaceSafe(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	s := WebhookSink(srv.URL, WebhookOpts{})

	done := make(chan struct{}, 2)
	closer := func() {
		defer func() { _ = recover() }()
		_ = s.Close()
		done <- struct{}{}
	}
	go closer()
	go closer()
	<-done
	<-done

	// Third call should also succeed.
	if err := s.Close(); err != nil {
		t.Fatalf("third Close = %v, want nil", err)
	}
}

// TestWebhookWriteAfterClose pins that the sink is safe to call after
// shutdown, derived loggers held past Stop don't crash, and don't
// silently accumulate entries that never ship.
func TestWebhookWriteAfterClose(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	s := WebhookSink(srv.URL, WebhookOpts{})
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := s.Write([]byte(`{"a":1}`)); err != ErrSinkClosed {
		t.Fatalf("Write after Close = %v, want ErrSinkClosed", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("second Close = %v, want nil", err)
	}
}

// A Write that passed the closed check before Close, and took the queue
// lock after it, used to append behind the final drain: the entry was
// never sent and never counted (2026-10-27 L3). It refuses instead.
func TestWebhookWriteRacingCloseRefuses(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	s := WebhookSink(srv.URL, WebhookOpts{}).(*webhookSink)

	s.mu.Lock()
	wrote := make(chan error, 1)
	go func() { wrote <- s.Write([]byte(`{"a":1}`)) }()
	time.Sleep(20 * time.Millisecond) // Write is past the closed check, parked on mu
	s.closeOnce.Do(func() { close(s.closed) })
	s.mu.Unlock()

	if err := <-wrote; err != ErrSinkClosed {
		t.Errorf("Write that took the lock after Close = %v, want ErrSinkClosed", err)
	}
	_ = s.Close()
}

// TestWebhookCloseInterruptsRetry pins that a Close mid-retry returns
// quickly even when the server is wedged, without this, App.Stop would
// block for up to (Timeout × MaxRetries).
func TestWebhookCloseInterruptsRetry(t *testing.T) {
	// Server: always 503 (retryable), holds the connection.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	s := WebhookSink(srv.URL, WebhookOpts{
		BatchSize:     1,
		BatchInterval: time.Hour,
		MaxRetries:    20,                     // many retries to make total possible delay huge
		Timeout:       100 * time.Millisecond, // each HTTP attempt small but retry sleep grows
	})
	_ = s.Write([]byte(`{"k":1}`))
	time.Sleep(50 * time.Millisecond) // let the worker pick it up + start retrying

	closed := make(chan struct{})
	start := time.Now()
	go func() {
		_ = s.Close()
		close(closed)
	}()
	select {
	case <-closed:
		if d := time.Since(start); d > 2*time.Second {
			t.Fatalf("Close took %v — should interrupt retry promptly", d)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Close did not return; retry sleep is not shutdown-aware")
	}
}

// TestWebhookDroppedCounterAdvances pins the new observability hook:
// drops are no longer silent.
func TestWebhookDroppedCounterAdvances(t *testing.T) {
	block := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-block
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	defer close(block)

	s := WebhookSink(srv.URL, WebhookOpts{
		BatchSize:     1000,
		BatchInterval: time.Hour,
		QueueSize:     2,
		Timeout:       20 * time.Millisecond,
		MaxRetries:    0,
	}).(*webhookSink)
	defer s.Close()

	for range 50 {
		_ = s.Write([]byte(`{"k":1}`))
	}
	if s.Dropped() == 0 {
		t.Fatal("Dropped() returned 0 after over-filling QueueSize=2 with 50 writes")
	}
}

func TestWebhookDropsOldestWhenQueueFull(t *testing.T) {
	// Server never responds in time; queue fills.
	block := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-block
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	defer close(block)

	s := WebhookSink(srv.URL, WebhookOpts{
		BatchSize:     1000,
		BatchInterval: time.Hour,
		QueueSize:     2,
		Timeout:       50 * time.Millisecond,
		MaxRetries:    0,
	})
	defer s.Close()

	// Write more than QueueSize; should not panic, should not block.
	done := make(chan struct{})
	go func() {
		for range 100 {
			_ = s.Write([]byte(`{"k":1}`))
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Write blocked when queue full")
	}
}

// A redirect is refused, not followed: a 307 replays the body and every
// configured header (X-API-Key here) to whatever host it names
// (2026-10-27 I5).
func TestWebhookRefusesRedirects(t *testing.T) {
	var leaked atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		leaked.Add(1)
	}))
	defer other.Close()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
	}))
	defer srv.Close()

	s := WebhookSink(srv.URL, WebhookOpts{BatchSize: 1, BatchInterval: time.Hour, Headers: map[string]string{"X-API-Key": "k"}})
	_ = s.Write([]byte(`{"i":1}`))
	deadline := time.Now().Add(2 * time.Second)
	for hits.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	_ = s.Close()
	if hits.Load() == 0 {
		t.Fatal("the webhook never posted")
	}
	if n := leaked.Load(); n != 0 {
		t.Fatalf("the redirect target got %d requests carrying the key and batch", n)
	}
}

// A 3xx or 4xx is the receiver's final word (a rotated key's 401, a 413
// for an oversize batch): posting it again cannot succeed. postOnce
// returned a plain error, which isRetryable counts as transport trouble,
// so every batch went out MaxRetries+1 times (round 7 R7-073). A 5xx
// still retries.
func TestWebhookNoRetryOn4xx(t *testing.T) {
	for _, code := range []int{http.StatusMultipleChoices, http.StatusUnauthorized, http.StatusRequestEntityTooLarge, 499} {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.WriteHeader(code)
		}))
		s := WebhookSink(srv.URL, WebhookOpts{BatchSize: 1, BatchInterval: time.Hour, MaxRetries: 3})
		_ = s.Write([]byte(`{"i":1}`))
		deadline := time.Now().Add(2 * time.Second)
		for hits.Load() == 0 && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		// The first backoff is 250ms; give a retry room to land.
		time.Sleep(600 * time.Millisecond)
		_ = s.Close()
		srv.Close()
		if n := hits.Load(); n != 1 {
			t.Errorf("status %d: posted %d times, want 1", code, n)
		}
	}
}

func TestWebhookRetriesOn5xx(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	s := WebhookSink(srv.URL, WebhookOpts{BatchSize: 1, BatchInterval: time.Hour, MaxRetries: 3})
	_ = s.Write([]byte(`{"i":1}`))
	deadline := time.Now().Add(3 * time.Second)
	for hits.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	_ = s.Close()
	if n := hits.Load(); n != 2 {
		t.Fatalf("posted %d times, want 2 (a 502 then a retry)", n)
	}
}

// WebhookOpts.Headers cannot override Content-Type, however the key is
// spelled: the body is always the JSON envelope. The skip compared the
// key to "Content-Type" exactly, so "content-type" replaced it and a
// collector that routes on the media type refused or mis-parsed every
// batch.
func TestWebhookContentTypeIsForcedWhateverTheKeyCase(t *testing.T) {
	got := make(chan http.Header, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		select {
		case got <- r.Header.Clone():
		default:
		}
	}))
	defer srv.Close()

	s := WebhookSink(srv.URL, WebhookOpts{
		BatchSize: 1,
		Headers:   map[string]string{"content-type": "text/plain", "x-source": "app"},
	})
	_ = s.Write([]byte(`{"i":1}`))
	select {
	case h := <-got:
		if ct := h.Values("Content-Type"); len(ct) != 1 || ct[0] != "application/json" {
			t.Errorf("Content-Type = %q, want exactly application/json", ct)
		}
		if h.Get("X-Source") != "app" {
			t.Errorf("X-Source = %q, want the configured header", h.Get("X-Source"))
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no batch arrived")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
}
