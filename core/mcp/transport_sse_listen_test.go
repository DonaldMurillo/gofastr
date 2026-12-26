package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/stream"
	"github.com/DonaldMurillo/gofastr/internal/clientip"
)

type sseEvent struct{ event, data string }

func parseSSEEvents(s string) []sseEvent {
	s = strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
	var events []sseEvent
	var cur sseEvent
	var dataLines []string
	dispatch := func() {
		if len(dataLines) > 0 || cur.event != "" {
			cur.data = strings.Join(dataLines, "\n")
			events = append(events, cur)
		}
		cur, dataLines = sseEvent{}, nil
	}
	for line := range strings.SplitSeq(s, "\n") {
		if line == "" {
			dispatch()
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		field, value, hasColon := strings.Cut(line, ":")
		if hasColon && strings.HasPrefix(value, " ") {
			value = value[1:]
		}
		if field == "event" {
			cur.event = value
		} else if field == "data" {
			dataLines = append(dataLines, value)
		}
	}
	return events
}

func listenBody(id, notifications string) string {
	return `{"jsonrpc":"2.0","id":` + id + `,"method":"subscriptions/listen","params":{` + modernMeta + `,"notifications":` + notifications + `}}`
}

type listenStream struct {
	resp   *http.Response
	lines  *bufio.Reader
	cancel context.CancelFunc
}

func openListen(t *testing.T, url, body string) *listenStream {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url+"/mcp", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set(ProtocolVersionHeader, "2026-07-28")
	req.Header.Set(MethodHeader, "subscriptions/listen")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	ls := &listenStream{resp: resp, lines: bufio.NewReader(resp.Body), cancel: cancel}
	t.Cleanup(func() { cancel(); resp.Body.Close() })
	return ls
}

func (ls *listenStream) next(t *testing.T) map[string]any {
	t.Helper()
	var data strings.Builder
	for {
		line, err := ls.lines.ReadString('\n')
		if err != nil {
			t.Fatalf("stream ended: %v", err)
		}
		line = strings.TrimRight(line, "\r\n")
		switch {
		case strings.HasPrefix(line, "data: "):
			data.WriteString(strings.TrimPrefix(line, "data: "))
		case line == "" && data.Len() > 0:
			var m map[string]any
			if err := json.Unmarshal([]byte(data.String()), &m); err != nil {
				t.Fatalf("event %q: %v", data.String(), err)
			}
			return m
		}
	}
}

func subscriptionID(m map[string]any) any {
	p, _ := m["params"].(map[string]any)
	meta, _ := p["_meta"].(map[string]any)
	return meta[MetaSubscriptionID]
}

func listenServer(t *testing.T) (*Server, *httptest.Server) {
	t.Helper()
	s := modernServer(t)
	_ = s.RegisterResource("r://b", "b", "text/plain", func(context.Context) (ResourceContents, error) { return ResourceContents{Text: "b"}, nil })
	srv := httptest.NewServer(s.ServeSSE("/mcp"))
	t.Cleanup(srv.Close)
	return s, srv
}

func waitSubscribers(t *testing.T, s *Server, n int) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if sseRegistryCount(s) == n {
			return
		}
	}
	t.Fatalf("server never held %d streams", n)
}

func TestEndpointEventNamesMountPath(t *testing.T) {
	ts := httptest.NewServer(NewServer().ServeSSE("/mcp"))
	t.Cleanup(ts.Close)
	resp, err := ts.Client().Get(ts.URL + "/mcp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	br := bufio.NewReader(resp.Body)
	var lines []string
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatalf("stream ended early: %v", err)
		}
		if line = strings.TrimRight(line, "\r\n"); line == "" {
			break
		}
		lines = append(lines, line)
	}
	if len(lines) != 2 || lines[0] != "event: endpoint" || lines[1] != "data: /mcp" {
		t.Fatalf("first event=%q", lines)
	}
}

