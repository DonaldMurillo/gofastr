package analyzers_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/contracts"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

const ecImports = "import (\n\t\"fmt\"\n\t\"github.com/DonaldMurillo/gofastr/core/datexport\"\n)\nvar _ = fmt.Sprintf\nvar _ datexport.DataEraser\n"

// --- GOFASTR1415: erase-cover ---

func TestTokenTableBesideErasedSessions(t *testing.T) {
	tokSrc := "package vault\n" + ecImports +
		"type TokenStore struct{ db DB; table string }\n" +
		"func (s *TokenStore) ensure() {\n" +
		"\ts.db.Exec(fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (\n\t\tuser_id TEXT NOT NULL,\n\t\taccess_token TEXT NOT NULL\n\t)`, s.table))\n}\n"
	ds := fixture(t, map[string]string{
		"battery/vault/sessions.go": "package vault\n" + ecImports +
			"type SessionStore struct{ db DB; table string }\n" +
			"func (s *SessionStore) ensure() { s.db.Exec(fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (id TEXT PRIMARY KEY, user_id TEXT NOT NULL)`, s.table)) }\n",
		"battery/vault/tokens.go": tokSrc,
		"battery/vault/erase.go": "package vault\n" + ecImports +
			"type DB interface{ Exec(string, ...any) }\n" +
			"func wire(store any) {\n\tif ss, ok := store.(*SessionStore); ok {\n" +
			"\t\tdatexport.RegisterEraser(datexport.DataEraser{Name: \"sessions\", Table: ss.table, Column: \"user_id\"})\n" +
			"\t\tdatexport.Register(datexport.DataExporter{Name: \"sessions\", Table: ss.table})\n\t}\n}\n",
	})
	d := assertOne(t, ds, contracts.RuleEraseCover, "DataEraser", "DataExporter")
	if d.File != "battery/vault/tokens.go" || d.Line != lineOf(tokSrc, "CREATE TABLE") {
		t.Errorf("finding at %s, want battery/vault/tokens.go:%d", d.Location(), lineOf(tokSrc, "CREATE TABLE"))
	}
}

func TestRegisteredTokenTableIsQuiet(t *testing.T) {
	ds := fixture(t, map[string]string{
		"battery/vault/tokens.go": "package vault\n" + ecImports +
			"type DB interface{ Exec(string, ...any) }\ntype Config struct{ Table string }\ntype TokenStore struct{ db DB; table string }\n" +
			"func NewTokenStore(db DB, c Config) *TokenStore { t := c.Table; if t == \"\" { t = \"oauth_grants\" }; s := &TokenStore{db: db, table: t}; s.ensure(); return s }\n" +
			"func (s *TokenStore) ensure() { s.db.Exec(fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (user_id TEXT NOT NULL, access_token TEXT NOT NULL)`, s.table)) }\n",
		"battery/vault/erase.go": "package vault\n" + ecImports +
			"func init() { datexport.RegisterEraser(datexport.DataEraser{Name: \"oauth_grants\", Table: \"oauth_grants\", Column: \"user_id\"}) }\n" +
			"func wire(store any) { if ts, ok := store.(*TokenStore); ok { datexport.Register(datexport.DataExporter{Name: \"oauth_grants\", Table: ts.table}) } }\n",
	})
	assertNot(t, ds, contracts.RuleEraseCover, "both planes declared")
}

func TestErasedButNotExportedNamesExportPlane(t *testing.T) {
	ds := fixture1(t, "framework/ledger/ledger.go", "package ledger\n"+ecImports+
		"const ledgerTable = \"activity_ledger\"\n"+
		"func ensure(db interface{ Exec(string, ...any) }) { db.Exec(fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (id TEXT PRIMARY KEY, actor_id TEXT, diff TEXT)`, ledgerTable)) }\n"+
		"func init() { datexport.RegisterEraser(datexport.DataEraser{Name: \"ledger\", Table: ledgerTable, Column: \"actor_id\", Mode: datexport.EraseAnonymize}) }\n")
	d := assertOne(t, ds, contracts.RuleEraseCover, "DataExporter")
	if strings.Contains(d.Message, "DataEraser") {
		t.Errorf("only export plane missing: %s", d.Message)
	}
}

func TestPayloadTableThroughQuotingMethod(t *testing.T) {
	src := "package relay\n" + ecImports +
		"type Relay struct{ db interface{ Exec(string, ...any) }; table string }\n" +
		"func (r *Relay) qt() string { return quoteFolded(r.table) }\n" +
		"func quoteFolded(s string) string { return \"\\\"\" + s + \"\\\"\" }\n" +
		"func (r *Relay) ensure() {\n\tr.db.Exec(fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (\n\t\tid TEXT PRIMARY KEY,\n\t\ttype TEXT NOT NULL,\n\t\tpayload TEXT\n\t)`, r.qt()))\n}\n"
	d := assertOne(t, fixture1(t, "framework/relay/relay.go", src), contracts.RuleEraseCover)
	if d.Line != lineOf(src, "CREATE TABLE") {
		t.Fatalf("want line %d, got %v", lineOf(src, "CREATE TABLE"), d)
	}
	ds := fixture(t, map[string]string{
		"framework/relay/relay.go": src,
		"framework/relay/erase.go": "package relay\n" + ecImports +
			"func registerPlanes(table string) {\n\tdatexport.RegisterEraser(datexport.DataEraser{Name: \"relay\", Table: table, Column: \"user_id\"})\n\tdatexport.Register(datexport.DataExporter{Name: \"relay\", Table: table})\n}\n" +
			"func (r *Relay) wire() { registerPlanes(r.table) }\n",
	})
	assertNot(t, ds, contracts.RuleEraseCover, "helper binds r.table")
}

func TestSuffixedSiblingIsItsOwnTable(t *testing.T) {
	src := "package limit\n" + ecImports +
		"type Store struct{ db interface{ Exec(string, ...any) }; table string }\n" +
		"func (s *Store) ensure() {\n" +
		"\ts.db.Exec(fmt.Sprintf(\"CREATE TABLE IF NOT EXISTS %s (user_id TEXT PRIMARY KEY, until BIGINT)\", s.table))\n" +
		"\ts.db.Exec(fmt.Sprintf(\"CREATE TABLE IF NOT EXISTS %s (user_id TEXT NOT NULL, at BIGINT)\", s.table+\"_attempts\"))\n}\n" +
		"func (s *Store) wire() {\n\tdatexport.RegisterEraser(datexport.DataEraser{Name: \"limit\", Table: s.table, Column: \"user_id\"})\n\tdatexport.Register(datexport.DataExporter{Name: \"limit\", Table: s.table})\n}\n"
	d := assertOne(t, fixture1(t, "battery/limit/limit.go", src), contracts.RuleEraseCover, "_attempts")
	if d.Line != lineOf(src, "_attempts") {
		t.Fatalf("want _attempts line %d, got %v", lineOf(src, "_attempts"), d)
	}
}

func TestVirtualAndMultiStatementTables(t *testing.T) {
	src := "package find\n" + ecImports +
		"type Index struct{ db interface{ Exec(string, ...any) }; quoted string }\n" +
		"func (x *Index) ensure() {\n\tx.db.Exec(fmt.Sprintf(`CREATE VIRTUAL TABLE IF NOT EXISTS %s USING fts5(id UNINDEXED, fields UNINDEXED, text, tokenize='porter')`, x.quoted))\n}\n" +
		"const schema = `\nCREATE TABLE IF NOT EXISTS notes (\n    id INTEGER PRIMARY KEY,\n    owner TEXT NOT NULL\n);\n\nCREATE TABLE IF NOT EXISTS replies (\n    id INTEGER PRIMARY KEY,\n    body TEXT NOT NULL\n);\n`\n"
	hs := assertCount(t, fixture1(t, "battery/find/find.go", src), contracts.RuleEraseCover, 3)
	want := []int{lineOf(src, "CREATE VIRTUAL"), lineOf(src, "notes"), lineOf(src, "replies")}
	if !slices.Equal(diagLines(hs), want) {
		t.Fatalf("want lines %v, got %v", want, diagLines(hs))
	}
}

func TestEraseCoverSilentPostures(t *testing.T) {
	ds := fixture(t, map[string]string{
		"framework/lease/lease.go": "package lease\n" + ecImports +
			"func ensure(db interface{ Exec(string, ...any) }) {\n" +
			"\tdb.Exec(\"CREATE TABLE IF NOT EXISTS cron_ticks (lease_key BIGINT PRIMARY KEY, last_tick TIMESTAMP)\")\n" +
			"\tdb.Exec(\"CREATE TABLE IF NOT EXISTS occurrences (id TEXT PRIMARY KEY, claim_owner TEXT NOT NULL, owner_count INTEGER)\")\n}\n",
		"framework/gen/gen.go": "package gen\n" + ecImports +
			"func ddl(table, idCol, emailCol string) string { return fmt.Sprintf(\"CREATE TABLE IF NOT EXISTS %s (%s TEXT PRIMARY KEY, %s TEXT UNIQUE NOT NULL)\", table, idCol, emailCol) }\n",
		"framework/docs/docs.go":  "package docs\nconst example = \"db.Exec(fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (user_id TEXT)`, s.table))\"\nconst prose = \"A CREATE TABLE in core/ that names a column (user_id, payload) is checked.\"\n",
		"internal/store/store.go": "package store\nfunc ensure(db interface{ Exec(string, ...any) }) { db.Exec(\"CREATE TABLE IF NOT EXISTS notes (id TEXT PRIMARY KEY, user_id TEXT NOT NULL)\") }\n",
		"core/cachebox/cache.go":  "package cachebox\nfunc ensure(db interface{ Exec(string, ...any) }) {\n\t//gofastr:allow(GOFASTR1415) rows expire within sixty seconds and hold only a hash\n\tdb.Exec(\"CREATE TABLE IF NOT EXISTS replay (key TEXT PRIMARY KEY, body BLOB, expires_at BIGINT)\")\n}\n",
	})
	assertNot(t, ds, contracts.RuleEraseCover, "silent postures")
}

