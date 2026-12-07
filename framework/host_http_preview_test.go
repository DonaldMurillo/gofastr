package framework

import (
	"context"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/devpreview"
)

// servePreviewTestApp serves an app on a listener bound to bind, waits until
// it is ready and returns its port; the app shuts down when the test ends.
func servePreviewTestApp(t *testing.T, bind string) string {
	t.Helper()
	app := quietServeApp()
	ready := make(chan struct{})
	app.OnReady(func(string) { close(ready) })
	ln, err := net.Listen("tcp4", bind)
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = app.Serve(ln) }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = app.Shutdown(ctx)
	})
	select {
	case <-ready:
	case <-time.After(5 * time.Second):
		t.Fatal("app never became ready")
	}
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	return port
}

// answersPreviewHop sends the preview probe with the origin key over
// loopback and reports whether the app answered it as the wrapped origin.
func answersPreviewHop(t *testing.T, port string) (bool, int) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, "http://127.0.0.1:"+port+devpreview.ProbePath, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set(devpreview.OriginKeyHeader, "test-origin")
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode == http.StatusNoContent && resp.Header.Get(devpreview.OriginReadyHeader) == "1", resp.StatusCode
}

func TestHTTPHostAnswersThePreviewHopOnlyOnALoopbackBind(t *testing.T) {
	t.Setenv(devpreview.OriginKeyEnv, "test-origin")
	for _, tc := range []struct {
		bind    string
		wrapped bool
	}{{"127.0.0.1:0", true}, {"0.0.0.0:0", false}} {
		t.Run(tc.bind, func(t *testing.T) {
			got, status := answersPreviewHop(t, servePreviewTestApp(t, tc.bind))
			if got != tc.wrapped {
				t.Fatalf("bind %s answered the preview hop = %v (status %d), want %v", tc.bind, got, status, tc.wrapped)
			}
		})
	}
}

func TestHTTPHostAnswersThePreviewHopOnceSetupCompletes(t *testing.T) {
	t.Setenv(devpreview.OriginKeyEnv, "test-origin")
	t.Setenv("GOFASTR_SETUP", "")
	t.Setenv("GOFASTR_ROLE", "")
	app := NewApp(WithoutDefaultMiddleware(), WithSetup(&mockSetupRunnerSwappable{incomplete: true}))
	addr, stop := startOnRandomPort(t, app)
	defer stop()
	_, port, _ := net.SplitHostPort(addr)
	if got, status := answersPreviewHop(t, port); got {
		t.Fatalf("the preview hop reached an app still in setup (status %d)", status)
	}
	resp, err := http.Post("http://"+addr+"/setup", "application/x-www-form-urlencoded", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if got, status := answersPreviewHop(t, port); !got {
		t.Fatalf("the preview hop stayed closed after setup completed (status %d)", status)
	}
}
