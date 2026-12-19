package crud

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/filter"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

// softDeletedLinks is issue_links with soft delete on, so a deleted link is
// a hidden pivot row.
func softDeletedLinks() entity.EntityConfig {
	cfg := readerLinksConfig()
	cfg.Scope = &entity.ScopeConfig{SoftDelete: true}
	return cfg
}

func wantCounts(t *testing.T, what string, got map[string]int, err error, want map[string]int) {
	t.Helper()
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	if !maps.Equal(got, want) {
		t.Errorf("%s = %v, want %v", what, got, want)
	}
}

// TestCountRelatedCountsOnlyReadableRows: a related issue hidden by the
// owner, tenant, soft-delete, ReadScope or Before-hook gate is never
// counted, a deleted pivot row links nothing, and a parent the caller may
// not read counts zero even when its related rows are visible.
func TestCountRelatedCountsOnlyReadableRows(t *testing.T) {
	f := newReaderFixture(t, scopedIssuesConfig(), softDeletedLinks())
	f.seedTracker(t)
	f.hideClosed()
	r := f.handler(f.issues).Reader(aliceT1())

	got, err := r.CountRelated("blocks", []string{"i1", "i2", "i4", "nope", ""}, ListOptions{})
	// i1 blocks i2..i7; only i2 is readable. i2's link to i8 is deleted.
	// i4 is bob's: hidden, so its visible link to i2 counts nothing.
	// An empty id still comes back, at zero.
	wantCounts(t, "blocks", got, err, map[string]int{"i1": 1, "i2": 1, "i4": 0, "nope": 0, "": 0})

	got, err = r.CountRelated("blocked_by", []string{"i1", "i2", "i8"}, ListOptions{})
	// i2 is blocked by i1 and by bob's i4, which is hidden.
	wantCounts(t, "blocked_by", got, err, map[string]int{"i1": 1, "i2": 1, "i8": 0})

	// i8 blocks nothing: its only link is deleted.
	got, err = r.CountRelated("blocks", []string{"i1", "i8"}, ListOptions{})
	wantCounts(t, "blocks of i1 and i8", got, err, map[string]int{"i1": 1, "i8": 0})

	open := ListOptions{Filters: []filter.ParsedFilter{{Field: "status", Op: filter.OpEq, Value: "open"}}}
	got, err = r.CountRelated("blocks", []string{"i1"}, open)
	wantCounts(t, "blocks with status=open", got, err, map[string]int{"i1": 1})
	draft := ListOptions{Filters: []filter.ParsedFilter{{Field: "status", Op: filter.OpEq, Value: "draft"}}}
	got, err = r.CountRelated("blocks", []string{"i1"}, draft)
	wantCounts(t, "blocks with status=draft", got, err, map[string]int{"i1": 0})

	// has_many onto the links: the deleted link l28 is not counted, and
	// bob's hidden i4 counts none of its readable links.
	got, err = r.CountRelated("outgoing", []string{"i1", "i2", "i4"}, ListOptions{})
	wantCounts(t, "outgoing", got, err, map[string]int{"i1": 6, "i2": 1, "i4": 0})

	// many_to_one from a link to its blocked issue. The deleted link l28
	// points at the readable i8 but is itself hidden.
	links := f.handler(f.links).Reader(aliceT1())
	got, err = links.CountRelated("blocked", []string{"l12", "l13", "l14", "l15", "l16", "l17", "l28"}, ListOptions{})
	wantCounts(t, "blocked", got, err, map[string]int{"l12": 1, "l13": 0, "l14": 0, "l15": 0, "l16": 0, "l17": 0, "l28": 0})
}

