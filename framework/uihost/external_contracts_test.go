package uihost_test

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

type clickActions struct{ component.ContextOnly }

func (clickActions) Actions() { component.On("click", func(*component.ComponentContext) {}) }

func TestManifestWhileCompilingActions(t *testing.T) {
	for range 25 {
		host := uihost.New(app.NewApp("race"))
		r := router.New()
		host.Mount(r)
		host.CompileActions("initial", clickActions{})
		done := make(chan struct{})
		go func() {
			defer close(done)
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, httptest.NewRequest("GET", "/__gofastr/manifest.js", nil))
			if rec.Code != 200 {
				t.Errorf("manifest status %d", rec.Code)
			}
		}()
		for id := 0; ; id++ {
			host.CompileActions(fmt.Sprintf("screen-%d", id), clickActions{})
			select {
			case <-done:
				goto next
			default:
			}
		}
	next:
	}
}

type observedScreen struct{}

func (observedScreen) Render() render.HTML         { return render.Text("observed") }
func (observedScreen) SetParams(map[string]string) {}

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
		t.Errorf("cleared observer panicked:\n%s", logs.String())
	}
	uihost.SetObserver(func(string) { panic("observer") })
	if code := get("/orders/1", ""); code != http.StatusOK {
		t.Errorf("panicking observer answered %d, want 200", code)
	}
}

type plainComp struct{ html string }

func (c *plainComp) Render() render.HTML { return render.Text(c.html) }

var _ component.Component = (*plainComp)(nil)

func TestTransitionHeaderOnTheWire(t *testing.T) {
	nav := func(pick string) string {
		a := app.NewApp("t")
		shell := app.NewLayout("shell", app.LayoutSpec{
			Primary: app.PrimaryConfig{
				Transitions:   map[string]app.Transition{"slide": app.Slide(app.Right, 120*time.Millisecond)},
				TransitionFor: func(context.Context) string { return pick },
			},
		}, func(_ context.Context, l *app.LayoutTree) render.HTML { return l.Primary() })
		a.SetDefaultLayout(shell)
		a.RegisterScreen(app.NewScreen("/", &plainComp{html: "HOME"}), nil)
		a.RegisterScreen(app.NewScreen("/s", &plainComp{html: "S"}), nil)
		host := uihost.New(a, uihost.WithNoLiveChannel())
		req := httptest.NewRequest(http.MethodGet, "/s", nil)
		req.Header.Set("X-Gofastr-Navigate", "1")
		req.Header.Set("X-Gofastr-From", "/")
		rec := httptest.NewRecorder()
		host.ServeHTTP(rec, req)
		return rec.Header().Get("X-Gofastr-Transition")
	}
	if got := nav("slide"); got != "slide" {
		t.Fatalf("X-Gofastr-Transition = %q, want slide", got)
	}
	if got := nav("nosuch"); got != "" {
		t.Fatalf("unknown pick carries header %q, want empty", got)
	}
}
