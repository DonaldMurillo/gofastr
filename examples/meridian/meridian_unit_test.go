package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/battery/webhook"
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/examples/meridian/entities"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/entityui"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

func TestTelemetryDirFollowsTheDatabase(t *testing.T) {
	dir := t.TempDir()
	for _, c := range []struct{ name, database, set, want string }{
		{"beside a database elsewhere", "file:" + filepath.Join(dir, "e2e.db"), "", filepath.Join(dir, "meridian-telemetry")},
		{"options on file ignored", "file:" + filepath.Join(dir, "e2e.db") + "?_busy_timeout=5000", "", filepath.Join(dir, "meridian-telemetry")},
		{"default database", "", "", "meridian-telemetry"},
		{"not a file", "postgres://localhost/meridian", "", "meridian-telemetry"},
		{"explicit env", "file:" + filepath.Join(dir, "e2e.db"), filepath.Join(dir, "elsewhere"), filepath.Join(dir, "elsewhere")},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("DATABASE_URL", c.database)
			t.Setenv("TELEMETRY_DIR", c.set)
			if got := telemetryDir(); got != c.want {
				t.Errorf("telemetryDir() = %q, want %q", got, c.want)
			}
		})
	}
}

func TestAuthPolicyAsksDecider(t *testing.T) {
	admin := &auth.BasicUser{ID: "u1", Email: "a@example.com", Roles: []string{"admin"}}
	deny := func(context.Context, []string, access.Permission, access.Ref) access.Decision {
		return access.DecisionDeny
	}
	gate := authPolicy("/login", "admin")
	signedIn := handler.SetUser(context.Background(), admin)
	if d := gate.Decide(signedIn); d.Kind != app.DecisionAllow {
		t.Fatalf("admin with no decider = %+v, want allow", d)
	}
	if d := gate.Decide(access.WithDecider(signedIn, deny)); d.Kind == app.DecisionAllow {
		t.Error("SECURITY: denying Decider did not bind role-gated screen")
	}
	scoped := auth.WithTokenScopes(signedIn, []string{"customers:read"})
	if d := gate.Decide(scoped); d.Kind == app.DecisionAllow {
		t.Error("SECURITY: scoped API token passed role-gated screen")
	}
	if d := authPolicy("/login", "").Decide(scoped); d.Kind == app.DecisionAllow {
		t.Error("SECURITY: scoped API token passed signed-in screen gate")
	}
	member := handler.SetUser(context.Background(), &auth.BasicUser{ID: "u2", Roles: []string{"member"}})
	if d := gate.Decide(member); d.Kind != app.DecisionBlock || d.Status != 403 {
		t.Errorf("member without role = %+v, want 403", d)
	}
	anon := app.WithRequest(context.Background(), httptest.NewRequest("GET", "/app/admin", nil))
	if d := gate.Decide(anon); d.Kind != app.DecisionRedirect || !strings.HasPrefix(d.URL, "/login?next=") {
		t.Errorf("anonymous visitor = %+v, want redirect to /login?next=", d)
	}
}

func newTestAppUI(t *testing.T) *entityui.UI {
	t.Helper()
	db := sqltest.OpenMemory(t)
	fwApp := framework.NewApp(framework.WithDB(db))
	entities.RegisterAll(fwApp)
	return fwApp.EntityUI(withViewStubs(fwApp, appExtensions))
}

func TestMissingEntityStatFailsClosed(t *testing.T) {
	ui := newTestAppUI(t)
	if got := ui.StatValue(context.Background(), "missing", "count", "", "", ""); got != "—" {
		t.Fatalf("StatValue for missing entity = %q, want em dash", got)
	}
	if bars := ui.GroupBars(context.Background(), "missing", "status"); len(bars) != 0 {
		t.Fatalf("GroupBars for missing entity = %#v, want empty", bars)
	}
}

func TestAnonymousListDrawsRefusalNotRows(t *testing.T) {
	html := newTestAppUI(t).List("customers").RenderCtx(context.Background()).String()
	if !strings.Contains(html, entityui.AccessDeniedTitle.English()) || strings.Contains(html, "<table") {
		t.Fatalf("anonymous list must draw refusal, not table:\n%s", html)
	}
}

