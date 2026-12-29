package stream

import (
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/netguard"
)

type flushRecorder struct {
	*httptest.ResponseRecorder
	flushed int
}

func (f *flushRecorder) Flush() { f.flushed++ }

func newFlushRecorder() *flushRecorder {
	return &flushRecorder{ResponseRecorder: httptest.NewRecorder()}
}

type chunkResponse struct {
	*httptest.ResponseRecorder
	short    bool
	flushErr error
}

func (r *chunkResponse) Write(p []byte) (int, error) {
	if r.short {
		return len(p) - 1, nil
	}
	return r.ResponseRecorder.Write(p)
}

func (r *chunkResponse) FlushError() error { return r.flushErr }

type deadlineRecorder struct {
	*httptest.ResponseRecorder
	armed []time.Time
}

func (d *deadlineRecorder) SetWriteDeadline(t time.Time) error {
	d.armed = append(d.armed, t)
	return nil
}

func assertSSEOutput(t *testing.T, fn func(*SSEWriter), want string, wantFlushes int) {
	t.Helper()
	rec := newFlushRecorder()
	fn(NewSSEWriter(rec))
	if got := rec.Body.String(); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if wantFlushes > 0 && rec.flushed != wantFlushes {
		t.Errorf("flushes = %d, want %d", rec.flushed, wantFlushes)
	}
}

func TestWriteEvent(t *testing.T) {
	assertSSEOutput(t, func(s *SSEWriter) {
		if err := s.WriteEvent("update", "hello world"); err != nil {
			t.Fatalf("WriteEvent: %v", err)
		}
	}, "event: update\ndata: hello world\n\n", 1)
}

func TestSSEWriterReportsFlushFailure(t *testing.T) {
	rec := &chunkResponse{ResponseRecorder: httptest.NewRecorder(), flushErr: io.ErrClosedPipe}
	if err := NewSSEWriter(rec).WriteComment("heartbeat"); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("heartbeat returned %v, want %v", err, io.ErrClosedPipe)
	}
}

func TestWriteData(t *testing.T) {
	assertSSEOutput(t, func(s *SSEWriter) {
		if err := s.WriteData("just data"); err != nil {
			t.Fatalf("WriteData: %v", err)
		}
	}, "data: just data\n\n", 0)
}

func TestWriteComment(t *testing.T) {
	assertSSEOutput(t, func(s *SSEWriter) {
		if err := s.WriteComment("ping"); err != nil {
			t.Fatalf("WriteComment: %v", err)
		}
	}, ": ping\n\n", 0)
}

func TestMultipleEvents(t *testing.T) {
	assertSSEOutput(t, func(s *SSEWriter) {
		_ = s.WriteData("first")
		_ = s.WriteEvent("custom", "second")
		_ = s.WriteComment("keepalive")
		_ = s.WriteData("third")
	}, "data: first\n\nevent: custom\ndata: second\n\n: keepalive\n\ndata: third\n\n", 4)
}

func TestContentTypeHeader(t *testing.T) {
	rec := newFlushRecorder()
	_ = NewSSEWriter(rec).WriteData("x")
	if ct := rec.Header().Get("Content-Type"); ct != "text/event-stream" {
		t.Errorf("Content-Type = %q", ct)
	}
}

func TestSSEWriterInitialFlushCommitsHeaders(t *testing.T) {
	rec := httptest.NewRecorder()
	sse := NewSSEWriter(rec)
	sse.Flush()
	if !rec.Flushed || rec.Body.Len() != 0 {
		t.Fatalf("initial Flush: flushed=%t body=%q", rec.Flushed, rec.Body.String())
	}
	if err := sse.WriteData("ready"); err != nil {
		t.Fatalf("WriteData: %v", err)
	}
	res := rec.Result()
	defer res.Body.Close()
	for name, want := range map[string]string{
		"Content-Type":  "text/event-stream",
		"Cache-Control": "no-cache",
		"Connection":    "keep-alive",
	} {
		if got := res.Header.Get(name); got != want {
			t.Errorf("committed %s = %q, want %q", name, got, want)
		}
	}
	if got := rec.Body.String(); got != "data: ready\n\n" {
		t.Errorf("body = %q", got)
	}
}

func TestCacheControlHeader(t *testing.T) {
	rec := newFlushRecorder()
	_ = NewSSEWriter(rec).WriteData("x")
	if cc := rec.Header().Get("Cache-Control"); cc != "no-cache" {
		t.Errorf("Cache-Control = %q", cc)
	}
}

