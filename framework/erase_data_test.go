package framework

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/datexport"
	"github.com/DonaldMurillo/gofastr/core/featureflag"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/migrate"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/internal/testdb"
	migrate2 "github.com/DonaldMurillo/gofastr/framework/migrate"
	"github.com/DonaldMurillo/gofastr/framework/owner"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	"github.com/DonaldMurillo/gofastr/internal/teststorage"
)

// A battery delete eraser removed the user row, and the database's ON DELETE
// CASCADE removed the profile with it. The cascade plan was seeded from
// owner-scoped tables alone, so the profile's photo and its audit diff
// survived an erasure that reported success (2026-10-27 S14). Battery delete
// matches now seed the same plan, so the profile is staged, read and
// reported like any cascaded row, and so is the user row itself.
func TestEraseBatteryDeleteSeedsCascade(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		store := newRecordingStore("av/u1.png", "ph/u1.png", "ph/u2.png")
		app := usersWithProfiles(t, db, store)
		seedUsersProfiles(t, db, `'ph/u2.png'`, `, ('r2','profiles','create','p2','admin','2024-01-01T00:00:00Z','{"new":{"photo":"ph/u2.png"}}')`)
		assertUsersProfilesErased(t, db, eraseBoth(t, app, "u1"))
		checkFalsef(t, store.present["av/u1.png"] || store.present["ph/u1.png"] || !store.present["ph/u2.png"], "objects = %v", store.present)
		wantAuditDiffs(t, db, map[string]string{"r0": erasedAuditDiff, "r1": erasedAuditDiff, "r2": `{"new":{"photo":"ph/u2.png"}}`})
	})
}

// SQLite lets a TEXT key hold NULL in a table made without NOT NULL on it
// (a hand-made one, or one an older build created), and no foreign key can
// name such a row. The seed leaves it to the eraser's own delete, so it is
// erased and counted once instead of being staged where the staged delete
// cannot match it.
func TestEraseSeedLeavesNullKeyToEraser(t *testing.T) {
	db := openTestDB(t, migrate.DialectSQLite)
	execSQL(t, db, `CREATE TABLE users (id TEXT PRIMARY KEY, login TEXT, avatar TEXT)`)
	app := usersWithProfiles(t, db, newRecordingStore())
	execSQL(t, db, `INSERT INTO users (id, login) VALUES ('i1','u1'), (NULL,'u1'), ('i2','u2')`)
	checkEq(t, batteryRows(eraseBoth(t, app, "u1"), "users"), 2)
	wantTableIDs(t, db, "users", "i2")
}

// The entity names its table users and the battery eraser public.users
// (main.users on SQLite; here the test's own schema): one table, but
// matched by spelling the eraser seeded nothing, and the profile its delete
// cascaded to kept its photo and audit diff (2026-10-31 review). The
// eraser's table is matched by the table the catalog resolves it to, on
// both dialects.
func TestEraseSeedMatchesSchemaQualified(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, dialect Dialect) {
		store := newRecordingStore("av/u1.png", "ph/u1.png")
		app := usersWithProfilesAt(t, db, store, pgSchema(t, db, dialect)+".users")
		seedUsersProfiles(t, db, `NULL`, "")
		assertUsersProfilesErased(t, db, eraseBoth(t, app, "u1"))
		checkFalsef(t, store.present["av/u1.png"] || store.present["ph/u1.png"], "objects = %v", store.present)
		wantAuditDiffs(t, db, map[string]string{"r0": erasedAuditDiff, "r1": erasedAuditDiff})
	})
}

// An anonymizer that names its table schema-qualified scrubs a file column
// and an audited row of the entity's table: the battery plane finds the
// table's key, file columns and entities by the same catalog match.
func TestEraseAnonymizerMatchesQualified(t *testing.T) {
	db := openTestDB(t, migrate.DialectPostgres)
	datexport.Reset(t)
	store := newRecordingStore("ph/u1.png")
	app := NewApp(WithDB(db), WithoutDefaultMiddleware(), WithFileStorage(store))
	app.Entity("bios", entity.EntityConfig{Table: "bios", Fields: []schema.Field{{Name: "user_id", Type: schema.String}, {Name: "photo", Type: schema.Image}}}.WithTimestamps(false))
	mustAutoMigrate(t, db, app)
	app.WithAuditLog(AuditConfig{})
	datexport.RegisterEraser(datexport.DataEraser{Name: "bios", Source: "test", Table: privVal[string](t, db, `SELECT current_schema()`) + ".bios", Column: "user_id", Mode: datexport.EraseAnonymize, ScrubColumns: []string{"photo"}})
	execSQL(t, db, `INSERT INTO bios (id, user_id, photo) VALUES ('b1','u1','ph/u1.png')`, `INSERT INTO audit_log (id, entity, op, record_id, actor_id, created_at, diff) VALUES ('r1','bios','create','b1','admin','2024-01-01T00:00:00Z','{"new":{"photo":"ph/u1.png"}}')`)
	eraseBoth(t, app, "u1")
	checkFalse(t, store.present["ph/u1.png"], "scrubbed photo survived")
	wantAuditDiffs(t, db, map[string]string{"r1": erasedAuditDiff})
}

// On Postgres a quoted "Users" a battery made is a table apart from the
// entity's users. The eraser on "Users" matched the entity's table, by its
// lowercased name or by a lowercased catalog id, and seeded deletes there:
// the erasure removed an unrelated users row and the profile it cascaded to
// (2026-10-31 review). The entity's name resolves as its unquoted DDL folds
// it and the eraser's as its own table is spelled, and the two compare with
// their case kept.
func TestEraseKeepsCaseKeptTableApart(t *testing.T) {
	db := openTestDB(t, migrate.DialectPostgres)
	schemaName := privVal[string](t, db, `SELECT current_schema()`)
	for _, spelling := range []string{"Users", schemaName + ".Users"} {
		t.Run(spelling, func(t *testing.T) {
			execSQL(t, db, `DROP TABLE IF EXISTS profiles`, `DROP TABLE IF EXISTS users`, `DROP TABLE IF EXISTS audit_log`, `DROP TABLE IF EXISTS "Users"`, `CREATE TABLE "Users" (id TEXT PRIMARY KEY, login TEXT)`)
			store := newRecordingStore("ph/u1.png")
			app := usersWithProfilesAt(t, db, store, spelling)
			execSQL(t, db, `INSERT INTO "Users" (id, login) VALUES ('x1','u1')`, `INSERT INTO users (id, login) VALUES ('i1','u1')`, `INSERT INTO profiles (id, user_id, photo) VALUES ('p1','i1','ph/u1.png')`)
			eraseBoth(t, app, "u1")
			checkEq(t, queryInt(t, db, `SELECT COUNT(*) FROM "Users"`), 0)
			wantTableIDs(t, db, "users", "i1")
			wantTableIDs(t, db, "profiles", "p1")
			checkTrue(t, store.present["ph/u1.png"], "profile photo deleted by eraser on another table")
		})
	}
}

// The other half of the same rule: an entity declaring Members has the
// table members, because AutoMigrate's DDL is unquoted and Postgres folds
// it. Resolved with its case kept, the entity's name found a battery's
// quoted "Members" instead, and that battery's eraser seeded deletes from
// the entity's members and the cards they cascade to.
func TestEraseEntityNameResolvesFolded(t *testing.T) {
	db := openTestDB(t, migrate.DialectPostgres)
	datexport.Reset(t)
	app := NewApp(WithDB(db), WithoutDefaultMiddleware(), WithFileStorage(newRecordingStore()))
	app.Entity("members", entity.EntityConfig{Table: "Members", Fields: strF("login")}.WithTimestamps(false))
	app.Entity("cards", entity.EntityConfig{Table: "cards", Fields: strF("member_id"), Relations: []entity.Relation{entity.BelongsTo("member", "members", "member_id").OnDeleteAction(entity.OnDeleteCascade)}}.WithTimestamps(false))
	mustAutoMigrate(t, db, app)
	app.WithAuditLog(AuditConfig{})
	datexport.RegisterEraser(datexport.DataEraser{Name: "members", Source: "test", Table: "Members", Column: "login", Mode: datexport.EraseDelete})
	execSQL(t, db, `CREATE TABLE "Members" (id TEXT PRIMARY KEY, login TEXT)`, `INSERT INTO "Members" (id, login) VALUES ('x1','u1')`, `INSERT INTO members (id, login) VALUES ('i1','u1')`, `INSERT INTO cards (id, member_id) VALUES ('c1','i1')`)
	eraseBoth(t, app, "u1")
	checkEq(t, queryInt(t, db, `SELECT COUNT(*) FROM "Members"`), 0)
	wantTableIDs(t, db, "members", "i1")
	wantTableIDs(t, db, "cards", "c1")
}

// Two anonymizers on one table and match column: each tombstoned the
// match column, so the second matched nothing and the phone survived.
func TestEraseTwoAnonymizersOneColumn(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		datexport.Reset(t)
		execSQL(t, db, `CREATE TABLE contacts (id TEXT PRIMARY KEY, user_id TEXT, email TEXT, phone TEXT)`, `INSERT INTO contacts VALUES ('c1','u1','a@x','555'), ('c2','u2','b@x','666')`)
		for name, col := range map[string]string{"contacts_email": "email", "contacts_phone": "phone"} {
			datexport.RegisterEraser(datexport.DataEraser{Name: name, Source: "test", Table: "contacts", Column: "user_id", Mode: datexport.EraseAnonymize, ScrubColumns: []string{col}})
		}
		rep := eraseBoth(t, NewApp(WithDB(db)), "u1")
		var uid, email, phone string
		must(t, db.QueryRow(`SELECT user_id, email, phone FROM contacts WHERE id = 'c1'`).Scan(&uid, &email, &phone))
		checkFalsef(t, uid != "[erased]" || email != "[erased]" || phone != "[erased]", "c1 = (%q, %q, %q)", uid, email, phone)
		for _, b := range rep.Batteries {
			checkEq(t, b.RowsAffected, 1, b.Name)
		}
		wantTableIDs(t, db, "contacts", "c1", "c2")
		checkEq(t, privVal[string](t, db, `SELECT email FROM contacts WHERE id = 'c2'`), "b@x")
	})
}