func flatCatalog(t *testing.T, name string) map[string]string {
	t.Helper()
	raw, err := localeFS.ReadFile("locales/" + name)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	var walk func(prefix string, node map[string]any)
	walk = func(prefix string, node map[string]any) {
		for k, v := range node {
			switch v := v.(type) {
			case string:
				out[prefix+k] = v
			case map[string]any:
				walk(prefix+k+".", v)
			default:
				t.Fatalf("%s%s is neither text nor group", prefix, k)
			}
		}
	}
	walk("", doc)
	return out
}

func TestSpanishCatalogMatchesPhrases(t *testing.T) {
	c, err := i18n.LoadJSONCatalog(localeFS, "locales")
	if err != nil {
		t.Fatal(err)
	}
	for _, is := range i18n.CheckCatalog(c, "es", i18n.Skip("entity.", "ui.json."), i18n.Require("ui.", "meridian.", "app.", "uihost.")) {
		t.Errorf("%s: %s (English %q, Spanish %q)", is.Key, is.Problem, is.English, is.Text)
	}
}

type yamlEntitySpec struct {
	Name   string `yaml:"name"`
	Fields []struct {
		Name   string   `yaml:"name"`
		Values []string `yaml:"values"`
	} `yaml:"fields"`
	Display struct {
		Views []struct {
			Key string `yaml:"key"`
		} `yaml:"views"`
	} `yaml:"display"`
	States struct {
		Transitions []struct {
			Key string `yaml:"key"`
		} `yaml:"transitions"`
	} `yaml:"states"`
}

func addDeclaredEntityKeys(known map[string]bool, e yamlEntitySpec) {
	base := "entity." + e.Name + "."
	for _, k := range []string{"singular", "plural", "description", "fields.created_at.label", "fields.updated_at.label"} {
		known[base+k] = true
	}
	for _, f := range e.Fields {
		known[base+"fields."+f.Name+".label"] = true
		known[base+"fields."+f.Name+".help"] = true
		for _, v := range f.Values {
			known[base+"fields."+f.Name+".values."+v] = true
		}
	}
	for _, v := range e.Display.Views {
		known[base+"views."+v.Key] = true
	}
	for _, tr := range e.States.Transitions {
		known[base+"transitions."+tr.Key] = true
	}
}

func TestSpanishCatalogNamesDeclaredEntities(t *testing.T) {
	raw, err := os.ReadFile("gofastr.yml")
	if err != nil {
		t.Fatal(err)
	}
	var spec struct {
		Entities []yamlEntitySpec `yaml:"entities"`
	}
	if err := yaml.Unmarshal(raw, &spec); err != nil {
		t.Fatal(err)
	}
	known := map[string]bool{}
	for _, e := range spec.Entities {
		addDeclaredEntityKeys(known, e)
	}
	if len(known) == 0 {
		t.Fatal("setup: gofastr.yml declared nothing")
	}
	for k := range flatCatalog(t, "es.json") {
		if strings.HasPrefix(k, "entity.") && !known[k] {
			t.Errorf("%s names nothing gofastr.yml declares", k)
		}
	}
}

func bootFigures(t *testing.T) (r any) {
	t.Helper()
	db := sqltest.OpenMemory(t)
	fwApp := framework.NewApp(framework.WithDB(db))
	entities.RegisterAll(fwApp)
	saved := appUI
	t.Cleanup(func() { appUI = saved })
	defer func() {
		if p := recover(); p != nil {
			r = p
		}
	}()
	if err := RegisterGenerated(fwApp, nil, db); err != nil {
		return err
	}
	return nil
}

func TestFiguresPassBootCheck(t *testing.T) {
	if r := bootFigures(t); r != nil {
		t.Fatalf("Meridian's own figures stopped the boot: %v", r)
	}
}

func TestBrokenFigureStopsBoot(t *testing.T) {
	cases := []struct {
		name  string
		brk   func() func()
		wants []string
	}{
		{"revenue stat", func() func() {
			saved := revenueStats
			revenueStats = slices.Clone(saved)
			revenueStats[1].field = "total"
			return func() { revenueStats = saved }
		}, []string{`admin page "revenue"`, `stat "Collected"`, "total"}},
		{"revenue chart", func() func() {
			saved := revenueCharts
			revenueCharts = slices.Clone(saved)
			revenueCharts[1].groupBy = "channel"
			return func() { revenueCharts = saved }
		}, []string{`admin page "revenue"`, `chart "Payments by method"`, "channel"}},
		{"billing figure", func() func() {
			saved := billingFigures
			billingFigures = slices.Clone(saved)
			billingFigures[0].where = `state = "open"`
			return func() { billingFigures = saved }
		}, []string{`customers side panel "billing"`, `stat "Outstanding"`, "state"}},
		{"heatmap cell", func() func() {
			saved := paymentStatuses
			paymentStatuses = append(slices.Clone(saved), "bounced")
			return func() { paymentStatuses = saved }
		}, []string{`admin page "revenue"`, `stat "Payments by method and status"`, "bounced"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			defer c.brk()()
			r := bootFigures(t)
			if r == nil {
				t.Fatal("Meridian booted with broken figure")
			}
			msg := fmt.Sprint(r)
			for _, want := range c.wants {
				if !strings.Contains(msg, want) {
					t.Errorf("boot refusal %q does not name %s", msg, want)
				}
			}
		})
	}
}