// TestCountRelatedRunsTargetAndPivotHooks: the target's own BeforeList
// narrows a has_many count, the pivot's narrows a many_to_many count, and
// the target's BeforeGet narrows a many_to_one count as ?include= runs it.
func TestCountRelatedRunsTargetAndPivotHooks(t *testing.T) {
	f := newReaderFixture(t, readerIssuesConfig(), readerLinksConfig())
	f.seedTracker(t)
	f.hooks["issue_links"].RegisterHook(hook.BeforeList, func(_ context.Context, data any) error {
		p := data.(*hook.ListPayload)
		p.Where = append(p.Where, hook.WhereClause{SQL: "blocked_id <> $1", Args: []any{"i2"}})
		return nil
	})
	f.hooks["issues"].RegisterHook(hook.BeforeGet, func(_ context.Context, data any) error {
		p := data.(*hook.GetPayload)
		p.Where = append(p.Where, hook.WhereClause{SQL: "id <> $1", Args: []any{"i3"}})
		return nil
	})
	r := f.handler(f.issues).Reader(ctxWithUser("alice"))
	got, err := r.CountRelated("outgoing", []string{"i1"}, ListOptions{})
	wantCounts(t, "outgoing", got, err, map[string]int{"i1": 5})
	got, err = r.CountRelated("blocks", []string{"i1"}, ListOptions{})
	wantCounts(t, "blocks", got, err, map[string]int{"i1": 5})
	links := f.handler(f.links).Reader(ctxWithUser("alice"))
	got, err = links.CountRelated("blocked", []string{"l13", "l14"}, ListOptions{})
	wantCounts(t, "blocked", got, err, map[string]int{"l13": 0, "l14": 1})
}