// A delete and an anonymizer on one table: the anonymizer, sorted first,
// tombstoned the match column and the delete then matched nothing.
func TestEraseDeleteAfterAnonymizer(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		datexport.Reset(t)
		execSQL(t, db, `CREATE TABLE notes2 (id TEXT PRIMARY KEY, user_id TEXT, body TEXT)`, `INSERT INTO notes2 VALUES ('n1','u1','secret')`)
		datexport.RegisterEraser(datexport.DataEraser{Name: "a_scrub", Source: "test", Table: "notes2", Column: "user_id", Mode: datexport.EraseAnonymize, ScrubColumns: []string{"body"}})
		datexport.RegisterEraser(datexport.DataEraser{Name: "b_drop", Source: "test", Table: "notes2", Column: "user_id", Mode: datexport.EraseDelete})
		rep := eraseBoth(t, NewApp(WithDB(db)), "u1")
		wantTableIDs(t, db, "notes2")
		checkFalsef(t, len(rep.Batteries) != 2 || rep.Batteries[0].Name != "a_scrub" || rep.Batteries[1].RowsAffected != 1, "batteries = %+v", rep.Batteries)
	})
}

// A row a battery eraser deletes or scrubs keeps no audit copy: the
// audit plane scrubbed only the rows the entity plane staged, so an
// admin's audit diff of the user's email outlived the user.
func TestEraseBatteryRowsScrubAudit(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := newUsersApp(t, db, newRecordingStore())
		execSQL(t, db, `INSERT INTO users (id, email) VALUES ('u1','a@x'), ('u2','b@x')`, `INSERT INTO bios (id, user_id, body) VALUES ('b1','u1','about me')`,
			`INSERT INTO audit_log (id, entity, op, record_id, actor_id, created_at, diff) VALUES ('r1','users','create','u1','admin','2024-01-01T00:00:00Z','{"new":{"email":"a@x"}}'), ('r2','bios','create','b1','admin','2024-01-01T00:00:00Z','{"new":{"body":"about me"}}'), ('r3','users','create','u2','admin','2024-01-01T00:00:00Z','{"new":{"email":"b@x"}}')`)
		eraseBoth(t, app, "u1")
		wantAuditDiffs(t, db, map[string]string{"r1": erasedAuditDiff, "r2": erasedAuditDiff, "r3": `{"new":{"email":"b@x"}}`})
	})
}

// A row a battery eraser deletes takes its stored objects with it, and a
// file column an anonymizer scrubs gives up its object: only the entity
// plane's rows were read for keys, so the avatar and photo stayed.
func TestEraseBatteryRowsDropFiles(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		store := newRecordingStore("av/u1.png", "av/u2.png", "ph/u1.png")
		app := newUsersApp(t, db, store)
		execSQL(t, db, `INSERT INTO users (id, email, avatar) VALUES ('u1','a@x','av/u1.png'), ('u2','b@x','av/u2.png')`, `INSERT INTO bios (id, user_id, body, photo) VALUES ('b1','u1','hi','ph/u1.png')`)
		eraseBoth(t, app, "u1")
		checkFalsef(t, store.present["av/u1.png"] || store.present["ph/u1.png"] || !store.present["av/u2.png"], "objects = %v", store.present)
	})
}

// The erasure locks the rows it reads stored-object keys from. Under
// Postgres READ COMMITTED an avatar swapped in between the read and the
// delete went with the row, and its object stayed reachable.
func TestEraseLocksRowsItReadsKeysOf(t *testing.T) {
	db := testdb.Open(t, migrate2.DialectPostgres)
	db.SetMaxOpenConns(2)
	datexport.Reset(t)
	store := newRecordingStore("av/old.png", "av/new.png")
	app := NewApp(WithDB(db), WithFileStorage(store))
	must(t, app.Registry.Register(entity.Define("profiles", entity.EntityConfig{Table: "profiles", Scope: &entity.ScopeConfig{OwnerField: "owner_id"}, Fields: []schema.Field{{Name: "avatar", Type: schema.Image}, {Name: "owner_id", Type: schema.String}}}.WithTimestamps(false))))
	mustAutoMigrate(t, db, app)
	execSQL(t, db, `INSERT INTO profiles (id, avatar, owner_id) VALUES ('p1','av/old.png','u1')`)
	var swapErr error
	eraseKeysRead = func() {
		ctx := context.Background()
		conn, err := db.Conn(ctx)
		if err != nil {
			swapErr = err
			return
		}
		defer conn.Close()
		if _, swapErr = conn.ExecContext(ctx, `SET lock_timeout = '300ms'`); swapErr == nil {
			_, swapErr = conn.ExecContext(ctx, `UPDATE profiles SET avatar = 'av/new.png' WHERE id = 'p1'`)
			_, _ = conn.ExecContext(ctx, `RESET lock_timeout`)
		}
	}
	t.Cleanup(func() { eraseKeysRead = nil })
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	mustf(t, err2(app.EraseUserData(ctx, "u1")), "EraseUserData")
	switch {
	case swapErr != nil && strings.Contains(swapErr.Error(), "lock timeout"):
	case swapErr != nil:
		t.Fatalf("swap: %v", swapErr)
	case store.present["av/new.png"]:
		t.Error("the avatar swapped in before the delete survived the erasure")
	}
	checkFalse(t, store.present["av/old.png"], "old avatar survived")
}

func TestEraseDeletesUnownedChildRows(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := newListsApp(t, db)
		execSQL(t, db, `INSERT INTO lists (id, owner_id) VALUES ('l1','u1'), ('l2','u2')`, `INSERT INTO items (id, list_id) VALUES ('i1','l1'), ('i2','l2')`, `INSERT INTO item_notes (id, item_id) VALUES ('n1','i1'), ('n2','i2')`)
		rep := mustErase(t, app, "u1")
		wantTableIDs(t, db, "lists", "l2")
		wantTableIDs(t, db, "items", "i2")
		wantTableIDs(t, db, "item_notes", "n2")
		for _, tbl := range []string{"items", "item_notes"} {
			r, ok := cascadeResult(rep, tbl)
			checkTruef(t, ok && r.Source == "cascade" && r.Mode == "delete" && r.RowsAffected == 1, "Cascaded[%s] = %+v", tbl, r)
		}
		checkEq(t, rep.TotalErased(), 3)
		checkEq(t, mustErase(t, app, "u1").TotalErased(), 0)
	})
}

func TestEraseDryRunCountsCascade(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := newListsApp(t, db)
		execSQL(t, db, `INSERT INTO lists (id, owner_id) VALUES ('l1','u1')`, `INSERT INTO items (id, list_id) VALUES ('i1','l1'), ('i3','l1')`)
		r, _ := cascadeResult(mustErase(t, app, "u1", WithEraseDryRun()), "items")
		checkEq(t, r.RowsAffected, 2)
		wantTableIDs(t, db, "lists", "l1")
		wantTableIDs(t, db, "items", "i1", "i3")
	})
}

// Both tables owner-scoped, but the child row is another user's: u2's
// comment on u1's post must go with the post, and u2's comment on u2's
// own post must stay.
func TestEraseDeletesOtherUsersChildRows(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := migratedApp(t, db, ownedEnt("posts", "owner_id"),
			entity.Define("comments", entity.EntityConfig{Table: "comments", Scope: &entity.ScopeConfig{OwnerField: "owner_id"}, Fields: strF("owner_id", "post_id", "parent_id"), Relations: []entity.Relation{entity.BelongsTo("post", "posts", "post_id"), entity.BelongsTo("parent", "comments", "parent_id")}}.WithTimestamps(false)))
		execSQL(t, db, `INSERT INTO posts (id, owner_id) VALUES ('p1','u1'), ('p2','u2')`, `INSERT INTO comments (id, owner_id, post_id, parent_id) VALUES ('c1','u2','p1',NULL), ('c2','u2','p2',NULL), ('c3','u1','p2',NULL)`, `INSERT INTO comments (id, owner_id, post_id, parent_id) VALUES ('c4','u2','p2','c3')`)
		rep := mustErase(t, app, "u1")
		wantTableIDs(t, db, "posts", "p2")
		wantTableIDs(t, db, "comments", "c2")
		r, ok := cascadeResult(rep, "comments")
		checkTruef(t, ok && r.RowsAffected == 2, "Cascaded[comments] = %+v", r)
		for _, e := range rep.Entities {
			checkFalsef(t, e.Table == "comments" && e.RowsAffected != 1, "Entities[comments] = %+v", e)
		}
	})
}

// A composite key is followed column for column.
func TestEraseFollowsCompositeForeignKey(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := migratedApp(t, db,
			entity.Define("orders", entity.EntityConfig{Table: "orders", PrimaryKey: []string{"store", "no"}, Scope: &entity.ScopeConfig{OwnerField: "owner_id"}, Fields: strF("store", "no", "owner_id")}.WithTimestamps(false)),
			entity.Define("order_lines", entity.EntityConfig{Table: "order_lines", Fields: strF("order_store", "order_no"), Relations: []entity.Relation{entity.BelongsTo("order", "orders", "order_store", "order_no")}}.WithTimestamps(false)))
		execSQL(t, db, `INSERT INTO orders (store, no, owner_id) VALUES ('s1','1','u1'), ('s1','2','u2'), ('s2','1','u2')`, `INSERT INTO order_lines (id, order_store, order_no) VALUES ('l1','s1','1'), ('l2','s1','2'), ('l3','s2','1')`)
		mustErase(t, app, "u1")
		wantTableIDs(t, db, "order_lines", "l2", "l3")
	})
}

// A relation the database answers with SET NULL keeps the child row; the
// erasure must not delete it in the database's place.
func TestEraseLeavesSetNullChildren(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := migratedApp(t, db, ownedEnt("lists", "owner_id"),
			entity.Define("items", entity.EntityConfig{Table: "items", Fields: strF("list_id"), Relations: []entity.Relation{entity.BelongsTo("list", "lists", "list_id").OnDeleteAction(entity.OnDeleteSetNull)}}.WithTimestamps(false)))
		execSQL(t, db, `INSERT INTO lists (id, owner_id) VALUES ('l1','u1')`, `INSERT INTO items (id, list_id) VALUES ('i1','l1')`)
		mustErase(t, app, "u1")
		wantTableIDs(t, db, "items", "i1")
		list := privVal[sql.NullString](t, db, `SELECT list_id FROM items WHERE id = 'i1'`)
		checkFalsef(t, list.Valid, "items.list_id = %q, want NULL", list.String)
	})
}