func TestCoverageFromAnotherPackageDoesNotCount(t *testing.T) {
	ds := fixture(t, map[string]string{
		"core/tasks/store.go": "package tasks\nfunc ensure(db interface{ Exec(string, ...any) }) { db.Exec(\"CREATE TABLE IF NOT EXISTS agent_tasks (id TEXT PRIMARY KEY, owner TEXT NOT NULL, task_json TEXT NOT NULL)\") }\n",
		"framework/mount.go": "package framework\n" + ecImports +
			"func init() {\n\tdatexport.RegisterEraser(datexport.DataEraser{Name: \"agent_tasks\", Table: \"agent_tasks\", Column: \"owner\"})\n\tdatexport.Register(datexport.DataExporter{Name: \"agent_tasks\", Table: \"agent_tasks\"})\n}\n",
	})
	if d := assertOne(t, ds, contracts.RuleEraseCover); d.File != "core/tasks/store.go" {
		t.Fatalf("want core/tasks/store.go, got %v", d)
	}
}

func TestWrongLiteralDoesNotCover(t *testing.T) {
	ds := fixture1(t, "battery/notes/notes.go", "package notes\n"+ecImports+
		"const notesTable = \"user_notes\"\n"+
		"const ddl = `CREATE TABLE IF NOT EXISTS ` + notesTable + ` (id TEXT PRIMARY KEY, user_id TEXT NOT NULL)`\n"+
		"func init() {\n\tdatexport.RegisterEraser(datexport.DataEraser{Name: \"notes\", Table: \"notes\", Column: \"user_id\"})\n\tdatexport.Register(datexport.DataExporter{Name: \"notes\", Table: notesTable})\n}\n")
	d := assertOne(t, ds, contracts.RuleEraseCover, "DataEraser")
	if strings.Contains(d.Message, "no datexport.DataExporter") {
		t.Fatalf("want only eraser plane missing, got %v", d)
	}
}

func TestFieldAssignedTableCovers(t *testing.T) {
	ds := fixture1(t, "battery/notes/notes.go", "package notes\n"+ecImports+
		"const notesTable = \"notes\"\n"+
		"func ensure(db interface{ Exec(string, ...any) }) { db.Exec(\"CREATE TABLE IF NOT EXISTS notes (id TEXT PRIMARY KEY, user_id TEXT NOT NULL)\") }\n"+
		"func init() {\n\tvar e datexport.DataEraser; e.Name = \"notes\"; e.Table = notesTable; datexport.RegisterEraser(e)\n\tx := &datexport.DataExporter{Name: \"notes\"}; x.Table = notesTable; datexport.Register(*x)\n}\n")
	assertNot(t, ds, contracts.RuleEraseCover, "field-assigned planes")
}

func TestForeignClosureParamIsNotTheStore(t *testing.T) {
	ds := fixture1(t, "battery/vault/t.go", "package vault\nimport \"example.com/app/other\"\n"+ecImports+
		"type Store struct{ db interface{ Exec(string, ...any) }; table string }\n"+
		"func WithAudit(run func(func(*other.Audit))) func(*Store) { return func(s *Store) { run(func(s *other.Audit) { s.table = \"sessions\" }) } }\n"+
		"func (s *Store) ensure() { s.db.Exec(fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (id TEXT NOT NULL, user_id TEXT NOT NULL)`, s.table)) }\n"+
		"func init() { datexport.RegisterEraser(datexport.DataEraser{Name: \"sessions\", Table: \"sessions\", Column: \"user_id\"}); datexport.Register(datexport.DataExporter{Name: \"sessions\", Table: \"sessions\"}) }\n")
	assertHas(t, ds, contracts.RuleEraseCover)
}

func TestEraseCoverWiderColumns(t *testing.T) {
	ds := fixture1(t, "core/wide/wide.go", "package wide\nfunc ensure(db interface{ Exec(string, ...any) }) {\n"+
		"\tdb.Exec(\"CREATE TABLE IF NOT EXISTS a (id TEXT PRIMARY KEY, uid TEXT)\")\n"+
		"\tdb.Exec(\"CREATE TABLE IF NOT EXISTS b (id TEXT PRIMARY KEY, member_id TEXT)\")\n"+
		"\tdb.Exec(\"CREATE TABLE IF NOT EXISTS c (id TEXT PRIMARY KEY, data BLOB)\")\n"+
		"\tdb.Exec(\"CREATE TABLE IF NOT EXISTS d (id TEXT PRIMARY KEY, content TEXT)\")\n"+
		"\tdb.Exec(`CREATE TABLE IF NOT EXISTS e (id TEXT PRIMARY KEY, -- the key, as issued\n owner_id TEXT)`)\n"+
		"\tdb.Exec(`CREATE TABLE IF NOT EXISTS f (id TEXT PRIMARY KEY, /* the key */ owner_id TEXT)`)\n"+
		"\tdb.Exec(`CREATE TABLE IF NOT EXISTS g (id TEXT PRIMARY KEY, \"note--1\" TEXT, owner_id TEXT)`)\n"+
		"\tdb.Exec(`CREATE TABLE IF NOT EXISTS h (id TEXT PRIMARY KEY, \"user's\" TEXT, owner_id TEXT)`)\n"+
		"\tdb.Exec(`CREATE TABLE IF NOT EXISTS i (id TEXT PRIMARY KEY, \"a\"\"b,--c\" TEXT, owner_id TEXT)`)\n}\n")
	assertCount(t, ds, contracts.RuleEraseCover, 9)
}

func TestAlterAddColumnIsSeen(t *testing.T) {
	src := "package widgets\n" + ecImports +
		"func migrate(db interface{ Exec(string, ...any) }) {\n" +
		"\tdb.Exec(\"CREATE TABLE IF NOT EXISTS widgets (id TEXT PRIMARY KEY)\")\n" +
		"\tdb.Exec(\"ALTER TABLE widgets ADD COLUMN IF NOT EXISTS owner_id TEXT\")\n" +
		"\tdb.Exec(\"ALTER TABLE widgets ADD COLUMN color TEXT\")\n" +
		"\tdb.Exec(\"ALTER TABLE gadgets ADD COLUMN payload TEXT, ADD COLUMN size INT\")\n" +
		"\tdb.Exec(\"CREATE TABLE IF NOT EXISTS gizmos (id TEXT PRIMARY KEY, user_id TEXT)\")\n" +
		"\tdb.Exec(\"ALTER TABLE gizmos ADD COLUMN email TEXT\")\n}\n" +
		"func init() {\n\tdatexport.RegisterEraser(datexport.DataEraser{Name: \"gadgets\", Table: \"gadgets\", Column: \"id\"})\n\tdatexport.Register(datexport.DataExporter{Name: \"gadgets\", Table: \"gadgets\"})\n}\n"
	hs := assertCount(t, fixture1(t, "framework/widgets/widgets.go", src), contracts.RuleEraseCover, 2)
	if hs[0].Line != lineOf(src, "owner_id") || !strings.Contains(hs[0].Message, "owner_id") || hs[1].Line != lineOf(src, "gizmos") {
		t.Fatalf("unexpected findings: %v", hs)
	}
}

const ecRenamedQueue = "package jobq\n" + ecImports +
	"type Queue struct{ db interface{ Exec(string, ...any) }; table string }\n" +
	"type Option func(*Queue)\n" +
	"func WithTable(name string) Option { return func(q *Queue) { q.table = name } }\n" +
	"func New(db interface{ Exec(string, ...any) }, opts ...Option) *Queue {\n" +
	"\tq := &Queue{db: db, table: \"jobs\"}\n\tfor _, o := range opts { o(q) }\n" +
	"\tq.db.Exec(fmt.Sprintf(\"CREATE TABLE IF NOT EXISTS %s (id TEXT PRIMARY KEY, user_id TEXT, payload TEXT)\", q.qt()))\n\tNEWCALL\n\treturn q\n}\n" +
	"func (q *Queue) qt() string { return quoteFolded(q.table) }\nfunc quoteFolded(s string) string { return \"\\\"\" + s + \"\\\"\" }\n"

const ecLiteralRegistration = "package jobq\n" + ecImports +
	"func init() {\n\tdatexport.Register(datexport.DataExporter{Name: \"jobs\", Table: \"jobs\"})\n\tdatexport.RegisterEraser(datexport.DataEraser{Name: \"jobs\", Table: \"jobs\", Column: \"user_id\"})\n}\n"