func TestDashboardStatCheckedAtBoot(t *testing.T) {
	db := sqltest.OpenMemory(t)
	fwApp := framework.NewApp(framework.WithDB(db))
	text := func(names ...string) []schema.Field {
		out := make([]schema.Field, len(names))
		for i, n := range names {
			out[i] = schema.Field{Name: n, Type: schema.String}
		}
		return out
	}
	fwApp.Entity("subscriptions", entity.EntityConfig{Table: "subscriptions", Fields: append(text("status"), schema.Field{Name: "mrr", Type: schema.Decimal})})
	fwApp.Entity("customers", entity.EntityConfig{Table: "customers", Fields: text("name")})
	fwApp.Entity("invoices", entity.EntityConfig{Table: "invoices", Fields: text("status")})
	fwApp.Entity("plans", entity.EntityConfig{Table: "plans", Fields: text("name")})
	saved := appUI
	t.Cleanup(func() { appUI = saved })
	appUI = fwApp.EntityUI(entityui.Extensions{})

	got := func() (r any) {
		defer func() { r = recover() }()
		mountDashboardScreen(fwApp, nil, db)
		return nil
	}()
	if got == nil {
		t.Fatal("mountDashboardScreen mounted cards over missing column")
	}
	msg := fmt.Sprint(got)
	for _, want := range []string{`screen "dashboard"`, `stat_card "Active customers"`, "status"} {
		if !strings.Contains(msg, want) {
			t.Errorf("boot refusal %q does not name %s", msg, want)
		}
	}
}

type fakeUsers map[string]auth.User

func (f fakeUsers) FindByID(_ context.Context, id string) (auth.User, error) {
	if u, ok := f[id]; ok {
		return u, nil
	}
	return nil, auth.ErrUserNotFound
}

func listPayloads(ctx context.Context, store *webhook.MemoryStore, subID string) []string {
	ds, _ := store.ListDeliveries(ctx, subID, 0)
	out := make([]string, 0, len(ds))
	for _, d := range ds {
		out = append(out, string(d.Payload))
	}
	return out
}

func setupMaskedCustomersApp(t *testing.T) *framework.App {
	t.Helper()
	db := sqltest.OpenMemory(t)
	fwApp := framework.NewApp(framework.WithDB(db), framework.WithoutDefaultMiddleware())
	entities.RegisterAll(fwApp)
	customers, err := fwApp.Registry.Get("customers")
	if err != nil {
		t.Fatal(err)
	}
	for i, f := range customers.Config.Fields {
		if f.Name == "mrr" {
			customers.Config.Fields[i].Mask = func(context.Context, any) any { return "hidden" }
		}
	}
	if err := framework.AutoMigrate(db, fwApp.Registry); err != nil {
		t.Fatal(err)
	}
	return fwApp
}