// A declared RESTRICT (or NO ACTION) means another user's child row blocks
// the parent's delete. Erasure refuses instead of deleting that row first,
// in a dry run too, and changes nothing.
func TestEraseRefusesRestrictChild(t *testing.T) {
	for _, action := range restrictActions {
		t.Run(string(action), func(t *testing.T) {
			forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
				app := newRestrictApp(t, db, action)
				execSQL(t, db, `INSERT INTO lists (id, owner_id) VALUES ('l1','u1'), ('l2','u1')`, `INSERT INTO tasks (id, owner_id, list_id) VALUES ('i1','u2','l1')`)
				for _, opts := range [][]EraseOption{{WithEraseDryRun()}, nil} {
					err := eraseErr(app, "u1", opts...)
					wantErrContains(t, err, "tasks.list")
					checkErrContains(t, err, `"tasks"`)
				}
				wantTableIDs(t, db, "lists", "l1", "l2")
				wantTableIDs(t, db, "tasks", "i1")
			})
		})
	}
}

// A RESTRICT relation with nothing to block erases normally, and so does
// one whose only child rows are the user's own, deleted first. tasks sorts
// after lists, so only the RESTRICT edge puts its rows first.
func TestEraseRestrictWithoutBlockers(t *testing.T) {
	for _, action := range restrictActions {
		t.Run(string(action), func(t *testing.T) {
			forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
				app := newRestrictApp(t, db, action)
				execSQL(t, db, `INSERT INTO lists (id, owner_id) VALUES ('l1','u1'), ('l2','u1'), ('l3','u2')`, `INSERT INTO tasks (id, owner_id, list_id) VALUES ('i1','u1','l1'), ('i3','u2','l3')`)
				rep := mustErase(t, app, "u1")
				wantTableIDs(t, db, "lists", "l3")
				wantTableIDs(t, db, "tasks", "i3")
				checkEq(t, rep.TotalErased(), 3)
				checkEq(t, len(rep.Cascaded), 0)
			})
		})
	}
}

// Pivot rows linking an erased row go with it, and are reported.
func TestEraseDeletesPivotRows(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := newPivotApp(t, db)
		execSQL(t, db, `INSERT INTO posts (id, owner_id, title) VALUES ('p1','u1','a'), ('p2','u2','b')`, `INSERT INTO tags (id, name) VALUES ('t1','go'), ('t2','sql')`, `INSERT INTO post_tags (post_id, tag_id) VALUES ('p1','t1'), ('p1','t2'), ('p2','t1')`)
		rep := mustErase(t, app, "u1")
		checkEq(t, countAll(t, db, "post_tags"), 1)
		wantTableIDs(t, db, "tags", "t1", "t2")
		r, ok := cascadeResult(rep, "post_tags")
		checkTruef(t, ok && r.RowsAffected == 2, "Cascaded[post_tags] = %+v", r)
	})
}

// The audit trail keeps its rows but loses the erased user's data: the
// diff of every row the user acted in, and of every row that records an
// erased row, is replaced by the erasure marker.
func TestEraseScrubsAuditDiff(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := NewApp(WithDB(db), WithoutDefaultMiddleware())
		app.Entity("notes", entity.EntityConfig{Table: "notes", Scope: &entity.ScopeConfig{OwnerField: "owner_id"}, Fields: []schema.Field{{Name: "body", Type: schema.String, Required: true}, {Name: "owner_id", Type: schema.String}}}.WithTimestamps(false))
		mustAutoMigrate(t, db, app)
		app.WithAuditLog(AuditConfig{})
		prev := owner.GetExtractor()
		owner.SetExtractor(func(ctx context.Context) (any, bool) {
			if u, ok := handler.GetUser(ctx); ok && u != nil {
				return u.(*auditActorUser).GetID(), true
			}
			return nil, false
		})
		t.Cleanup(func() { owner.SetExtractor(prev) })
		wantStatus(t, serveReq(t, app.Router(), http.MethodPost, "/notes", `{"body":"my private diary"}`, withJSON(), withReqCtx(handler.SetUser(context.Background(), &auditActorUser{id: "u1"}))), http.StatusCreated)
		noteID := privVal[string](t, db, `SELECT id FROM notes`)
		execSQL(t, db,
			`INSERT INTO audit_log (id, entity, op, record_id, actor_id, created_at, diff) VALUES ('adm1', 'notes', 'update', '`+noteID+`', 'admin', '2024-01-01T00:00:00Z', '{"new":{"body":"my private diary, edited","owner_id":"u1"}}')`,
			`INSERT INTO audit_log (id, entity, op, record_id, actor_id, created_at, diff) VALUES ('oth1', 'notes', 'create', 'n-other', 'u2', '2024-01-01T00:00:00Z', '{"new":{"body":"u2 stuff"}}')`)
		leaks := func() (out []string) {
			for _, diff := range sqltest.Column(t, db, `SELECT id || ': ' || diff FROM audit_log WHERE diff IS NOT NULL`) {
				if strings.Contains(diff, "u1") || strings.Contains(diff, "my private diary") {
					out = append(out, diff)
				}
			}
			return out
		}
		wantFalsef(t, len(leaks()) < 2, "fixture leaks = %v", leaks())
		rep := mustErase(t, app, "u1")
		checkEq(t, len(leaks()), 0)
		wantAuditDiffs(t, db, map[string]string{"adm1": erasedAuditDiff})
		checkContains(t, privVal[string](t, db, `SELECT diff FROM audit_log WHERE id = 'oth1'`), "u2 stuff")
		checkFalsef(t, rep.Audit == nil || rep.Audit.RowsAffected != 2, "report.Audit = %+v", rep.Audit)
		checkEq(t, countAll(t, db, "audit_log"), 3)
	})
}

// TestEraseUserData is the red-first scenario: erase one user across all owned
// entities + battery tables, leave the other user and the audit trail intact,
// stay idempotent, and report dry-run counts that match a real run.
func TestEraseUserData(t *testing.T) {
	app, db := newEraseTestApp(t)
	seedFullEraseFixture(t, db)
	datexport.Reset(t)
	datexport.RegisterEraser(datexport.DataEraser{Name: "auth_sessions", Source: "auth", Table: "auth_sessions", Column: "user_id", Mode: datexport.EraseDelete})
	regEmailEraser()
	datexport.RegisterEraser(datexport.DataEraser{Name: "user_prefs", Source: "test", Table: "user_prefs", Column: "user_id", Mode: datexport.EraseAnonymize, ScrubColumns: []string{"pref_value"}, Tombstone: "[scrubbed]"})
	report := mustErase(t, app, "u1")
	wantCounts(t, db, "documents", "owner_id", map[string]int{"u1": 0, "u2": 1})
	wantCounts(t, db, "notes", "owner_id", map[string]int{"u1": 0, "u2": 1})
	wantCounts(t, db, "auth_sessions", "user_id", map[string]int{"u1": 0, "u2": 1})
	wantCounts(t, db, "auth_users", "id", map[string]int{"u1": 0, "u2": 1})
	wantCounts(t, db, "user_prefs", "pref_value", map[string]int{"[scrubbed]": 1, "secret-pref-2": 1})
	checkEq(t, countAll(t, db, "tags"), 1)
	checkEq(t, countAll(t, db, "user_prefs"), 2)
	checkEq(t, countAll(t, db, "audit_log"), 4)
	checkTrue(t, equalStringSlices(sqltest.Column(t, db, "SELECT COALESCE(actor_id, '') FROM audit_log ORDER BY id"), []string{"[erased]", "[erased]", "u2", ""}))
	checkEq(t, privVal[string](t, db, "SELECT record_id FROM audit_log WHERE id = 'a1'"), "u1")
	checkFalsef(t, report.DryRun || report.TotalErased() != 9 || len(report.Entities) != 2 || len(report.Batteries) != 3 || report.Audit == nil || report.Audit.RowsAffected != 2, "report = %+v", report)
	checkEq(t, mustErase(t, app, "u1").TotalErased(), 0)
	beforeDocs, beforeAudit := countWhere(t, db, "documents", "owner_id", "u2"), countWhere(t, db, "audit_log", "actor_id", "u2")
	dry := mustErase(t, app, "u2", WithEraseDryRun())
	checkTrue(t, dry.DryRun)
	checkEq(t, dry.TotalErased(), 6)
	checkEq(t, countWhere(t, db, "documents", "owner_id", "u2"), beforeDocs)
	checkEq(t, countWhere(t, db, "audit_log", "actor_id", "u2"), beforeAudit)
	checkEq(t, countWhere(t, db, "user_prefs", "pref_value", "secret-pref-2"), 1)
}

// TestEraseUserData_NilSafe guards the nil-App / nil-DB entry guards.
func TestEraseUserData_NilSafe(t *testing.T) {
	wantErr(t, eraseErr((*App)(nil), "u1"), "nil App")
	wantErr(t, eraseErr(&App{}, "u1"), "nil DB")
}

// An empty user id must be refused before any statement runs: WHERE
// owner = ” matches every unowned row, so a host that calls this after
// failing to resolve the caller would wipe them.
func TestEraseUserData_RejectsEmptyUserID(t *testing.T) {
	app, _ := newEraseTestApp(t)
	for _, id := range []string{"", "   "} {
		wantEraseAndDryErr(t, app, id)
	}
}

// Erasure must delete children before parents: the generated foreign keys
// carry no ON DELETE CASCADE, so a lexical order that hits the parent first
// makes the whole transaction roll back and erases nothing.
func TestEraseUserData_ChildBeforeParentFKOrder(t *testing.T) {
	db := openSQLiteMem(t)
	execSQL(t, db, `PRAGMA foreign_keys = ON`, `CREATE TABLE accounts (id TEXT PRIMARY KEY, owner_id TEXT)`, `CREATE TABLE posts (id TEXT PRIMARY KEY, owner_id TEXT, account_id TEXT REFERENCES accounts(id))`, `INSERT INTO accounts VALUES ('a1','u1')`, `INSERT INTO posts VALUES ('p1','u1','a1')`)
	app := NewApp(WithDB(db))
	mustOK(t, app.Registry.Register(ownedEnt("accounts", "owner_id")))
	mustOK(t, app.Registry.Register(entity.Define("posts", entity.EntityConfig{Table: "posts", Scope: &entity.ScopeConfig{OwnerField: "owner_id"}, Fields: strF("owner_id", "account_id"), Relations: []entity.Relation{entity.BelongsTo("account", "accounts", "account_id")}})))
	mustErase(t, app, "u1")
	checkEq(t, countAll(t, db, "accounts"), 0)
	checkEq(t, countAll(t, db, "posts"), 0)
}

