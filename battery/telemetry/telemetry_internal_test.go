package telemetry

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"

	itel "github.com/DonaldMurillo/gofastr/internal/telemetry"
)

func TestVisitorStatusWriterPreservesHTMLContentTypeSniffing(t *testing.T) {
	type plainReader struct{ io.Reader }
	html := "<!doctype html><html><body>hello</body></html>"

	// io.Copy via ReadFrom (reader lacking WriterTo) must preserve HTML sniffing.
	rec1 := httptest.NewRecorder()
	w1 := &visitorStatusWriter{ResponseWriter: rec1, status: http.StatusOK}
	if n, err := io.Copy(w1, plainReader{strings.NewReader(html)}); err != nil || n != int64(len(html)) {
		t.Fatalf("ReadFrom HTML = (%d, %v), want (%d, nil)", n, err, len(html))
	}
	if ct := rec1.Header().Get("Content-Type"); ct != "text/html; charset=utf-8" {
		t.Fatalf("ReadFrom Content-Type = %q, want text/html; charset=utf-8", ct)
	}

	// Direct Write without prior WriteHeader must also preserve HTML sniffing.
	rec2 := httptest.NewRecorder()
	w2 := &visitorStatusWriter{ResponseWriter: rec2, status: http.StatusOK}
	if n, err := w2.Write([]byte(html)); err != nil || n != len(html) {
		t.Fatalf("Write HTML = (%d, %v), want (%d, nil)", n, err, len(html))
	}
	if ct := rec2.Header().Get("Content-Type"); ct != "text/html; charset=utf-8" {
		t.Fatalf("Write Content-Type = %q, want text/html; charset=utf-8", ct)
	}
}

// The number is telemetry.md's, written out.
func TestAlertsAreCheckedEvery15Seconds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w, err := itel.NewWriter(itel.Config{Dir: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		defer w.Close()
		var rounds atomic.Int32
		p := New(Config{})
		p.readHost = func(time.Time) itel.HostReading {
			rounds.Add(1)
			p.hostMinute = 0 // read again on the next round
			return itel.HostReading{}
		}
		stop, done := make(chan struct{}), make(chan struct{})
		go p.watch(nil, w, itel.NewRollup(), nil, stop, done)
		for n := range int32(3) {
			time.Sleep(15*time.Second - time.Nanosecond)
			synctest.Wait()
			if got := rounds.Load(); got != n {
				t.Errorf("%d rounds just before %ds, want %d", got, 15*(n+1), n)
			}
			time.Sleep(time.Nanosecond)
			synctest.Wait()
			if got := rounds.Load(); got != n+1 {
				t.Errorf("%d rounds at %ds, want %d", got, 15*(n+1), n+1)
			}
		}
		close(stop)
		<-done
	})
}

// A tool returns at most its cap, whatever limit asks for: an agent
// asking for a million lines gets five hundred, not the day's file.
func TestLimitArgIsCapped(t *testing.T) {
	for _, c := range []struct {
		in   any
		want int
	}{{nil, 50}, {1.0, 1}, {200.0, 200}, {201.0, 200}, {1e12, 200}, {7, 7}, {int64(9), 9}, {json.Number("12"), 12}} {
		params := map[string]any{}
		if c.in != nil {
			params["limit"] = c.in
		}
		got, err := limitArg(params, 50, 200)
		if err != nil || got != c.want {
			t.Errorf("limit %v: got %d, %v; want %d", c.in, got, err, c.want)
		}
	}
}

func TestToolArgumentsOfTheWrongShapeAreBadParams(t *testing.T) {
	for _, limit := range []any{json.Number("ten"), "10", []any{1.0}, math.NaN(), 0.5, int64(0)} {
		if got, err := limitArg(map[string]any{"limit": limit}, 50, 200); !errors.Is(err, errBadParam) {
			t.Errorf("limit %#v: got %d, %v; want errBadParam", limit, got, err)
		}
	}
	p, _ := alertApp(t, Config{})
	ctx := context.Background()
	for name, c := range map[string]struct {
		tool   func(context.Context, map[string]any) (any, error)
		params map[string]any
	}{
		"requests failed as a string":       {p.toolRequests, map[string]any{"failed": "yes"}},
		"requests slow as a number":         {p.toolRequests, map[string]any{"slow": 1}},
		"requests route as a number":        {p.toolRequests, map[string]any{"route": 7}},
		"requests search as a list":         {p.toolRequests, map[string]any{"search": []any{"x"}}},
		"requests status_class unknown":     {p.toolRequests, map[string]any{"status_class": "9xx"}},
		"requests status_class as a number": {p.toolRequests, map[string]any{"status_class": 5}},
		"requests since not a time":         {p.toolRequests, map[string]any{"since_ts": "yesterday"}},
		"requests until not a time":         {p.toolRequests, map[string]any{"until_ts": "tomorrow"}},
		"requests limit zero":               {p.toolRequests, map[string]any{"limit": 0}},
		"issues since not a time":           {p.toolIssues, map[string]any{"since_ts": "yesterday"}},
		"issues until not a time":           {p.toolIssues, map[string]any{"until_ts": "tomorrow"}},
		"issues limit a fraction":           {p.toolIssues, map[string]any{"limit": 1.5}},
		"stats since not a time":            {p.toolStats, map[string]any{"since_ts": "last week"}},
		"stats until not a time":            {p.toolStats, map[string]any{"until_ts": "next week"}},
		"request trace_id as a number":      {p.toolRequest, map[string]any{"trace_id": 12}},
		"logs level as a number":            {p.toolLogs, map[string]any{"level": 3}},
		"logs level unknown":                {p.toolLogs, map[string]any{"level": "LOUD"}},
		"logs text as a number":             {p.toolLogs, map[string]any{"text": 3}},
		"logs since not a time":             {p.toolLogs, map[string]any{"since_ts": "yesterday"}},
		"logs until not a time":             {p.toolLogs, map[string]any{"until_ts": "tomorrow"}},
		"logs limit as a string":            {p.toolLogs, map[string]any{"limit": "10"}},
	} {
		if res, err := c.tool(ctx, c.params); !errors.Is(err, errBadParam) {
			t.Errorf("%s: answered %v, %v; want errBadParam", name, res, err)
		}
	}
	if res, err := p.toolRequests(ctx, map[string]any{"status_class": "5xx", "search": "x", "since_ts": "2026-11-13T00:00:00Z"}); err != nil {
		t.Errorf("readable arguments were refused: %v, %v", res, err)
	}
}