func TestBridgedEventsReachOnlyTheirOwnersWebhook(t *testing.T) {
	fwApp := setupMaskedCustomersApp(t)
	users := fakeUsers{
		"alice": &auth.BasicUser{ID: "alice", Email: "alice@example.io"},
		"bob":   &auth.BasicUser{ID: "bob", Email: "bob@example.io"},
	}
	finder := func() userFinder { return users }
	store := webhook.NewMemoryStore()
	opts := webhookOptions(finder)
	opts.Logger = func(string, ...any) {}
	mgr := webhook.New(store, opts)
	ctx := context.Background()
	subOf := func(owner string) webhook.Subscriber {
		sub, err := mgr.SubscribeIn(ctx, webhook.Scope{Owner: owner}, webhook.Subscriber{URL: "https://example.com/" + owner, Secret: "x"})
		if err != nil {
			t.Fatal(err)
		}
		return sub
	}
	aliceHook, bobHook := subOf("alice"), subOf("bob")
	t.Cleanup(webhook.BridgeWithOptions(fwApp.Events(), mgr, nil, webhookBridgeOptions(fwApp, finder)...))

	mrr := "42424242424"
	if _, err := entities.NewCustomersRepo(fwApp).Create(handler.SetUser(ctx, users["alice"]), entities.CustomersInput{Name: "Acme", Email: "acme@example.io", Mrr: &mrr}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for len(listPayloads(ctx, store, aliceHook.ID)) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	got := listPayloads(ctx, store, aliceHook.ID)
	if len(got) != 1 || !strings.Contains(got[0], `"Acme"`) || strings.Contains(got[0], mrr) || !strings.Contains(got[0], `"hidden"`) {
		t.Fatalf("alice webhook payloads = %v", got)
	}
	if b := listPayloads(ctx, store, bobHook.ID); len(b) != 0 {
		t.Errorf("SECURITY: bob's webhook got alice's customer: %v", b)
	}
	if n, err := mgr.PublishScoped(ctx, webhook.Scope{Owner: "alice"}, "entity.created", []byte(`{}`)); err != nil || n != 1 {
		t.Fatalf("live publish queued %d, %v; want 1", n, err)
	}
	delete(users, "alice")
	if n, err := mgr.PublishScoped(ctx, webhook.Scope{Owner: "alice"}, "entity.created", []byte(`{}`)); err != nil || n != 0 {
		t.Errorf("deleted-account publish queued %d, %v; want 0", n, err)
	}
}

func TestTenantWebhookIsRecheckedByItsCreator(t *testing.T) {
	users := fakeUsers{"carol": &auth.BasicUser{ID: "carol"}}
	live := webhookAccountLive(func() userFinder { return users })
	ctx := context.Background()
	if !live(ctx, webhook.Subscriber{Tenant: "t1", CreatedBy: "carol"}, "entity.created") {
		t.Error("tenant webhook made by live account was refused")
	}
	for _, by := range []string{"gone", ""} {
		if live(ctx, webhook.Subscriber{Tenant: "t1", CreatedBy: by}, "entity.created") {
			t.Errorf("tenant webhook made by %q was allowed", by)
		}
	}
}

func TestRefusedCreateFormShowsEveryRefusal(t *testing.T) {
	ctx := context.Background()
	if general := string(refusedCreateForm("https://example.com/h", nil, "", "STORE-DOWN-MESSAGE").RenderCtx(ctx)); !strings.Contains(general, "STORE-DOWN-MESSAGE") {
		t.Error("general refusal dropped from form")
	}
	if field := string(refusedCreateForm("https://example.com/h", nil, "url", "URL-MESSAGE").RenderCtx(ctx)); !strings.Contains(field, "URL-MESSAGE") || !strings.Contains(field, "https://example.com/h") {
		t.Error("field refusal or input missing from form")
	}
}

type lifecycleActor struct{ id string }

func (a lifecycleActor) GetID() string      { return a.id }
func (a lifecycleActor) GetEmail() string   { return "ops@meridian.dev" }
func (a lifecycleActor) GetRoles() []string { return nil }

type lifecycleFixtures struct{}
type fixtures struct{ customer, plan string }

func lifecycleApp(t *testing.T) (context.Context, *framework.App) {
	t.Helper()
	db := sqltest.OpenMemory(t)
	fwApp := framework.NewApp(framework.WithDB(db), framework.WithoutDefaultMiddleware())
	entities.RegisterAll(fwApp)
	if err := framework.AutoMigrate(db, fwApp.Registry); err != nil {
		t.Fatalf("automigrate: %v", err)
	}
	ctx := handler.SetUser(context.Background(), lifecycleActor{id: "u1"})
	customer, err := entities.NewCustomersRepo(fwApp).Create(ctx, entities.CustomersInput{Name: "Acme", Email: "acme@example.io"})
	if err != nil {
		t.Fatalf("seed customer: %v", err)
	}
	plan, err := entities.NewPlansRepo(fwApp).Create(ctx, entities.PlansInput{Name: "Pro", Slug: "pro", Price: "99"})
	if err != nil {
		t.Fatalf("seed plan: %v", err)
	}
	return context.WithValue(ctx, lifecycleFixtures{}, fixtures{customer: customer.ID, plan: plan.ID}), fwApp
}

func lifecycleFixturesFrom(ctx context.Context) fixtures {
	f, _ := ctx.Value(lifecycleFixtures{}).(fixtures)
	return f
}

func TestInvoiceLifecycleIsEnforced(t *testing.T) {
	ctx, fwApp := lifecycleApp(t)
	f := lifecycleFixturesFrom(ctx)
	invoices := entities.NewInvoicesRepo(fwApp)
	inv, err := invoices.Create(ctx, entities.InvoicesInput{CustomerId: f.customer, Number: "T-1", Amount: "10"})
	if err != nil || inv.Status == nil || *inv.Status != entities.InvoicesStatusDraft {
		t.Fatalf("fresh invoice = %+v (%v), want draft", inv, err)
	}
	bad := entities.InvoicesStatusPaid
	if _, err := invoices.Create(ctx, entities.InvoicesInput{CustomerId: f.customer, Number: "T-2", Amount: "10", Status: &bad}); err == nil {
		t.Fatal("create must not mint a paid invoice")
	}
	if _, err := invoices.Transition(ctx, inv.ID, entities.InvoicesMoveMarkPaid); err == nil {
		t.Fatal("mark_paid from draft must be refused")
	}
	if issued, err := invoices.Transition(ctx, inv.ID, entities.InvoicesMoveIssue); err != nil || issued.Status == nil || *issued.Status != entities.InvoicesStatusOpen {
		t.Fatalf("issue = %+v, %v", issued, err)
	}
	if pastDue, err := invoices.Transition(ctx, inv.ID, entities.InvoicesMoveMarkPastDue); err != nil || pastDue.Status == nil || *pastDue.Status != entities.InvoicesStatusPastDue {
		t.Fatalf("mark_past_due = %+v, %v", pastDue, err)
	}
	if paid, err := invoices.Transition(ctx, inv.ID, entities.InvoicesMoveMarkPaid); err != nil || paid.Status == nil || *paid.Status != entities.InvoicesStatusPaid || paid.PaidOn == nil {
		t.Fatalf("mark_paid = %+v, %v", paid, err)
	}
}

func TestSubscriptionLifecycleIsEnforced(t *testing.T) {
	ctx, fwApp := lifecycleApp(t)
	f := lifecycleFixturesFrom(ctx)
	subs := entities.NewSubscriptionsRepo(fwApp)
	sub, err := subs.Create(ctx, entities.SubscriptionsInput{CustomerId: f.customer, PlanId: f.plan})
	if err != nil || sub.Status == nil || *sub.Status != entities.SubscriptionsStatusTrialing {
		t.Fatalf("fresh subscription = %+v (%v), want trialing", sub, err)
	}
	if _, err := subs.Transition(ctx, sub.ID, entities.SubscriptionsMoveMarkPastDue); err == nil {
		t.Fatal("mark_past_due from trialing must be refused")
	}
	for _, step := range []struct {
		move entities.SubscriptionsMove
		want entities.SubscriptionsStatusValue
	}{
		{entities.SubscriptionsMoveActivate, entities.SubscriptionsStatusActive},
		{entities.SubscriptionsMoveMarkPastDue, entities.SubscriptionsStatusPastDue},
		{entities.SubscriptionsMoveActivate, entities.SubscriptionsStatusActive},
		{entities.SubscriptionsMoveCancel, entities.SubscriptionsStatusCanceled},
	} {
		if got, err := subs.Transition(ctx, sub.ID, step.move); err != nil || got.Status == nil || *got.Status != step.want {
			t.Fatalf("%s = %+v (%v), want %s", step.move, got, err, step.want)
		}
	}
	if _, err := subs.Transition(ctx, sub.ID, entities.SubscriptionsMoveActivate); err == nil {
		t.Fatal("activate from canceled must be refused")
	}
}

func TestIssueStampsIssuedOn(t *testing.T) {
	ctx, fwApp := lifecycleApp(t)
	f := lifecycleFixturesFrom(ctx)
	invoices := entities.NewInvoicesRepo(fwApp)
	inv, err := invoices.Create(ctx, entities.InvoicesInput{CustomerId: f.customer, Number: "T-3", Amount: "10"})
	if err != nil || inv.IssuedOn != nil {
		t.Fatalf("draft invoice = %+v (%v)", inv, err)
	}
	issued, err := invoices.Transition(ctx, inv.ID, entities.InvoicesMoveIssue)
	if err != nil || issued.IssuedOn == nil || *issued.IssuedOn == "" {
		t.Fatalf("issue left issued_on blank: %+v (%v)", issued, err)
	}
}
