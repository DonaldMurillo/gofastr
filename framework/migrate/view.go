package migrate

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/core/schema"
	fwdb "github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/internal/asciicase"
)

// View is a declared database view: a SELECT over entity tables, created
// after its source tables and optionally queried read-only through the ORM
// (App.View).
type View struct {
	Name         string   // view name; also the registry key / table name for queries
	Select       string   // the SELECT body: "SELECT u.id, u.name FROM users u WHERE u.active"
	DependsOn    []string // source table/view names, for create-after ordering
	Columns      []Column // output columns, for the read-only ORM entity + OpenAPI
	Materialized bool     // Postgres MATERIALIZED VIEW (a plain VIEW otherwise; ignored on SQLite)
}

// render returns the dialect's forward (up) and inverse (down) DDL; it
// panics on a View.Name that is not a safe identifier.
func (v View) render(dialect Dialect) (up, down string) {
	name, err := query.SafeIdent(v.Name)
	if err != nil {
		panic(fmt.Sprintf("migrate: view name %q is not a valid SQL identifier: %v", v.Name, err))
	}
	name = ddlIdent(name)
	kind, materialized := "VIEW", v.Materialized && dialect == DialectPostgres
	if materialized {
		kind = "MATERIALIZED VIEW"
	}
	down = fmt.Sprintf("DROP %s IF EXISTS %s", kind, name)
	if dialect == DialectPostgres && !materialized {
		return fmt.Sprintf("CREATE OR REPLACE VIEW %s AS %s", name, v.Select), down
	}
	return fmt.Sprintf("%s;\nCREATE %s %s AS %s", down, kind, name, v.Select), down
}

func (v View) routine(dialect Dialect) Routine {
	up, down := v.render(dialect)
	return Routine{Name: v.Name, Up: up, Down: down}
}

// ToEntity builds the read-only, Unmanaged ORM entity for a view from its
// Columns, keyed on the columns marked PrimaryKey in column order. It returns
// nil when no columns are declared and panics when none is a key.
func (v View) ToEntity() *entity.Entity {
	if len(v.Columns) == 0 {
		return nil
	}
	fields := make([]schema.Field, len(v.Columns))
	var pk []string
	for i, c := range v.Columns {
		fields[i] = schema.Field{Name: c.Name, Type: c.Type, RawType: c.RawType}
		if c.PrimaryKey {
			pk = append(pk, c.Name)
		}
	}
	if len(pk) == 0 {
		panic(fmt.Sprintf("migrate: view %q declares Columns but no PrimaryKey column: mark its key columns PrimaryKey: true (the id the ORM reads), or drop Columns to keep the view migration-only", v.Name))
	}
	timestamps := false
	return &entity.Entity{Config: entity.EntityConfig{
		Name: v.Name, Table: v.Name, Fields: fields, PrimaryKey: pk, Unmanaged: true,
		Timestamps: &timestamps, Scope: &entity.ScopeConfig{}, Pagination: &entity.PaginationConfig{}, Exposure: &entity.ExposureConfig{},
	}}
}

// applyViews runs every view's Up at boot, a view after the views it
// depends on.
func applyViews(ctx context.Context, tx *sql.Tx, views []View, dialect Dialect) error {
	views, err := mergeViews(views, dialect)
	if err != nil {
		return err
	}
	ordered := orderViews(views, dialect)
	dependents := viewDependents(ordered)
	for _, v := range ordered {
		if err := applyView(ctx, tx, v, dependents[v.Name], dialect); err != nil {
			return fmt.Errorf("migrate view %s: %w", v.Name, err)
		}
	}
	return nil
}

func applyView(ctx context.Context, tx *sql.Tx, v View, dependents []View, dialect Dialect) error {
	if dialect == DialectPostgres {
		if err := pgClearView(ctx, tx, v, dependents); err != nil {
			return err
		}
		if !v.Materialized {
			return pgReplaceView(ctx, tx, v, dependents)
		}
	}
	_, err := tx.ExecContext(ctx, v.routine(dialect).Up)
	return err
}

func pgClearView(ctx context.Context, tx *sql.Tx, v View, dependents []View) error {
	stale, err := pgStaleViewKind(ctx, tx, v)
	if err != nil || (stale == "" && !v.Materialized) {
		return err
	}
	for _, d := range slices.Backward(dependents) {
		if err := pgDropView(ctx, tx, d); err != nil {
			return fmt.Errorf("drop dependent view %s: %w", d.Name, err)
		}
	}
	if stale == "" {
		return nil
	}
	if _, err := tx.ExecContext(ctx, stale); err != nil {
		return fmt.Errorf("drop the old kind: %w", err)
	}
	return nil
}

func pgRecreateView(ctx context.Context, tx *sql.Tx, dependents []View, up, down string) error {
	for _, d := range slices.Backward(dependents) {
		if err := pgDropView(ctx, tx, d); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, down); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, strings.Replace(up, "CREATE OR REPLACE VIEW", "CREATE VIEW", 1))
	return err
}