func TestRenamedTableNeedsItsOwnRegistration(t *testing.T) {
	qSrc := strings.Replace(ecRenamedQueue, "NEWCALL", "", 1)
	d := assertOne(t, fixture(t, map[string]string{"battery/jobq/queue.go": qSrc, "battery/jobq/export.go": ecLiteralRegistration}),
		contracts.RuleEraseCover, "DataEraser", "DataExporter")
	if d.File != "battery/jobq/queue.go" || d.Line != lineOf(qSrc, "CREATE TABLE") {
		t.Fatalf("want queue.go:%d, got %v", lineOf(qSrc, "CREATE TABLE"), d)
	}
	ds := fixture(t, map[string]string{
		"battery/jobq/queue.go": strings.Replace(ecRenamedQueue, "NEWCALL", "registerJobs(q.table)", 1),
		"battery/jobq/export.go": "package jobq\n" + ecImports +
			"func init() { registerJobs(\"jobs\") }\nfunc registerJobs(table string) {\n\tdatexport.Register(datexport.DataExporter{Name: \"jobs\", Table: table})\n\tdatexport.RegisterEraser(datexport.DataEraser{Name: \"jobs\", Table: table, Column: \"user_id\"})\n}\n",
	})
	assertNot(t, ds, contracts.RuleEraseCover, "constructor registers q.table")
}

func TestRenamedTableErasedOnlyUnderDefault(t *testing.T) {
	ds := fixture(t, map[string]string{
		"battery/jobq/queue.go": strings.Replace(ecRenamedQueue, "NEWCALL", `datexport.Register(datexport.DataExporter{Name: "jobs", Table: q.table})`, 1),
		"battery/jobq/export.go": "package jobq\n" + ecImports +
			"func init() { datexport.RegisterEraser(datexport.DataEraser{Name: \"jobs\", Table: \"jobs\", Column: \"user_id\"}) }\n",
	})
	d := assertOne(t, ds, contracts.RuleEraseCover, "DataEraser")
	if strings.Contains(d.Message, "DataExporter (") {
		t.Fatalf("want only eraser missing, got %v", d)
	}
}

func TestLiteralOnlyFieldKeepsLiteralCoverage(t *testing.T) {
	ds := fixture(t, map[string]string{
		"battery/jobq/queue.go": strings.NewReplacer(
			"NEWCALL", "",
			`func WithTable(name string) Option { return func(q *Queue) { q.table = name } }`,
			`func WithLegacyTable() Option { return func(q *Queue) { q.table = "jobs" } }`,
		).Replace(ecRenamedQueue),
		"battery/jobq/export.go": ecLiteralRegistration,
	})
	assertNot(t, ds, contracts.RuleEraseCover, "literal-only field")
}

func TestTableSetStructCoversTheConfiguredField(t *testing.T) {
	store := "package vault\n" + ecImports +
		"type DB interface{ Exec(string, ...any) }\ntype SessionStore struct{ db DB; table string }\n" +
		"func NewSessionStore(db DB, table string) *SessionStore { s := &SessionStore{db: db, table: table}; s.db.Exec(fmt.Sprintf(\"CREATE TABLE IF NOT EXISTS %s (id TEXT PRIMARY KEY, user_id TEXT NOT NULL)\", quoteFolded(s.table))); return s }\n" +
		"func quoteFolded(s string) string { return \"\\\"\" + s + \"\\\"\" }\n"
	planes := "package vault\n" + ecImports +
		"type tableSet struct{ sessions string }\nfunc canonical() tableSet { return tableSet{sessions: \"sessions\"} }\n" +
		"func configured(store any) tableSet { var t tableSet; if ss, ok := store.(*SessionStore); ok { t.sessions = ss.table }; return t }\n" +
		"func init() { register(canonical()) }\nfunc wire(store any) { register(configured(store)) }\n" +
		"func register(t tableSet) { for _, e := range []struct{ name, table string }{\"sessions\", t.sessions} { if e.table != \"\" { datexport.RegisterEraser(datexport.DataEraser{Name: e.name, Table: e.table, Column: \"user_id\"}); datexport.Register(datexport.DataExporter{Name: e.name, Table: e.table}) } } }\n"
	planes = strings.Replace(planes, `{"sessions", t.sessions}`, `{{"sessions", t.sessions}}`, 1)
	assertNot(t, fixture(t, map[string]string{"battery/vault/store.go": store, "battery/vault/planes.go": planes}),
		contracts.RuleEraseCover, "tableSet reaches ss.table")
	assertOne(t, fixture(t, map[string]string{
		"battery/vault/store.go":  store,
		"battery/vault/planes.go": strings.Replace(planes, "t.sessions = ss.table", "_ = ss", 1),
	}), contracts.RuleEraseCover)
}

// --- GOFASTR1414: dialect-drift ---

func TestDialectDriftMissingPredicateIsReported(t *testing.T) {
	ds := fixture1(t, "delivery.go", "package outbox\nimport (\"context\"; \"database/sql\")\n"+
		"func (o *Outbox) claimDeliveriesPostgres(ctx context.Context, db *sql.DB) error {\n\tq := `SELECT d.row_id, d.consumer FROM deliveries d WHERE d.status = 'pending' AND (d.claimed_until IS NULL OR d.claimed_until <= $2) AND (d.next_attempt_at IS NULL OR d.next_attempt_at <= $2) ORDER BY d.created_at LIMIT $3`\n\t_, err := db.Query(q); return err\n}\n"+
		"func (o *Outbox) claimDeliveriesSQLite(ctx context.Context, db *sql.DB) error {\n\tpick := `SELECT d.row_id, d.consumer FROM deliveries d WHERE d.status = 'pending' AND (d.claimed_until IS NULL OR d.claimed_until <= ?) ORDER BY d.created_at LIMIT ?`\n\t_, err := db.Query(pick); return err\n}\n")
	assertOne(t, ds, contracts.RuleDialectDrift, "next_attempt_at", "claimDeliveriesSQLite")
}

func TestDialectDriftEquivalentTwinsAreQuiet(t *testing.T) {
	ds := fixture1(t, "sql.go", "package webhook\nimport (\"context\"; \"database/sql\"; \"strings\")\n"+
		"func (s *SQLStore) claimPostgres(ctx context.Context, db *sql.DB) error {\n\tq := `UPDATE deliveries SET attempts = attempts + 1 WHERE id IN (SELECT id FROM deliveries WHERE status = $2 AND next_attempt_at <= $3 ORDER BY next_attempt_at LIMIT 5 FOR UPDATE SKIP LOCKED) RETURNING id`\n\t_, err := db.Query(q); return err\n}\n"+
		"func (s *SQLStore) claimSqlite(ctx context.Context, tx *sql.Tx) error {\n\tselQ := `SELECT id FROM deliveries WHERE status = ? AND next_attempt_at <= ? ORDER BY next_attempt_at LIMIT 5`\n\tif _, err := tx.Query(selQ); err != nil { return err }\n\tph := []string{\"?\", \"?\"}\n\tupdQ := `UPDATE deliveries SET attempts = attempts + 1 WHERE id IN (` + strings.Join(ph, \",\") + `)`\n\t_, err := tx.Exec(updQ); return err\n}\n")
	assertNot(t, ds, contracts.RuleDialectDrift, "equivalent twins")
}

func TestDialectDriftBranchArmsAreCompared(t *testing.T) {
	ds := fixture1(t, "branch.go", "package store\nimport (\"database/sql\"; \"fmt\")\ntype Store struct{ dialect string }\n"+
		"func (s *Store) settle(db *sql.DB, id string) error {\n\tif s.dialect == \"postgres\" { _, err := db.Exec(fmt.Sprintf(`UPDATE deliveries SET status = 'done' WHERE id = $1 AND (attempts < 5 OR attempts IS NULL)`), id); return err }\n\t_, err := db.Exec(`UPDATE deliveries SET status = 'done' WHERE id = ?`, id); return err\n}\n"+
		"func (s *Store) subUpsert(db *sql.DB) error {\n\tif s.dialect == \"postgres\" { _, err := db.Exec(`INSERT INTO subs (id, url) VALUES ($1, $2) ON CONFLICT (id) DO UPDATE SET url = EXCLUDED.url`); return err }\n\t_, err := db.Exec(`INSERT INTO subs (id, url) VALUES (?, ?) ON CONFLICT (id) DO UPDATE SET url = excluded.url`); return err\n}\n")
	assertOne(t, ds, contracts.RuleDialectDrift, "attempts")
}

func TestDialectDriftBranchLabelsFollowTheCondition(t *testing.T) {
	const rich = "`UPDATE deliveries SET status = 'done' WHERE id = ? AND attempts < 5`"
	const poor = "`UPDATE deliveries SET status = 'done' WHERE id = ?`"
	head := "package store\nimport \"database/sql\"\ntype Store struct{ dialect string }\nfunc (s *Store) settle(db *sql.DB, id string) error {\n"
	for name, tc := range map[string]struct{ body, want string }{
		"sqlite then, return":     {"\tif s.dialect == \"sqlite\" { _, err := db.Exec(" + rich + ", id); return err }\n\t_, err := db.Exec(" + poor + ", id); return err\n}\n", "dialect branch's other arm's WHERE lacks the predicate its SQLite twin dialect branch enforces"},
		"not postgres then, else": {"\tvar err error\n\tif s.dialect != \"postgres\" { _, err = db.Exec(" + rich + ", id) } else { _, err = db.Exec(" + poor + ", id) }\n\treturn err\n}\n", "dialect branch's other arm's WHERE lacks the predicate its SQLite twin dialect branch enforces"},
		"sqlite then, rich else":  {"\tvar err error\n\tif s.dialect == \"sqlite\" { _, err = db.Exec(" + poor + ", id) } else { _, err = db.Exec(" + rich + ", id) }\n\treturn err\n}\n", "dialect branch's WHERE lacks the predicate its Postgres twin dialect branch's other arm enforces"},
		"not sqlite then, else":   {"\tvar err error\n\tif s.dialect != \"sqlite\" { _, err = db.Exec(" + poor + ", id) } else { _, err = db.Exec(" + rich + ", id) }\n\treturn err\n}\n", "dialect branch's WHERE lacks the predicate its SQLite twin dialect branch's other arm enforces"},
		"postgres then, return":   {"\tif s.dialect == \"postgres\" { _, err := db.Exec(" + rich + ", id); return err }\n\t_, err := db.Exec(" + poor + ", id); return err\n}\n", "dialect branch's other arm's WHERE lacks the predicate its Postgres twin dialect branch enforces"},
	} {
		t.Run(name, func(t *testing.T) {
			assertOne(t, fixture1(t, "branch.go", head+tc.body), contracts.RuleDialectDrift, tc.want)
		})
	}
	t.Run("two branches of opposite sense are not paired with each other", func(t *testing.T) {
		ds := fixture1(t, "branch.go", head+"\tif s.dialect == \"postgres\" { _, err := db.Exec("+rich+", id); return err }\n\t_, err := db.Exec("+rich+", id); return err\n}\n"+
			"func (s *Store) reopen(db *sql.DB, id string) error {\n\tif s.dialect == \"sqlite\" { _, err := db.Exec("+poor+", id); return err }\n\t_, err := db.Exec("+poor+", id); return err\n}\n")
		assertNot(t, ds, contracts.RuleDialectDrift, "each branch agrees with its own other arm")
	})
}

