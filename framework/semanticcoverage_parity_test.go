package framework

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	uiapp "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/event"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/semcov"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

type covScreen struct{}

func (covScreen) Render() render.HTML         { return render.Text("report") }
func (covScreen) SetParams(map[string]string) {}

func TestBothCoverageEntrypointsRecordEveryKind(t *testing.T) {
	for name, enable := range map[string]func(t *testing.T, app *App){
		"RecordSemanticCoverage": func(t *testing.T, app *App) { RecordSemanticCoverage(t, app) },
		"GOFASTR_SEMANTIC_COVERAGE": func(t *testing.T, app *App) {
			t.Setenv(semanticCoverageEnv, "1")
			app.enableSemanticCoverageFromEnv()
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			semcov.Reset()
			t.Cleanup(semcov.Reset)
			t.Cleanup(clearCoverageObservers)
			t.Setenv("GOFASTR_SEMANTIC_COVERAGE_DIR", dir)
			t.Setenv(semanticCoverageOptOut, "")
			app := NewApp(WithConfig(AppConfig{Name: "cov-" + name}))
			for _, name := range []string{"orders", "invoices"} {
				app.Entity(name, EntityConfig{Fields: []schema.Field{{Name: "total", Type: schema.String}}})
			}
			app.Router().Get("/orders/{id}", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
			site := uiapp.NewApp("cov")
			site.RegisterScreen(uiapp.NewScreen("/reports/:id", covScreen{}), nil)
			site.RegisterScreen(uiapp.NewScreen("/invoices/:id", covScreen{}), nil)
			app.Mount(uihost.New(site))
			enable(t, app)

			app.Router().ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/reports/7", nil))
			app.Router().ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/invoices/7", nil))
			app.Router().ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/orders/42", nil))
			assertRecordsEveryKind(t, dir)
		})
	}
}

func clearCoverageObservers() {
	access.SetObserver(nil)
	hook.SetObserver(nil)
	event.SetObserver(nil)
	uihost.SetObserver(nil)
	semcov.SetScreenObserver(nil)
}

func assertRecordsEveryKind(t *testing.T, dir string) {
	t.Helper()
	policy := access.NewRolePolicy()
	policy.Grant("editor", "orders:read")
	access.Can(access.WithRoles(access.WithPolicy(context.Background(), policy), []string{"editor"}), "orders:read")
	reg := hook.NewHookRegistry()
	reg.SetLabel("orders")
	reg.RegisterHook(hook.BeforeCreate, func(context.Context, any) error { return nil })
	if err := reg.ExecuteHooks(context.Background(), hook.BeforeCreate, nil); err != nil {
		t.Fatal(err)
	}
	if err := event.NewEventBus().Emit(context.Background(), event.Event{Type: "order.placed"}); err != nil {
		t.Fatal(err)
	}
	if err := semcov.Flush(); err != nil {
		t.Fatal(err)
	}
	m, err := semcov.Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	for kind, ok := range map[string]bool{
		"route":      m.CoveredRoute("GET", "/orders/{id}"),
		"screen":     m.CoveredRoute("GET", "/reports/:id"),
		"entity":     m.CoveredEntity("orders"),
		"permission": m.CoveredPermission("orders:read"),
		"role":       m.CoveredRole("editor"),
		"hook":       m.CoveredHook("orders", "beforecreate"),
		"event":      m.CoveredEvent("order.placed"),
	} {
		if !ok {
			t.Errorf("%s not recorded", kind)
		}
	}
	if !m.CoveredRoute("GET", "/invoices/:id") || m.CoveredEntity("invoices") {
		t.Error("a screen named after an entity must be recorded as a route and credit no entity")
	}
}