func TestToolsRefuseBeforeThePluginStarts(t *testing.T) {
	p := New(Config{EnableMCP: true})
	for name, tool := range map[string]func(context.Context, map[string]any) (any, error){
		"requests": p.toolRequests, "issues": p.toolIssues, "stats": p.toolStats, "request": p.toolRequest, "logs": p.toolLogs,
	} {
		if res, err := tool(context.Background(), nil); res != nil || err == nil || err.Error() != "telemetry: not started" {
			t.Errorf("%s: %v, %v; want the not started error", name, res, err)
		}
	}
}

type pushRecorder struct {
	*httptest.ResponseRecorder
	pushed []string
}

func (r *pushRecorder) Push(target string, _ *http.PushOptions) error {
	r.pushed = append(r.pushed, target)
	return nil
}

func TestVisitorStatusWriterPassesThroughWhatItsWriterSupports(t *testing.T) {
	rec := httptest.NewRecorder()
	plain := &visitorStatusWriter{ResponseWriter: rec, status: http.StatusOK}
	if plain.Unwrap() != http.ResponseWriter(rec) {
		t.Error("Unwrap did not return the wrapped writer")
	}
	if conn, rw, err := plain.Hijack(); conn != nil || rw != nil || !errors.Is(err, http.ErrNotSupported) {
		t.Errorf("Hijack on a recorder = %v, %v, %v; want ErrNotSupported", conn, rw, err)
	}
	if err := plain.Push("/app.css", nil); !errors.Is(err, http.ErrNotSupported) {
		t.Errorf("Push on a recorder = %v, want ErrNotSupported", err)
	}
	pusher := &pushRecorder{ResponseRecorder: rec}
	w := &visitorStatusWriter{ResponseWriter: pusher}
	if err := w.Push("/app.css", nil); err != nil || len(pusher.pushed) != 1 || pusher.pushed[0] != "/app.css" {
		t.Errorf("Push = %v, the writer saw %v", err, pusher.pushed)
	}
	w.Flush()
	w.WriteHeader(http.StatusInternalServerError)
	if !rec.Flushed || w.status != http.StatusOK || rec.Code != http.StatusOK {
		t.Errorf("after Flush then WriteHeader(500): flushed=%v, recorded status %d, sent %d; want a flushed 200 kept", rec.Flushed, w.status, rec.Code)
	}
}

type brokenWriter struct {
	*httptest.ResponseRecorder
	short bool
}

var errBrokenPipe = errors.New("broken pipe")

func (b brokenWriter) Write(p []byte) (int, error) {
	if b.short {
		return len(p) - 1, nil
	}
	return 0, errBrokenPipe
}

func TestVisitorStatusWriterReadFromReportsWhatItCopied(t *testing.T) {
	for name, c := range map[string]struct {
		under     func(*httptest.ResponseRecorder) http.ResponseWriter
		header    int
		src       io.Reader
		n         int64
		err       error
		wantWrote bool
		body      string
	}{
		"after an explicit status":  {nil, http.StatusCreated, strings.NewReader("made"), 4, nil, true, "made"},
		"an empty reader":           {nil, 0, strings.NewReader(""), 0, nil, false, ""},
		"a reader that fails":       {nil, 0, iotest.ErrReader(errBrokenPipe), 0, errBrokenPipe, false, ""},
		"a writer that fails":       {func(r *httptest.ResponseRecorder) http.ResponseWriter { return brokenWriter{r, false} }, 0, strings.NewReader("lost"), 0, errBrokenPipe, true, ""},
		"a writer that stops short": {func(r *httptest.ResponseRecorder) http.ResponseWriter { return brokenWriter{r, true} }, 0, strings.NewReader("lost"), 3, io.ErrShortWrite, true, ""},
	} {
		rec := httptest.NewRecorder()
		w := &visitorStatusWriter{ResponseWriter: rec, status: http.StatusOK}
		if c.under != nil {
			w.ResponseWriter = c.under(rec)
		}
		if c.header != 0 {
			w.WriteHeader(c.header)
		}
		n, err := w.ReadFrom(c.src)
		if n != c.n || !errors.Is(err, c.err) || (err == nil) != (c.err == nil) || w.wroteHeader != c.wantWrote || rec.Body.String() != c.body {
			t.Errorf("%s: ReadFrom = %d, %v (header latched %v, body %q); want %d, %v, %v, %q", name, n, err, w.wroteHeader, rec.Body.String(), c.n, c.err, c.wantWrote, c.body)
		}
	}
}
