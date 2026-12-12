package desktop

import (
	"context"
	"io"
	"net/http"
	"testing"
	"time"

	appui "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

type localeScreen struct{}

func (localeScreen) Render() render.HTML { return render.Text("home") }

// The desktop gate runs inside the router, after WithLocalePrefixes took the
// locale segment off the path, so it must not take a second one: /pl/pl/api
// routes to /pl/api and stays gated although /api is an open prefix.
func TestDesktopGateTakesLocaleOffOnce(t *testing.T) {
	t.Setenv("GOFASTR_ISOLATION", "off")
	cat := i18n.NewMapCatalog()
	cat.Set("pl", i18n.Define("desktop.locale.word", "word").Key(), i18n.Message{Text: "słowo"})
	site := appui.NewApp("DesktopLocale")
	site.Register("/", localeScreen{}, nil)
	b := New(Config{ID: "locale.example.app", Title: "L", Shell: newFakeShell(), Logger: testLogger(t), DataDir: t.TempDir(), OpenPrefixes: []string{"/api"}})
	app := framework.NewApp(framework.WithI18n(i18n.NewTranslator(cat, "en")), framework.WithLocalePrefixes())
	app.Mount(uihost.New(site))
	text := func(s string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, s) }
	}
	app.Router().Get("/api/things", text("open"))
	app.Router().Get("/{name}/api/things", text("param-route"))
	app.RegisterBattery(b)
	b.armGate()
	ready := make(chan string, 1)
	app.OnReady(func(addr string) {
		b.setHostPin(addr)
		select {
		case ready <- addr:
		default:
		}
	})
	go func() { _ = app.Start("127.0.0.1:0") }()
	addr := <-ready
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = app.Shutdown(ctx)
	})
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for _, c := range []struct {
		path string
		want int
	}{
		{"/api/things", http.StatusOK},
		{"/pl/api/things", http.StatusOK},
		{"/pl/pl/api/things", http.StatusForbidden},
		{"/x/pl/api/things", http.StatusForbidden},
		{"/pl/gated", http.StatusForbidden},
	} {
		resp, err := client.Get("http://" + addr + c.path)
		if err != nil {
			t.Fatalf("GET %s: %v", c.path, err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != c.want {
			t.Errorf("GET %s with no session = %d %q; want %d", c.path, resp.StatusCode, body, c.want)
		}
	}
}
