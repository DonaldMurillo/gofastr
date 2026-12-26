package acp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func LimitHeldBytes(s *Server, n int) int {
	was := s.heldBytesLimit
	s.heldBytesLimit = n
	return was
}

func TestConnCloseKeepsTeardownArmLive(t *testing.T) {
	c := newConn(io.Discard)
	c.close()
	c.close()
	if c.closed == nil {
		t.Fatal("closed channel set to nil")
	}
	select {
	case <-c.closed:
	case <-time.After(2 * time.Second):
		t.Fatal("teardown arm never fired")
	}
}

func TestConnCloseIsRaceFreeUnderReaders(t *testing.T) {
	c := newConn(io.Discard)
	done := make(chan struct{})
	for range 8 {
		go func() {
			select {
			case <-c.closed:
			case <-time.After(2 * time.Second):
			}
			done <- struct{}{}
		}()
	}
	c.close()
	for range 8 {
		<-done
	}
}

func TestClientAfterCloseWritesNothing(t *testing.T) {
	r, w := io.Pipe()
	defer r.Close()
	c := newConn(w)
	c.close()
	client := &Client{conn: c, sessionID: "s1"}
	errs := make(chan error, 2)
	go func() { errs <- client.Update(AgentMessageChunk("m1", "late")) }()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		_, err := client.RequestPermission(ctx, ToolCallUpdate{ToolCallID: "t1"}, nil)
		errs <- err
	}()
	for range 2 {
		select {
		case err := <-errs:
			if err == nil {
				t.Error("write after close succeeded")
			}
		case <-time.After(2 * time.Second):
			t.Fatal("Client call blocked after close")
		}
	}
}

func TestCloseFreesCallsQueuedOnStall(t *testing.T) {
	r, w := io.Pipe()
	defer r.Close()
	c := newConn(w)
	client := &Client{conn: c, sessionID: "s1"}
	go func() { _ = client.Update(AgentMessageChunk("m1", "stuck")) }()
	time.Sleep(20 * time.Millisecond)
	errs := make(chan error, 2)
	go func() { errs <- client.Update(AgentMessageChunk("m2", "queued")) }()
	go func() {
		_, err := client.RequestPermission(context.Background(), ToolCallUpdate{ToolCallID: "t1"}, nil)
		errs <- err
	}()
	time.Sleep(20 * time.Millisecond)
	c.close()
	for range 2 {
		select {
		case err := <-errs:
			if err == nil {
				t.Error("queued write succeeded after close")
			}
		case <-time.After(2 * time.Second):
			t.Fatal("queued call stayed blocked after close")
		}
	}
}

func TestPermissionCancelsBlockedWrite(t *testing.T) {
	r, w := io.Pipe()
	defer r.Close()
	client := &Client{conn: newConn(w), sessionID: "s1"}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	errs := make(chan error, 1)
	go func() { _, err := client.RequestPermission(ctx, ToolCallUpdate{ToolCallID: "t1"}, nil); errs <- err }()
	select {
	case err := <-errs:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v, want DeadlineExceeded", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("permission request stayed blocked in write")
	}
}