func TestConnectionHeader(t *testing.T) {
	rec := newFlushRecorder()
	_ = NewSSEWriter(rec).WriteData("x")
	if conn := rec.Header().Get("Connection"); conn != "keep-alive" {
		t.Errorf("Connection = %q", conn)
	}
}

func TestSSEWriterPreservesPresetHeaders(t *testing.T) {
	for _, first := range []struct {
		name string
		send func(*testing.T, *SSEWriter)
	}{
		{"write", func(t *testing.T, sse *SSEWriter) {
			if err := sse.WriteData("ready"); err != nil {
				t.Fatalf("WriteData: %v", err)
			}
		}},
		{"flush", func(_ *testing.T, sse *SSEWriter) { sse.Flush() }},
	} {
		t.Run(first.name, func(t *testing.T) {
			for _, tc := range []struct{ name, key, value, want string }{
				{name: "defaults"},
				{name: "content-type", key: "Content-Type", value: "text/event-stream; charset=utf-8", want: "text/event-stream; charset=utf-8"},
				{name: "html-content-type", key: "Content-Type", value: "text/html", want: "text/event-stream"},
				{name: "json-content-type", key: "Content-Type", value: "application/json", want: "text/event-stream"},
				{name: "malformed-content-type", key: "Content-Type", value: "text/event-stream; charset", want: "text/event-stream"},
				{name: "cache-control", key: "Cache-Control", value: "no-store", want: "no-store"},
				{name: "connection", key: "Connection", value: "upgrade", want: "upgrade"},
				{name: "empty-cache-control", key: "Cache-Control"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					checkSSEWriterPresetHeaders(t, first.send, tc.key, tc.value, tc.want)
				})
			}
		})
	}
}

func checkSSEWriterPresetHeaders(t *testing.T, send func(*testing.T, *SSEWriter), presetKey, presetValue, wantPreset string) {
	t.Helper()
	rec := httptest.NewRecorder()
	if presetKey != "" {
		rec.Header().Set(presetKey, presetValue)
	}
	send(t, NewSSEWriter(rec))
	if !rec.Flushed {
		t.Fatal("response was not flushed")
	}
	res := rec.Result()
	defer res.Body.Close()
	for key, want := range map[string]string{
		"Content-Type":  "text/event-stream",
		"Cache-Control": "no-cache",
		"Connection":    "keep-alive",
	} {
		if key == presetKey {
			want = wantPreset
		}
		if values := res.Header.Values(key); len(values) != 1 || values[0] != want {
			t.Errorf("committed %s = %q, want [%q]", key, values, want)
		}
	}
}

func TestHeadersNotSetBeforeFirstWrite(t *testing.T) {
	rec := newFlushRecorder()
	_ = NewSSEWriter(rec)
	if ct := rec.Header().Get("Content-Type"); ct != "" {
		t.Errorf("Content-Type should be empty before first write, got %q", ct)
	}
}

func TestSetRetry(t *testing.T) {
	rec := newFlushRecorder()
	NewSSEWriter(rec).SetRetry(5)
	if body := rec.Body.String(); !strings.Contains(body, "retry: 5000\n\n") {
		t.Errorf("got %q", body)
	}
}

func TestSetRetryWritesMillisecondsFromSeconds(t *testing.T) {
	rec := httptest.NewRecorder()
	NewSSEWriter(rec).SetRetry(5)
	got := rec.Body.String()
	if !strings.Contains(got, "retry: 5000\n") || !strings.HasSuffix(got, "retry: 5000\n\n") || !rec.Flushed {
		t.Fatalf("SetRetry(5) wrote %q flushed=%v", got, rec.Flushed)
	}
}