// The audit-plane options are part of the public erasure surface: a host
// that renamed audit_log via AuditConfig.Table must be able to point the
// erasure at it, and to choose the tombstone written into actor_id.
func TestEraseUserData_AuditTableAndTombstoneOptions(t *testing.T) {
	app, db := newEraseTestApp(t)
	execSQL(t, db, `CREATE TABLE compliance_trail (actor_id TEXT, record_id TEXT)`, `INSERT INTO compliance_trail VALUES ('u1','r1'), ('u2','r2')`)
	rep := mustErase(t, app, "u1", WithEraseAuditTable("compliance_trail"), WithEraseAuditTombstone("<gone>"))
	wantFalsef(t, rep.Audit == nil || rep.Audit.RowsAffected != 1, "audit = %+v", rep.Audit)
	checkEq(t, privVal[string](t, db, `SELECT actor_id FROM compliance_trail WHERE record_id = 'r1'`), "<gone>")
	checkEq(t, privVal[string](t, db, `SELECT actor_id FROM compliance_trail WHERE record_id = 'r2'`), "u2")
}

// Erasure failures must surface, not silently report zero: a missing owner
// column (a schema/registry mismatch) has to abort the transaction so a
// compliance caller never records a "successful" erasure that erased nothing.
func TestEraseUserData_ErrorsOnMissingOwnerColumn(t *testing.T) {
	app, db := newEraseTestApp(t)
	execSQL(t, db, `DROP TABLE documents`, `CREATE TABLE documents (id TEXT PRIMARY KEY, title TEXT)`)
	wantEraseAndDryErr(t, app, "u1")
}

// A registered eraser pointing at a column the table does not have must
// fail loudly for the same reason the entity plane does: on SQLite the
// quoted unknown identifier degrades to a string literal, so the erasure
// would report success having matched nothing.
func TestEraseUserData_ErrorsOnMissingEraserColumn(t *testing.T) {
	app, db := newEraseTestApp(t)
	execSQL(t, db, `CREATE TABLE plugin_rows (id TEXT PRIMARY KEY, note TEXT)`)
	regEraser(t, datexport.DataEraser{Name: "plugin_rows", Source: "test", Table: "plugin_rows", Column: "user_id", Mode: datexport.EraseDelete})
	wantEraseAndDryErr(t, app, "u1")
}

// An anonymizing eraser with no ScrubColumns is a misconfiguration, not a
// no-op: it would report rows "erased" while leaving them intact.
func TestEraseUserData_AnonymizeRequiresScrubColumns(t *testing.T) {
	app, db := newEraseTestApp(t)
	execSQL(t, db, `CREATE TABLE trace_rows (user_id TEXT, detail TEXT)`, `INSERT INTO trace_rows VALUES ('u1','d')`)
	regEraser(t, datexport.DataEraser{Name: "trace_rows", Source: "test", Table: "trace_rows", Column: "user_id", Mode: datexport.EraseAnonymize})
	wantErr(t, eraseErr(app, "u1"), "anonymize with no ScrubColumns succeeded")
	checkEq(t, countAll(t, db, "trace_rows"), 1)
}

// A relation cycle must not hang the ordering pass, it degrades to the
// input (lexical) order, which is the best available answer.
func TestOrderChildrenFirst_CycleDegradesToInputOrder(t *testing.T) {
	app := NewApp()
	mustOK(t, app.Registry.Register(entity.Define("a", entity.EntityConfig{Table: "a", Scope: &entity.ScopeConfig{OwnerField: "owner_id"}, Relations: []entity.Relation{entity.BelongsTo("b", "b", "b_id")}})))
	mustOK(t, app.Registry.Register(entity.Define("b", entity.EntityConfig{Table: "b", Scope: &entity.ScopeConfig{OwnerField: "owner_id"}, Relations: []entity.Relation{entity.BelongsTo("a", "a", "a_id")}})))
	got := orderTables([]string{"a", "b"}, mustVal(app.buildDataGraph())(t).edges, false)
	wantEq(t, len(got), 2)
	wantTrue(t, got[0] != got[1], "duplicate table in cycle order")
}

// The battery plane's anonymize path, end to end: scrub columns are set to
// the tombstone AND the match column is cut, which is what makes a re-run
// idempotent by count.
func TestEraseUserData_AnonymizeEraserScrubsAndIsIdempotent(t *testing.T) {
	app, db := newEraseTestApp(t)
	execSQL(t, db, `CREATE TABLE tickets (user_id TEXT, email TEXT, body TEXT)`, `INSERT INTO tickets VALUES ('u1','a@x.test','hello'), ('u2','b@x.test','hi')`)
	regEraser(t, datexport.DataEraser{Name: "tickets", Source: "test", Table: "tickets", Column: "user_id", ScrubColumns: []string{"email"}, Mode: datexport.EraseAnonymize})
	b, _ := eraseBattery(mustErase(t, app, "u1"), "tickets")
	checkEq(t, b.RowsAffected, 1)
	checkEq(t, b.Mode, "anonymize")
	var email, user string
	must(t, db.QueryRow(`SELECT user_id, email FROM tickets WHERE body = 'hello'`).Scan(&user, &email))
	checkFalse(t, email == "a@x.test" || user == "u1", "scrub or match column still linked")
	checkEq(t, batteryRows(mustErase(t, app, "u1"), "tickets"), 0)
	checkEq(t, privVal[string](t, db, `SELECT email FROM tickets WHERE body = 'hi'`), "b@x.test")
}

// A registered eraser whose table does not exist is skipped, not fatal: a
// battery may be imported without its schema ever being created. The
// entity plane and audit plane still run.
func TestEraseUserData_AbsentEraserTableIsSkipped(t *testing.T) {
	app, _ := newEraseTestApp(t)
	regEraser(t, datexport.DataEraser{Name: "never_created", Source: "test", Table: "never_created", Column: "user_id", Mode: datexport.EraseDelete})
	rep := mustErase(t, app, "u1")
	checkEq(t, batteryRows(rep, "never_created"), -1)
	checkFalse(t, len(rep.Entities) == 0)
	mustErase(t, app, "u2", WithEraseDryRun())
}

// The report's TotalErased sums every plane, the number a compliance log
// records.
func TestEraseReport_TotalErasedSumsAllPlanes(t *testing.T) {
	checkEq(t, (EraseReport{Entities: []EraseTableResult{{RowsAffected: 2}, {RowsAffected: 3}}, Batteries: []EraseTableResult{{RowsAffected: 4}}, Audit: &EraseTableResult{RowsAffected: 5}}).TotalErased(), 14)
	checkEq(t, (EraseReport{}).TotalErased(), 0)
}

// requireColumn's contract, exercised directly: present column passes,
// missing column errors naming both table and column, and an absent table
// defers to the caller's existence probe rather than erroring here.
func TestRequireColumn(t *testing.T) {
	db, ctx := openSQLiteMem(t), context.Background()
	execSQL(t, db, `CREATE TABLE t (id TEXT PRIMARY KEY, owner_id TEXT)`)
	wantNoErr(t, requireColumn(ctx, db, "t", "owner_id", migrate2.DialectSQLite))
	wantNoErr(t, requireColumn(ctx, db, "t", "OWNER_ID", migrate2.DialectSQLite))
	err := requireColumn(ctx, db, "t", "nope", migrate2.DialectSQLite)
	wantErrContains(t, err, `"t"`)
	checkErrContains(t, err, `"nope"`)
	wantNoErr(t, requireColumn(ctx, db, "absent_table", "any", migrate2.DialectSQLite))
}

// A failure partway through the erasure must roll the whole thing back:
// a partially-erased user is neither erased nor intact, and the report must
// not claim rows that no longer exist.
func TestEraseUserData_RollsBackOnMidFlightFailure(t *testing.T) {
	app, db := newEraseTestApp(t)
	seedFullEraseFixture(t, db)
	execSQL(t, db, `CREATE TABLE locked_rows (user_id TEXT, note TEXT)`, `INSERT INTO locked_rows VALUES ('u1','keep')`, `CREATE TRIGGER no_delete BEFORE DELETE ON locked_rows BEGIN SELECT RAISE(ABORT, 'deletion refused'); END`)
	regEraser(t, datexport.DataEraser{Name: "locked_rows", Source: "test", Table: "locked_rows", Column: "user_id", Mode: datexport.EraseDelete})
	before := countAll(t, db, "documents")
	wantFalse(t, before == 0)
	wantErr(t, eraseErr(app, "u1"), "refused delete succeeded")
	checkEq(t, countAll(t, db, "documents"), before)
	checkEq(t, countAll(t, db, "locked_rows"), 1)
}

// A user's magic-link tokens are erased via the email identity, while another
// user's tokens survive. This is the gap the seam exists to close: pre-seam the
// token table was unreachable (keyed by email; the eraser receives only the
// user id) and the tokens silently survived, letting a pre-erasure magic link
// re-create the account after erasure.
func TestEraseUserData_EmailIdentityErasesMagicLinkTokens(t *testing.T) {
	app, db := newMagicLinkApp(t, `INSERT INTO auth_users (id, email) VALUES ('u1','u1@x.test'),('u2','u2@x.test')`, `INSERT INTO magic_link_tokens (token, email, expires_at) VALUES ('t1','u1@x.test',0),('t1b','u1@x.test',0),('t2','u2@x.test',0)`)
	rep := mustErase(t, app, "u1")
	wantCounts(t, db, "magic_link_tokens", "email", map[string]int{"u1@x.test": 0, "u2@x.test": 1})
	wantCounts(t, db, "auth_users", "id", map[string]int{"u1": 0, "u2": 1})
	checkEq(t, batteryRows(rep, "magic_link_tokens"), 2)
}