// pgReplaceView runs a plain Postgres view's CREATE OR REPLACE VIEW and, when
// Postgres refuses it, drops the view and creates it again.
func pgReplaceView(ctx context.Context, tx *sql.Tx, v View, dependents []View) error {
	up, down := v.render(DialectPostgres)
	var replaceErr error
	err := fwdb.InSavepoint(ctx, tx, func(ctx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, up); err != nil {
			// Give the statement error its own identity for the retry check.
			replaceErr = fmt.Errorf("%w", err)
		}
		return replaceErr
	})
	if err == nil || err != replaceErr || ctx.Err() != nil {
		return err
	}
	return fwdb.InSavepoint(ctx, tx, func(ctx context.Context, tx *sql.Tx) error {
		if err := pgRecreateView(ctx, tx, dependents, up, down); err != nil {
			return fmt.Errorf("%w (dropping the view to recreate it also failed: %v)", replaceErr, err)
		}
		return nil
	})
}

// pgLiveViewDrop returns the Postgres DROP statement for the live relation named
// like v (empty if none exists) and whether the live relation is materialized.
func pgLiveViewDrop(ctx context.Context, q execQueryer, v View) (dropSQL string, liveMat bool, err error) {
	kind := ""
	err = forEachRow(ctx, q, `SELECT relkind::text FROM pg_class WHERE oid = to_regclass($1) AND relkind IN ('v', 'm')`, []any{ddlIdent(v.Name)}, func(rows *sql.Rows) error {
		return rows.Scan(&kind)
	})
	if err != nil {
		return "", false, fmt.Errorf("read the live kind: %w", err)
	}
	if kind == "" {
		return "", false, nil
	}
	as := v
	as.Materialized = kind == "m"
	_, down := as.render(DialectPostgres)
	return down, as.Materialized, nil
}

func pgStaleViewKind(ctx context.Context, q execQueryer, v View) (string, error) {
	dropSQL, liveMat, err := pgLiveViewDrop(ctx, q, v)
	if err != nil || dropSQL == "" || liveMat == v.Materialized {
		return "", err
	}
	return dropSQL, nil
}

func pgDropView(ctx context.Context, exec execQueryer, v View) error {
	dropSQL, _, err := pgLiveViewDrop(ctx, exec, v)
	if err != nil || dropSQL == "" {
		return err
	}
	_, err = exec.ExecContext(ctx, dropSQL)
	return err
}

func mergeViews(views []View, dialect Dialect) ([]View, error) {
	at := make(map[string]int, len(views))
	out := make([]View, 0, len(views))
	for _, v := range views {
		key := tableKey(dialect, v.Name)
		i, repeated := at[key]
		if !repeated {
			at[key] = len(out)
			out = append(out, v)
			continue
		}
		renamed := v
		renamed.Name = out[i].Name
		want, _ := out[i].render(dialect)
		if got, _ := renamed.render(dialect); got != want {
			return nil, fmt.Errorf("migrate: view %q is already declared, as %q, with another definition: the database holds one view of that name, so rename one or remove it", v.Name, out[i].Name)
		}
		out[i].DependsOn = slices.Concat(out[i].DependsOn, v.DependsOn)
	}
	return out, nil
}

func respellViews(prev map[string]RoutineDef, views []View, dialect Dialect) map[string]RoutineDef {
	out := maps.Clone(prev)
	for _, v := range views {
		for _, name := range slices.Sorted(maps.Keys(prev)) {
			if name != v.Name && tableKey(dialect, name) == tableKey(dialect, v.Name) {
				out[v.Name] = prev[name]
				delete(out, name)
			}
		}
	}
	return out
}

func orderViews(views []View, dialect Dialect) []View {
	names := make(map[string]string, len(views))
	for _, v := range views {
		names[tableKey(dialect, v.Name)] = v.Name
	}
	out := slices.Clone(views)
	for i, v := range out {
		out[i].DependsOn = slices.Clone(v.DependsOn)
		for j, d := range v.DependsOn {
			if name, ok := names[tableKey(dialect, d)]; ok {
				out[i].DependsOn[j] = name
			}
		}
	}
	return topoSortViews(out)
}

func viewDependents(ordered []View) map[string][]View {
	pos := make(map[string]int, len(ordered))
	for i, v := range ordered {
		pos[asciicase.Lower(v.Name)] = i
	}
	out := map[string][]View{}
	for i, v := range ordered {
		reads := map[int]bool{}
		var walk func(View)
		walk = func(x View) {
			for _, d := range x.DependsOn {
				if j, ok := pos[asciicase.Lower(d)]; ok && !reads[j] {
					reads[j] = true
					walk(ordered[j])
				}
			}
		}
		walk(v)
		for _, j := range slices.Sorted(maps.Keys(reads)) {
			if j != i {
				out[ordered[j].Name] = append(out[ordered[j].Name], v)
			}
		}
	}
	return out
}

// topoSortViews orders views so a view comes after the views it depends on;
// table dependencies are ignored and cycles fall back to name order.
func topoSortViews(views []View) []View {
	byName, names := make(map[string]View, len(views)), make([]string, len(views))
	for i, v := range views {
		byName[asciicase.Lower(v.Name)], names[i] = v, v.Name
	}
	sort.Strings(names)
	visited, out := map[string]bool{}, make([]View, 0, len(views))
	var visit func(name string)
	visit = func(name string) {
		name = asciicase.Lower(name)
		v, ok := byName[name]
		if !ok || visited[name] {
			return
		}
		visited[name] = true
		for _, d := range slices.Sorted(slices.Values(v.DependsOn)) {
			visit(d)
		}
		out = append(out, v)
	}
	for _, n := range names {
		visit(n)
	}
	return out
}