func TestListenFiltersAndTags(t *testing.T) {
	s, srv := listenServer(t)
	a := openListen(t, srv.URL, listenBody(`"sub-a"`, `{"toolsListChanged":true,"resourceSubscriptions":["r://a","r://a"]}`))
	if a.resp.StatusCode != http.StatusOK || a.resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("listen=%d %s", a.resp.StatusCode, a.resp.Header.Get("Content-Type"))
	}
	ack := a.next(t)
	p, _ := ack["params"].(map[string]any)
	honored, _ := p["notifications"].(map[string]any)
	if ack["method"] != "notifications/subscriptions/acknowledged" || subscriptionID(ack) != "sub-a" ||
		honored["toolsListChanged"] != true || honored["promptsListChanged"] != nil || len(honored["resourceSubscriptions"].([]any)) != 1 {
		t.Fatalf("ack=%v", ack)
	}
	b := openListen(t, srv.URL, listenBody(`7`, `{"promptsListChanged":true,"resourceSubscriptions":["r://b"]}`))
	if ack := b.next(t); subscriptionID(ack) != float64(7) {
		t.Fatalf("ack=%v", ack)
	}
	waitSubscribers(t, s, 2)
	s.NotifyToolsListChanged()
	s.NotifyPromptsListChanged()
	s.NotifyResourcesListChanged()
	s.NotifyResourceUpdated("r://b")
	s.NotifyResourceUpdated("r://a")
	expect := func(ls *listenStream, id any, method, uri string) {
		t.Helper()
		got := ls.next(t)
		gp, _ := got["params"].(map[string]any)
		if got["method"] != method || subscriptionID(got) != id || (uri != "" && gp["uri"] != uri) {
			t.Fatalf("delivered=%v want %s %s %v", got, method, uri, id)
		}
	}
	expect(a, "sub-a", "notifications/tools/list_changed", "")
	expect(a, "sub-a", "notifications/resources/updated", "r://a")
	expect(b, float64(7), "notifications/prompts/list_changed", "")
	expect(b, float64(7), "notifications/resources/updated", "r://b")
}

func TestListenHonorsResourceGate(t *testing.T) {
	s := modernServer(t)
	_ = s.RegisterResource("r://secret", "s", "text/plain",
		func(context.Context) (ResourceContents, error) { return ResourceContents{Text: "s"}, nil },
		WithResourceGate(func(context.Context) error { return errors.New("no") }))
	srv := httptest.NewServer(s.ServeSSE("/mcp"))
	t.Cleanup(srv.Close)
	ls := openListen(t, srv.URL, listenBody(`1`, `{"toolsListChanged":true,"resourceSubscriptions":["r://secret"]}`))
	ls.next(t)
	waitSubscribers(t, s, 1)
	s.NotifyResourceUpdated("r://secret")
	s.NotifyToolsListChanged()
	if got := ls.next(t); got["method"] != "notifications/tools/list_changed" {
		t.Fatalf("delivered=%v", got)
	}
}

func TestListenReleasesOnClose(t *testing.T) {
	s, srv := listenServer(t)
	a := openListen(t, srv.URL, listenBody(`1`, `{"resourceSubscriptions":["r://a"]}`))
	a.next(t)
	b := openListen(t, srv.URL, listenBody(`2`, `{"resourceSubscriptions":["r://b"]}`))
	b.next(t)
	waitSubscribers(t, s, 2)
	held := func(uri string) int { s.sseMu.Lock(); defer s.sseMu.Unlock(); return s.listenSubs[uri] }
	if held("r://a") != 1 || held("r://b") != 1 {
		t.Fatalf("held a=%d b=%d", held("r://a"), held("r://b"))
	}
	a.cancel()
	waitSubscribers(t, s, 1)
	if held("r://a") != 0 || held("r://b") != 1 {
		t.Fatalf("after close: held a=%d b=%d", held("r://a"), held("r://b"))
	}
}

