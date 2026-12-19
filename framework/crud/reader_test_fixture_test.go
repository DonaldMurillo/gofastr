package crud

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

// readerFixture is a headless issue tracker: issues block one another
// through issue_links, and both entities have CRUD off and ReaderRelations.
type readerFixture struct {
	db     *sql.DB
	issues *entity.Entity
	links  *entity.Entity
	hooks  map[string]*hook.HookRegistry
	reg    stubRegistry
}

const readerIssuesDDL = `CREATE TABLE issues (
	id TEXT PRIMARY KEY,
	owner TEXT,
	tenant_id TEXT,
	status TEXT,
	secret TEXT,
	deleted_at TEXT
)`

const readerLinksDDL = `CREATE TABLE issue_links (
	id TEXT PRIMARY KEY,
	blocker_id TEXT,
	blocked_id TEXT,
	owner TEXT,
	tenant_id TEXT,
	deleted_at TEXT
)`

// readerIssuesConfig is the issues entity with every relation the reader
// tests count: blocks and blocked_by through issue_links, and the links
// themselves.
func readerIssuesConfig() entity.EntityConfig {
	off := false
	return entity.EntityConfig{
		Table: "issues",
		Fields: []schema.Field{
			{Name: "owner", Type: schema.String},
			{Name: "status", Type: schema.String},
			{Name: "secret", Type: schema.String},
		},
		Exposure: &entity.ExposureConfig{CRUD: &off, ReaderRelations: true},
		Relations: []entity.Relation{
			entity.ManyToMany("blocks", "issues", "issue_links", "blocker_id", "blocked_id"),
			entity.ManyToMany("blocked_by", "issues", "issue_links", "blocked_id", "blocker_id"),
			entity.HasMany("outgoing", "issue_links", "blocker_id"),
		},
	}.WithTimestamps(false)
}

func readerLinksConfig() entity.EntityConfig {
	off := false
	return entity.EntityConfig{
		Table: "issue_links",
		Fields: []schema.Field{
			{Name: "blocker_id", Type: schema.String},
			{Name: "blocked_id", Type: schema.String},
			{Name: "owner", Type: schema.String},
		},
		Exposure: &entity.ExposureConfig{CRUD: &off, ReaderRelations: true},
		Relations: []entity.Relation{
			entity.BelongsTo("blocker", "issues", "blocker_id"),
			entity.BelongsTo("blocked", "issues", "blocked_id"),
		},
	}.WithTimestamps(false)
}

func newReaderFixture(t testing.TB, issuesCfg, linksCfg entity.EntityConfig) *readerFixture {
	t.Helper()
	return newReaderFixtureOn(t, sqltest.OpenMemory(t), issuesCfg, linksCfg)
}

// newReaderFixtureOn is newReaderFixture on db.
func newReaderFixtureOn(t testing.TB, db *sql.DB, issuesCfg, linksCfg entity.EntityConfig) *readerFixture {
	t.Helper()
	installSecurityOwnerExtractor(t)
	for _, ddl := range []string{readerIssuesDDL, readerLinksDDL} {
		if _, err := db.Exec(ddl); err != nil {
			t.Fatal(err)
		}
	}
	f := &readerFixture{db: db, hooks: map[string]*hook.HookRegistry{
		"issues": hook.NewHookRegistry(), "issue_links": hook.NewHookRegistry(),
	}}
	f.issues = entity.Define("issues", issuesCfg)
	f.links = entity.Define("issue_links", linksCfg)
	f.issues.SetDB(db)
	f.links.SetDB(db)
	f.reg = stubRegistry{byName: map[string]*entity.Entity{"issues": f.issues, "issue_links": f.links}}
	return f
}

// handler is a CrudHandler of ent wired as App wires one.
func (f *readerFixture) handler(ent *entity.Entity) *CrudHandler {
	return f.handlerOn(ent, f.db)
}

// handlerOn is handler reading through ex.
func (f *readerFixture) handlerOn(ent *entity.Entity, ex DBExecutor) *CrudHandler {
	ch := NewCrudHandler(ent, ex).WithJSONCase(CaseSnake)
	ch.Registry = f.reg
	ch.Hooks = f.hooks[ent.GetName()]
	ch.ChildHooks = func(name string) *hook.HookRegistry { return f.hooks[name] }
	return ch
}

