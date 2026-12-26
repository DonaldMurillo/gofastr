package framework

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/event"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

// App.Reader reads an entity with CRUD off and Exposure.Reader under the gates its routes
// would run, reads through an App.InTx transaction, and projects the
// entity's events, while App.ProjectEvent keeps refusing that entity.
func TestAppReaderReadsAHeadlessEntity(t *testing.T) {
	db := sqltest.OpenMemory(t)
	off := false
	app := NewApp(WithDB(db), WithoutDefaultMiddleware())
	app.Entity("ledger", entity.EntityConfig{Table: "ledger",
		Fields:   []schema.Field{{Name: "title", Type: schema.String}},
		Exposure: &entity.ExposureConfig{CRUD: &off, Reader: true}})
	if err := AutoMigrate(db, app.Registry); err != nil {
		t.Fatal(err)
	}
	user := handler.SetUser(context.Background(), &a2aTestUser{id: "u-alice"})

	anon, err := app.Reader(context.Background(), "ledger")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := anon.List(crud.ListOptions{}); !errors.Is(err, crud.ErrForbidden) {
		t.Errorf("anonymous List of a sign-in entity: %v, want ErrForbidden", err)
	}

	id := createAndRollBack(t, app, user)
	r, err := app.Reader(user, "ledger")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Get(id); !crud.IsNotFound(err) {
		t.Errorf("Get after rollback: %v, want not found", err)
	}

	ev := event.Event{Type: event.EntityCreated, Data: map[string]any{
		event.DataKeyEntity: "ledger", "record": map[string]any{"id": "1", "title": "t"}}}
	if _, ok := app.ProjectEvent(user, ev); ok {
		t.Error("App.ProjectEvent projected an entity with CRUD off")
	}
	if _, ok := r.ProjectEvent(ev); !ok {
		t.Error("Reader.ProjectEvent refused its own headless entity's event")
	}
	if _, ok := anon.ProjectEvent(ev); ok {
		t.Error("Reader.ProjectEvent projected for an anonymous caller")
	}

	if _, err := app.Reader(user, "nope"); err == nil {
		t.Error("App.Reader of an unregistered entity succeeded")
	}
	if _, err := NewApp(WithoutDefaultMiddleware()).Reader(user, "ledger"); err == nil {
		t.Error("App.Reader without a database succeeded")
	}
}

// createAndRollBack creates a ledger row inside App.InTx, checks a Reader
// made in the transaction sees it, rolls back and returns its id.
func createAndRollBack(t *testing.T, app *App, user context.Context) string {
	t.Helper()
	var id string
	errRollback := errors.New("roll back")
	err := app.InTx(user, func(ctx context.Context, _ *sql.Tx) error {
		row, err := app.MustCrudHandler("ledger").CreateOne(ctx, map[string]any{"title": "pending"})
		if err != nil {
			return err
		}
		id, _ = row["id"].(string)
		r, err := app.Reader(ctx, "ledger")
		if err != nil {
			return err
		}
		if _, err := r.Get(id); err != nil {
			t.Errorf("Get inside the transaction: %v", err)
		}
		if n, err := r.Count(crud.ListOptions{}); err != nil || n != 1 {
			t.Errorf("Count inside the transaction = %d, %v", n, err)
		}
		return errRollback
	})
	if !errors.Is(err, errRollback) {
		t.Fatalf("InTx: %v", err)
	}
	return id
}

// App.Reader wires one read handler per registered entity however often it
// is called, and a hook registered after the first Reader still runs.
func TestAppReaderWiresOneHandlerPerEntity(t *testing.T) {
	db := sqltest.OpenMemory(t)
	app := NewApp(WithDB(db), WithoutDefaultMiddleware())
	for _, name := range []string{"ledger", "notes"} {
		app.Entity(name, entity.EntityConfig{Table: name,
			Fields: []schema.Field{{Name: "title", Type: schema.String}}})
	}
	if err := AutoMigrate(db, app.Registry); err != nil {
		t.Fatal(err)
	}
	user := handler.SetUser(context.Background(), &a2aTestUser{id: "u-alice"})
	if _, err := app.MustCrudHandler("ledger").CreateOne(user, map[string]any{"title": "open"}); err != nil {
		t.Fatal(err)
	}
	readLedger := func() int {
		t.Helper()
		r, err := app.Reader(user, "ledger")
		if err != nil {
			t.Fatal(err)
		}
		n, err := r.Count(crud.ListOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := readLedger(); n != 1 {
		t.Fatalf("first Count = %d, want 1", n)
	}
	app.HookRegistry("ledger").RegisterHook(hook.BeforeList, func(_ context.Context, data any) error {
		p := data.(*hook.ListPayload)
		p.Where = append(p.Where, hook.WhereClause{SQL: "title <> $1", Args: []any{"open"}})
		return nil
	})
	if n := readLedger(); n != 0 {
		t.Errorf("Count after a later BeforeList = %d, want 0", n)
	}

	if held := readHandlersAfter(t, app, user, 50); held != 2 {
		t.Errorf("App holds %d read handlers for 2 entities", held)
	}
}

// readHandlersAfter makes n Readers of each of ledger and notes and counts
// the read handlers app then holds.
func readHandlersAfter(t *testing.T, app *App, user context.Context, n int) int {
	t.Helper()
	for range n {
		for _, name := range []string{"ledger", "notes"} {
			if _, err := app.Reader(user, name); err != nil {
				t.Fatal(err)
			}
		}
	}
	app.readHandlersMu.RLock()
	held := len(app.readHandlers)
	app.readHandlersMu.RUnlock()
	return held
}

// App.Reader refuses an entity whose CRUD routes mount in a route group,
// because the group's access and middleware run only on a request; the
// same entity registered with App.Entity, or grouped with CRUD off and
// Exposure.Reader, reads.
func TestAppReaderRefusesGroupMountedEntity(t *testing.T) {
	db := sqltest.OpenMemory(t)
	off := false
	app := NewApp(WithDB(db), WithoutDefaultMiddleware())
	admin := app.Group("/admin")
	app.GroupEntity(admin, "audit_notes", entity.EntityConfig{
		Fields: []schema.Field{{Name: "body", Type: schema.String}}}.WithTimestamps(false))
	app.GroupEntity(admin, "drafts", entity.EntityConfig{
		Fields:   []schema.Field{{Name: "body", Type: schema.String}},
		Exposure: &entity.ExposureConfig{CRUD: &off, Reader: true}}.WithTimestamps(false))
	app.Entity("notes", entity.EntityConfig{
		Fields: []schema.Field{{Name: "body", Type: schema.String}}}.WithTimestamps(false))
	if err := AutoMigrate(db, app.Registry); err != nil {
		t.Fatal(err)
	}
	user := handler.SetUser(context.Background(), &a2aTestUser{id: "u-alice"})
	if _, err := app.Reader(user, "audit_notes"); err == nil {
		t.Error("SECURITY: App.Reader read an entity whose routes sit behind a route group")
	}
	for _, name := range []string{"drafts", "notes"} {
		r, err := app.Reader(user, name)
		if err == nil {
			_, err = r.List(crud.ListOptions{})
		}
		if err != nil {
			t.Errorf("App.Reader(%q): %v", name, err)
		}
	}
}