// ValuePrefix is prepended to the bound value on both bind paths: the
// resolved identity and the plain user id.
func TestEraseValuePrefixBindsTaggedRows(t *testing.T) {
	app, db := newMagicLinkDB(t, `INSERT INTO auth_users (id, email) VALUES ('u1','u1@x.test'),('u2','u2@x.test')`, `INSERT INTO magic_link_tokens (token, email, expires_at) VALUES ('a','magiclink:u1@x.test',0),('b','pwreset:u1',0),('c','u1@x.test',0),('d','magiclink:u2@x.test',0),('e','pwreset:u2',0)`)
	datexport.Reset(t)
	regEmailResolver()
	datexport.RegisterEraser(datexport.DataEraser{Name: "ml", Source: "auth", Table: "magic_link_tokens", Column: "email", Mode: datexport.EraseDelete, Identity: datexport.IdentityEmail, ValuePrefix: "magiclink:"})
	datexport.RegisterEraser(datexport.DataEraser{Name: "reset", Source: "auth", Table: "magic_link_tokens", Column: "email", Mode: datexport.EraseDelete, ValuePrefix: "pwreset:"})
	mustErase(t, app, "u1")
	wantCounts(t, db, "magic_link_tokens", "email", map[string]int{"magiclink:u1@x.test": 0, "pwreset:u1": 0, "u1@x.test": 1, "magiclink:u2@x.test": 1, "pwreset:u2": 1})
}

// A table that stores a transformed key names the transformation with
// Spell: the eraser binds what Spell returns for the identity, not the
// identity itself, so a row stored under a digest is erased too.
func TestEraseSpellBindsTransformedRows(t *testing.T) {
	app, db := newMagicLinkDB(t, `INSERT INTO auth_users (id, email) VALUES ('u1','u1@x.test'),('u2','u2@x.test')`, `INSERT INTO magic_link_tokens (token, email, expires_at) VALUES ('a','sha-u1@x.test',0),('b','sha-u2@x.test',0),('c','u1@x.test',0)`)
	datexport.Reset(t)
	regEmailResolver()
	datexport.RegisterEraser(datexport.DataEraser{Name: "digested", Source: "auth", Table: "magic_link_tokens", Column: "email", Mode: datexport.EraseDelete, Identity: datexport.IdentityEmail, Spell: func(email string) string { return "sha-" + email }})
	mustErase(t, app, "u1")
	wantCounts(t, db, "magic_link_tokens", "email", map[string]int{"sha-u1@x.test": 0, "sha-u2@x.test": 1, "u1@x.test": 1})
}

// Spell applies to the user id as it does to any other identity: an
// eraser keyed on a transformed user id binds what Spell returns for it.
func TestEraseSpellAppliesToUserID(t *testing.T) {
	app, db := newMagicLinkDB(t, `INSERT INTO auth_users (id, email) VALUES ('u1','u1@x.test'),('u2','u2@x.test')`, `INSERT INTO magic_link_tokens (token, email, expires_at) VALUES ('a','sha-u1',0),('b','sha-u2',0),('c','u1',0)`)
	datexport.Reset(t)
	datexport.RegisterEraser(datexport.DataEraser{Name: "digested", Source: "auth", Table: "magic_link_tokens", Column: "email", Mode: datexport.EraseDelete, Spell: func(id string) string { return "sha-" + id }})
	mustErase(t, app, "u1")
	wantCounts(t, db, "magic_link_tokens", "email", map[string]int{"sha-u1": 0, "sha-u2": 1, "u1": 1})
}

// A second erasure is idempotent. After the first erase the user row is gone,
// so the email identity CANNOT be resolved, the magic-link eraser is SKIPPED
// (not failed), the user-id erasers match zero rows, and the report carries
// zero with no error. An unresolvable identity is "nothing left to match", not
// a failure.
func TestEraseUserData_EmailIdentityIdempotentSecondRun(t *testing.T) {
	app, _ := newMagicLinkApp(t, `INSERT INTO auth_users (id, email) VALUES ('u1','u1@x.test')`, `INSERT INTO magic_link_tokens (token, email, expires_at) VALUES ('t1','u1@x.test',0)`)
	mustErase(t, app, "u1")
	rep := mustErase(t, app, "u1")
	checkEq(t, rep.TotalErased(), 0)
	checkTruef(t, slices.Contains(rep.Skipped, "magic_link_tokens"), "Skipped = %v", rep.Skipped)
}

// Dry-run takes the SAME resolution path as a real erase, it resolves the
// email, counts the token rows that would be deleted, and leaves the DB
// untouched.
func TestEraseUserData_EmailIdentityDryRunCounts(t *testing.T) {
	app, db := newMagicLinkApp(t, `INSERT INTO auth_users (id, email) VALUES ('u1','u1@x.test')`, `INSERT INTO magic_link_tokens (token, email, expires_at) VALUES ('t1','u1@x.test',0),('t1b','u1@x.test',0)`)
	rep := mustErase(t, app, "u1", WithEraseDryRun())
	checkTrue(t, rep.DryRun)
	checkEq(t, batteryRows(rep, "magic_link_tokens"), 2)
	checkEq(t, countWhere(t, db, "magic_link_tokens", "email", "u1@x.test"), 2)
	checkEq(t, countWhere(t, db, "auth_users", "id", "u1"), 1)
}

// An eraser that declares a non-user-id identity with NO registered resolver
// must FAIL LOUD, an unresolvable declared identity means the erasure is
// incomplete, and silently-incomplete is the failure mode this primitive
// exists to prevent. Both real and dry-run paths must fail.
func TestEraseUserData_IdentityWithoutResolverFailsLoud(t *testing.T) {
	app, _ := newMagicLinkDB(t, `INSERT INTO auth_users (id, email) VALUES ('u1','u1@x.test')`)
	datexport.Reset(t)
	datexport.RegisterEraser(datexport.DataEraser{Name: "magic_link_tokens", Source: "auth", Table: "magic_link_tokens", Column: "email", Mode: datexport.EraseDelete, Identity: datexport.IdentityEmail})
	wantEraseAndDryErr(t, app, "u1")
}

// The resolved value is BOUND, not interpolated into SQL. An email containing
// a single quote (o'brien@x.test) must erase correctly, neither breaking the
// statement nor injecting past the match. Interpolating it would syntax-error
// the DELETE or delete more than intended.
func TestEraseUserData_EmailIdentityBindsQuotedValue(t *testing.T) {
	app, db := newMagicLinkApp(t)
	privExec(t, db, `INSERT INTO auth_users (id, email) VALUES ('u1',$1),('u2',$2)`, "o'brien@x.test", "u2@x.test")
	privExec(t, db, `INSERT INTO magic_link_tokens (token, email, expires_at) VALUES ($1,$3,0),($2,$4,0)`, "tok-u1", "tok-u2", "o'brien@x.test", "u2@x.test")
	mustErase(t, app, "u1")
	wantCounts(t, db, "magic_link_tokens", "email", map[string]int{"o'brien@x.test": 0, "u2@x.test": 1})
}

// A user row stored before canonicalization still reaches its tokens,
// which hold the canonical address: the resolver's Canonicalize rewrites
// the bound value. One returning "" binds the raw value.
func TestEraseUserData_EmailIdentityCanonicalizes(t *testing.T) {
	app, db := newMagicLinkDB(t, `INSERT INTO auth_users (id, email) VALUES ('u1','Mixed@X.test'),('u2','Raw@X.test'),('u3','other@x.test')`, `INSERT INTO magic_link_tokens (token, email, expires_at) VALUES ('a','magiclink:mixed@x.test',0),('b','magiclink:Raw@X.test',0),('c','magiclink:other@x.test',0)`)
	datexport.Reset(t)
	datexport.RegisterIdentityResolver(datexport.IdentityEmail, datexport.DataIdentityResolver{
		Table: "auth_users", IDColumn: "id", ValueColumn: "email",
		Canonicalize: func(s string) string {
			if strings.HasPrefix(s, "Raw") {
				return ""
			}
			return strings.ToLower(s)
		},
	})
	datexport.RegisterEraser(datexport.DataEraser{Name: "ml", Source: "auth", Table: "magic_link_tokens", Column: "email", Mode: datexport.EraseDelete, Identity: datexport.IdentityEmail, ValuePrefix: "magiclink:"})
	mustErase(t, app, "u1")
	mustErase(t, app, "u2")
	wantCounts(t, db, "magic_link_tokens", "email", map[string]int{"magiclink:mixed@x.test": 0, "magiclink:Raw@X.test": 0, "magiclink:other@x.test": 1})
}

// A store eraser with EraseResolved gets the identities the erasure
// resolved before its SQL part deleted the user row they come from.
func TestEraseUserData_StoreEraserGetsResolvedIdentities(t *testing.T) {
	app, db := newMagicLinkApp(t, `INSERT INTO auth_users (id, email) VALUES ('u1','u1@x.test')`)
	got := captureResolvedStore(t, "mem")
	mustErase(t, app, "u1", WithEraseDryRun())
	mustErase(t, app, "u1")
	wantEq(t, len(*got), 2)
	for _, u := range *got {
		wantEq(t, u.ID, "u1")
		wantEmailEq(t, u, "u1@x.test")
	}
	wantEq(t, countWhere(t, db, "auth_users", "id", "u1"), 0)
}

// A store eraser that fails gets the same identities on the retry, though
// the first run's SQL part deleted the user row they were read from; once
// every store erased, nothing of them is kept.
func TestEraseUserData_RetryKeepsResolvedIdentities(t *testing.T) {
	app, db := newMagicLinkApp(t, `INSERT INTO auth_users (id, email) VALUES ('u1','u1@x.test')`)
	fail := true
	got := flakyResolvedStore(t, "flaky", &fail)
	wantErr(t, eraseErr(app, "u1"))
	wantEq(t, countWhere(t, db, "auth_users", "id", "u1"), 0)
	fail = false
	mustErase(t, app, "u1")
	wantEq(t, len(*got), 2)
	wantEmailEq(t, (*got)[1], "u1@x.test")
	wantEq(t, countRet(t, db, "user_id", "u1"), 0)
}

// The identities a failed erasure keeps belong to its tenant: another
// tenant's erasure of the same user id never reads them.
func TestEraseUserData_KeptIdentitiesArePerTenant(t *testing.T) {
	app, _ := newMagicLinkApp(t, `INSERT INTO auth_users (id, email) VALUES ('u1','u1@a.test')`)
	fail := true
	got := flakyResolvedStore(t, "flaky", &fail)
	wantErr(t, eraseErr(app, "u1", WithEraseTenant("a")))
	fail = false
	mustErase(t, app, "u1", WithEraseTenant("b"))
	wantEmailAbsent(t, (*got)[1], "tenant b got tenant a's kept identity")
	mustErase(t, app, "u1", WithEraseTenant("a"))
	wantEmailEq(t, (*got)[2], "u1@a.test")
}