func TestSetRetryCapsAtMaxInt64(t *testing.T) {
	if int64(math.MaxInt) <= math.MaxInt64/1000 {
		t.Skip("int cannot reach the overflow guard on this platform")
	}
	rec := httptest.NewRecorder()
	NewSSEWriter(rec).SetRetry(math.MaxInt)
	if got, want := rec.Body.String(), "retry: 9223372036854775807\n\n"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestSetID(t *testing.T) {
	rec := newFlushRecorder()
	sse := NewSSEWriter(rec)
	sse.SetID("42")
	_ = sse.WriteData("payload")
	if !strings.Contains(rec.Body.String(), "id: 42\n") {
		t.Errorf("expected id field in %q", rec.Body.String())
	}
}

func TestSetIDOnlyAppliesOnce(t *testing.T) {
	rec := newFlushRecorder()
	sse := NewSSEWriter(rec)
	sse.SetID("42")
	_ = sse.WriteData("first")
	_ = sse.WriteData("second")
	if count := strings.Count(rec.Body.String(), "id: 42\n"); count != 1 {
		t.Errorf("expected id once, got %d", count)
	}
}

func TestMultilineData(t *testing.T) {
	assertSSEOutput(t, func(s *SSEWriter) { _ = s.WriteData("line1\nline2\nline3") }, "data: line1\ndata: line2\ndata: line3\n\n", 0)
}

func TestLastEventIDFromHeader(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/events", nil)
	req.Header.Set("Last-Event-ID", "123")
	if got := LastEventID(req); got != "123" {
		t.Errorf("LastEventID = %q, want 123", got)
	}
}

func TestLastEventIDFromQueryParam(t *testing.T) {
	if got := LastEventID(httptest.NewRequest(http.MethodGet, "/events?last_event_id=456", nil)); got != "456" {
		t.Errorf("LastEventID = %q, want 456", got)
	}
}

func TestLastEventIDHeaderOverridesQuery(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/events?last_event_id=456", nil)
	req.Header.Set("Last-Event-ID", "123")
	if got := LastEventID(req); got != "123" {
		t.Errorf("LastEventID = %q, want 123", got)
	}
}

func TestLastEventIDEmpty(t *testing.T) {
	if got := LastEventID(httptest.NewRequest(http.MethodGet, "/events", nil)); got != "" {
		t.Errorf("LastEventID = %q, want empty", got)
	}
}

func TestWriteMessage(t *testing.T) {
	assertSSEOutput(t, func(s *SSEWriter) { _ = s.WriteMessage("hello") }, "event: message\ndata: hello\n\n", 0)
}

func TestWriteError(t *testing.T) {
	assertSSEOutput(t, func(s *SSEWriter) { _ = s.WriteError("something broke") }, "event: error\ndata: something broke\n\n", 0)
}

func TestWriteDone(t *testing.T) {
	assertSSEOutput(t, func(s *SSEWriter) { _ = s.WriteDone() }, "event: done\ndata: [DONE]\n\n", 0)
}

func TestEncodeMessage(t *testing.T) {
	if got, want := Encode(Event{Type: Message, Data: "hello"}), "data: hello\n\n"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestEncodeError(t *testing.T) {
	if got, want := Encode(Event{Type: Error, Data: "fail"}), "event: error\ndata: fail\n\n"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestEncodeDone(t *testing.T) {
	if got, want := Encode(Event{Type: Done, Data: "[DONE]"}), "event: done\ndata: [DONE]\n\n"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestEncodeCustom(t *testing.T) {
	if got, want := Encode(Event{Type: Custom, Name: "update", Data: "payload"}), "event: update\ndata: payload\n\n"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestEncodeWithID(t *testing.T) {
	if got, want := Encode(Event{Type: Message, Data: "hi", ID: "99"}), "id: 99\ndata: hi\n\n"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestEncodeMultiline(t *testing.T) {
	if got, want := Encode(Event{Type: Message, Data: "a\nb\nc"}), "data: a\ndata: b\ndata: c\n\n"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestEventEncode_StripsNewlinesFromID(t *testing.T) {
	if out := Encode(Event{ID: "42\nevent: forged", Data: "hello"}); strings.Contains(out, "event: forged") {
		t.Fatalf("injected SSE field from ID: %q", out)
	}
}

func TestEventEncode_StripsNULFromID(t *testing.T) {
	if out := Encode(Event{ID: "42\x00event: forged", Data: "hello"}); strings.Contains(out, "\x00") || strings.Contains(out, "event: forged") {
		t.Fatalf("retained control payload in ID: %q", out)
	}
}

func TestEventEncode_StripsNewlinesFromCustomEventName(t *testing.T) {
	if out := Encode(Event{Type: Custom, Name: "update\ndata: forged", Data: "hello"}); strings.Contains(out, "data: forged") {
		t.Fatalf("injected SSE field from custom name: %q", out)
	}
}

func TestEventEncode_StripsNULFromCustomEventName(t *testing.T) {
	if out := Encode(Event{Type: Custom, Name: "update\x00data: forged", Data: "hello"}); strings.Contains(out, "\x00") || strings.Contains(out, "data: forged") {
		t.Fatalf("retained control payload in custom name: %q", out)
	}
}

func TestChunkedWriteChunk(t *testing.T) {
	rec := newFlushRecorder()
	if err := NewChunkedWriter(rec).WriteChunk([]byte("hello")); err != nil {
		t.Fatalf("WriteChunk: %v", err)
	}
	if rec.Body.String() != "hello" || rec.flushed == 0 {
		t.Errorf("body=%q flushed=%d", rec.Body.String(), rec.flushed)
	}
}

func TestChunkedMultipleWrites(t *testing.T) {
	rec := newFlushRecorder()
	cw := NewChunkedWriter(rec)
	_ = cw.WriteChunk([]byte("aaa"))
	_ = cw.WriteChunk([]byte("bbb"))
	if rec.Body.String() != "aaabbb" || rec.flushed != 2 {
		t.Errorf("body=%q flushed=%d", rec.Body.String(), rec.flushed)
	}
}

func TestChunkedClose(t *testing.T) {
	rec := newFlushRecorder()
	cw := NewChunkedWriter(rec)
	_ = cw.WriteChunk([]byte("data"))
	_ = cw.Close()
	if rec.flushed != 2 {
		t.Errorf("expected 2 flushes, got %d", rec.flushed)
	}
	_ = cw.Close()
	if rec.flushed != 3 {
		t.Errorf("expected 3 flushes, got %d", rec.flushed)
	}
}

func TestChunkedWriterReportsShortWrite(t *testing.T) {
	c := NewChunkedWriter(&chunkResponse{ResponseRecorder: httptest.NewRecorder(), short: true})
	if err := c.WriteChunk([]byte("chunk")); !errors.Is(err, io.ErrShortWrite) {
		t.Fatalf("error = %v", err)
	}
}

func TestChunkedWriterReportsFlushErrors(t *testing.T) {
	want := errors.New("flush failed")
	c := NewChunkedWriter(&chunkResponse{ResponseRecorder: httptest.NewRecorder(), flushErr: want})
	if err := c.WriteChunk([]byte("chunk")); !errors.Is(err, want) {
		t.Errorf("write error = %v", err)
	}
	if err := c.Close(); !errors.Is(err, want) {
		t.Errorf("close error = %v", err)
	}
}

func TestDefaultOriginCheckIsNetguards(t *testing.T) {
	for _, tc := range []struct {
		origin, host string
		want         bool
	}{
		{"", "app.example", true},
		{"https://app.example", "app.example", true},
		{"https://APP.example", "app.example", true},
		{"http://app.example:8080", "app.example:8080", true},
		{"https://evil.example", "app.example", false},
		{"https://app.example:9", "app.example", false},
		{"null", "app.example", false},
		{"null", "", false},
		{"%zz", "", false},
		{"app.example", "app.example", false},
	} {
		r := httptest.NewRequest(http.MethodGet, "/ws", nil)
		r.Host = tc.host
		if tc.origin != "" {
			r.Header.Set("Origin", tc.origin)
		}
		if got, shared := checkOrigin(r, nil), netguard.OriginAllowed(r, nil); got != shared || got != tc.want {
			t.Errorf("Origin %q Host %q: ws=%v netguard=%v want=%v", tc.origin, tc.host, got, shared, tc.want)
		}
	}
	r := httptest.NewRequest(http.MethodGet, "/ws", nil)
	r.Header.Set("Origin", "https://evil.example")
	if !checkOrigin(r, func(*http.Request) bool { return true }) {
		t.Error("CheckOrigin did not replace default check")
	}
}

func TestSSEWriterArmsWriteDeadline(t *testing.T) {
	for name, write := range map[string]func(*SSEWriter) error{
		"event":   func(s *SSEWriter) error { return s.WriteEvent("x", "y") },
		"data":    func(s *SSEWriter) error { return s.WriteData("y") },
		"comment": func(s *SSEWriter) error { return s.WriteComment("ping") },
		"retry":   func(s *SSEWriter) error { s.SetRetry(3); return nil },
		"flush":   func(s *SSEWriter) error { s.Flush(); return nil },
	} {
		t.Run(name, func(t *testing.T) {
			rec := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
			before := time.Now()
			if err := write(NewSSEWriter(rec)); err != nil {
				t.Fatal(err)
			}
			if len(rec.armed) < 2 {
				t.Fatalf("armed %v: want deadline then clear", rec.armed)
			}
			if d := rec.armed[0]; !d.After(before) || d.After(before.Add(time.Minute)) {
				t.Fatalf("deadline %v out of bounds", d)
			}
			if d := rec.armed[len(rec.armed)-1]; !d.IsZero() {
				t.Fatalf("deadline %v still armed", d)
			}
		})
	}
}

func TestSSEWriterSurvivesIdleOnHTTP2(t *testing.T) {
	old := sseWriteTimeout
	sseWriteTimeout = 100 * time.Millisecond
	t.Cleanup(func() { sseWriteTimeout = old })
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		s := NewSSEWriter(w)
		for range 2 {
			if err := s.WriteData("x"); err != nil {
				return
			}
			time.Sleep(4 * sseWriteTimeout)
		}
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()
	resp, err := srv.Client().Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.ProtoMajor != 2 {
		t.Fatalf("proto = %s, want HTTP/2", resp.Proto)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil || string(body) != "data: x\n\ndata: x\n\n" {
		t.Fatalf("body=%q err=%v", body, err)
	}
}

func TestSSEWriterWritesWithoutDeadlineSupport(t *testing.T) {
	rec := httptest.NewRecorder()
	if err := NewSSEWriter(rec).WriteData("y"); err != nil || rec.Body.String() != "data: y\n\n" {
		t.Fatalf("err=%v body=%q", err, rec.Body.String())
	}
}

func TestSSE_DataStripsCRandNUL(t *testing.T) {
	for _, p := range []string{"hello\rretry: 0", "hello\nevent: forged", "hello\x00id: forged", "line1\r\nline2"} {
		t.Run(p, func(t *testing.T) {
			rec := newFlushRecorder()
			if err := NewSSEWriter(rec).WriteData(p); err != nil {
				t.Fatalf("WriteData: %v", err)
			}
			if body := rec.Body.String(); strings.Contains(body, "\r") || strings.Contains(body, "\x00") {
				t.Fatalf("WriteData leaked CR/NUL: %q", body)
			}
		})
	}
}

func TestSSE_SetRetryDropsNonPositive(t *testing.T) {
	for _, v := range []int{0, -1, -100} {
		rec := newFlushRecorder()
		NewSSEWriter(rec).SetRetry(v)
		if strings.Contains(rec.Body.String(), "retry:") {
			t.Fatalf("SetRetry(%d) leaked retry: %q", v, rec.Body.String())
		}
	}
}

func TestSSE_EventNameInjection(t *testing.T) {
	rr := httptest.NewRecorder()
	_ = NewSSEWriter(rr).WriteEvent("message\nevent: injected", "data")
	eventCount := 0
	for _, line := range strings.Split(rr.Body.String(), "\n") {
		if strings.HasPrefix(line, "event: ") {
			eventCount++
		}
	}
	if eventCount > 1 {
		t.Errorf("event name created %d event directives (want 1)", eventCount)
	}
}

func TestSSE_DataInjection(t *testing.T) {
	rr := httptest.NewRecorder()
	_ = NewSSEWriter(rr).WriteData("normal\nevent: injected\ndata: pwned")
	if body := rr.Body.String(); strings.Contains(body, "event: injected\n") && !strings.Contains(body, "data: event: injected") {
		t.Errorf("raw event directive in data not prefixed: %q", body)
	}
}

func TestSSE_CommentInjection(t *testing.T) {
	rr := httptest.NewRecorder()
	_ = NewSSEWriter(rr).WriteComment("test\r\nSet-Cookie: evil=true")
	if strings.Contains(rr.Body.String(), "Set-Cookie:") {
		t.Errorf("comment injected HTTP header")
	}
}

func TestSSE_CorrectContentType(t *testing.T) {
	rr := httptest.NewRecorder()
	_ = NewSSEWriter(rr).WriteData("test")
	if ct := rr.Header().Get("Content-Type"); ct != "text/event-stream" {
		t.Errorf("Content-Type = %q", ct)
	}
}

func TestSSE_CacheControlSet(t *testing.T) {
	rr := httptest.NewRecorder()
	_ = NewSSEWriter(rr).WriteData("test")
	if cc := rr.Header().Get("Cache-Control"); cc != "no-cache" {
		t.Errorf("Cache-Control = %q", cc)
	}
}

func TestSSE_LastEventIDFromHeader(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/stream", nil)
	req.Header.Set("Last-Event-ID", "event-42")
	if got := LastEventID(req); got != "event-42" {
		t.Errorf("got %q, want event-42", got)
	}
}

func TestSSE_LastEventIDQueryFallback(t *testing.T) {
	if got := LastEventID(httptest.NewRequest(http.MethodGet, "/stream?last_event_id=event-99", nil)); got != "event-99" {
		t.Errorf("got %q, want event-99", got)
	}
}

func TestSSE_LastEventIDHeaderPriority(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/stream?last_event_id=query-id", nil)
	req.Header.Set("Last-Event-ID", "header-id")
	if got := LastEventID(req); got != "header-id" {
		t.Errorf("got %q, want header-id", got)
	}
}

func TestSSE_LastEventIDHeaderStripsNewlines(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/stream", nil)
	req.Header.Set("Last-Event-ID", "42\nevent: forged")
	if got := LastEventID(req); got != "42" {
		t.Fatalf("got %q, want 42", got)
	}
}

func TestSSE_LastEventIDHeaderStripsNUL(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/stream", nil)
	req.Header.Set("Last-Event-ID", "42\x00event: forged")
	if got := LastEventID(req); got != "42" {
		t.Fatalf("got %q, want 42", got)
	}
}

func TestSSE_LastEventIDQueryStripsNewlines(t *testing.T) {
	if got := LastEventID(httptest.NewRequest(http.MethodGet, "/stream?last_event_id=42%0Aevent:%20forged", nil)); got != "42" {
		t.Fatalf("got %q, want 42", got)
	}
}

func TestSSE_LastEventIDQueryStripsNUL(t *testing.T) {
	if got := LastEventID(httptest.NewRequest(http.MethodGet, "/stream?last_event_id=42%00event:%20forged", nil)); got != "42" {
		t.Fatalf("got %q, want 42", got)
	}
}

func TestSSE_WriteData_StripsInjectedIDNewlines(t *testing.T) {
	rr := httptest.NewRecorder()
	sw := NewSSEWriter(rr)
	sw.SetID("42\nevent: forged")
	_ = sw.WriteData("hello")
	if strings.Contains(rr.Body.String(), "event: forged") {
		t.Fatalf("queued ID injected field: %q", rr.Body.String())
	}
}

func TestSSE_WriteData_StripsInjectedIDNUL(t *testing.T) {
	rr := httptest.NewRecorder()
	sw := NewSSEWriter(rr)
	sw.SetID("42\x00event: forged")
	_ = sw.WriteData("hello")
	if body := rr.Body.String(); strings.Contains(body, "\x00") || strings.Contains(body, "event: forged") {
		t.Fatalf("queued ID retained NUL: %q", body)
	}
}

func TestSSE_ControlOnlyIDEmitsNoIDField(t *testing.T) {
	for name, write := range map[string]func(*SSEWriter) error{
		"WriteData":  func(s *SSEWriter) error { return s.WriteData("x") },
		"WriteEvent": func(s *SSEWriter) error { return s.WriteEvent("e", "x") },
	} {
		t.Run(name, func(t *testing.T) {
			rec := newFlushRecorder()
			s := NewSSEWriter(rec)
			s.SetID("\nid: forged")
			if err := write(s); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(rec.Body.String(), "id:") {
				t.Fatalf("control-only id emitted id field: %q", rec.Body.String())
			}
			if err := write(s); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(rec.Body.String(), "id:") {
				t.Fatalf("control-only id leaked into next event: %q", rec.Body.String())
			}
		})
	}
}

type noFlushWriter struct{ header http.Header }

func (w noFlushWriter) Header() http.Header       { return w.header }
func (noFlushWriter) Write(p []byte) (int, error) { return len(p), nil }
func (noFlushWriter) WriteHeader(int)             {}

func TestWritersRefuseAResponseThatCannotFlush(t *testing.T) {
	for name, build := range map[string]func(http.ResponseWriter){
		"sse":     func(w http.ResponseWriter) { NewSSEWriter(w) },
		"chunked": func(w http.ResponseWriter) { NewChunkedWriter(w) },
	} {
		build(httptest.NewRecorder())
		func() {
			defer func() {
				if got, _ := recover().(string); got != "stream: http.ResponseWriter does not implement http.Flusher" {
					t.Errorf("%s writer on a non-flushing response: recovered %q", name, got)
				}
			}()
			build(noFlushWriter{http.Header{}})
		}()
	}
	for kind, want := range map[EventType]string{Message: "message", Error: "error", Done: "done", Custom: "custom", EventType(42): "unknown(42)"} {
		if kind.String() != want {
			t.Errorf("EventType(%d).String() = %q, want %q", int(kind), kind.String(), want)
		}
	}
}
