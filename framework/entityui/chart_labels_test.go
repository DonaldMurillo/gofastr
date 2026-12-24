package entityui

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
)

func ownedCustomersUI(t *testing.T) *testUI {
	t.Helper()
	installOwnerExtractor(t)
	customers := entity.EntityConfig{
		Fields: fields(
			schema.Field{Name: "name", Type: schema.String},
			schema.Field{Name: "owner_id", Type: schema.String},
		),
		Scope: &entity.ScopeConfig{OwnerField: "owner_id"},
	}.WithTimestamps(false)
	orders := entity.EntityConfig{
		Fields:    fields(schema.Field{Name: "customer_id", Type: schema.Relation, To: "customers"}),
		Relations: []entity.Relation{entity.BelongsTo("customer", "customers", "customer_id")},
		Exposure:  &entity.ExposureConfig{Public: true},
	}.WithTimestamps(false)
	return newTestUI(t,
		map[string]entity.EntityConfig{"customers": customers, "orders": orders},
		map[string][]map[string]any{
			"customers": {
				{"id": "cus-1", "name": "Acme_Ltd", "owner_id": "u1"},
				{"id": "cus-2", "name": "Rival plc", "owner_id": "u2"},
			},
			"orders": {
				{"id": "o1", "customer_id": "cus-1"}, {"id": "o2", "customer_id": "cus-1"},
				{"id": "o3", "customer_id": "cus-2"}, {"id": "o4", "customer_id": nil},
			},
		},
	)
}

func barLabels(ctx context.Context, x *testUI, name, groupBy string) []string {
	var out []string
	for _, b := range x.ui.GroupBars(ctx, name, groupBy) {
		out = append(out, b.Label)
	}
	slices.Sort(out)
	return out
}

func TestRelationChartsShowTitles(t *testing.T) {
	x := ownedCustomersUI(t)
	ctx := x.userCtx("/dash", "", "u1")
	want := []string{"Acme_Ltd", "cus-2", "—"}
	if got := barLabels(ctx, x, "orders", "customer_id"); !slices.Equal(got, want) {
		t.Errorf("bars = %q, want %q: the caller's customer by name, another owner's by id", got, want)
	}
	var slicesGot []string
	for _, s := range x.ui.GroupSlices(ctx, "orders", "customer_id") {
		slicesGot = append(slicesGot, s.Label)
	}
	if slices.Sort(slicesGot); !slices.Equal(slicesGot, want) {
		t.Errorf("slices = %q, want %q", slicesGot, want)
	}
	line := string(x.ui.LineChart(ctx, "orders", "customer_id"))
	if !strings.Contains(line, "Acme_Ltd") || strings.Contains(line, "Rival") {
		t.Errorf("the line chart does not name the caller's customer alone:\n%s", line)
	}
}

func TestRelationChartsKeepMaskedTitles(t *testing.T) {
	x := ownedCustomersUI(t)
	ch, err := x.host.Crud(mustEntity(t, x, "customers"))
	if err != nil {
		t.Fatal(err)
	}
	ch.Hooks = hook.NewHookRegistry()
	ch.Hooks.RegisterHook(hook.AfterList, func(_ context.Context, data any) error {
		for _, r := range data.(*hook.ListPayload).Results {
			r["name"] = "****"
		}
		return nil
	})
	want := []string{"****", "cus-2", "—"}
	if got := barLabels(x.userCtx("/dash", "", "u1"), x, "orders", "customer_id"); !slices.Equal(got, want) {
		t.Errorf("bars = %q, want %q as the list shows them", got, want)
	}
}

func TestChartLabelsReadLikeTheList(t *testing.T) {
	x := newTestUI(t,
		map[string]entity.EntityConfig{"things": {
			Fields: fields(
				schema.Field{Name: "stage", Type: schema.Enum, Values: []string{"past_due"}},
				schema.Field{Name: "ok", Type: schema.Bool},
				schema.Field{Name: "day", Type: schema.Date},
				schema.Field{Name: "n", Type: schema.Int},
				schema.Field{Name: "price", Type: schema.Decimal},
			),
			Exposure: &entity.ExposureConfig{Public: true},
			Display:  &entity.DisplayConfig{Fields: map[string]entity.FieldDisplay{"price": {Input: "money"}}},
		}},
		map[string][]map[string]any{"things": {
			{"id": "t1", "stage": "past_due", "ok": true, "day": "2026-01-02", "n": -3, "price": "-5"},
		}})
	ctx := x.userCtx("/dash", "", "u1")
	list := listHTML(t, x.ui.List("things"), ctx)
	for field, want := range map[string]string{
		"stage": "Past due", "ok": "Yes", "day": "Jan 2, 2026", "n": "-3", "price": "-$5.00",
	} {
		if !strings.Contains(list, want) {
			t.Fatalf("the list does not show %s as %q:\n%s", field, want, list)
		}
		if got := barLabels(ctx, x, "things", field); !slices.Equal(got, []string{want}) {
			t.Errorf("bars by %s = %q, want %q", field, got, want)
		}
	}
}

func TestChartLabelsOnPostgres(t *testing.T) {
	db := pgtest.DB(t)
	public := &entity.ExposureConfig{Public: true}
	reg := &testRegistry{ents: map[string]*entity.Entity{}}
	for name, cfg := range map[string]entity.EntityConfig{
		"teams": {Fields: fields(schema.Field{Name: "name", Type: schema.String}), Exposure: public},
		"tasks": {Exposure: public, Fields: fields(
			schema.Field{Name: "team_id", Type: schema.Relation, To: "teams"},
			schema.Field{Name: "ok", Type: schema.Bool},
			schema.Field{Name: "day", Type: schema.Date},
			schema.Field{Name: "cost", Type: schema.Decimal},
		)},
	} {
		e := entity.Define(name, cfg.WithTimestamps(false))
		e.SetDB(db)
		reg.ents[name] = e
	}
	if err := migrate.AutoMigrate(db, reg); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO teams (id, name) VALUES ('t1', 'Core_team')`,
		`INSERT INTO tasks (id, team_id, ok, day, cost) VALUES ('k1', 't1', true, '2026-01-02', -1.5)`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	x := &testUI{tb: t, db: db, host: &testHost{reg: reg, db: db, cruds: map[string]*crud.CrudHandler{}, apis: map[string]string{}}}
	ui, err := New(x.host, Extensions{})
	if err != nil {
		t.Fatal(err)
	}
	x.ui = ui
	for field, want := range map[string]string{"team_id": "Core_team", "ok": "Yes", "day": "Jan 2, 2026", "cost": "-1.50"} {
		if got := barLabels(x.userCtx("/dash", "", "u1"), x, "tasks", field); !slices.Equal(got, []string{want}) {
			t.Errorf("bars by %s = %q, want %q", field, got, want)
		}
	}
}