func TestPermissionCancelsQueuedWrite(t *testing.T) {
	r, w := io.Pipe()
	defer r.Close()
	client := &Client{conn: newConn(w), sessionID: "s1"}
	go func() { _ = client.Update(AgentMessageChunk("m1", "stuck")) }()
	time.Sleep(20 * time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	errs := make(chan error, 1)
	go func() { _, err := client.RequestPermission(ctx, ToolCallUpdate{ToolCallID: "t1"}, nil); errs <- err }()
	select {
	case err := <-errs:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v, want DeadlineExceeded", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("permission request stayed queued")
	}
}

func TestAbandonedWriteFreesSlot(t *testing.T) {
	r, w := io.Pipe()
	defer r.Close()
	client := &Client{conn: newConn(w), sessionID: "s1"}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := client.RequestPermission(ctx, ToolCallUpdate{ToolCallID: "t1"}, nil); err == nil {
		t.Fatal("permission request on unread output succeeded")
	}
	read := make(chan []byte, 1)
	go func() { buf, _ := io.ReadAll(r); read <- buf }()
	errs := make(chan error, 1)
	go func() { errs <- client.Update(AgentMessageChunk("m1", "after")) }()
	select {
	case err := <-errs:
		if err != nil {
			t.Fatalf("update after abandoned write: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("abandoned write never released slot")
	}
	_ = w.Close()
	if lines := strings.Split(strings.TrimSuffix(string(<-read), "\n"), "\n"); len(lines) != 2 {
		t.Fatalf("got %d lines, want 2: %q", len(lines), lines)
	}
}

func TestCloseFreesBlockedPermission(t *testing.T) {
	r, w := io.Pipe()
	defer r.Close()
	c := newConn(w)
	client := &Client{conn: c, sessionID: "s1"}
	errs := make(chan error, 1)
	go func() {
		_, err := client.RequestPermission(context.Background(), ToolCallUpdate{ToolCallID: "t1"}, nil)
		errs <- err
	}()
	time.Sleep(20 * time.Millisecond)
	c.close()
	select {
	case err := <-errs:
		if !errors.Is(err, errConnClosed) {
			t.Fatalf("err = %v, want errConnClosed", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("blocked permission outlived connection")
	}
}

type panicWriter struct{ msg string }

func (w panicWriter) Write([]byte) (int, error) { panic(w.msg) }

func TestWriterPanicBreaksStream(t *testing.T) {
	client := &Client{conn: newConn(panicWriter{msg: "writer"}), sessionID: "s1"}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if _, err := client.RequestPermission(ctx, ToolCallUpdate{ToolCallID: "t1"}, nil); !errors.Is(err, errWriterPanicked) {
		t.Fatalf("err = %v, want errWriterPanicked", err)
	}
	if err := client.Update(AgentMessageChunk("m1", "after")); !errors.Is(err, errWriterPanicked) {
		t.Fatalf("update after panic: %v", err)
	}
}

func TestWriterPanicIsLogged(t *testing.T) {
	file, err := os.CreateTemp(t.TempDir(), "panic-log")
	if err != nil {
		t.Fatal(err)
	}
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(file, nil)))
	t.Cleanup(func() { slog.SetDefault(prev); _ = file.Close() })
	client := &Client{conn: newConn(panicWriter{msg: "writer\nforged\x1b\u202e"}), sessionID: "s1"}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if _, err := client.RequestPermission(ctx, ToolCallUpdate{ToolCallID: "t1"}, nil); !errors.Is(err, errWriterPanicked) {
		t.Fatalf("err = %v", err)
	}
	data, err := os.ReadFile(file.Name())
	if err != nil {
		t.Fatal(err)
	}
	var record map[string]any
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatalf("missing diagnostic: %q (%v)", data, err)
	}
	panicText, _ := record["panic"].(string)
	stack, _ := record["stack"].(string)
	if record["operation"] != "write" || !strings.Contains(panicText, "writer") ||
		strings.ContainsAny(panicText, "\n\x1b\u202e") || !strings.Contains(stack, "runtime/debug.Stack") {
		t.Fatalf("unsafe diagnostic: %#v", record)
	}
}

type countingWriter struct{ n atomic.Int64 }

func (w *countingWriter) Write(b []byte) (int, error) { w.n.Add(1); return len(b), nil }

func TestCancelledPermissionSendsNothing(t *testing.T) {
	var out countingWriter
	client := &Client{conn: newConn(&out), sessionID: "s1"}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for range 64 {
		if _, err := client.RequestPermission(ctx, ToolCallUpdate{ToolCallID: "t1"}, nil); !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v", err)
		}
	}
	if out.n.Load() != 0 {
		t.Fatalf("cancelled permission wrote %d frames", out.n.Load())
	}
	errs := make(chan error, 1)
	go func() { errs <- client.Update(AgentMessageChunk("m1", "after")) }()
	select {
	case err := <-errs:
		if err != nil || out.n.Load() != 1 {
			t.Fatalf("update after cancelled calls: err=%v frames=%d", err, out.n.Load())
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cancelled permission kept write slot")
	}
}

func TestEmptyRequiredFieldsKept(t *testing.T) {
	for _, c := range []struct {
		v    any
		want []string
	}{
		{TextToolContent(""), []string{`"text":""`}},
		{ContentBlock{Type: ContentResourceLink}, []string{`"uri":""`, `"name":""`}},
		{ToolCallContent{Type: "diff"}, []string{`"path":""`, `"newText":""`}},
		{ToolCallContent{Type: "terminal"}, []string{`"terminalId":""`}},
	} {
		b, err := json.Marshal(c.v)
		if err != nil {
			t.Fatal(err)
		}
		for _, w := range c.want {
			if !strings.Contains(string(b), w) {
				t.Errorf("%s lacks %s", b, w)
			}
		}
	}
	if b, _ := json.Marshal(ContentBlock{Type: ContentText, Text: "hi"}); string(b) != `{"type":"text","text":"hi"}` {
		t.Errorf("text block = %s", b)
	}
}

type shortWriter struct{}

func (shortWriter) Write(p []byte) (int, error) { return len(p) - 1, nil }

func TestWriteFrameReportsShortWrite(t *testing.T) {
	if err := newConn(shortWriter{}).writeFrame(map[string]int{"a": 1}); !errors.Is(err, io.ErrShortWrite) {
		t.Fatalf("writeFrame = %v, want io.ErrShortWrite", err)
	}
}

type partialWriter struct{ calls int }

func (p *partialWriter) Write(b []byte) (int, error) {
	p.calls++
	if p.calls == 1 {
		return 1, errors.New("disk full")
	}
	return len(b), nil
}

func TestPartialWriteLatches(t *testing.T) {
	w := &partialWriter{}
	c := newConn(w)
	if c.writeFrame(map[string]int{"a": 1}) == nil {
		t.Fatal("partial write succeeded")
	}
	if c.writeFrame(map[string]int{"b": 2}) == nil || w.calls != 1 {
		t.Fatalf("writes = %d, want 1", w.calls)
	}
}