// An erasure whose store erasers all succeed writes nothing for a retry
// and needs no DDL: the kept-identities table is not created.
func TestEraseUserData_SuccessKeepsNoIdentities(t *testing.T) {
	app, db := newMagicLinkApp(t, `INSERT INTO auth_users (id, email) VALUES ('u1','u1@x.test')`)
	captureResolvedStore(t, "ok")
	mustErase(t, app, "u1")
	wantEq(t, queryInt(t, db, `SELECT COUNT(*) FROM sqlite_master WHERE name = ?`, eraseIdentitiesTable), 0)
}

// A kept identity past its expiry is not handed to a retry.
func TestEraseUserData_KeptIdentitiesExpire(t *testing.T) {
	app, db := newMagicLinkApp(t)
	got := captureResolvedStore(t, "late")
	seedRet(t, db, "late", "u1@x.test", -time.Hour)
	mustErase(t, app, "u1")
	wantEmailAbsent(t, (*got)[0], "expired kept identity reached store")
}

// The auth stores create a configured "Members" as the folded members, as
// AutoMigrate does. The SQLite existence probe compared sqlite_master's
// name with case, so the eraser registered under "Members" was skipped and
// the erasure reported success with the account still there.
func TestEraseFindsFoldedTable(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		execSQL(t, db, `CREATE TABLE members (id TEXT PRIMARY KEY, email TEXT)`, `INSERT INTO members (id, email) VALUES ('u1', 'a@x.test'), ('u2', 'b@x.test')`)
		regEraser(t, datexport.DataEraser{Name: "fold_members", Source: "test", Table: "Members", Column: "id", Mode: datexport.EraseDelete})
		mustErase(t, NewApp(WithDB(db)), "u1")
		wantEq(t, queryInt(t, db, `SELECT COUNT(*) FROM members WHERE id = 'u1'`), 0)
	})
}

// EraseRemoveMember takes the erased user out of every JSON array that
// lists them and leaves the rows, the other members and the rows that
// never listed them alone. A second run changes nothing.
func TestEraseRemoveMemberDropsTheUser(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		execSQL(t, db, `CREATE TABLE cohorts (key TEXT PRIMARY KEY, kind TEXT NOT NULL, users TEXT NOT NULL)`,
			`INSERT INTO cohorts VALUES ('a','flag','["u1","u2"]'), ('b','flag','["u2"]'), ('c','flag','["u1"]'), ('d','flag','[]'), ('e','other','["u1"]'), ('f','flag','["u10","u1x"]')`)
		regEraser(t, datexport.DataEraser{Name: "cohorts", Source: "test", Table: "cohorts", Column: "users", Mode: datexport.EraseRemoveMember, Where: []datexport.Equals{{Column: "kind", Value: "flag"}}})
		app := NewApp(WithDB(db))
		b, _ := eraseBattery(mustErase(t, app, "u1"), "cohorts")
		checkEq(t, b.RowsAffected, 2)
		checkEq(t, b.Mode, "remove")
		wantMembersRows(t, db, "cohorts", map[string][]string{"a": {"u2"}, "b": {"u2"}, "c": {}, "d": {}, "e": {"u1"}, "f": {"u10", "u1x"}})
		checkEq(t, batteryRows(mustErase(t, app, "u1"), "cohorts"), 0)
	})
}

// With a MemberSeparator, a member is matched by the part after its first
// separator: a qualified "acme:u1" goes with the bare "u1", while a member
// whose qualifier merely spells the value ("u1:other") or whose value only
// ends in it ("x:acme:u1") stays. The Where conditions still narrow the
// rows, their placeholders following the separator's.
func TestEraseRemoveMemberQualified(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		execSQL(t, db, `CREATE TABLE qcohorts (key TEXT PRIMARY KEY, kind TEXT NOT NULL, users TEXT NOT NULL)`,
			`INSERT INTO qcohorts VALUES ('a','flag','["acme:u1","u1",":u1","acme:u2","u1:other","x:acme:u1","b%3Ac:u1"]'), ('b','flag','["acme:u10"]'), ('c','other','["acme:u1"]')`)
		regEraser(t, datexport.DataEraser{Name: "qcohorts", Source: "test", Table: "qcohorts", Column: "users", Mode: datexport.EraseRemoveMember, MemberSeparator: ":", Where: []datexport.Equals{{Column: "kind", Value: "flag"}}})
		mustErase(t, NewApp(WithDB(db)), "u1")
		wantMembersRows(t, db, "qcohorts", map[string][]string{"a": {"acme:u2", "u1:other", "x:acme:u1"}, "b": {"acme:u10"}, "c": {"acme:u1"}})
	})
}

// An erasure that carries a tenant (WithEraseTenant, or the tenant the
// request's context resolved) removes only that tenant's entry for the
// user and the bare forms. User ids are per tenant, so erasing acme's u1
// used to take "beta:u1", another tenant's user, off the list too. A
// tenant id holding the separator or '%' is matched in featureflag's
// escaped spelling. WithEraseTenant("") overrides a context tenant and
// erases every tenant's entry, the behaviour with no tenant at all.
func TestEraseRemoveMemberTenantScoped(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		ctx, odd := context.Background(), featureflag.UserEntry("a:b%c", "u1")
		seed := `["acme:u1","beta:u1","u1",":u1","acme:u2","` + odd + `","x:acme:u1"]`
		execSQL(t, db, `CREATE TABLE tcohorts (key TEXT PRIMARY KEY, users TEXT NOT NULL)`)
		regEraser(t, datexport.DataEraser{Name: "tcohorts", Source: "test", Table: "tcohorts", Column: "users", Mode: datexport.EraseRemoveMember, MemberSeparator: ":"})
		app := NewApp(WithDB(db))
		for _, tc := range []struct {
			name string
			ctx  context.Context
			opts []EraseOption
			want []string
		}{
			{"option", ctx, []EraseOption{WithEraseTenant("acme")}, []string{"beta:u1", "acme:u2", odd, "x:acme:u1"}},
			{"request tenant", handler.SetTenantID(ctx, "acme"), nil, []string{"beta:u1", "acme:u2", odd, "x:acme:u1"}},
			{"escaped tenant", ctx, []EraseOption{WithEraseTenant("a:b%c")}, []string{"acme:u1", "beta:u1", "acme:u2", "x:acme:u1"}},
			{"explicit no tenant wins over the request's", handler.SetTenantID(ctx, "acme"), []EraseOption{WithEraseTenant("")}, []string{"acme:u2", "x:acme:u1"}},
			{"no tenant: every tenant", ctx, nil, []string{"acme:u2", "x:acme:u1"}},
		} {
			resetMembers(t, db, "tcohorts", seed)
			mustf(t, err2(app.EraseUserData(tc.ctx, "u1", tc.opts...)), "%s", tc.name)
			checkTruef(t, slices.Equal(readMembers(t, db, "tcohorts"), tc.want), "%s: got %v, want %v", tc.name, readMembers(t, db, "tcohorts"), tc.want)
		}
	})
}

// A list written before tenant-qualified entries held bare user ids, so a
// user id with a ':' ("google:42") sits there whole. Erasing that user
// removes the entry, whatever tenant the erasure carries: it used to
// compare only the part after the first ':' ("42") and left the erased
// user's id behind. Erasing user 42 of tenant acme leaves it: under
// either reading it is not acme's user 42.
func TestEraseRemoveMemberLegacyColonEntry(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		execSQL(t, db, `CREATE TABLE lcohorts (key TEXT PRIMARY KEY, users TEXT NOT NULL)`)
		regEraser(t, datexport.DataEraser{Name: "lcohorts", Source: "test", Table: "lcohorts", Column: "users", Mode: datexport.EraseRemoveMember, MemberSeparator: ":"})
		app := NewApp(WithDB(db))
		for _, tc := range []struct {
			name, user string
			opts       []EraseOption
			want       []string
		}{
			{"legacy user, no tenant", "google:42", nil, []string{"42"}},
			{"legacy user, tenant acme", "google:42", []EraseOption{WithEraseTenant("acme")}, []string{"42"}},
			{"acme's user 42", "42", []EraseOption{WithEraseTenant("acme")}, []string{"google:42", "acme:google:42"}},
		} {
			resetMembers(t, db, "lcohorts", `["google:42","42","acme:google:42"]`)
			mustErase(t, app, tc.user, tc.opts...)
			checkTruef(t, slices.Equal(readMembers(t, db, "lcohorts"), tc.want), "%s: got %v, want %v", tc.name, readMembers(t, db, "lcohorts"), tc.want)
		}
	})
}

// The delete correlates the target table with its staging table. A table
// whose name is the staging alias must not resolve to the staging table
// inside the subquery: that compares staged keys with themselves, and
// every row of the table matches.
func TestEraseTableNamedLikeAlias(t *testing.T) { eraseOwnerTable(t, "d", "owner_id") }

// Erasure names a mixed-case owner-scoped table the way AutoMigrate's
// unquoted DDL stored it, so Postgres finds it.
func TestEraseMixedCaseEntity(t *testing.T) { eraseOwnerTable(t, "Notes", "OwnerID") }

// The audit log stores a record id with its control bytes stripped, so
// erasure matches the id in that spelling: an admin's audit copy of a row
// whose key holds a newline is scrubbed with the row.
func TestEraseAuditMatchesStrippedKey(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := NewApp(WithDB(db), WithoutDefaultMiddleware())
		app.Entity("notes", entity.EntityConfig{Table: "notes", Scope: &entity.ScopeConfig{OwnerField: "owner_id"}, Fields: strF("owner_id")}.WithTimestamps(false))
		mustAutoMigrate(t, db, app)
		app.WithAuditLog(AuditConfig{})
		privExec(t, db, `INSERT INTO notes (id, owner_id) VALUES ($1, 'u1')`, "a\nb")
		execSQL(t, db, `INSERT INTO audit_log (id, entity, op, record_id, actor_id, created_at, diff) VALUES ('adm1', 'notes', 'update', '`+sanitizeAuditField("a\nb")+`', 'admin', '2024-01-01T00:00:00Z', '{"new":{"body":"secret"}}')`)
		mustErase(t, app, "u1")
		wantAuditDiffs(t, db, map[string]string{"adm1": erasedAuditDiff})
	})
}