func TestDialectDriftSwitchCasesAreCompared(t *testing.T) {
	ds := fixture1(t, "switch.go", "package migrate\nimport \"database/sql\"\ntype Dialect int\nconst (DialectSQLite Dialect = iota; DialectPostgres)\n"+
		"func prune(db *sql.DB, d Dialect, cutoff string) error {\n\tswitch d {\n\tcase DialectPostgres: _, err := db.Exec(`DELETE FROM occurrences WHERE schedule_id = $1 AND status = 'skipped' AND created_at < $2`, \"s\", cutoff); return err\n\tcase DialectSQLite: _, err := db.Exec(`DELETE FROM occurrences WHERE schedule_id = ? AND created_at < ?`, \"s\", cutoff); return err\n\t}\n\treturn nil\n}\n")
	assertOne(t, ds, contracts.RuleDialectDrift, "status = 'skipped'")
	quoted := fixture1(t, "sweep.go", "package schedule\nimport \"database/sql\"\n"+
		"func prune(db *sql.DB, d Dialect) error {\n\tswitch d {\n\tcase DialectPostgres: _, err := db.Exec(`DELETE FROM occurrences WHERE created_at < $1 AND \"sold and shipped\" = $2`); return err\n\tcase DialectSQLite: _, err := db.Exec(`DELETE FROM occurrences WHERE created_at < ?`); return err\n\t}\n\treturn nil\n}\n")
	assertOne(t, quoted, contracts.RuleDialectDrift, "sold and shipped")
}

func TestDialectDriftSwitchIsComparedOnlyWithItsOwnArms(t *testing.T) {
	ds := fixture1(t, "switch.go", "package migrate\nimport \"database/sql\"\ntype Dialect int\nconst (DialectSQLite Dialect = iota; DialectPostgres)\n"+
		"func prune(db *sql.DB, d Dialect, cutoff string) error {\n\tswitch d {\n\tcase DialectPostgres: _, err := db.Exec(`DELETE FROM occurrences WHERE schedule_id = $1 AND status = 'skipped'`, \"s\"); return err\n\tcase DialectSQLite: _, err := db.Exec(`DELETE FROM occurrences WHERE schedule_id = ? AND status = 'skipped'`, \"s\"); return err\n\t}\n\treturn nil\n}\n"+
		"func drop(db *sql.DB, d Dialect, id string) error {\n\tswitch d {\n\tcase DialectPostgres: _, err := db.Exec(`DELETE FROM occurrences WHERE id = $1`, id); return err\n\tcase DialectSQLite: _, err := db.Exec(`DELETE FROM occurrences WHERE id = ?`, id); return err\n\t}\n\treturn nil\n}\n")
	assertNot(t, ds, contracts.RuleDialectDrift, "each switch agrees with its own arms")
}

func TestDialectDriftDifferentCatalogsAreQuiet(t *testing.T) {
	ds := fixture(t, map[string]string{
		"bulk.go": "package migrate\nimport (\"context\"; \"database/sql\")\n" +
			"func tableExistsBulkPostgres(ctx context.Context, db *sql.DB) error { _, err := db.Query(\"SELECT tablename FROM pg_tables WHERE schemaname = current_schema() AND lower(tablename) IN ($1)\"); return err }\n" +
			"func tableExistsBulkSQLite(ctx context.Context, db *sql.DB) error { _, err := db.Query(\"SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?\"); return err }\n",
		"export.go": "package export\nimport \"database/sql\"\n" +
			"func tableExists(db *sql.DB, dialect, table string) error {\n\tif dialect == \"postgres\" { var ok bool; return db.QueryRow(\"SELECT EXISTS (SELECT 1 FROM information_schema.tables WHERE table_name = $1)\", table).Scan(&ok) }\n\tvar name string; return db.QueryRow(\"SELECT name FROM sqlite_master WHERE type = 'table' AND name = $1\", table).Scan(&name)\n}\n",
	})
	assertNot(t, ds, contracts.RuleDialectDrift, "different system catalogs")
}

func TestDialectDriftSameTableSubsetIsCompared(t *testing.T) {
	ds := fixture1(t, "delivery.go", "package outbox\nimport (\"database/sql\"; \"fmt\")\n"+
		"func claimPostgres(db *sql.DB) error { q := fmt.Sprintf(`UPDATE %s SET claimed_until = $1, attempts = attempts + 1 WHERE id IN (SELECT id FROM %s WHERE status = 'pending' AND (claimed_until IS NULL OR claimed_until <= $2) AND (next_attempt_at IS NULL OR next_attempt_at <= $2) LIMIT $3)`, \"deliveries\", \"deliveries\"); _, err := db.Query(q); return err }\n"+
		"func claimSqlite(db *sql.DB) error { pick := fmt.Sprintf(`SELECT id FROM %s WHERE status = 'pending' AND (claimed_until IS NULL OR claimed_until <= ?) LIMIT ?`, \"deliveries\"); _, err := db.Query(pick); return err }\n")
	assertOne(t, ds, contracts.RuleDialectDrift, "next_attempt_at")
}

func TestDialectDriftSkipsLeadingProse(t *testing.T) {
	ds := fixture1(t, "claim.go", "package jobs\nimport \"database/sql\"\n"+
		"func claimJobsPostgres(db *sql.DB) error { what := \"claim with postgres: select the oldest free row\"; _, err := db.Query(\"SELECT id FROM jobs WHERE status = 'pending' AND (next_at IS NULL OR next_at <= $1)\", what); return err }\n"+
		"func claimJobsSQLite(db *sql.DB) error { what := \"claim with sqlite: delete from jobs runs on ack\"; _, err := db.Query(\"SELECT id FROM jobs WHERE status = 'pending'\", what); return err }\n")
	assertOne(t, ds, contracts.RuleDialectDrift, "next_at")
}

func TestDialectDriftSQLite3NamesPair(t *testing.T) {
	ds := fixture1(t, "claim.go", "package jobs\nconst claimJobsPostgreSQL = \"SELECT id FROM jobs WHERE status = 'pending' AND (next_at IS NULL OR next_at <= $1)\"\nconst claimJobsSQLite3 = \"SELECT id FROM jobs WHERE status = 'pending'\"\n")
	assertOne(t, ds, contracts.RuleDialectDrift, "claimJobsSQLite3")
}

func TestDialectDriftNegatedBranchAndSQLiteOnlyPredicate(t *testing.T) {
	ds := fixture1(t, "branch.go", "package store\nimport \"database/sql\"\ntype Store struct{ dialect string }\n"+
		"func (s *Store) settle(db *sql.DB, id string) error {\n\tif s.dialect != \"postgres\" { _, err := db.Exec(`UPDATE deliveries SET status = 'done' WHERE id = ? AND attempts < 5`, id); return err } else { _, err := db.Exec(`UPDATE deliveries SET status = 'done' WHERE id = $1`, id); return err }\n}\n")
	if d := assertOne(t, ds, contracts.RuleDialectDrift, "attempts < 5"); d.Line != 5 {
		t.Errorf("negated branch reported on line %d, want 5", d.Line)
	}
	ds = fixture1(t, "claim.go", "package jobs\nconst claimJobsPostgres = \"SELECT id FROM jobs WHERE status = 'pending'\"\nconst claimJobsSQLite = \"SELECT id FROM jobs WHERE status = 'pending' AND (next_at IS NULL OR next_at <= ?)\"\n")
	if d := assertOne(t, ds, contracts.RuleDialectDrift, "claimJobsPostgres's WHERE", "its SQLite twin claimJobsSQLite"); d.Line != 2 {
		t.Errorf("the Postgres side is the one missing the predicate, reported line %d", d.Line)
	}
}

func TestDialectDriftAliasedUpdate(t *testing.T) {
	for name, pair := range map[string][2]string{
		"as alias":   {"deliveries AS p", "deliveries AS p"},
		"bare alias": {"deliveries p", "deliveries p"},
		"only":       {"ONLY deliveries", "deliveries"},
	} {
		t.Run(name, func(t *testing.T) {
			ds := fixture1(t, "delivery.go", "package outbox\nimport \"database/sql\"\n"+
				"func (o *Outbox) settlePostgres(db *sql.DB) error { _, err := db.Exec(`UPDATE "+pair[0]+" SET status = 'claimed' WHERE status = 'pending' AND lease_until <= $1`); return err }\n"+
				"func (o *Outbox) settleSQLite(db *sql.DB) error { _, err := db.Exec(`UPDATE "+pair[1]+" SET status = 'claimed' WHERE status = 'pending'`); return err }\n")
			assertOne(t, ds, contracts.RuleDialectDrift, "lease_until")
		})
	}
}