func TestListenRefusals(t *testing.T) {
	s, srv := listenServer(t)
	for _, tc := range []struct{ name, notifications string }{
		{"uris not an array", `{"resourceSubscriptions":"r://a"}`},
		{"empty uri", `{"resourceSubscriptions":[""]}`},
		{"flag not a bool", `{"toolsListChanged":"yes"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ls := openListen(t, srv.URL, listenBody(`1`, tc.notifications))
			var out map[string]any
			if err := json.NewDecoder(ls.resp.Body).Decode(&out); err != nil || errCode(out) != ErrInvalidParams {
				t.Fatalf("listen=%v err=%v", out, err)
			}
		})
	}
	s.SetGate(func(context.Context) error { return errors.New("no") })
	ls := openListen(t, srv.URL, listenBody(`1`, `{"toolsListChanged":true}`))
	var out map[string]any
	if err := json.NewDecoder(ls.resp.Body).Decode(&out); err != nil || out["error"] == nil {
		t.Fatalf("refusing gate=%v err=%v", out, err)
	}
}

func TestListenOnlyOnStreamingTransport(t *testing.T) {
	s := modernServer(t)
	if status, out := modernPOST(t, s, listenBody(`1`, `{"toolsListChanged":true}`),
		map[string]string{ProtocolVersionHeader: "2026-07-28", MethodHeader: "subscriptions/listen"}); status != http.StatusNotFound || errCode(out) != ErrMethodNotFound {
		t.Fatalf("ServeHTTP listen=%d %v", status, out)
	}
	if direct := handleJSON(t, s, listenBody(`1`, `{}`)); errCode(direct) != ErrMethodNotFound {
		t.Fatalf("HandleRequest listen=%v", direct)
	}
	discover := `{"jsonrpc":"2.0","id":1,"method":"server/discover","params":{` + modernMeta + `}}`
	hdr := map[string]string{ProtocolVersionHeader: "2026-07-28", MethodHeader: "server/discover"}
	caps := func(out map[string]any) map[string]any {
		r, _ := out["result"].(map[string]any)
		c, _ := r["capabilities"].(map[string]any)
		return c
	}
	_, plain := modernPOST(t, s, discover, hdr)
	if tools, _ := caps(plain)["tools"].(map[string]any); tools == nil || tools["listChanged"] != nil {
		t.Fatalf("ServeHTTP caps=%v", caps(plain))
	}
	_, streaming := modernPOST(t, s.ServeSSE("/mcp"), discover, hdr)
	tools, _ := caps(streaming)["tools"].(map[string]any)
	res, _ := caps(streaming)["resources"].(map[string]any)
	if tools["listChanged"] != true || res["subscribe"] != true || res["listChanged"] != true {
		t.Fatalf("ServeSSE caps=%v", caps(streaming))
	}
}

func TestListenRefusesAmbiguousEnvelope(t *testing.T) {
	_, srv := listenServer(t)
	for _, tc := range []struct {
		name, body string
		code       float64
	}{
		{"object id", strings.Replace(listenBody(`1`, `{}`), `"id":1`, `"id":{"x":1}`, 1), ErrInvalidRequest},
		{"duplicate filter key", listenBody(`1`, `{"toolsListChanged":false,"toolsListChanged":true}`), ErrInvalidRequest},
		{"case-folded filter key", listenBody(`1`, `{"toolsListChanged":true,"TOOLSLISTCHANGED":true}`), ErrInvalidRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ls := openListen(t, srv.URL, tc.body)
			var out map[string]any
			if err := json.NewDecoder(ls.resp.Body).Decode(&out); err != nil || errCode(out) != tc.code {
				t.Fatalf("listen=%v err=%v want=%v", out, err, tc.code)
			}
		})
	}
}

func TestListenCapsURIsPerCaller(t *testing.T) {
	s, srv := listenServer(t)
	parts := make([]string, maxResourceSubscriptionsPerCaller)
	for i := range parts {
		parts[i] = `"r://a/` + strings.Repeat("x", i%7) + string(rune('a'+i%26)) + "/" + strconv.Itoa(i) + `"`
	}
	a := openListen(t, srv.URL, listenBody(`1`, `{"resourceSubscriptions":[`+strings.Join(parts, ",")+`]}`))
	if ack := a.next(t); ack["method"] != "notifications/subscriptions/acknowledged" {
		t.Fatalf("first stream=%v", ack)
	}
	waitSubscribers(t, s, 1)
	b := openListen(t, srv.URL, listenBody(`2`, `{"resourceSubscriptions":["r://one-more"]}`))
	var out map[string]any
	if err := json.NewDecoder(b.resp.Body).Decode(&out); err != nil || errCode(out) != ErrInvalidParams {
		t.Fatalf("past cap=%v err=%v", out, err)
	}
	same := openListen(t, srv.URL, listenBody(`3`, `{"resourceSubscriptions":["r://a/a/0"]}`))
	if ack := same.next(t); ack["method"] != "notifications/subscriptions/acknowledged" {
		t.Fatalf("existing uri=%v", ack)
	}
}

func TestListenSurvivesLegacyUnsubscribe(t *testing.T) {
	s, srv := listenServer(t)
	ls := openListen(t, srv.URL, listenBody(`1`, `{"resourceSubscriptions":["r://a"]}`))
	ls.next(t)
	waitSubscribers(t, s, 1)
	for range 2 {
		resp, err := http.Post(srv.URL+"/mcp", "application/json", strings.NewReader(`{"jsonrpc":"2.0","id":9,"method":"resources/unsubscribe","params":{"uri":"r://a"}}`))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	s.NotifyResourceUpdated("r://a")
	if got := ls.next(t); got["method"] != "notifications/resources/updated" {
		t.Fatalf("after legacy unsubscribe=%v", got)
	}
}

func TestListenAndLegacyShareCallerCap(t *testing.T) {
	s, srv := listenServer(t)
	parts := make([]string, maxResourceSubscriptionsPerCaller)
	for i := range parts {
		parts[i] = `"r://cap/` + strconv.Itoa(i) + `"`
	}
	ls := openListen(t, srv.URL, listenBody(`1`, `{"resourceSubscriptions":[`+strings.Join(parts, ",")+`]}`))
	ls.next(t)
	waitSubscribers(t, s, 1)
	r := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	r.RemoteAddr = "127.0.0.1:1"
	ctx := WithRequest(context.Background(), r)
	if resp := s.HandleRequest(ctx, Request{JSONRPC: "2.0", ID: 1, Method: "resources/subscribe", Params: json.RawMessage(`{"uri":"r://one-more"}`)}); resp.Error == nil || resp.Error.Code != ErrInvalidParams {
		t.Fatalf("past shared cap=%+v", resp)
	}
	if again := s.HandleRequest(ctx, Request{JSONRPC: "2.0", ID: 1, Method: "resources/subscribe", Params: json.RawMessage(`{"uri":"r://cap/0"}`)}); again.Error != nil {
		t.Fatalf("re-subscribe=%v", again.Error)
	}
}

func TestListenFilterKeepsBufferFree(t *testing.T) {
	s := NewServer()
	sub, ok := s.addFilteredSSESubscriber(context.Background(), "k", &listenFilter{uris: map[string]bool{"r://a": true}})
	if !ok {
		t.Fatal("subscriber refused")
	}
	for range 4 * sseSubBufferSize {
		s.NotifyToolsListChanged()
	}
	s.sseMu.Lock()
	_, alive := s.sseSubs[sub]
	queued := len(sub.ch)
	s.sseMu.Unlock()
	if !alive || queued != 0 {
		t.Fatalf("alive=%v queued=%d", alive, queued)
	}
}

func TestListenGracefulClosure(t *testing.T) {
	s, srv := listenServer(t)
	s.SetSSESeatCap(1)
	s.SetSSESeatOverflow(SeatOverflowEvictOldest)
	first := openListen(t, srv.URL, listenBody(`"a"`, `{"toolsListChanged":true}`))
	first.next(t)
	waitSubscribers(t, s, 1)
	second := openListen(t, srv.URL, listenBody(`"b"`, `{"toolsListChanged":true}`))
	second.next(t)
	got := first.next(t)
	r, _ := got["result"].(map[string]any)
	meta, _ := r["_meta"].(map[string]any)
	if got["id"] != "a" || r["resultType"] != "complete" || meta[MetaSubscriptionID] != "a" {
		t.Fatalf("evicted message=%v", got)
	}
}

type slowClose struct {
	http.ResponseWriter
	release <-chan struct{}
}

func (w slowClose) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w slowClose) Write(p []byte) (int, error) {
	if strings.Contains(string(p), `"resultType":"complete"`) {
		<-w.release
	}
	return w.ResponseWriter.Write(p)
}

func TestEvictedListenLeavesReplacementSubscribed(t *testing.T) {
	s := modernServer(t)
	s.SetSSESeatCap(1)
	s.SetSSESeatOverflow(SeatOverflowEvictOldest)
	release, closed := make(chan struct{}), make(chan struct{}, 2)
	h := s.ServeSSE("/mcp")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeHTTP(slowClose{ResponseWriter: w, release: release}, r)
		closed <- struct{}{}
	}))
	t.Cleanup(srv.Close)
	first := openListen(t, srv.URL, listenBody(`"a"`, `{"resourceSubscriptions":["r://a"]}`))
	first.next(t)
	second := openListen(t, srv.URL, listenBody(`"b"`, `{"toolsListChanged":true,"resourceSubscriptions":["r://a"]}`))
	second.next(t)
	close(release)
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("evicted stream never closed")
	}
	s.NotifyResourceUpdated("r://a")
	s.NotifyToolsListChanged()
	if got := second.next(t); got["method"] != "notifications/resources/updated" {
		t.Fatalf("replacement got=%v", got)
	}
}

func TestListenSeatRefusalIsJSON(t *testing.T) {
	s, srv := listenServer(t)
	s.SetSSESeatCap(1)
	first := openListen(t, srv.URL, listenBody(`1`, `{"toolsListChanged":true}`))
	first.next(t)
	waitSubscribers(t, s, 1)
	second := openListen(t, srv.URL, listenBody(`2`, `{"toolsListChanged":true}`))
	var out map[string]any
	if second.resp.StatusCode != http.StatusTooManyRequests || json.NewDecoder(second.resp.Body).Decode(&out) != nil || errCode(out) != ErrTooManyStreams || out["id"] != float64(2) {
		t.Fatalf("seat refusal=%d %v", second.resp.StatusCode, out)
	}
}

func TestStreamSSEFramesLikeStreamEncode(t *testing.T) {
	for _, c := range []struct{ name, data, want string }{
		{"", "", "data: \n\n"},
		{"tick", "hello", "event: tick\ndata: hello\n\n"},
		{"ok\ndata: pwned", "a\nb\n\nevent: forged", "event: ok\ndata: a\ndata: b\ndata: \ndata: event: forged\n\n"},
		{"x\x00y", "\n\n", "event: x\ndata: \ndata: \ndata: \n\n"},
		{"name", "line1\nline2\nline3", "event: name\ndata: line1\ndata: line2\ndata: line3\n\n"},
	} {
		var b strings.Builder
		StreamSSE(&b, c.name, c.data)
		if b.String() != c.want {
			t.Errorf("StreamSSE(%q,%q)=%q want %q", c.name, c.data, b.String(), c.want)
		}
		if enc := stream.Encode(stream.Event{Type: stream.Custom, Name: c.name, Data: c.data}); enc != b.String() {
			t.Errorf("StreamSSE != stream.Encode: %q vs %q", b.String(), enc)
		}
	}
	for _, c := range []struct{ data, want string }{
		{"a\r\nb\rc", "event: e\ndata: a\ndata: b\ndata: c\n\n"},
		{"nul\x00kept", "event: e\ndata: nul\x00kept\n\n"},
	} {
		var b strings.Builder
		StreamSSE(&b, "e", c.data)
		if b.String() != c.want {
			t.Errorf("StreamSSE(%q)=%q want %q", c.data, b.String(), c.want)
		}
	}
}

func TestSSEPostMixedCaseAccept(t *testing.T) {
	h := newSecurityTestServer(t).ServeSSE("/mcp")
	for _, tc := range []struct{ accept, want string }{
		{"Text/Event-Stream", "text/event-stream"},
		{"text/event-stream", "text/event-stream"},
		{"text/event-stream;q=1", "application/json"},
		{"text/event-stream, application/json", "application/json"},
		{"", "application/json"},
	} {
		req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", tc.accept)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if got := rec.Header().Get("Content-Type"); got != tc.want {
			t.Errorf("Accept %q: Content-Type=%q want %q", tc.accept, got, tc.want)
		}
	}
}

func TestStreamSSE_RoundTripsJSONRPCPayload(t *testing.T) {
	original := map[string]any{"jsonrpc": "2.0", "id": float64(7), "result": map[string]any{"msg": "draft event: sale and more data: leaked"}}
	encoded, _ := json.Marshal(original)
	var buf bytes.Buffer
	StreamSSE(&buf, "message", string(encoded))
	evs := parseSSEEvents(buf.String())
	if len(evs) != 1 || evs[0].event != "message" {
		t.Fatalf("events=%+v", evs)
	}
	var decoded map[string]any
	if err := json.Unmarshal([]byte(evs[0].data), &decoded); err != nil || !reflect.DeepEqual(decoded, original) {
		t.Fatalf("SECURITY: [mcp-sse] roundtrip mismatch: err=%v got=%#v", err, decoded)
	}
}

func TestStreamSSE_MultilineDataRoundTrips(t *testing.T) {
	checkSSESingleEventPayload(t, "line1\nline2 has event: x\ndata: y\nline4")
}

func TestStreamSSE_CRAndCRLFStayData(t *testing.T) {
	for _, payload := range []string{"hello\n\nevent: forged\ndata: owned", "a\revent: forged\r\rb", "x\r\nid: 7\r\nretry: 1", "nul\x00byte"} {
		var buf bytes.Buffer
		StreamSSE(&buf, "", payload)
		body := buf.String()
		for _, line := range strings.Split(strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(body), "\n") {
			if line != "" && !strings.HasPrefix(line, "data:") {
				t.Errorf("payload %q: non-data line %q", payload, line)
			}
		}
		if strings.Count(body, "\n\n") != 1 {
			t.Errorf("payload %q: framed %q", payload, body)
		}
	}
}

var streamPort atomic.Int32

type streamAttempt struct {
	rec  *httptest.ResponseRecorder
	done chan struct{}
}

func startStream(t *testing.T, h http.Handler, ctx context.Context) *streamAttempt {
	t.Helper()
	return startStreamWith(t, h, ctx, "192.0.2.1", "")
}

func startStreamWith(t *testing.T, h http.Handler, ctx context.Context, remoteIP, xff string) *streamAttempt {
	t.Helper()
	at := &streamAttempt{rec: httptest.NewRecorder(), done: make(chan struct{})}
	req := httptest.NewRequest(http.MethodGet, "/sse", nil).WithContext(ctx)
	req.Header.Set("Accept", "text/event-stream")
	if xff != "" {
		req.Header.Set("X-Forwarded-For", xff)
	}
	req.RemoteAddr = fmt.Sprintf("%s:%d", remoteIP, 20000+streamPort.Add(1))
	go func() { defer close(at.done); h.ServeHTTP(at.rec, req) }()
	return at
}

func waitDone(t *testing.T, attempts []*streamAttempt, n int) []*streamAttempt {
	t.Helper()
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(2 * time.Millisecond) {
		var done []*streamAttempt
		for _, at := range attempts {
			select {
			case <-at.done:
				done = append(done, at)
			default:
			}
		}
		if len(done) >= n {
			return done
		}
	}
	t.Fatalf("timed out waiting for %d/%d streams", n, len(attempts))
	return nil
}

func drainStreams(t *testing.T, s *Server, cancel context.CancelFunc, attempts []*streamAttempt) {
	t.Helper()
	cancel()
	for _, at := range attempts {
		<-at.done
	}
	if got := sseRegistryCount(s); got != 0 {
		t.Errorf("registry kept %d subscribers", got)
	}
}

func TestSSESubscriberSeatsBounded(t *testing.T) {
	s := NewServer()
	s.SetGate(func(context.Context) error { return errors.New("gate refused") })
	h := s.ServeSSE("/sse")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	attempts := make([]*streamAttempt, 64)
	for i := range attempts {
		attempts[i] = startStreamWith(t, h, ctx, "192.0.2.1", "")
	}
	done := waitDone(t, attempts, 64)
	if held := sseRegistryCount(s); held != 0 {
		t.Errorf("SECURITY: [mcp-sse-seats] refused caller holds %d seats", held)
	}
	for _, at := range done {
		if at.rec.Code != http.StatusForbidden {
			t.Errorf("status=%d want 403", at.rec.Code)
		}
	}
	drainStreams(t, s, cancel, attempts)
}

func TestSSESubscriberSeatsRefusePastCap(t *testing.T) {
	s := NewServer()
	h := s.ServeSSE("/sse")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	attempts := make([]*streamAttempt, 64)
	for i := range attempts {
		attempts[i] = startStreamWith(t, h, ctx, "192.0.2.1", "")
	}
	waitForSubscribers(t, s, defaultSSESeatCap)
	refused := waitDone(t, attempts, 64-defaultSSESeatCap)
	if sseRegistryCount(s) != defaultSSESeatCap || len(refused) != 64-defaultSSESeatCap {
		t.Fatalf("held=%d refused=%d", sseRegistryCount(s), len(refused))
	}
	for _, at := range refused {
		if at.rec.Code != http.StatusTooManyRequests {
			t.Errorf("status=%d want 429", at.rec.Code)
		}
	}
	drainStreams(t, s, cancel, attempts)
}

func TestSSESubscriberSeatsEvictOldest(t *testing.T) {
	s := NewServer()
	s.SetSSESeatCap(2)
	s.SetSSESeatOverflow(SeatOverflowEvictOldest)
	h := s.ServeSSE("/sse")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a := startStreamWith(t, h, ctx, "192.0.2.1", "")
	waitForSubscribers(t, s, 1)
	b := startStreamWith(t, h, ctx, "192.0.2.1", "")
	waitForSubscribers(t, s, 2)
	c := startStreamWith(t, h, ctx, "192.0.2.1", "")
	select {
	case <-a.done:
	case <-time.After(3 * time.Second):
		t.Fatal("oldest seat not evicted")
	}
	waitForSubscribers(t, s, 2)
	select {
	case <-b.done:
		t.Fatal("b evicted")
	case <-c.done:
		t.Fatal("c evicted")
	default:
	}
	drainStreams(t, s, cancel, []*streamAttempt{a, b, c})
}

func TestSSESeatKeyGroupsIPv6PrefixAndHonorsTrustedProxies(t *testing.T) {
	trusted := clientip.ParseProxies([]string{"10.0.0.1"})
	mk := func(remote, xff string, trust bool) (*http.Request, context.Context) {
		r := httptest.NewRequest(http.MethodGet, "/mcp", nil)
		r.RemoteAddr = remote
		if xff != "" {
			r.Header.Set("X-Forwarded-For", xff)
		}
		ctx := r.Context()
		if trust {
			ctx = clientip.WithTrusted(ctx, trusted)
		}
		return r, ctx
	}
	rA, cA := mk("[2001:db8:abcd:1234::1]:1111", "", false)
	rB, cB := mk("[2001:db8:abcd:1234::99]:2222", "", false)
	if a, b := sseSeatKey(cA, rA), sseSeatKey(cB, rB); a != b || a != "peer:2001:db8:abcd:1234::/64" {
		t.Fatalf("IPv6 /64 keys=%q %q", a, b)
	}
	rS, cS := mk("203.0.113.10:5555", "198.51.100.7", false)
	if got := sseSeatKey(cS, rS); got != "peer:203.0.113.10" {
		t.Fatalf("untrusted XFF=%q", got)
	}
	rP, cP := mk("10.0.0.1:4444", "2001:db8:cafe:1::42", true)
	if got := sseSeatKey(cP, rP); got != "peer:2001:db8:cafe:1::/64" {
		t.Fatalf("trusted XFF=%q", got)
	}
	if got := sseSeatKey(context.Background(), rP.WithContext(cP)); got != "peer:2001:db8:cafe:1::/64" {
		t.Fatalf("r.Context trusted=%q", got)
	}
	rN, cN := mk("10.0.0.1:4444", "", true)
	if got := sseSeatKey(cN, rN); got != "peer:10.0.0.1" {
		t.Fatalf("no XFF=%q", got)
	}
	rE, cE := mk("", "", false)
	if got := sseSeatKey(cE, rE); got != "anon" {
		t.Fatalf("empty=%q", got)
	}
}

func TestSSESeatKeyIgnoresXFFFromUntrustedPeerWhenProxiesSet(t *testing.T) {
	ctx := clientip.WithTrusted(context.Background(), clientip.ParseProxies([]string{"10.0.0.1"}))
	keys := map[string]bool{}
	for i, xff := range []string{"198.51.100.7", "198.51.100.8", "2001:db8:beef::1"} {
		r := httptest.NewRequest(http.MethodGet, "/mcp", nil).WithContext(ctx)
		r.RemoteAddr = fmt.Sprintf("203.0.113.10:%d", 6000+i)
		r.Header.Set("X-Forwarded-For", xff)
		keys[sseSeatKey(ctx, r)] = true
	}
	if len(keys) != 1 || !keys["peer:203.0.113.10"] {
		t.Fatalf("SECURITY: [mcp-sse-seats] rotating XFF changed seat key: %v", keys)
	}
	s := NewServer()
	s.SetSSESeatCap(2)
	h := s.ServeSSE("/sse")
	streamCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	attempts := make([]*streamAttempt, 3)
	for i := range attempts {
		attempts[i] = startStreamWith(t, h, streamCtx, "203.0.113.10", fmt.Sprintf("198.51.100.%d", 20+i))
	}
	waitForSubscribers(t, s, 2)
	if refused := waitDone(t, attempts, 1); len(refused) != 1 || refused[0].rec.Code != http.StatusTooManyRequests {
		t.Fatalf("SECURITY: [mcp-sse-seats] rotating XFF escaped cap")
	}
	drainStreams(t, s, cancel, attempts)
}

func TestRevokedIdleStreamCloses(t *testing.T) {
	var revoked atomic.Bool
	s := NewServer()
	s.sseKeepAlive = 20 * time.Millisecond
	s.SetGate(func(ctx context.Context) error {
		if _, ok := handler.GetUser(ctx); !ok {
			return fmt.Errorf("authentication required")
		}
		return nil
	})
	h := s.ServeSSE("/mcp")
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := handler.WithPrincipalCheck(handler.SetUser(r.Context(), revocableUser{}), func(ctx context.Context) (context.Context, bool) {
			return ctx, !revoked.Load()
		})
		h.ServeHTTP(w, r.WithContext(ctx))
	}))
	t.Cleanup(ts.Close)
	events := openStream(t, ts, false)
	waitForSubscribers(t, s, 1)
	revoked.Store(true)
	select {
	case ev, ok := <-events:
		if ok {
			t.Fatalf("SECURITY: [revocation] revoked idle stream received %+v", ev)
		}
		waitForSubscribers(t, s, 0)
	case <-time.After(3 * time.Second):
		t.Fatal("SECURITY: [revocation] revoked idle stream stayed open")
	}
}

func TestIdleStreamSurvivesKeepAlive(t *testing.T) {
	s := NewServer()
	s.sseKeepAlive = 10 * time.Millisecond
	events := openStream(t, newNotificationServer(t, s), true)
	waitForSubscribers(t, s, 1)
	time.Sleep(100 * time.Millisecond)
	s.NotifyToolsListChanged()
	if ev := awaitSSE(t, events, "list_changed after keep-alives"); ev.event != "message" {
		t.Fatalf("event=%q want message", ev.event)
	}
}

type idUser string

func (u idUser) GetID() string { return string(u) }

func subscribeCall(t *testing.T, s *Server, ctx context.Context, method, uri string) {
	t.Helper()
	params, _ := json.Marshal(map[string]string{"uri": uri})
	if resp := s.HandleRequest(ctx, Request{JSONRPC: "2.0", ID: 1, Method: method, Params: params}); resp.Error != nil {
		t.Fatalf("%s %s: %v", method, uri, resp.Error)
	}
}

func TestUnsubscribeReleasesOnlyOwn(t *testing.T) {
	s := NewServer()
	events := openStream(t, newNotificationServer(t, s), false)
	waitForSubscribers(t, s, 1)
	alice, mallory := handler.SetUser(context.Background(), idUser("alice")), handler.SetUser(context.Background(), idUser("mallory"))
	subscribeCall(t, s, alice, "resources/subscribe", "docs://x")
	subscribeCall(t, s, mallory, "resources/unsubscribe", "docs://x")
	subscribeCall(t, s, mallory, "resources/unsubscribe", "docs://x")
	s.NotifyResourceUpdated("docs://x")
	if method, uri := decodeNotification(t, awaitSSE(t, events, "update")); method != "notifications/resources/updated" || uri != "docs://x" {
		t.Fatalf("got %q %q", method, uri)
	}
	subscribeCall(t, s, alice, "resources/unsubscribe", "docs://x")
	s.NotifyResourceUpdated("docs://x")
	expectNoSSE(t, events, "update after own unsubscribe")
}

func TestSubscriptionRecordBounded(t *testing.T) {
	s, refused := NewServer(), 0
	for i := range maxResourceSubscriptionPairs + 500 {
		r := httptest.NewRequest(http.MethodPost, "/mcp", nil)
		r.RemoteAddr = fmt.Sprintf("[2001:db8:%x::1]:4000", i+1)
		params, _ := json.Marshal(map[string]string{"uri": fmt.Sprintf("docs://%d", i%10)})
		if resp := s.HandleRequest(WithRequest(context.Background(), r), Request{JSONRPC: "2.0", ID: 1, Method: "resources/subscribe", Params: params}); resp.Error != nil {
			refused++
		}
	}
	s.sseMu.Lock()
	pairs, uris := len(s.resourceSubsBy), len(s.resourceSubs)
	s.sseMu.Unlock()
	if pairs > maxResourceSubscriptionPairs || refused == 0 || uris != 10 {
		t.Fatalf("pairs=%d refused=%d uris=%d", pairs, refused, uris)
	}
	r := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	r.RemoteAddr = "[2001:db8:1::1]:4000"
	params, _ := json.Marshal(map[string]string{"uri": "docs://0"})
	if resp := s.HandleRequest(WithRequest(context.Background(), r), Request{JSONRPC: "2.0", ID: 1, Method: "resources/subscribe", Params: params}); resp.Error != nil {
		t.Fatalf("re-subscribe refused: %v", resp.Error)
	}
}

func TestSubscribePerCallerDistinctURICap(t *testing.T) {
	s := NewServer()
	alice, bob := handler.SetUser(context.Background(), idUser("alice")), handler.SetUser(context.Background(), idUser("bob"))
	for i := range maxResourceSubscriptionsPerCaller {
		subscribeCall(t, s, alice, "resources/subscribe", fmt.Sprintf("docs://alice/%d", i))
	}
	params, _ := json.Marshal(map[string]string{"uri": "docs://alice/extra"})
	if resp := s.HandleRequest(alice, Request{JSONRPC: "2.0", ID: 2, Method: "resources/subscribe", Params: params}); resp.Error == nil {
		t.Errorf("SECURITY: [dos] caller exceeded per-caller cap")
	}
	subscribeCall(t, s, alice, "resources/subscribe", "docs://alice/0")
	subscribeCall(t, s, bob, "resources/subscribe", "docs://bob/0")
	subscribeCall(t, s, bob, "resources/subscribe", "docs://bob/1")
}

func TestSubscribePerCallerCapGroupsIPv6ByPrefix(t *testing.T) {
	s := NewServer()
	sub := func(host, uri string) Response {
		r := httptest.NewRequest(http.MethodPost, "/mcp", nil)
		r.RemoteAddr = "[" + host + "]:4000"
		params, _ := json.Marshal(map[string]string{"uri": uri})
		return s.HandleRequest(WithRequest(context.Background(), r), Request{JSONRPC: "2.0", ID: 1, Method: "resources/subscribe", Params: params})
	}
	for i := range maxResourceSubscriptionsPerCaller {
		if resp := sub(fmt.Sprintf("2001:db8::%x", i+1), fmt.Sprintf("docs://sixtyfour/%d", i)); resp.Error != nil {
			t.Fatalf("subscribe %d failed: %v", i, resp.Error)
		}
	}
	if resp := sub("2001:db8:0:0:dead::1", "docs://sixtyfour/extra"); resp.Error == nil {
		t.Errorf("SECURITY: [dos] rotating hosts inside /64 drew fresh budget")
	}
	if resp := sub("2001:db9::1", "docs://other/0"); resp.Error != nil {
		t.Errorf("different /64 refused: %v", resp.Error)
	}
}

func TestUnsubscribeKeepsOtherCallers(t *testing.T) {
	s := NewServer()
	events := openStream(t, newNotificationServer(t, s), false)
	waitForSubscribers(t, s, 1)
	alice, bob := handler.SetUser(context.Background(), idUser("alice")), handler.SetUser(context.Background(), idUser("bob"))
	subscribeCall(t, s, alice, "resources/subscribe", "docs://y")
	subscribeCall(t, s, bob, "resources/subscribe", "docs://y")
	subscribeCall(t, s, bob, "resources/unsubscribe", "docs://y")
	subscribeCall(t, s, bob, "resources/unsubscribe", "docs://y")
	s.NotifyResourceUpdated("docs://y")
	if method, _ := decodeNotification(t, awaitSSE(t, events, "update")); method != "notifications/resources/updated" {
		t.Fatalf("got %q", method)
	}
}