// TestCountRelatedRefusesBadOptions: options that do not apply to a count,
// an unknown relation and a hidden relation are refused.
func TestCountRelatedRefusesBadOptions(t *testing.T) {
	cfg := readerIssuesConfig()
	cfg.Relations = append(cfg.Relations, entity.Relation{
		Type: entity.RelHasMany, Name: "secret_links", Entity: "issue_links", ForeignKey: []string{"blocked_id"}, Hidden: true,
	})
	f := newReaderFixture(t, cfg, readerLinksConfig())
	r := f.handler(f.issues).Reader(ctxWithUser("alice"))
	for name, opts := range map[string]ListOptions{
		"limit":   {Limit: 1},
		"offset":  {Offset: 1},
		"sorts":   {Sorts: []filter.ParsedSort{{Field: "id"}}},
		"fields":  {Fields: []string{"id"}},
		"include": {Includes: []string{"blocks"}},
		"nested":  {NestedFilters: []NestedFilter{{Relation: "blocks", Field: "id", Value: "x"}}},
		"deleted": {Deleted: true},
		"hidden":  {Filters: []filter.ParsedFilter{{Field: "nope", Op: filter.OpEq, Value: "x"}}},
	} {
		if _, err := r.CountRelated("blocks", []string{"i1"}, opts); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	for _, rel := range []string{"nope", "secret_links"} {
		if _, err := r.CountRelated(rel, []string{"i1"}, ListOptions{}); err == nil {
			t.Errorf("relation %s: accepted", rel)
		}
	}
}

// countingExec counts the queries run through it.
type countingExec struct {
	DBExecutor
	queries atomic.Int32
}

func (c *countingExec) QueryContext(ctx context.Context, q string, args ...any) (*sql.Rows, error) {
	c.queries.Add(1)
	return c.DBExecutor.QueryContext(ctx, q, args...)
}

func (c *countingExec) QueryRowContext(ctx context.Context, q string, args ...any) *sql.Row {
	c.queries.Add(1)
	return c.DBExecutor.QueryRowContext(ctx, q, args...)
}

// TestCountRelatedRunsOneQueryPerChunk: a page of ids costs one query, and
// ids past relationBatchSize split into chunks whose counts all come back.
func TestCountRelatedRunsOneQueryPerChunk(t *testing.T) {
	f := newReaderFixture(t, scopedIssuesConfig(), softDeletedLinks())
	f.seedTracker(t)
	f.hideClosed()
	exec := &countingExec{DBExecutor: f.db}
	r := f.handlerOn(f.issues, exec).Reader(aliceT1())
	if _, err := r.CountRelated("blocks", []string{"i1"}, ListOptions{}); err != nil {
		t.Fatal(err)
	}

	exec.queries.Store(0)
	got, err := r.CountRelated("blocks", []string{"i1", "i2", "i8"}, ListOptions{})
	wantCounts(t, "blocks", got, err, map[string]int{"i1": 1, "i2": 1, "i8": 0})
	if n := exec.queries.Load(); n != 1 {
		t.Errorf("a three-id page ran %d queries, want 1", n)
	}

	ids := make([]string, 2*relationBatchSize+10)
	for i := range ids {
		ids[i] = fmt.Sprintf("x%d", i)
	}
	ids[0], ids[len(ids)-1] = "i1", "i2"
	exec.queries.Store(0)
	got, err = r.CountRelated("blocks", ids, ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got["i1"] != 1 || got["i2"] != 1 || len(got) != len(ids) {
		t.Errorf("chunked counts: i1=%d i2=%d over %d ids, want 1, 1 over %d", got["i1"], got["i2"], len(got), len(ids))
	}
	if n := exec.queries.Load(); n != 3 {
		t.Errorf("%d ids ran %d queries, want 3", len(ids), n)
	}
}

// TestReaderReadsThroughTheTransaction: a Reader made from a context that
// carries a transaction sees that transaction's uncommitted rows.
func TestReaderReadsThroughTheTransaction(t *testing.T) {
	f := newReaderFixture(t, scopedIssuesConfig(), softDeletedLinks())
	f.seedTracker(t)
	tx, err := f.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, stmt := range []string{
		`INSERT INTO issues (id, owner, tenant_id, status) VALUES ('i9', 'alice', 't1', 'open')`,
		`INSERT INTO issue_links (id, blocker_id, blocked_id, owner, tenant_id) VALUES ('l19', 'i1', 'i9', 'alice', 't1')`,
	} {
		if _, err := tx.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	r := f.handler(f.issues).Reader(db.WithTx(aliceT1(), tx))
	if _, err := r.Get("i9"); err != nil {
		t.Errorf("Get of a row written in the transaction: %v", err)
	}
	got, err := r.CountRelated("blocks", []string{"i1"}, ListOptions{})
	// i2 and the closed i3 (no Before hook here), plus i9 from the transaction.
	wantCounts(t, "blocks in the transaction", got, err, map[string]int{"i1": 3})
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	after := f.handler(f.issues).Reader(aliceT1())
	if _, err := after.Get("i9"); !IsNotFound(err) {
		t.Errorf("Get after rollback: %v, want not found", err)
	}
}

// TestCountRelatedRefusalWrapsForbidden: a refusal names ErrForbidden so a
// caller can tell it from a query failure.
func TestCountRelatedRefusalWrapsForbidden(t *testing.T) {
	f := newReaderFixture(t, readerIssuesConfig(), readerLinksConfig())
	_, err := f.handler(f.issues).Reader(context.Background()).CountRelated("blocks", nil, ListOptions{})
	if !errors.Is(err, ErrForbidden) {
		t.Errorf("anonymous CountRelated: %v", err)
	}
}

// selfIssuesConfig is scopedIssuesConfig with a parent issue and a
// many_to_many that joins issues through the issues table itself.
func selfIssuesConfig() entity.EntityConfig {
	cfg := scopedIssuesConfig()
	cfg.Fields = append(cfg.Fields, schema.Field{Name: "parent_id", Type: schema.String})
	cfg.Relations = append(cfg.Relations,
		entity.BelongsTo("parent", "issues", "parent_id"),
		entity.ManyToMany("twins", "issues", "issues", "id", "parent_id"))
	return cfg
}

// TestCountRelatedReachesTheOuterRowOnASelfRelation: a many_to_one onto its
// own table counts a readable parent issue and skips hidden ones, so the
// target's check binds to the outer row and not to itself.
func TestCountRelatedReachesTheOuterRowOnASelfRelation(t *testing.T) {
	f := newReaderFixture(t, selfIssuesConfig(), readerLinksConfig())
	f.exec(t, `ALTER TABLE issues ADD COLUMN parent_id TEXT`)
	f.seedTracker(t)
	f.hideClosed()
	// i1's parent i2 is readable, i2's parent i3 is closed, i8's is bob's i4.
	f.exec(t, `UPDATE issues SET parent_id = CASE id WHEN 'i1' THEN 'i2' WHEN 'i2' THEN 'i3' WHEN 'i8' THEN 'i4' END`)
	r := f.handler(f.issues).Reader(aliceT1())
	got, err := r.CountRelated("parent", []string{"i1", "i2", "i8"}, ListOptions{})
	wantCounts(t, "parent", got, err, map[string]int{"i1": 1, "i2": 0, "i8": 0})

	// A join table that is the target table leaves no outer row to name.
	if _, err := r.CountRelated("twins", []string{"i1"}, ListOptions{}); err == nil || !strings.Contains(err.Error(), "its own target table") {
		t.Errorf("twins through issues: %v", err)
	}
}

// countOverAwkwardTables runs relation counts over table names that broke
// the count's SQL, on a database open returns: a keyword parent table, a
// self relation on a table named like a fixed alias would be, and a join
// table spelled in another case than its target.
func countOverAwkwardTables(t *testing.T, open func(*testing.T) *sql.DB) {
	t.Run("keyword parent table", func(t *testing.T) {
		cfg := readerLinksConfig()
		cfg.Table = "order"
		f := newReaderFixtureOn(t, open(t), readerIssuesConfig(), cfg)
		f.seedTracker(t)
		f.exec(t, `ALTER TABLE issue_links RENAME TO "order"`)
		got, err := f.handler(f.links).Reader(aliceT1()).CountRelated("blocked", []string{"l12"}, ListOptions{})
		wantCounts(t, "blocked from order", got, err, map[string]int{"l12": 1})
	})
	for _, table := range []string{"gofastr_rel_parent", "issues_ref", "gofastr_ref", "GOFASTR_REF2", strings.Repeat("t", 63)} {
		t.Run("self relation on "+table, func(t *testing.T) {
			cfg := selfIssuesConfig()
			cfg.Table = table
			f := newReaderFixtureOn(t, open(t), cfg, readerLinksConfig())
			f.exec(t, `ALTER TABLE issues ADD COLUMN parent_id TEXT`)
			f.seedTracker(t)
			f.exec(t, `UPDATE issues SET parent_id = 'i2' WHERE id = 'i1'`)
			f.exec(t, `ALTER TABLE issues RENAME TO `+table)
			got, err := f.handler(f.issues).Reader(aliceT1()).CountRelated("parent", []string{"i1"}, ListOptions{})
			wantCounts(t, "parent", got, err, map[string]int{"i1": 1})
		})
	}
	t.Run("join table in another case", func(t *testing.T) {
		cfg := selfIssuesConfig()
		cfg.Relations[len(cfg.Relations)-1].Through = "ISSUES"
		f := newReaderFixtureOn(t, open(t), cfg, readerLinksConfig())
		f.exec(t, `ALTER TABLE issues ADD COLUMN parent_id TEXT`)
		f.seedTracker(t)
		_, err := f.handler(f.issues).Reader(aliceT1()).CountRelated("twins", []string{"i1"}, ListOptions{})
		if err == nil || !strings.Contains(err.Error(), "its own target table") {
			t.Errorf("twins through ISSUES: %v", err)
		}
	})
}

// TestCountRelatedSurvivesAwkwardTableNames: on SQLite, a keyword parent
// table is quoted, the parent's alias never shadows a self relation's
// target, and a join table matching its target in any case is refused.
func TestCountRelatedSurvivesAwkwardTableNames(t *testing.T) {
	countOverAwkwardTables(t, func(t *testing.T) *sql.DB { return sqltest.OpenMemory(t) })
}
