package telemetry

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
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
	}{{nil, 50}, {1.0, 1}, {200.0, 200}, {201.0, 200}, {1e12, 200}, {7, 7}} {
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