func (f *readerFixture) exec(t testing.TB, stmt string) {
	t.Helper()
	if _, err := f.db.Exec(stmt); err != nil {
		t.Fatal(err)
	}
}

// seedTracker writes issues i1..i8 for tenant t1 and alice unless noted,
// links i1 -> i2..i7, i2 -> i1, i4 -> i2, and a deleted link i2 -> i8.
//
//	i1, i2, i8 open    visible
//	i3 closed          hidden by the Before hooks
//	i4 bob             hidden by the owner scope
//	i5 deleted         hidden by soft delete
//	i6 tenant t2       hidden by the tenant scope
//	i7 draft           hidden by ReadScope
func (f *readerFixture) seedTracker(t *testing.T) {
	t.Helper()
	f.exec(t, `INSERT INTO issues (id, owner, tenant_id, status, secret, deleted_at) VALUES
		('i1', 'alice', 't1', 'open', 's1', NULL),
		('i2', 'alice', 't1', 'open', 's2', NULL),
		('i3', 'alice', 't1', 'closed', 's3', NULL),
		('i4', 'bob', 't1', 'open', 's4', NULL),
		('i5', 'alice', 't1', 'open', 's5', '2026-01-01T00:00:00Z'),
		('i6', 'alice', 't2', 'open', 's6', NULL),
		('i7', 'alice', 't1', 'draft', 's7', NULL),
		('i8', 'alice', 't1', 'open', 's8', NULL)`)
	f.exec(t, `INSERT INTO issue_links (id, blocker_id, blocked_id, owner, tenant_id, deleted_at) VALUES
		('l12', 'i1', 'i2', 'alice', 't1', NULL),
		('l13', 'i1', 'i3', 'alice', 't1', NULL),
		('l14', 'i1', 'i4', 'alice', 't1', NULL),
		('l15', 'i1', 'i5', 'alice', 't1', NULL),
		('l16', 'i1', 'i6', 'alice', 't1', NULL),
		('l17', 'i1', 'i7', 'alice', 't1', NULL),
		('l21', 'i2', 'i1', 'alice', 't1', NULL),
		('l28', 'i2', 'i8', 'alice', 't1', '2026-01-01T00:00:00Z'),
		('l42', 'i4', 'i2', 'bob', 't1', NULL)`)
}

// scopedIssuesConfig turns on every row scope a GET applies: owner, tenant,
// soft delete and a ReadScope hiding drafts.
func scopedIssuesConfig() entity.EntityConfig {
	cfg := readerIssuesConfig()
	cfg.Scope = &entity.ScopeConfig{OwnerField: "owner", MultiTenant: true, SoftDelete: true}
	cfg.Exposure.ReadScope = &entity.ReadScopeConfig{
		Filter:       []entity.RowPredicate{{Field: "status", Op: "neq", Value: "draft"}},
		Unrestricted: "issues:all",
	}
	return cfg
}

// hideClosed registers BeforeList and BeforeGet hooks hiding closed issues.
func (f *readerFixture) hideClosed() {
	hide := func(_ context.Context, data any) error {
		switch p := data.(type) {
		case *hook.ListPayload:
			p.Where = append(p.Where, hook.WhereClause{SQL: "status <> $1", Args: []any{"closed"}})
		case *hook.GetPayload:
			p.Where = append(p.Where, hook.WhereClause{SQL: "status <> $1", Args: []any{"closed"}})
		}
		return nil
	}
	f.hooks["issues"].RegisterHook(hook.BeforeList, hide)
	f.hooks["issues"].RegisterHook(hook.BeforeGet, hide)
}

// aliceT1 is alice signed in to tenant t1.
func aliceT1() context.Context {
	return tenant.SetTenantID(ctxWithUser("alice"), "t1")
}

func withPermission(ctx context.Context, perm string) context.Context {
	p := access.NewRolePolicy()
	_ = p.Grant("member", access.Permission(perm))
	return access.WithRoles(access.WithPolicy(ctx, p), []string{"member"})
}

func joinedIDs(rows []map[string]any) string {
	return strings.Join(idsOf(rows), ",")
}
