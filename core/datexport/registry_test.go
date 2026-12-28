package datexport_test

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/datexport"
)

func TestRegisterIncludesKeyColumns(t *testing.T) {
	datexport.Reset(t)
	columns := []string{"body", "second"}
	for _, keys := range []string{"first,second", " first , second ", "first,Second"} {
		datexport.Register(datexport.DataExporter{Name: "notes", Table: "notes", PrimaryKey: keys, Columns: columns})
		if got := datexport.All()[0].Columns; !slices.Equal(got, []string{"body", "second", "first"}) {
			t.Fatalf("primary key %q: archive columns = %v, want [body second first]", keys, got)
		}
	}
	if !slices.Equal(columns, []string{"body", "second"}) {
		t.Fatal("registration changed the caller's columns")
	}
}

func TestRegisterRejectsTraversalName(t *testing.T) {
	const name = "../../escape"
	defer datexport.Unregister(name)
	panicked := func() (p bool) {
		defer func() { p = recover() != nil }()
		datexport.Register(datexport.DataExporter{
			Name: name, Source: "redtest", Table: "t", PrimaryKey: "id", Columns: []string{"id"},
		})
		return false
	}()
	if panicked {
		return
	}
	for _, e := range datexport.All() {
		if e.Name == name {
			t.Errorf("SECURITY: [datexport] Register accepted traversal Name %q verbatim", name)
			return
		}
	}
}

func TestRegisterAndAll(t *testing.T) {
	datexport.Reset(t)
	datexport.Register(datexport.DataExporter{
		Name: "auth_sessions", Source: "auth", Table: "auth_sessions", PrimaryKey: "id", Columns: []string{"id", "user_id"},
	})
	got := datexport.All()
	if len(got) != 1 || got[0].Name != "auth_sessions" || got[0].Source != "auth" || got[0].Table != "auth_sessions" ||
		got[0].PrimaryKey != "id" || len(got[0].Columns) != 2 {
		t.Fatalf("entry mismatch: %+v", got)
	}
}

func TestAllSortedByName(t *testing.T) {
	datexport.Reset(t)
	datexport.Register(datexport.DataExporter{Name: "zeta", Table: "z"})
	datexport.Register(datexport.DataExporter{Name: "alpha", Table: "a"})
	datexport.Register(datexport.DataExporter{Name: "mid", Table: "m"})
	got := datexport.All()
	if len(got) != 3 || got[0].Name != "alpha" || got[1].Name != "mid" || got[2].Name != "zeta" {
		t.Fatalf("All() not sorted by Name: %+v", got)
	}
}

func TestRegisterDupNameReplaces(t *testing.T) {
	datexport.Reset(t)
	datexport.Register(datexport.DataExporter{Name: "jobs", Table: "jobs_old", Columns: []string{"id"}})
	datexport.Register(datexport.DataExporter{Name: "jobs", Table: "jobs_new", Columns: []string{"id", "state"}})
	if got := datexport.All(); len(got) != 1 || got[0].Table != "jobs_new" || len(got[0].Columns) != 2 {
		t.Fatalf("last-writer-wins violated: %+v", got)
	}
}

func TestRegisterCopiesColumns(t *testing.T) {
	datexport.Reset(t)
	cols := []string{"id", "email"}
	datexport.Register(datexport.DataExporter{Name: "users", Table: "users", Columns: cols})
	cols[0] = "mutated"
	if got := datexport.All()[0].Columns[0]; got != "id" {
		t.Fatalf("caller slice aliased into registry: %q", got)
	}
}

func TestAllReturnsCopies(t *testing.T) {
	datexport.Reset(t)
	datexport.Register(datexport.DataExporter{Name: "users", Table: "users", Columns: []string{"id"}})
	out := datexport.All()
	out[0].Columns[0], out[0].Table = "mutated", "mutated"
	if fresh := datexport.All()[0]; fresh.Columns[0] != "id" || fresh.Table != "users" {
		t.Fatalf("All() result aliased into registry: %+v", fresh)
	}
}