// --- GOFASTR1409: unfenced-claim ---

func TestUnfencedReleaseIsReported(t *testing.T) {
	src := "package queue\nimport \"database/sql\"\n" +
		"func (q *DBQueue) Ack(db *sql.DB, table, id, token string) error { _, err := db.Exec(`DELETE FROM %s WHERE id = $1 AND status='claimed' AND claim_token = $2`, table, id, token); return err }\n" +
		"func (q *DBQueue) release(db *sql.DB, table, id, now string) error {\n\t_, err := db.Exec(`UPDATE %s SET status='pending', attempts = CASE WHEN attempts > 0 THEN attempts - 1 ELSE 0 END, scheduled_at = $1 WHERE id = $2`, table, now, id)\n\treturn err\n}\n"
	d := assertHas(t, fixture1(t, "dbq.go", src), contracts.RuleUnfencedClaim)
	if d.Line != lineOf(src, "UPDATE %s") {
		t.Errorf("line %d, want %d", d.Line, lineOf(src, "UPDATE %s"))
	}
}

func TestFencedReleaseIsQuiet(t *testing.T) {
	ds := fixture1(t, "dbq.go", "package queue\nimport \"database/sql\"\n"+
		"func (q *DBQueue) Ack(db *sql.DB, table, id, token string) error { _, err := db.Exec(`DELETE FROM %s WHERE id = $1 AND status='claimed' AND claim_token = $2`, table, id, token); return err }\n"+
		"func (q *DBQueue) release(db *sql.DB, table, id, token, now string) error { _, err := db.Exec(`UPDATE %s SET status='pending', attempts = CASE WHEN attempts > 0 THEN attempts - 1 ELSE 0 END, scheduled_at = $1 WHERE id = $2 AND claim_token = $3`, table, now, id, token); return err }\n")
	assertNot(t, ds, contracts.RuleUnfencedClaim, "fenced release")
}

func TestUnfencedClaimFiresOnUnrelatedSites(t *testing.T) {
	src := "package shard\nimport \"database/sql\"\n" +
		"func complete(db *sql.DB, shard, id, tok string) error { _, err := db.Exec(\"DELETE FROM %s WHERE id = $1 AND status='claimed' AND lease_token = $2\", shard, id, tok); return err }\n" +
		"func heartbeat(db *sql.DB, shard, id, at string) error {\n\t_, err := db.Exec(\"UPDATE %s SET touched_at = $1 WHERE id = $2 AND status='claimed'\", shard, at, id)\n\treturn err\n}\n"
	d := assertHas(t, fixture1(t, "shards.go", src), contracts.RuleUnfencedClaim)
	if d.Line != lineOf(src, "UPDATE %s") {
		t.Errorf("line %d, want %d", d.Line, lineOf(src, "UPDATE %s"))
	}
}

func TestUnfencedClaimFencedPosturesAreQuiet(t *testing.T) {
	ds := fixture1(t, "postures.go", "package pool\nimport \"database/sql\"\n"+
		"func ack(db *sql.DB, t, id, tok string) { db.Exec(\"DELETE FROM %s WHERE id = $1 AND status='claimed' AND owner_token = $2\", t, id, tok) }\n"+
		"func claim(db *sql.DB, t, id, at, tok string) { db.Exec(\"UPDATE %s SET status='claimed', claimed_at=$1, owner_token=$2, attempts = attempts + 1 WHERE id = $3\", t, at, tok, id) }\n"+
		"func sweep(db *sql.DB, t, id, cutoff string) { db.Exec(\"UPDATE %s SET status='failed' WHERE id=$1 AND status='claimed' AND claimed_at IS NOT NULL AND claimed_at <= $2 AND attempts >= max_attempts\", t, id, cutoff) }\n"+
		"func replay(db *sql.DB, t, id, now string) { db.Exec(\"UPDATE %s SET status='pending', attempts=0, scheduled_at=$1 WHERE id=$2 AND status='failed'\", t, now, id) }\n"+
		"func nack(db *sql.DB, t, id, tok string) { db.Exec(\"UPDATE %s SET status='pending' WHERE id = $1 AND owner_token = $2\", t, id, tok) }\n")
	assertNot(t, ds, contracts.RuleUnfencedClaim, "four fenced postures")
}

func TestUnfencedClaimNeedsAFencedSibling(t *testing.T) {
	ds := fixture1(t, "lease.go", "package outbox\nimport \"database/sql\"\nfunc settle(db *sql.DB, t, rowID, consumer string, n int) { db.Exec(`UPDATE %s SET status='pending', attempts=$1, next_attempt_at=now() WHERE row_id=$2 AND consumer=$3 AND status='pending'`, t, n, rowID, consumer) }\n")
	assertNot(t, ds, contracts.RuleUnfencedClaim, "no fenced sibling")
}

func TestUnfencedClaimIgnoresPlainWrites(t *testing.T) {
	ds := fixture1(t, "plain.go", "package queue\nimport \"database/sql\"\n"+
		"func ack(db *sql.DB, t, id, tok string) { db.Exec(\"DELETE FROM %s WHERE id = $1 AND status='claimed' AND claim_token = $2\", t, id, tok) }\n"+
		"func rename(db *sql.DB, t, id, name string) { db.Exec(\"UPDATE %s SET display_name = $1 WHERE id = $2\", t, name, id) }\n")
	assertNot(t, ds, contracts.RuleUnfencedClaim, "plain write")
}

func TestUnfencedClaimNotNullIsNoFence(t *testing.T) {
	ds := fixture(t, map[string]string{
		"dbq.go":        "package queue\nvar qs = []string{\"DELETE FROM jobs WHERE id = $1 AND claim_token = $2\", \"UPDATE jobs SET status='pending', claimed_at = NULL WHERE id = $1 AND claim_token IS NOT NULL\"}\n",
		"other/lone.go": "package other\nconst release = \"UPDATE jobs SET status='pending', claimed_at = NULL WHERE id = $1 AND claim_token IS NOT NULL\"\n",
	})
	if d := assertOne(t, ds, contracts.RuleUnfencedClaim); d.File != "dbq.go" {
		t.Fatalf("want dbq.go, got %v", d)
	}
}

func TestUnfencedClaimArmsPerPackage(t *testing.T) {
	ds := fixture(t, map[string]string{
		"queue/ack.go":      "package queue\nconst ackSQL = \"DELETE FROM jobs WHERE id = $1 AND status='claimed' AND claim_token = $2\"\n",
		"queue/release.go":  "package queue\nconst releaseSQL = \"UPDATE jobs SET status='pending', claimed_at = NULL WHERE id = $1\"\n",
		"queue/schedule.go": "package queue\nconst upsertSQL = \"INSERT INTO schedules (id, max_attempts) VALUES ($1, $2) ON CONFLICT(id) DO UPDATE SET max_attempts = excluded.max_attempts\"\n",
		"other/release.go":  "package other\nconst releaseSQL = \"UPDATE jobs SET status='pending', claimed_at = NULL WHERE id = $1\"\n",
	})
	if d := assertOne(t, ds, contracts.RuleUnfencedClaim); d.File != "queue/release.go" {
		t.Fatalf("want queue/release.go, got %v", d)
	}
}

func TestUnfencedClaimReversedAndTerminalQuiet(t *testing.T) {
	ds := fixture1(t, "pool.go", "package pool\nvar qs = []string{\n"+
		"\t\"DELETE FROM jobs WHERE id = $1 AND claim_token = $2\",\n"+
		"\t\"UPDATE jobs SET status='pending', claim_token = NULL WHERE id = $1 AND now() > lease_until\",\n"+
		"\t\"UPDATE jobs SET status='failed' WHERE id = $1 AND $2 >= claimed_at AND attempts >= max_attempts\",\n"+
		"\t\"DELETE FROM jobs WHERE status = 'cancelled' AND claimed_at IS NOT NULL\",\n"+
		"\t\"DELETE FROM jobs WHERE status = 'canceled' AND attempts > 0\",\n"+
		"\t\"UPDATE jobs SET attempts = 0 WHERE id = $1 AND status = 'expired'\",\n"+
		"\t\"UPDATE jobs SET claimed_at = NULL WHERE id = $1 AND claim_token IS NULL\",\n}\n")
	assertNot(t, ds, contracts.RuleUnfencedClaim, "reversed bound and terminal statuses")
}

func TestUnfencedClaimTokenClearIsReported(t *testing.T) {
	ds := fixture1(t, "dbq.go", "package queue\nvar qs = []string{\n"+
		"\t\"DELETE FROM jobs WHERE id = $1 AND claim_token = $2\",\n"+
		"\t\"UPDATE jobs SET status='pending', claim_token = NULL WHERE id = $1\",\n"+
		"\t\"UPDATE jobs SET status='pending', claim_token = '' WHERE id = $1\",\n}\n")
	assertCount(t, ds, contracts.RuleUnfencedClaim, 2)
}

// --- GOFASTR1416: ddl-constraint ---