// EnsureAuditTable folds a custom table's name, and erasure names it the
// same way: AuditTrail is audittrail on Postgres.
func TestEraseMixedCaseAuditTable(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		mustf(t, EnsureAuditTable(db, "AuditTrail"), "EnsureAuditTable")
		execSQL(t, db, `INSERT INTO audittrail (id, entity, op, record_id, actor_id, created_at, diff) VALUES ('r1', 'notes', 'update', 'a', 'u1', '2024-01-01T00:00:00Z', '{"new":{"body":"secret"}}')`)
		mustErase(t, NewApp(WithDB(db), WithoutDefaultMiddleware()), "u1", WithEraseAuditTable("AuditTrail"))
		var actor, diff string
		must(t, db.QueryRow(`SELECT actor_id, diff FROM audittrail WHERE id = 'r1'`).Scan(&actor, &diff))
		checkFalsef(t, actor == "u1" || diff != erasedAuditDiff, "audit row = (%q, %q)", actor, diff)
	})
}

// Two comments that name each other: no insert order satisfies the
// constraint, so the restore inserts one with its reference empty and sets
// it once both rows exist.
func TestImportRestoresRowCycle(t *testing.T) {
	forEachRestore(t, newBlogApp, func(t *testing.T, db *sql.DB) {
		execSQL(t, db, `INSERT INTO posts (id, title) VALUES ('p1','hello')`, `INSERT INTO comments (id, post_id, parent_id) VALUES ('c1','p1',NULL)`, `INSERT INTO comments (id, post_id, parent_id) VALUES ('c2','p1','c1')`, `UPDATE comments SET parent_id = 'c2' WHERE id = 'c1'`)
	}, func(t *testing.T, dst *sql.DB, _ migrate2.Dialect) {
		checkEq(t, privVal[string](t, dst, `SELECT parent_id FROM comments WHERE id = 'c1'`), "c2")
		checkEq(t, privVal[string](t, dst, `SELECT parent_id FROM comments WHERE id = 'c2'`), "c1")
	})
}

// A raw table with no primary key that references an owned row: nothing
// can reference it back, so its rows go by their foreign key, and the
// erasure neither fails nor touches another user's rows.
func TestEraseKeylessRawChild(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := NewApp(WithDB(db))
		mustOK(t, app.Registry.Register(ownedEnt("docs", "owner_id")))
		app.Table(migrate2.Table{Name: "doc_events", Columns: []migrate2.Column{{Name: "doc_id", Type: schema.String}, {Name: "kind", Type: schema.String}}, ForeignKeys: []migrate2.ForeignKey{{Columns: []string{"doc_id"}, RefTable: "docs"}}})
		mustAutoMigrate(t, db, app)
		execSQL(t, db, `INSERT INTO docs (id, owner_id) VALUES ('d1','u1'), ('d2','u2')`, `INSERT INTO doc_events (doc_id, kind) VALUES ('d1','open'), ('d1','edit'), ('d2','open')`)
		for _, rep := range []EraseReport{mustErase(t, app, "u1", WithEraseDryRun()), mustErase(t, app, "u1")} {
			r, _ := cascadeResult(rep, "doc_events")
			checkEq(t, r.RowsAffected, 2)
		}
		checkTrue(t, slices.Equal(sqltest.Column(t, db, `SELECT doc_id FROM doc_events ORDER BY doc_id`), []string{"d2"}))
		wantTableIDs(t, db, "docs", "d2")
	})
}

// A staging table hides an app table of the same name from every
// unqualified reference, so a staging name never reuses a graph table's.
func TestEraseStagingNameAvoidsTables(t *testing.T) {
	eraseOwnerTable(t, "gofastr_erase_0", "owner_id")
}

// An entity whose table and column names carry capitals: AutoMigrate's
// DDL leaves them unquoted, so Postgres folds them, and the export and
// import must name them the same way.
func TestExportMixedCaseEntity(t *testing.T) {
	forEachRestore(t, func(t *testing.T, db *sql.DB) *App { return migratedApp(t, db, plainEnt("Widgets", "UserName")) },
		func(t *testing.T, db *sql.DB) {
			execSQL(t, db, `INSERT INTO Widgets (id, UserName) VALUES ('w1', 'alice')`)
		},
		func(t *testing.T, dst *sql.DB, _ migrate2.Dialect) {
			checkEq(t, privVal[string](t, dst, `SELECT UserName FROM Widgets WHERE id = 'w1'`), "alice")
		})
}

// A variants column may spell a key with \u escapes. The other user's row
// still names the object, so erasing u1 must leave it in storage.
func TestEraseSeesEscapedVariantKey(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		datexport.Reset(t)
		local := teststorage.New(t, t.TempDir())
		app := NewApp(WithDB(db), WithFileStorage(local))
		mustOK(t, app.Registry.Register(entity.Define("profiles", entity.EntityConfig{Table: "profiles", Scope: &entity.ScopeConfig{OwnerField: "owner_id"}, Fields: []schema.Field{{Name: "avatar", Type: schema.Image}, {Name: "avatar_variants", Type: schema.JSON}, {Name: "owner_id", Type: schema.String}}}.WithTimestamps(false))))
		mustAutoMigrate(t, db, app)
		key := uploadAvatar(t, local, "shared", "victim.png")
		var esc strings.Builder
		for i := range len(key) {
			fmt.Fprintf(&esc, `\u%04x`, key[i])
		}
		ins := `INSERT INTO profiles (id, avatar, avatar_variants, owner_id) VALUES ($1, NULL, $2, $3)`
		privExec(t, db, ins, "v", `[{"storage_ref":"`+esc.String()+`"}]`, "u2")
		privExec(t, db, ins, "p1", `[{"storage_ref":"`+key+`"}]`, "u1")
		mustErase(t, app, "u1")
		checkStatus(t, serveUpload(t, local, key), http.StatusOK)
	})
}

// SQLite lets a TEXT primary key hold NULL. Such a row cannot be told apart
// by its key, so erasing it is refused, in the dry run too, and the staging
// still converges instead of re-adding the row on every pass.
func TestEraseRefusesNullKeyChild(t *testing.T) {
	db := openTestDB(t, migrate2.DialectSQLite)
	app := NewApp(WithDB(db))
	mustOK(t, app.Registry.Register(ownedEnt("docs", "owner_id")))
	app.Table(migrate2.Table{Name: "doc_tags", Columns: []migrate2.Column{{Name: "tag", Type: schema.String, PrimaryKey: true}, {Name: "doc_id", Type: schema.String}}, ForeignKeys: []migrate2.ForeignKey{{Columns: []string{"doc_id"}, RefTable: "docs"}}})
	execSQL(t, db, `CREATE TABLE doc_tags (tag TEXT PRIMARY KEY, doc_id TEXT, FOREIGN KEY (doc_id) REFERENCES docs(id))`)
	mustAutoMigrate(t, db, app)
	execSQL(t, db, `INSERT INTO docs (id, owner_id) VALUES ('d1','u1')`, `INSERT INTO doc_tags (tag, doc_id) VALUES (NULL,'d1'), ('x','d1')`)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, opts := range [][]EraseOption{{WithEraseDryRun()}, nil} {
		wantErrContains(t, err2(app.EraseUserData(ctx, "u1", opts...)), "NULL primary key")
	}
	wantTableIDs(t, db, "docs", "d1")
}

// A keyless child matched through a composite key whose first column a SET
// NULL relation also uses: the parent behind that relation must not be
// deleted first, or the child no longer matches and survives the count.
func TestEraseKeylessChildBeforeSetNull(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		links := migrate2.Table{Name: "doc_links", Columns: []migrate2.Column{{Name: "store", Type: schema.String}, {Name: "no", Type: schema.Int}}, ForeignKeys: []migrate2.ForeignKey{{Columns: []string{"store", "no"}, RefTable: "z_docs"}, {Columns: []string{"store"}, RefTable: "a_stores"}}}.ToEntity()
		links.Config.Relations[1].OnDelete = entity.OnDeleteSetNull
		app := migratedApp(t, db, ownedEnt("a_stores", "owner_id"),
			entity.Define("z_docs", entity.EntityConfig{Table: "z_docs", Scope: &entity.ScopeConfig{OwnerField: "owner_id"}, PrimaryKey: []string{"store", "no"}, Fields: []schema.Field{{Name: "store", Type: schema.String, Required: true}, {Name: "no", Type: schema.Int, Required: true}, {Name: "owner_id", Type: schema.String}}}.WithTimestamps(false)),
			links)
		execSQL(t, db, `INSERT INTO a_stores (id, owner_id) VALUES ('s1','u1')`, `INSERT INTO z_docs (store, no, owner_id) VALUES ('s1', 1, 'u1')`, `INSERT INTO doc_links (store, no) VALUES ('s1', 1)`)
		r, _ := cascadeResult(eraseBoth(t, app, "u1"), "doc_links")
		checkEq(t, r.RowsAffected, 1)
		checkEq(t, countAll(t, db, "doc_links"), 0)
	})
}

// Two tables naming each other, every row the user's: no table order
// deletes them, so the references between erased rows are cut first.
func TestEraseTableCycle(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := newCycleApp(t, db)
		seedCycle(t, db)
		execSQL(t, db, `INSERT INTO a_side (id, owner_id, b_id) VALUES ('a2','u2',NULL)`, `INSERT INTO b_side (id, owner_id, a_id) VALUES ('b2','u2','a2')`)
		eraseBoth(t, app, "u1")
		wantTableIDs(t, db, "a_side", "a2")
		wantTableIDs(t, db, "b_side", "b2")
	})
}

// A self-reference declared ON DELETE RESTRICT, every row the user's: the
// erasure removes them all, and the dry run agrees.
func TestEraseRestrictSelfReference(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := migratedApp(t, db, entity.Define("nodes", entity.EntityConfig{Table: "nodes", Scope: &entity.ScopeConfig{OwnerField: "owner_id"}, Fields: strF("owner_id", "parent_id"), Relations: []entity.Relation{entity.BelongsTo("parent", "nodes", "parent_id").OnDeleteAction(entity.OnDeleteRestrict)}}.WithTimestamps(false)))
		execSQL(t, db, `INSERT INTO nodes (id, owner_id, parent_id) VALUES ('n1','u1',NULL)`, `INSERT INTO nodes (id, owner_id, parent_id) VALUES ('n2','u1','n1')`, `INSERT INTO nodes (id, owner_id, parent_id) VALUES ('n3','u1','n2')`, `INSERT INTO nodes (id, owner_id, parent_id) VALUES ('m1','u2',NULL)`)
		eraseBoth(t, app, "u1")
		wantTableIDs(t, db, "nodes", "m1")
	})
}