func TestUnregister(t *testing.T) {
	datexport.Reset(t)
	datexport.Register(datexport.DataExporter{Name: "users", Table: "users"})
	if !datexport.Unregister("users") || datexport.Unregister("users") || len(datexport.All()) != 0 {
		t.Fatal("Unregister failed")
	}
}

func TestEraserDupNameReplaces(t *testing.T) {
	datexport.Reset(t)
	datexport.RegisterEraser(datexport.DataEraser{Name: "sessions", Table: "sessions", Column: "user_id", Mode: datexport.EraseDelete})
	datexport.RegisterEraser(datexport.DataEraser{Name: "sessions", Table: "sessions_v2", Column: "owner_id", Mode: datexport.EraseAnonymize, ScrubColumns: []string{"owner_id"}})
	if got := datexport.AllErasers(); len(got) != 1 || got[0].Table != "sessions_v2" || got[0].Mode != datexport.EraseAnonymize {
		t.Fatalf("last-writer-wins violated: %+v", got)
	}
}

func TestEraserCopiesScrubColumns(t *testing.T) {
	datexport.Reset(t)
	scrub := []string{"email"}
	datexport.RegisterEraser(datexport.DataEraser{Name: "audit", Table: "audit", Column: "actor_id", Mode: datexport.EraseAnonymize, ScrubColumns: scrub})
	scrub[0] = "mutated"
	out := datexport.AllErasers()
	if out[0].ScrubColumns[0] != "email" {
		t.Fatalf("caller slice aliased into registry: %q", out[0].ScrubColumns[0])
	}
	out[0].ScrubColumns[0] = "mutated"
	if got := datexport.AllErasers()[0].ScrubColumns[0]; got != "email" {
		t.Fatalf("AllErasers() result aliased into registry: %q", got)
	}
}

func TestAllErasersSortedByName(t *testing.T) {
	datexport.Reset(t)
	datexport.RegisterEraser(datexport.DataEraser{Name: "b", Table: "b", Column: "user_id"})
	datexport.RegisterEraser(datexport.DataEraser{Name: "a", Table: "a", Column: "user_id"})
	if got := datexport.AllErasers(); len(got) != 2 || got[0].Name != "a" || got[1].Name != "b" {
		t.Fatalf("AllErasers() not sorted: %+v", got)
	}
}

func TestUnregisterEraser(t *testing.T) {
	datexport.Reset(t)
	datexport.RegisterEraser(datexport.DataEraser{Name: "sessions", Table: "sessions", Column: "user_id"})
	if !datexport.UnregisterEraser("sessions") || datexport.UnregisterEraser("sessions") {
		t.Fatal("UnregisterEraser failed")
	}
}

func TestResolverReplaceAndLookup(t *testing.T) {
	datexport.Reset(t)
	datexport.RegisterIdentityResolver(datexport.IdentityEmail, datexport.DataIdentityResolver{Table: "users_old", IDColumn: "id", ValueColumn: "email"})
	datexport.RegisterIdentityResolver(datexport.IdentityEmail, datexport.DataIdentityResolver{Table: "auth_users", IDColumn: "id", ValueColumn: "email"})
	if r, ok := datexport.ResolveIdentity(datexport.IdentityEmail); !ok || r.Table != "auth_users" {
		t.Fatalf("ResolveIdentity = %+v, %v", r, ok)
	}
}

func TestResolveIdentityMissing(t *testing.T) {
	datexport.Reset(t)
	if _, ok := datexport.ResolveIdentity(datexport.IdentityEmail); ok {
		t.Fatal("ResolveIdentity reported unregistered resolver")
	}
}

func TestUnregisterIdentityResolver(t *testing.T) {
	datexport.Reset(t)
	datexport.RegisterIdentityResolver(datexport.IdentityEmail, datexport.DataIdentityResolver{Table: "auth_users", IDColumn: "id", ValueColumn: "email"})
	if !datexport.UnregisterIdentityResolver(datexport.IdentityEmail) || datexport.UnregisterIdentityResolver(datexport.IdentityEmail) {
		t.Fatal("UnregisterIdentityResolver failed")
	}
}