const dcStore = "package vault\nimport (\"fmt\"; \"github.com/DonaldMurillo/gofastr/core/query\"; \"github.com/DonaldMurillo/gofastr/core/schema\")\n" +
	"type DB interface{ Exec(string, ...any) }\ntype TicketStore struct{ db DB; table string }\n" +
	"func NewTicketStore(db DB, table string) *TicketStore { return &TicketStore{db: db, table: table} }\n" +
	"func (s *TicketStore) EnsureSchema(sqlite bool) {\n" +
	"\ts.db.Exec(fmt.Sprintf(\"CREATE TABLE IF NOT EXISTS %s (id TEXT NOT NULL, ticket TEXT TICKETDEF NOT NULL, owner_id TEXT NOT NULL, expires_at BIGINT NOT NULL)\", query.QuoteFolded(s.table)))\n" +
	"\ton := func(suffix string) string { return query.IndexOn(sqlite, query.QuoteFolded(\"idx_\"+s.table+suffix), query.QuoteFolded(s.table)) }\n" +
	"\tfor _, idx := range []string{fmt.Sprintf(\"CREATE INDEX IF NOT EXISTS %s (expires_at)\", on(\"_expires\")), INDEXES} { s.db.Exec(idx) }\n}\n" +
	"func TicketEntityFields() []schema.Field {\n\treturn []schema.Field{\n\t\t{Name: \"ticket\", Type: schema.String, Required: true FIELDFLAG},\n\t\t{Name: \"owner_id\", Type: schema.String, Required: true},\n\t\t{Name: \"expires_at\", Type: schema.Timestamp, Required: true},\n\t}\n}\n"

const dcUniqueIndex = `fmt.Sprintf("CREATE UNIQUE INDEX IF NOT EXISTS %s (ticket)", on("_ticket")),`

func dcFixture(t *testing.T, ticketDef, indexes, fieldFlag string) ([]contracts.Diagnostic, string) {
	t.Helper()
	src := strings.NewReplacer("TICKETDEF", ticketDef, "INDEXES", indexes, "FIELDFLAG", fieldFlag).Replace(dcStore)
	return countRule(t, fixture1(t, "battery/vault/tickets.go", src), contracts.RuleDDLConstraint), src
}

func TestInlineUniqueBesideEntityNeverRuns(t *testing.T) {
	hs, src := dcFixture(t, "UNIQUE", "", "")
	d := assertOne(t, hs, contracts.RuleDDLConstraint, "ticket UNIQUE", "AutoMigrate")
	if d.Line != lineOf(src, "CREATE TABLE") {
		t.Fatalf("want line %d, got %v", lineOf(src, "CREATE TABLE"), d)
	}
	hs2, _ := dcFixture(t, "REFERENCES users(id)", "", "")
	assertOne(t, hs2, contracts.RuleDDLConstraint, "ticket REFERENCES")
	computed := strings.Replace(src, `{Name: "ticket"`, `{Name: "ticket" + suffix`, 1)
	assertNot(t, fixture1(t, "battery/vault/tickets.go", computed), contracts.RuleDDLConstraint, "a field name with an unread part is not ticket")
}

func TestUniqueDeclaredBesideStandaloneIndex(t *testing.T) {
	hs, src := dcFixture(t, "UNIQUE", dcUniqueIndex, ", Unique: true")
	if len(hs) != 3 {
		t.Fatalf("want 3 findings, got %d: %v", len(hs), hs)
	}
	createLine, fieldLine := lineOf(src, "CREATE TABLE"), lineOf(src, `"ticket"`)
	var inline, field int
	for _, h := range hs {
		if h.Line == createLine && strings.Contains(h.Message, "two unique indexes") {
			inline++
		}
		if h.Line == fieldLine && strings.Contains(h.Message, "marked Unique") {
			field++
		}
	}
	if inline != 1 || field != 1 {
		t.Fatalf("want inline on %d and field on %d, got %v", createLine, fieldLine, hs)
	}
}

func TestStandaloneUniqueIndexIsQuiet(t *testing.T) {
	if hs, _ := dcFixture(t, "", dcUniqueIndex, ""); len(hs) != 0 {
		t.Fatalf("want quiet, got %v", hs)
	}
}

func TestDDLConstraintQuietPostures(t *testing.T) {
	for _, idx := range []string{
		"",
		`fmt.Sprintf("CREATE UNIQUE INDEX IF NOT EXISTS %s (ticket) WHERE owner_id <> ''", on("_ticket")),`,
		`fmt.Sprintf("CREATE UNIQUE INDEX IF NOT EXISTS %s (ticket, owner_id)", on("_ticket_owner")),`,
		`fmt.Sprintf("CREATE UNIQUE INDEX IF NOT EXISTS idx_audit_ticket ON audit (ticket)"),`,
	} {
		if hs, _ := dcFixture(t, "", idx, ", Unique: true"); len(hs) != 0 {
			t.Fatalf("want quiet for %s, got %v", idx, hs)
		}
	}
	assertNot(t, fixture1(t, "battery/vault/members.go", "package vault\nimport (\"fmt\"; \"github.com/DonaldMurillo/gofastr/core/schema\")\ntype DB interface{ Exec(string, ...any) }\n"+
		"func ensure(db DB, emailCol string) { db.Exec(fmt.Sprintf(\"CREATE TABLE IF NOT EXISTS members (id TEXT PRIMARY KEY, %s TEXT UNIQUE NOT NULL, name TEXT, roles TEXT)\", emailCol)) }\n"+
		"func MemberFields() []schema.Field { return []schema.Field{{Name: \"name\", Type: schema.String}, {Name: \"roles\", Type: schema.String}} }\n"), contracts.RuleDDLConstraint, "verb column")
	assertNot(t, fixture1(t, "battery/vault/keys.go", "package vault\nimport \"github.com/DonaldMurillo/gofastr/core/schema\"\ntype DB interface{ Exec(string, ...any) }\n"+
		"func ensure(db DB) { db.Exec(\"CREATE TABLE IF NOT EXISTS keys (id TEXT PRIMARY KEY, name TEXT NOT NULL UNIQUE, created_at BIGINT)\") }\n"+
		"func OtherFields() []schema.Field { return []schema.Field{{Name: \"name\", Type: schema.String}, {Name: \"colour\", Type: schema.String}} }\n"), contracts.RuleDDLConstraint, "no matching entity")
}

func TestPlainCreateTable(t *testing.T) {
	src := "package vault\ntype DB interface{ Exec(string, ...any) }\nfunc ensure(db DB) {\n\tdb.Exec(\"CREATE TABLE seats (id TEXT PRIMARY KEY, code TEXT UNIQUE)\")\n\tdb.Exec(\"CREATE UNIQUE INDEX seats_code ON seats (code)\")\n}\n"
	d := assertOne(t, fixture1(t, "framework/vault/seats.go", src), contracts.RuleDDLConstraint, "two unique indexes")
	if d.Line != lineOf(src, "CREATE TABLE") {
		t.Fatalf("want line %d, got %v", lineOf(src, "CREATE TABLE"), d)
	}
}

// --- GOFASTR1417: settle-stamp ---

const ssQueue = "package workq\nimport \"fmt\"\ntype DB interface{ Exec(string, ...any) }\ntype Queue struct{ db DB; table string }\n" +
	"func (q *Queue) qt() string { return quote(q.table) }\nfunc quote(s string) string { return \"\\\"\" + s + \"\\\"\" }\n" +
	"func (q *Queue) claim(id, tok string) { q.db.Exec(fmt.Sprintf(`UPDATE %s SET status='claimed', claimed_at=$1, updated_at=$1, claim_token=$2 WHERE id = $3`, q.qt()), 1, tok, id) }\n" +
	"func (q *Queue) ack(id string) { q.db.Exec(fmt.Sprintf(`UPDATE %s SET status='done', updated_at=$1 WHERE id = $2 AND status='claimed'`, q.qt()), 1, id) }\n" +
	"func (q *Queue) nack(id, why string) { q.db.Exec(fmt.Sprintf(`UPDATE %s SET status = CASE WHEN attempts >= max_attempts THEN 'failed' ELSE 'pending' END, updated_at = $1, last_error = CASE WHEN $2 = '' THEN last_error ELSE $2 END WHERE id = $3 AND status='claimed'`, q.qt()), 1, why, id) }\n" +
	"func (q *Queue) heartbeat(id string) { q.db.Exec(fmt.Sprintf(\"UPDATE %s SET claimed_at=$1 WHERE id=$2\", q.qt()), 1, id) }\n" +
	"func (q *Queue) sweep(id string) {\n\tq.db.Exec(fmt.Sprintf(`SWEEP`, q.qt()), id)\n}\n"

func ssFixture(t *testing.T, sweep string) ([]contracts.Diagnostic, string) {
	t.Helper()
	src := strings.Replace(ssQueue, "SWEEP", sweep, 1)
	return countRule(t, fixture1(t, "battery/workq/queue.go", src), contracts.RuleSettleStamp), src
}

func TestSweepThatSkipsStampsFires(t *testing.T) {
	hs, src := ssFixture(t, "UPDATE %s SET status='failed' WHERE id=$1 AND status='claimed' AND attempts >= max_attempts")
	d := assertOne(t, hs, contracts.RuleSettleStamp, "updated_at", "last_error", "3 sibling")
	if d.Line != lineOf(src, "q.db.Exec(fmt.Sprintf(`UPDATE %s SET status='failed'") {
		t.Fatalf("wrong line: %v", d)
	}
	if hs, _ := ssFixture(t, "UPDATE %s SET status='failed', updated_at=$1, last_error=$2 WHERE id=$3 AND status='claimed' AND attempts >= max_attempts"); len(hs) != 0 {
		t.Fatalf("want quiet, got %v", hs)
	}
}

