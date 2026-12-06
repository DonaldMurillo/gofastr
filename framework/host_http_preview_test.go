package framework

import (
	"context"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/devpreview"
)

func TestHTTPHostAnswersThePreviewHopOnlyOnALoopbackBind(t *testing.T) {
	t.Setenv(devpreview.OriginKeyEnv, "test-origin")
	for _, tc := range []struct {
		bind    string
		wrapped bool
	}{{"127.0.0.1:0", true}, {"0.0.0.0:0", false}} {
		t.Run(tc.bind, func(t *testing.T) {
			app := quietServeApp()
			ready := make(chan struct{})
			app.OnReady(func(string) { close(ready) })
			ln, err := net.Listen("tcp4", tc.bind)
			if err != nil {
				t.Fatal(err)
			}
			go func() { _ = app.Serve(ln) }()
			defer func() {
				ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				defer cancel()
				_ = app.Shutdown(ctx)
			}()
			select {
			case <-ready:
			case <-time.After(5 * time.Second):
				t.Fatal("app never became ready")
			}
			_, port, _ := net.SplitHostPort(ln.Addr().String())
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
			got := resp.StatusCode == http.StatusNoContent && resp.Header.Get(devpreview.OriginReadyHeader) == "1"
			if got != tc.wrapped {
				t.Fatalf("bind %s answered the preview hop = %v (status %d), want %v", tc.bind, got, resp.StatusCode, tc.wrapped)
			}
		})
	}
}
