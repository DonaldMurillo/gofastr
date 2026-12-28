package datexport

import (
	"context"
	"reflect"
	"slices"
	"testing"
)

func nopErase(context.Context, string, bool) (int, error) { return 0, nil }

func storeNames() []string {
	var out []string
	for _, e := range AllStoreErasers() {
		out = append(out, e.Name+"/"+e.Source)
	}
	return out
}

func mustPanic(t *testing.T, label string, fn func()) {
	t.Helper()
	defer func() {
		if recover() == nil {
			t.Errorf("%s did not panic", label)
		}
	}()
	fn()
}

func TestSameNameStoresBothStay(t *testing.T) {
	Reset(t)
	t.Cleanup(func() { Reset(t) })
	_, first := RegisterStoreEraser(StoreEraser{Name: "s", Source: "a", Erase: nopErase})
	name, second := RegisterStoreEraser(StoreEraser{Name: "s", Source: "b", Erase: nopErase})
	if name != "s#2" {
		t.Errorf("second registration named %q, want s#2", name)
	}
	if got := storeNames(); !slices.Equal(got, []string{"s/a", "s#2/b"}) {
		t.Fatalf("two stores = %v", got)
	}
	first()
	if got := storeNames(); !slices.Equal(got, []string{"s#2/b"}) {
		t.Fatalf("after first unregister = %v", got)
	}
	_, third := RegisterStoreEraser(StoreEraser{Name: "s", Source: "c", Erase: nopErase})
	if got := storeNames(); !slices.Equal(got, []string{"s/c", "s#2/b"}) {
		t.Fatalf("third store = %v", got)
	}
	first()
	second()
	third()
	if got := AllStoreErasers(); len(got) != 0 {
		t.Fatalf("after unregister: %+v", got)
	}
}

func TestStoreEraserNeedsNameAndErase(t *testing.T) {
	for _, e := range []StoreEraser{{Erase: nopErase}, {Name: "s"}} {
		mustPanic(t, "RegisterStoreEraser", func() { RegisterStoreEraser(e) })
	}
}

func TestProducersListedFirst(t *testing.T) {
	Reset(t)
	t.Cleanup(func() { Reset(t) })
	RegisterStoreEraser(StoreEraser{Name: "b", Source: "q", Erase: nopErase})
	RegisterStoreEraser(StoreEraser{Name: "z", Source: "p", Erase: nopErase, Producer: true})
	RegisterStoreEraser(StoreEraser{Name: "a", Source: "q", Erase: nopErase})
	RegisterStoreEraser(StoreEraser{Name: "y", Source: "p", Erase: nopErase, Producer: true})
	if got, want := storeNames(), []string{"y/p", "z/p", "a/q", "b/q"}; !slices.Equal(got, want) {
		t.Errorf("store erasers = %v, want %v", got, want)
	}
}

func TestStoreEraserNeedsExactlyOneEraseFunc(t *testing.T) {
	Reset(t)
	t.Cleanup(func() { Reset(t) })
	resolved := func(context.Context, ErasedUser, bool) (int, error) { return 0, nil }
	for name, e := range map[string]StoreEraser{
		"neither": {Name: "s", Source: "a"},
		"both":    {Name: "s", Source: "a", Erase: nopErase, EraseResolved: resolved},
	} {
		mustPanic(t, name, func() { RegisterStoreEraser(e) })
	}
	_, un := RegisterStoreEraser(StoreEraser{Name: "s", Source: "a", EraseResolved: resolved})
	un()
}

func TestErasedUserIdentity(t *testing.T) {
	u := ErasedUser{ID: "u1", Identities: map[IdentityKind]string{IdentityEmail: "a@example.com"}}
	if v, ok := u.Identity(IdentityEmail); !ok || v != "a@example.com" {
		t.Errorf("resolved email = %q, %v", v, ok)
	}
	if _, ok := (ErasedUser{ID: "u1"}).Identity(IdentityEmail); ok {
		t.Error("an unresolved kind reads as resolved")
	}
	if _, ok := (ErasedUser{Identities: map[IdentityKind]string{IdentityEmail: ""}}).Identity(IdentityEmail); ok {
		t.Error("an empty value reads as resolved")
	}
}

func TestSweepDatexportAllErasersKeepsEveryField(t *testing.T) {
	Reset(t)
	t.Cleanup(func() { Reset(t) })
	in := DataEraser{
		Name: "flags", Source: "featureflag", Table: "flags", Column: "users",
		Mode: EraseRemoveMember, ScrubColumns: []string{"a"}, Tombstone: "x",
		Identity: IdentityEmail, ValuePrefix: "p:", Where: []Equals{{Column: "k", Value: "v"}}, MemberSeparator: ":",
	}
	want := in
	want.Where = []Equals{{Column: "k", Value: "v"}}
	RegisterEraser(in)
	in.Where[0].Value = "changed"
	if got := AllErasers(); len(got) != 1 || !reflect.DeepEqual(got[0], want) {
		t.Fatalf("AllErasers = %+v, want %+v", got, want)
	}
}

func TestSweepDatexportNameRefusesDots(t *testing.T) {
	for _, name := range []string{"..", "a.b", "."} {
		mustPanic(t, "Register("+name+")", func() { Register(DataExporter{Name: name, Table: "t"}) })
	}
}

func TestSweepDatexportRegisterLeavesCallerColumns(t *testing.T) {
	Reset(t)
	t.Cleanup(func() { Reset(t) })
	cols := make([]string, 1, 4)
	cols[0] = "body"
	Register(DataExporter{Name: "n", Table: "t", PrimaryKey: "id", Columns: cols})
	if spare := cols[:2][1]; spare != "" {
		t.Fatalf("Register wrote %q into the caller's Columns array", spare)
	}
}

func TestSweepDatexportUnregisterRemovesOnlyItsOwn(t *testing.T) {
	Reset(t)
	t.Cleanup(func() { Reset(t) })
	_, first := RegisterStoreEraser(StoreEraser{Name: "s", Erase: nopErase})
	first()
	RegisterStoreEraser(StoreEraser{Name: "s", Erase: nopErase})
	first()
	if n := len(AllStoreErasers()); n != 1 {
		t.Fatalf("stale unregister removed later store: %d left", n)
	}
}

func TestSweepDatexportResetClearsStoreErasers(t *testing.T) {
	RegisterStoreEraser(StoreEraser{Name: "s", Erase: nopErase})
	Reset(t)
	if n := len(AllStoreErasers()); n != 0 {
		t.Fatalf("%d store erasers survived Reset", n)
	}
}