func TestSettleStampQuietPostures(t *testing.T) {
	for _, sql := range []string{
		"UPDATE %s SET claimed_at=$1 WHERE id=$2",
		"UPDATE %s SET lease_status='x' WHERE id=$1",
		"UPDATE audit_rows SET status='failed' WHERE id=$1",
		"INSERT INTO %s (id, status) VALUES ($1, 'pending') ON CONFLICT (id) DO UPDATE SET status = excluded.status",
		"UPDATE %s SET status='claimed', claim_token=$1 WHERE id=$2 AND status='claimed'",
	} {
		if hs, _ := ssFixture(t, sql); len(hs) != 0 {
			t.Fatalf("want quiet for %s, got %v", sql, hs)
		}
	}
	for _, sql := range []string{
		"UPDATE %s SET status='pending', claim_token=$1 WHERE id=$2 AND status='claimed'",
		"UPDATE %s SET status='failed' WHERE id=$1 AND updated_at < $2",
	} {
		if hs, _ := ssFixture(t, sql); len(hs) != 1 {
			t.Fatalf("want 1 finding for %s, got %v", sql, hs)
		}
	}
}

func TestSettleStampQuotedColumns(t *testing.T) {
	if hs, _ := ssFixture(t, `UPDATE %s SET status='failed', "last_error"=$2, "updated_at"=now() WHERE id=$3`); len(hs) != 0 {
		t.Fatalf("want quiet, got %v", hs)
	}
	for _, sql := range []string{
		`UPDATE %s SET "status"='failed' WHERE id=$1`,
		`UPDATE %s SET "from"=$1, status='failed' WHERE id=$2`,
	} {
		if hs, _ := ssFixture(t, sql); len(hs) != 1 {
			t.Fatalf("want 1 finding for %s, got %v", sql, hs)
		}
	}
}

func TestSettleStampNeedsAConvention(t *testing.T) {
	for _, src := range []string{
		"package plain\nimport \"database/sql\"\nfunc a(db *sql.DB) { db.Exec(\"UPDATE tasks SET status='a', updated_at=$1 WHERE id=$2\") }\nfunc b(db *sql.DB) { db.Exec(\"UPDATE tasks SET status='b' WHERE id=$1\") }\nfunc c(db *sql.DB) { db.Exec(\"UPDATE tasks SET status='c' WHERE id=$1\") }\n",
		"package plain\nimport \"database/sql\"\nfunc a(db *sql.DB) { db.Exec(\"UPDATE tasks SET status='a', updated_at=$1 WHERE id=$2\") }\nfunc b(db *sql.DB) { db.Exec(\"UPDATE tasks SET status='b' WHERE id=$1\") }\n",
		"package two\nimport \"fmt\"\ntype DB interface{ Exec(string, ...any) }\ntype Jobs struct{ db DB; table string }\ntype Runs struct{ db DB; table string }\nfunc (j *Jobs) a() { j.db.Exec(fmt.Sprintf(\"UPDATE %s SET status='a', updated_at=$1\", j.table)) }\nfunc (j *Jobs) b() { j.db.Exec(fmt.Sprintf(\"UPDATE %s SET status='b', updated_at=$1\", j.table)) }\nfunc (r *Runs) c() { r.db.Exec(fmt.Sprintf(\"UPDATE %s SET status='c'\", r.table)) }\n",
	} {
		assertNot(t, fixture1(t, "framework/p/p.go", src), contracts.RuleSettleStamp, "no convention")
	}
}

func TestSettleStampStatementsInOneLiteral(t *testing.T) {
	src := "package script\n\nconst Script = `\nUPDATE runs SET status='done', updated_at=now() WHERE id=1;\nUPDATE runs SET status='failed', last_error='x' WHERE id=2;\nUPDATE runs SET status='failed' WHERE id=3\nUPDATE runs SET status='failed', updated_at=now() WHERE status='failed'\n`\n"
	d := assertOne(t, fixture1(t, "framework/script/script.go", src), contracts.RuleSettleStamp, "2 sibling")
	if d.Line != 6 {
		t.Fatalf("want line 6, got %v", d)
	}
}

// --- GOFASTR1418: nullable-key ---

func nkFixture(t *testing.T, name, body string) []contracts.Diagnostic {
	t.Helper()
	marker := ""
	if rest, ok := strings.CutPrefix(body, "//"); ok {
		marker, body, _ = strings.Cut("//"+rest, "\n")
	}
	src := "package store\nimport \"fmt\"\nvar _ = fmt.Sprint\nfunc ddl(table, col, typ string) string {\n\t" + marker + "\n\treturn " + body + "\n}\n"
	return countRule(t, fixture1(t, name, src), contracts.RuleNullableKey)
}

type nullableKeyCase struct {
	name, ddl, insert, key string
	nullable               bool
	names                  string
}

func TestNullableKeyRuleMatchesSQLite(t *testing.T) {
	cases := []nullableKeyCase{
		{"text key", `CREATE TABLE IF NOT EXISTS t (id TEXT PRIMARY KEY, v TEXT)`, `INSERT INTO t (id, v) VALUES (NULL, 'a')`, "id", true, "column id "},
		{"text key says not null", `CREATE TABLE IF NOT EXISTS t (id TEXT PRIMARY KEY NOT NULL, v TEXT)`, `INSERT INTO t (id, v) VALUES (NULL, 'a')`, "id", false, ""},
		{"not null before the key", `CREATE TABLE t (id TEXT NOT NULL PRIMARY KEY, v TEXT)`, `INSERT INTO t (id, v) VALUES (NULL, 'a')`, "id", false, ""},
		{"key with a reference", `CREATE TABLE t (id TEXT PRIMARY KEY REFERENCES t(id), v TEXT)`, `INSERT INTO t (id, v) VALUES (NULL, 'a')`, "id", true, "column id "},
		{"bigint key is no rowid", `CREATE TABLE t (id BIGINT PRIMARY KEY, v TEXT)`, `INSERT INTO t (id, v) VALUES (NULL, 'a')`, "id", true, "column id "},
		{"integer key is the rowid", `CREATE TABLE t (id INTEGER PRIMARY KEY, v TEXT)`, `INSERT INTO t (id, v) VALUES (NULL, 'a')`, "id", false, ""},
		{"inline descending key is not the rowid", `CREATE TABLE t (id INTEGER PRIMARY KEY DESC, v TEXT)`, `INSERT INTO t (id) VALUES (NULL)`, "id", true, "column id "},
		{"table-level integer key is the rowid", `CREATE TABLE t (id INTEGER, v TEXT, PRIMARY KEY (id))`, `INSERT INTO t (id) VALUES (NULL)`, "id", false, ""},
		{"table-level descending key is the rowid", `CREATE TABLE t (id INTEGER, PRIMARY KEY (id DESC))`, `INSERT INTO t (id) VALUES (NULL)`, "id", false, ""},
		{"sized integer key is not the rowid", `CREATE TABLE t (id INTEGER(8) PRIMARY KEY)`, `INSERT INTO t (id) VALUES (NULL)`, "id", true, "column id "},
		{"without rowid rejects null keys", `CREATE TABLE t (id INTEGER PRIMARY KEY DESC) WITHOUT ROWID`, `INSERT INTO t (id) VALUES (NULL)`, "id", false, ""},
		{"strict tables reject null keys", `CREATE TABLE t (id TEXT PRIMARY KEY) STRICT`, `INSERT INTO t (id) VALUES (NULL)`, "id", false, ""},
		{"autoincrement key", `CREATE TABLE t (id INTEGER PRIMARY KEY AUTOINCREMENT, v TEXT)`, `INSERT INTO t (id, v) VALUES (NULL, 'a')`, "id", false, ""},
		{"checked integer key", `CREATE TABLE t (id INTEGER PRIMARY KEY CHECK (id = 1), v TEXT)`, `INSERT INTO t (id, v) VALUES (NULL, 'a')`, "id", false, ""},
		{"composite key, one column open", `CREATE TABLE t (a TEXT NOT NULL, b TEXT, v TEXT, PRIMARY KEY (a, b))`, `INSERT INTO t (a, b) VALUES ('x', NULL)`, "b", true, "column b "},
		{"composite integer key", `CREATE TABLE t (a INTEGER, b INTEGER NOT NULL, PRIMARY KEY (a, b))`, `INSERT INTO t (a, b) VALUES (NULL, 1)`, "a", true, "column a "},
		{"composite key, all not null", `CREATE TABLE t (a TEXT NOT NULL, b TEXT NOT NULL, PRIMARY KEY (a, b))`, `INSERT INTO t (a, b) VALUES ('x', NULL)`, "b", false, ""},
		{"named key constraint", `CREATE TABLE t (a TEXT, v TEXT, CONSTRAINT t_pk PRIMARY KEY (a))`, `INSERT INTO t (a) VALUES (NULL)`, "a", true, "column a "},
		{"apostrophe in a line comment", "CREATE TABLE t (v TEXT, -- the row's note\n w TEXT, id TEXT PRIMARY KEY)", `INSERT INTO t (id) VALUES (NULL)`, "id", true, "column id "},
		{"apostrophe in a block comment", "CREATE TABLE t (v TEXT /* it's */, id TEXT PRIMARY KEY)", `INSERT INTO t (id) VALUES (NULL)`, "id", true, "column id "},
		{"quoted key column", `CREATE TABLE t ("Key" TEXT, v TEXT, PRIMARY KEY ("Key"))`, `INSERT INTO t ("Key") VALUES (NULL)`, `"Key"`, true, "column key "},
		{"key after a line comment", "CREATE TABLE t (v TEXT, -- a note\n id TEXT PRIMARY KEY)", `INSERT INTO t (id) VALUES (NULL)`, "id", true, "column id "},
		{"comma and NOT NULL in a comment", "CREATE TABLE t (v TEXT, -- a note, NOT NULL upstream\n id TEXT PRIMARY KEY)", `INSERT INTO t (id) VALUES (NULL)`, "id", true, "column id "},
		{"key after a block comment", "CREATE TABLE t (v TEXT, /* a, b */ id TEXT PRIMARY KEY)", `INSERT INTO t (id) VALUES (NULL)`, "id", true, "column id "},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) { checkNullableKeyCase(t, c) })
	}
}

