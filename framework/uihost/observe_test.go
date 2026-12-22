package uihost_test

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

type observedScreen struct{}

func (observedScreen) Render() render.HTML         { return render.Text("observed") }
func (observedScreen) SetParams(map[string]string) {}

// TestObserverSeesTheScreensPattern: a full page and a client-side
// navigation report the pattern they match, a path with no screen reports
// nothing, and a panicking observer does not fail the page.
func TestObserverSeesTheScreensPattern(t *testing.T) {
	site := app.NewApp("observed")
	site.RegisterScreen(app.NewScreen("/orders/:id", observedScreen{}), nil)
	host := uihost.New(site)
	t.Cleanup(func() { uihost.SetObserver(nil) })

	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })

	var seen []string
	uihost.SetObserver(func(pattern string) { seen = append(seen, pattern) })
	get := func(path, navigate string) int {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if navigate != "" {
			req.Header.Set("X-Gofastr-Navigate", navigate)
		}
		rec := httptest.NewRecorder()
		host.ServeHTTP(rec, req)
		return rec.Code
	}
	get("/orders/1", "")
	get("/orders/2", "1")
	get("/nowhere", "")
	if want := []string{"/orders/:id", "/orders/:id"}; !slices.Equal(seen, want) {
		t.Errorf("observed %q, want %q", seen, want)
	}

	uihost.SetObserver(nil)
	get("/orders/1", "")
	if strings.Contains(logs.String(), "observer panicked") {
		t.Errorf("a missing screen or a cleared observer panicked:\n%s", logs.String())
	}

	uihost.SetObserver(func(string) { panic("observer") })
	if code := get("/orders/1", ""); code != http.StatusOK {
		t.Errorf("a panicking observer answered %d, want 200", code)
	}
}
