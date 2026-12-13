package framework

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/middleware"
)

// A route or group budget longer than RequestTimeout (Router.SetTimeout,
// SetRouteTimeout) is the deadline its handler is enforced under, so the
// in-flight claim must outlive that too: the check Start runs refuses the
// pair, naming both values, rather than let a retry run the handler a second
// time while the first is still inside its budget.
func TestIdempotencyClaimOutlivesRouteBudget(t *testing.T) {
	const routeBudget = 30 * time.Second
	app := NewApp(
		WithConfig(AppConfig{RequestTimeout: time.Second}),
		WithIdempotency(middleware.IdempotencyConfig{Principal: idemPrincipal}),
	)
	app.Router().Post("/exports", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	app.Router().SetRouteTimeout(http.MethodPost, "/exports", routeBudget)

	ttl := app.idempotency.Store.(middleware.InFlightTTLStore).InFlightTTL()
	err := app.checkIdempotencyInFlightTTL()
	if ttl <= routeBudget && err == nil {
		t.Fatalf("SECURITY: the in-flight TTL (%v) does not outlive the %v route budget and the startup check accepted it: "+
			"a retry of the same key runs the handler a second time while the first is still running", ttl, routeBudget)
	}
	for _, want := range []string{routeBudget.String(), "in-flight TTL"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("the startup check's refusal does not name %q: %v", want, err)
		}
	}
}

// A claim that outlives every budget, the app-wide one and the longest route
// one, is accepted; an inert key (no route has it) is not a budget.
func TestIdempotencyClaimOutlivesEveryBudget(t *testing.T) {
	app := NewApp(
		WithConfig(AppConfig{RequestTimeout: time.Second}),
		WithIdempotency(middleware.IdempotencyConfig{
			Principal: idemPrincipal,
			Store:     middleware.NewMemoryIdempotencyStore(time.Hour, middleware.WithMemoryIdempotencyInFlightTTL(time.Minute)),
		}),
	)
	app.Router().Post("/exports", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	app.Router().SetRouteTimeout(http.MethodPost, "/exports", 30*time.Second)
	app.Router().SetRouteTimeout(http.MethodGet, "/never-registered", time.Hour)
	if err := app.checkIdempotencyInFlightTTL(); err != nil {
		t.Fatalf("a claim longer than every enforced budget was refused: %v", err)
	}
}

// budgetBattery mounts, as battery/desktop does in its Init, a route with a
// budget far past the default claim.
type budgetBattery struct{}

func (budgetBattery) Name() string { return "budget" }

func (budgetBattery) Init(app *App) error {
	app.Router().Post("/exports", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	app.Router().SetRouteTimeout(http.MethodPost, "/exports", 11*time.Minute)
	return nil
}

// The check runs after the batteries' Init registered their routes, so a
// budget set there is refused and not served behind the default claim.
func TestIdempotencyCheckSeesBatteryBudgets(t *testing.T) {
	app := NewApp(
		WithIdempotency(middleware.IdempotencyConfig{Principal: idemPrincipal}),
	)
	app.RegisterBattery(budgetBattery{})
	stopped := make(chan error, 1)
	go func() { stopped <- app.Start("127.0.0.1:0") }()
	select {
	case err := <-stopped:
		if err == nil || !strings.Contains(err.Error(), "11m0s") {
			t.Fatalf("Start's answer does not name the battery's budget: %v", err)
		}
	case <-time.After(10 * time.Second):
		_ = app.Shutdown(context.Background())
		t.Fatal("SECURITY: Start served a route with an 11-minute battery budget behind the default idempotency claim")
	}
}

// The check is the host's whatever serves: a services host that opens no
// listener is refused the same pair.
func TestIdempotencyCheckRunsForServicesHost(t *testing.T) {
	app := NewApp(
		WithIdempotency(middleware.IdempotencyConfig{Principal: idemPrincipal}),
		WithConfig(AppConfig{DisableSignalHandling: true}),
	)
	app.RegisterBattery(budgetBattery{})
	stopped := make(chan error, 1)
	go func() { stopped <- app.Run(context.Background(), ServicesHost()) }()
	select {
	case err := <-stopped:
		if err == nil || !strings.Contains(err.Error(), "11m0s") {
			t.Fatalf("Run on a services host did not name the battery's budget: %v", err)
		}
	case <-time.After(10 * time.Second):
		_ = app.Shutdown(context.Background())
		t.Fatal("SECURITY: Run on a services host served a route with an 11-minute battery budget behind the default idempotency claim")
	}
}

// The start hooks register routes too. Under interactive setup they run
// after the listener is up, so the check runs again before the app is
// ready: a route a hook gives a long budget keeps it from going ready.
func TestIdempotencyCheckSeesDeferredStartRoutes(t *testing.T) {
	app := NewApp(
		WithIdempotency(middleware.IdempotencyConfig{Principal: idemPrincipal}),
		WithConfig(AppConfig{DisableSignalHandling: true}),
	)
	app.OnStart(func(context.Context) error {
		app.Router().Post("/exports", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
		app.Router().SetRouteTimeout(http.MethodPost, "/exports", 11*time.Minute)
		return nil
	})
	app.shutdownMu.Lock()
	app.startDeferred()
	app.shutdownMu.Unlock()
	select {
	case <-app.ServicesReady():
		t.Fatal("SECURITY: the app went ready with a start hook's 11-minute route behind the default idempotency claim")
	default:
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = app.Shutdown(ctx)
}

// With the request timeout disabled no deadline is enforced, so a route
// budget is not checked against the claim, as before.
func TestIdempotencyTimeoutDisabledSkipsCheck(t *testing.T) {
	app := NewApp(
		WithConfig(AppConfig{DisableRequestTimeout: true}),
		WithIdempotency(middleware.IdempotencyConfig{Principal: idemPrincipal}),
	)
	app.Router().Post("/exports", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	app.Router().SetRouteTimeout(http.MethodPost, "/exports", time.Hour)
	if err := app.checkIdempotencyInFlightTTL(); err != nil {
		t.Fatalf("a route budget was enforced as a deadline with the request timeout disabled: %v", err)
	}
}