func checkNullableKeyCase(t *testing.T, c nullableKeyCase) {
	t.Helper()
	hs := nkFixture(t, "store/ddl.go", "`"+c.ddl+"`")
	if fired := len(hs) == 1; fired != c.nullable {
		t.Fatalf("rule fired=%v, want %v: %v", fired, c.nullable, hs)
	}
	if c.nullable && !strings.Contains(hs[0].Message, c.names) {
		t.Errorf("message should name %q: %s", c.names, hs[0].Message)
	}
	db := sqltest.OpenMemory(t)
	if _, err := db.Exec(c.ddl); err != nil {
		t.Fatal(err)
	}
	_, insertErr := db.Exec(c.insert)
	var stored int
	if err := db.QueryRow(`SELECT COUNT(*) FROM t WHERE ` + c.key + ` IS NULL`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if (stored > 0) != c.nullable {
		t.Fatalf("SQLite stored %d NULL keys (insert error %v), rule said nullable=%v", stored, insertErr, c.nullable)
	}
}

func TestNullableKeySpellings(t *testing.T) {
	cases := []struct{ name, file, body, want string }{
		{"serial key", "store/ddl.go", "`CREATE TABLE t (id BIGSERIAL PRIMARY KEY, v TEXT)`", ""},
		{"table through a verb", "store/ddl.go", "fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (id TEXT PRIMARY KEY, v TEXT)`, table)", "column id "},
		{"column through a verb", "store/ddl.go", "fmt.Sprintf(`CREATE TABLE %s (%s TEXT PRIMARY KEY, v %s)`, table, col, typ)", "column col "},
		{"type through a verb", "store/ddl.go", "fmt.Sprintf(`CREATE TABLE %s (id %s PRIMARY KEY)`, table, typ)", "column id "},
		{"verb column, not null", "store/ddl.go", "fmt.Sprintf(`CREATE TABLE %s (%s TEXT PRIMARY KEY NOT NULL)`, table, col)", ""},
		{"composite through verbs", "store/ddl.go", "fmt.Sprintf(`CREATE TABLE %s (%s TEXT NOT NULL, %s TEXT, PRIMARY KEY (%s, %s))`, table, col, typ, col, typ)", "column typ "},
		{"composite through verbs, not null", "store/ddl.go", "fmt.Sprintf(`CREATE TABLE %s (%s TEXT NOT NULL, %s TEXT NOT NULL, PRIMARY KEY (%s, %s))`, table, col, typ, col, typ)", ""},
		{"indexed verbs", "store/ddl.go", "fmt.Sprintf(`CREATE TABLE %[1]s (%[2]s TEXT, PRIMARY KEY (%[2]s))`, table, col)", "column col "},
		{"concatenation", "store/ddl.go", "`CREATE TABLE ` + table + ` (` + col + ` TEXT, PRIMARY KEY (` + col + `))`", "column col "},
		{"concatenation, not null", "store/ddl.go", "`CREATE TABLE ` + table + ` (` + col + ` TEXT NOT NULL, PRIMARY KEY (` + col + `))`", ""},
		{"key names no declared column", "store/ddl.go", "`CREATE TABLE t (a TEXT NOT NULL, PRIMARY KEY (b))`", "no column of that name"},
		{"test file", "store/ddl_test.go", "`CREATE TABLE t (id TEXT PRIMARY KEY)`", ""},
		{"allowed with a reason", "store/ddl.go", "//gofastr:allow(GOFASTR1418) a trigger fills the key before the row lands\n`CREATE TABLE t (id TEXT PRIMARY KEY)`", ""},
		{"prose, not a statement", "store/ddl.go", "`run CREATE TABLE once per boot (id TEXT PRIMARY KEY is typical)`", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			hs := nkFixture(t, c.file, c.body)
			if c.want == "" {
				if len(hs) != 0 {
					t.Fatalf("want quiet, got %v", hs)
				}
				return
			}
			assertOne(t, hs, contracts.RuleNullableKey, c.want)
		})
	}
}

// --- sweep_data tests ---

func TestSweepDataDialectDriftNormalizesSpelling(t *testing.T) {
	src := "package main\nconst listJobsPostgres = `SELECT j.id FROM jobs j WHERE j.\"status\" IN ($1, $2) AND j.owner = $3`\nconst listJobsSQLite = \"SELECT id FROM jobs WHERE status IN (?) AND owner = ?\"\n"
	if got := ruleLines(t, contracts.RuleDialectDrift, src); got != nil {
		t.Errorf("want none, got %v", got)
	}
}

func TestSweepDataDialectDriftReportsThePoorerSideOfASubset(t *testing.T) {
	src := "package main\n\nconst claimJobsPostgres = \"SELECT id FROM jobs WHERE status = 'pending' AND next_at <= $1 AND id NOT IN ( SELECT job_id FROM locks )\"\n\nconst claimJobsSQLite = \"SELECT id FROM jobs WHERE status = 'pending'\"\n"
	if got := ruleLines(t, contracts.RuleDialectDrift, src); !slices.Equal(got, []int{5}) {
		t.Errorf("want [5], got %v", got)
	}
}

func TestSweepDataAbsoluteAttemptsReadsTheWholeSetValue(t *testing.T) {
	src := "package main\nimport \"database/sql\"\nfunc f(db *sql.DB) {\n\tdb.Exec(\"UPDATE jobs SET attempts = GREATEST(0, $1) WHERE id = $2\")\n\tdb.Exec(\"UPDATE jobs SET attempts = LEAST($1, max_attempts) WHERE id = $2\")\n\tdb.Exec(\"UPDATE jobs SET status = 'failed' WHERE attempts = $1\")\n}\n"
	if got := ruleLines(t, contracts.RuleAbsoluteAttempts, src); !slices.Equal(got, []int{4, 5}) {
		t.Errorf("want [4 5], got %v", got)
	}
}

func TestSweepDataDDLConstraintNeedsIfNotExistsAndTwoFields(t *testing.T) {
	src := "package main\nimport \"github.com/DonaldMurillo/gofastr/core/schema\"\ntype DB interface{ Exec(string, ...any) }\n" +
		"func ensure(db DB) { db.Exec(\"CREATE TABLE seats (id TEXT PRIMARY KEY, code TEXT UNIQUE, name TEXT)\"); db.Exec(\"CREATE TABLE IF NOT EXISTS pins (id TEXT PRIMARY KEY, pin TEXT UNIQUE, label TEXT)\") }\n" +
		"func SeatFields() []schema.Field { return []schema.Field{{Name: \"code\", Type: schema.String}, {Name: \"name\", Type: schema.String}} }\n" +
		"func PinFields() []schema.Field { return []schema.Field{{Name: \"pin\", Type: schema.String}} }\n"
	if got := ruleLines(t, contracts.RuleDDLConstraint, src); got != nil {
		t.Errorf("want none, got %v", got)
	}
}

func TestSweepDataPerformanceQuietShapes(t *testing.T) {
	src := "package main\nimport (\"database/sql\"; \"regexp\")\ntype items struct{}\nfunc (items) List(id string) []string { return nil }\ntype users struct{}\nfunc (users) GetByID(id string) string { return id }\n" +
		"func f(db *sql.DB, ids []string, pat string, list items, userRepo users) {\n\t_ = regexp.MustCompile(pat)\n\tfor _, id := range ids {\n\t\tgo func() { db.Query(\"SELECT 1 FROM t WHERE id = $1\", id) }()\n\t\t_ = list.List(id)\n\t\t_ = userRepo.GetByID(id)\n\t\tdb.Query(\"SELECT count(*) FROM t\")\n\t}\n}\n"
	if got := ruleLines(t, contracts.RuleRegexpCompilePerCall, src); got != nil {
		t.Errorf("regexp-per-call want none, got %v", got)
	}
	if got := ruleLines(t, contracts.RuleQueryInLoop, src); !slices.Equal(got, []int{lineOf(src, "GetByID(id)")}) {
		t.Errorf("query-in-loop want [%d], got %v", lineOf(src, "GetByID(id)"), got)
	}
}

func TestSweepDataDialectDriftSkipsAnUnspacedSubSelect(t *testing.T) {
	src := "package main\nconst lockedJobsPostgres = \"SELECT id FROM jobs WHERE status = $1 AND id IN (SELECT job_id FROM locks)\"\nconst lockedJobsSQLite = \"SELECT id FROM jobs WHERE status = ? AND id IN ( SELECT job_id FROM locks )\"\n"
	if got := ruleLines(t, contracts.RuleDialectDrift, src); got != nil {
		t.Errorf("want none, got %v", got)
	}
}