// Two delete erasers reaching one row through different columns: the dry
// run counts it once, as the erasure deletes it once.
func TestEraseDryRunCountsSharedRowOnce(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		datexport.Reset(t)
		execSQL(t, db, `CREATE TABLE msgs (id TEXT PRIMARY KEY, sender TEXT, recipient TEXT)`, `INSERT INTO msgs (id, sender, recipient) VALUES ('m1','u1','u1'), ('m2','u1','u2'), ('m3','u2','u2')`)
		datexport.RegisterEraser(datexport.DataEraser{Name: "sent", Source: "test", Table: "msgs", Column: "sender", Mode: datexport.EraseDelete})
		datexport.RegisterEraser(datexport.DataEraser{Name: "received", Source: "test", Table: "msgs", Column: "recipient", Mode: datexport.EraseDelete})
		checkEq(t, eraseBoth(t, NewApp(WithDB(db)), "u1").TotalErased(), 2)
		wantTableIDs(t, db, "msgs", "m3")
	})
}

func TestUnsharedKeysSkipsExternalURLs(t *testing.T) {
	got, err := sharedKeysApp(t).unsharedObjectKeys(context.Background(), migrate2.DialectSQLite, []string{"https://cdn.example.com/a.png", "http://x.test/b.png"})
	wantFalsef(t, err != nil || got != nil, "got %v, %v", got, err)
}

func TestFileRefColumnsNilRegistry(t *testing.T) {
	got, err := (&App{}).collectFileRefColumns(context.Background(), migrate2.DialectSQLite)
	wantFalsef(t, err != nil || got != nil, "got %v, %v", got, err)
}

func TestUnsharedKeysNamedByFileColumn(t *testing.T) {
	app := sharedKeysApp(t)
	execSQL(t, app.DB, `INSERT INTO profiles (id, avatar) VALUES ('p1', 'kept/a.png')`)
	got, err := app.unsharedObjectKeys(context.Background(), migrate2.DialectSQLite, []string{"kept/a.png"})
	wantFalsef(t, err != nil || len(got) != 0, "got %v, %v", got, err)
}

func TestVariantsScanAllWithoutLikeRun(t *testing.T) {
	app := sharedKeysApp(t)
	execSQL(t, app.DB, `INSERT INTO profiles (id, avatar_variants) VALUES ('p1', '[{"storage_ref":"///"}]')`)
	wantEq(t, likeRun("///"), "")
	wantTrue(t, slices.Equal(mustVal(app.unsharedObjectKeys(context.Background(), migrate2.DialectSQLite, []string{"///", "gone/b.png"}))(t), []string{"gone/b.png"}))
}

func TestUnsharedKeysClosedDBErrors(t *testing.T) {
	app, ctx := sharedKeysApp(t), context.Background()
	app.DB.Close()
	wantErr(t, err2(app.unsharedObjectKeys(ctx, migrate2.DialectSQLite, []string{"a/b.png"})))
	named := map[string]bool{}
	wantErr(t, app.markNamedInColumn(ctx, `"profiles"`, `"avatar"`, []string{"a/b.png"}, named))
	wantErr(t, app.markNamedInVariants(ctx, `"profiles"`, `"avatar_variants"`, []string{"a/b.png"}, named))
}

// TestEraseUserData_RemovesRenditions: the sibling <field>_variants column
// holds every stored rendition, and each is as much the user's file as the
// original. Erasure has to read that column, not just the primary.
func TestEraseUserData_RemovesRenditions(t *testing.T) {
	const primary, small, large = "uploads/profiles/avatar/a.png", "uploads/profiles/avatar/a.png_sm.webp", "uploads/profiles/avatar/a.png_lg.webp"
	store := newRecordingStore(primary, small, large)
	app, db := newProfilesEraseApp(t, WithFileStorage(store))
	seedProfile(t, db, primary, `[{"storage_ref":"`+small+`"},{"storage_ref":"`+large+`"}]`)
	mustErase(t, app, "u1")
	for _, k := range []string{primary, small, large} {
		checkFalsef(t, store.present[k], "object %q survived", k)
	}
}

// A malformed variants column is left alone rather than guessed at: it is
// not a rendition list, and erasure must not fail on one bad row.
func TestEraseUserData_TolerantOfUnparsableVariants(t *testing.T) {
	const primary = "uploads/profiles/avatar/b.png"
	store := newRecordingStore(primary)
	app, db := newProfilesEraseApp(t, WithFileStorage(store))
	seedProfile(t, db, primary, "not json at all")
	mustErase(t, app, "u1")
	checkFalse(t, store.present[primary], "primary object survived")
}

// The rows are committed by the time objects are deleted, so a storage
// failure cannot be swallowed: the caller needs the surviving keys named
// to finish the job by hand.
func TestEraseUserData_ReportsSurvivingObjects(t *testing.T) {
	const primary = "uploads/profiles/avatar/c.png"
	store := &recordingDeleteStore{present: map[string]bool{primary: true}, failOn: primary}
	app, db := newProfilesEraseApp(t, WithFileStorage(store))
	seedProfile(t, db, primary, "[]")
	wantErrContains(t, eraseErr(app, "u1"), primary)
	checkEq(t, countWhere(t, db, "profiles", "owner_id", "u1"), 0)
}

// An app with no Storage configured has nothing to delete and must not
// complain about it.
func TestEraseUserData_NoStorageConfigured(t *testing.T) {
	app, db := newProfilesEraseApp(t)
	seedProfile(t, db, "k", "[]")
	mustErase(t, app, "u1")
}

// A store outside the database (a semantic index's files, a Redis queue)
// held the erased user's data after EraseUserData reported success
// (2026-10-27 S24, S25). Registered store erasers now run after the SQL
// erasure commits, count in the dry run without removing, and report.
func TestEraseRunsStoreErasersAfterCommit(t *testing.T) {
	app, store := storeEraseApp(t)
	rep := eraseBoth(t, app, "u1")
	checkTruef(t, slices.Equal(store.calls, []string{"dry:u1", "erase:u1"}), "calls = %v", store.calls)
	checkFalsef(t, len(store.rowsAt) != 2 || store.rowsAt[1] != 0 || store.items["u1"] != 0 || store.items["u2"] != 1, "rowsAt=%v items=%v", store.rowsAt, store.items)
	checkFalsef(t, len(rep.Stores) != 1 || rep.Stores[0].Name != "files" || rep.Stores[0].RowsAffected != 3, "stores = %+v", rep.Stores)
}

// The SQL part is committed before a store eraser runs, so its failure
// cannot roll anything back: the erasure returns an error naming the store
// and does not report the store erased.
func TestEraseReportsFailedStoreEraser(t *testing.T) {
	app, store := storeEraseApp(t)
	store.fail = errors.New("disk full")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	rep, err := app.EraseUserData(ctx, "u1")
	wantErrContains(t, err, "files")
	checkErrContains(t, err, "disk full")
	checkFalsef(t, len(rep.Stores) != 0 || store.rowsAt[0] != 0 || len(rep.Entities) != 1 || rep.Entities[0].RowsAffected != 1, "rep=%+v rowsAt=%v", rep, store.rowsAt)
}

// A panicking store eraser is host code on the erasure path: it surfaces
// as the store's error, not a crashed request.
func TestStoreEraserPanicIsAnError(t *testing.T) {
	app, _ := storeEraseApp(t)
	_, _ = datexport.RegisterStoreEraser(datexport.StoreEraser{Name: "files", Source: "test", Erase: func(context.Context, string, bool) (int, error) { panic("boom") }})
	err := eraseErr(app, "u1")
	wantErrContains(t, err, "files")
	checkErrContains(t, err, "boom")
}

// An eraser's Where equalities narrow its match: a service account that
// shares the erased user's id keeps its rows, in both modes, and the
// report counts only the user's rows.
func TestEraseWhereNarrowsTheMatch(t *testing.T) {
	app, db := newEraseTestApp(t)
	execSQL(t, db, `CREATE TABLE tokens (id TEXT, owner_kind TEXT, owner_id TEXT)`, `INSERT INTO tokens VALUES ('t1','user','u1'), ('t2','service','u1'), ('t3','user','u2')`, `CREATE TABLE memos (id TEXT, owner_kind TEXT, owner_id TEXT, body TEXT)`, `INSERT INTO memos VALUES ('m1','user','u1','mine'), ('m2','service','u1','svc')`)
	user := []datexport.Equals{{Column: "owner_kind", Value: "user"}}
	regEraser(t, datexport.DataEraser{Name: "tokens", Source: "test", Table: "tokens", Column: "owner_id", Where: user, Mode: datexport.EraseDelete})
	regEraser(t, datexport.DataEraser{Name: "memos", Source: "test", Table: "memos", Column: "owner_id", Where: user, Mode: datexport.EraseAnonymize, ScrubColumns: []string{"body"}})
	rep := mustErase(t, app, "u1")
	checkEq(t, batteryRows(rep, "tokens"), 1)
	checkEq(t, batteryRows(rep, "memos"), 1)
	wantTableIDs(t, db, "tokens", "t2", "t3")
	var body, ownerCol string
	must(t, db.QueryRow(`SELECT body, owner_id FROM memos WHERE id = 'm2'`).Scan(&body, &ownerCol))
	checkFalsef(t, body != "svc" || ownerCol != "u1", "service memo scrubbed: (%q, %q)", body, ownerCol)
	checkFalse(t, privVal[string](t, db, `SELECT body FROM memos WHERE id = 'm1'`) == "mine")
}

// A Where column the table lacks fails the erasure: SQLite would read the
// unknown quoted name as a string literal and match nothing.
func TestEraseWhereRequiresTheColumn(t *testing.T) {
	app, db := newEraseTestApp(t)
	execSQL(t, db, `CREATE TABLE tokens (id TEXT, owner_id TEXT)`)
	regEraser(t, datexport.DataEraser{Name: "tokens", Source: "test", Table: "tokens", Column: "owner_id", Where: []datexport.Equals{{Column: "owner_kind", Value: "user"}}, Mode: datexport.EraseDelete})
	wantErr(t, eraseErr(app, "u1"), "missing Where column ran")
}
