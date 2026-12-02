package pmtestkit

import (
	"database/sql"
	"net/http"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/entity"
)

// OpenDB opens a one-connection in-memory SQLite database, closed when t
// ends, and runs ddl on it. It skips t when the test binary links no
// sqlite3 driver.
func OpenDB(t testing.TB, ddl string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Skip("sqlite3 driver not available")
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Exec(ddl); err != nil {
		t.Fatal(err)
	}
	return db
}

// SeedRow inserts one row owned by ownerID into a table Entity declares.
func SeedRow(t testing.TB, db *sql.DB, table, id, ownerID, subject string) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO `+table+` (id, user_id, subject) VALUES (?, ?, ?)`,
		id, ownerID, subject); err != nil {
		t.Fatal(err)
	}
}

// Entity is an entity over table owned through user_id, with a subject
// field. configure, when given, edits the config before Define.
func Entity(name, table string, configure func(*entity.EntityConfig)) *entity.Entity {
	cfg := entity.EntityConfig{Table: table,
		Fields: []schema.Field{{Name: "user_id", Type: schema.String}, {Name: "subject", Type: schema.String}},
		// All three groups materialized so configure callbacks can write
		// through them before Define normalizes.
		Scope:      &entity.ScopeConfig{OwnerField: "user_id"},
		Pagination: &entity.PaginationConfig{},
		Exposure:   &entity.ExposureConfig{},
	}
	if configure != nil {
		configure(&cfg)
	}
	return entity.Define(name, cfg.WithTimestamps(false))
}

// ArticlesAndSecrets opens one database holding articles and secrets, two
// Entity tables, installs the owner extractor until t ends, and serves
// their CRUD routes behind AuthMiddleware with a new policy. register adds
// the entities to the caller's registry and returns it.
func ArticlesAndSecrets(t testing.TB, register func(ents ...*entity.Entity) entity.Registry) (*sql.DB, http.Handler, *access.RolePolicy) {
	t.Helper()
	InstallOwnerExtractor(t)
	db := OpenDB(t,
		//gofastr:allow(GOFASTR1415) test fixture tables in a test-only kit (cmd/repolint.TestTestKitsAreImportedOnlyByTests); no app ever creates them
		`CREATE TABLE articles (id TEXT NOT NULL PRIMARY KEY, user_id TEXT NOT NULL, subject TEXT);`+
			`CREATE TABLE secrets (id TEXT NOT NULL PRIMARY KEY, user_id TEXT NOT NULL, subject TEXT);`)
	articles, secrets := Entity("articles", "articles", nil), Entity("secrets", "secrets", nil)
	articles.SetDB(db)
	secrets.SetDB(db)
	reg := register(articles, secrets)
	policy := access.NewRolePolicy()
	return db, CrudRoutes(db, reg, policy, nil, articles, secrets), policy
}

// CrudRoutes serves each entity's CRUD routes at "/<table>" over db,
// resolving relations through reg, behind AuthMiddleware with policy and
// rolesFor.
func CrudRoutes(db *sql.DB, reg entity.Registry, policy *access.RolePolicy, rolesFor func(string) []string, ents ...*entity.Entity) http.Handler {
	inner := router.New()
	for _, ent := range ents {
		ch := crud.NewCrudHandler(ent, db)
		ch.Registry = reg
		ch.JSONCase = crud.CaseSnake
		crud.RegisterCrudRoutes(inner, ch, "/"+ent.GetTable(), crud.CrudRouteOptions{NoLLMMD: true})
	}
	return AuthMiddleware(policy, rolesFor)(inner)
}