func TestAllIdentityResolversIsCopy(t *testing.T) {
	datexport.Reset(t)
	datexport.RegisterIdentityResolver(datexport.IdentityEmail, datexport.DataIdentityResolver{Table: "auth_users", IDColumn: "id", ValueColumn: "email"})
	out := datexport.AllIdentityResolvers()
	if len(out) != 1 {
		t.Fatalf("len = %d, want 1", len(out))
	}
	delete(out, datexport.IdentityEmail)
	if _, ok := datexport.ResolveIdentity(datexport.IdentityEmail); !ok {
		t.Fatal("mutating the returned map reached the registry")
	}
}

func TestResetClearsAllPlanes(t *testing.T) {
	datexport.Reset(t)
	datexport.Register(datexport.DataExporter{Name: "users", Table: "users"})
	datexport.RegisterEraser(datexport.DataEraser{Name: "users", Table: "users", Column: "id"})
	datexport.RegisterIdentityResolver(datexport.IdentityEmail, datexport.DataIdentityResolver{Table: "auth_users", IDColumn: "id", ValueColumn: "email"})
	datexport.Reset(t)
	if len(datexport.All()) != 0 || len(datexport.AllErasers()) != 0 || len(datexport.AllIdentityResolvers()) != 0 {
		t.Fatal("entries survived Reset")
	}
}

func TestScopedNameSeparatesTables(t *testing.T) {
	for _, tc := range []struct{ base, table, want string }{
		{"a2a_tasks", "a2a_tasks", "a2a_tasks"},
		{"a2a_tasks", "t1_a2a_tasks", "a2a_tasks-t1_a2a_tasks"},
		{"a2a_tasks", "main.a2a_tasks", "a2a_tasks-main-2ea2a_tasks"},
		{"a2a_tasks", "main-2ea2a_tasks", "a2a_tasks-main-2d2ea2a_tasks"},
		{"flags", "Flags", "flags"},
		{"flags", "Flags_v2", "flags-flags_v2"},
		{"flags", "drapeaux_é", "flags-drapeaux_-c3-a9"},
	} {
		if got := datexport.ScopedName(tc.base, tc.table); got != tc.want {
			t.Errorf("ScopedName(%q, %q) = %q, want %q", tc.base, tc.table, got, tc.want)
		}
	}
}

func TestScopedNamesBothRegister(t *testing.T) {
	datexport.Reset(t)
	t.Cleanup(func() { datexport.Reset(t) })
	for _, table := range []string{"a2a_tasks", "main.a2a_tasks"} {
		datexport.Register(datexport.DataExporter{
			Name: datexport.ScopedName("a2a_tasks", table), Source: "a2a", Table: table, PrimaryKey: "id", Columns: []string{"id"},
		})
	}
	if got := datexport.All(); len(got) != 2 {
		t.Fatalf("registered %d exporters, want 2: %+v", len(got), got)
	}
}

func TestScopedNameFoldsCase(t *testing.T) {
	if a, b := datexport.ScopedName("event_outbox", "Events"), datexport.ScopedName("event_outbox", "events"); a != b {
		t.Errorf("Events=%q events=%q", a, b)
	}
	if n := datexport.ScopedName("event_outbox", "EVENT_OUTBOX"); n != "event_outbox" {
		t.Errorf("EVENT_OUTBOX=%q", n)
	}
	if n := datexport.ScopedName("Events", "Events"); n != "Events" {
		t.Errorf("Events=%q", n)
	}
}

func TestScopedNameBoundsLength(t *testing.T) {
	long := strings.Repeat("t", 240)
	a := datexport.ScopedName("event_outbox", long+"_a")
	b := datexport.ScopedName("event_outbox", long+"_b")
	re := regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	for _, n := range []string{a, b} {
		if len(n)+len(".ndjson") > 255 || !re.MatchString(n) {
			t.Errorf("invalid bounded name %q (len %d)", n, len(n))
		}
	}
	if a == b || len(datexport.ScopedName(long, long)) > 200 || a != datexport.ScopedName("event_outbox", long+"_a") {
		t.Errorf("ScopedName collision/bound/determinism failure: a=%q b=%q", a, b)
	}
}
