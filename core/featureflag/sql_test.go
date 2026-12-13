package featureflag

import (
	"context"
	"database/sql"
	"reflect"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

func openSQLStore(t *testing.T) (*sql.DB, *SQLStore) {
	t.Helper()
	db := sqltest.OpenMemory(t)
	s, err := NewSQLStore(db)
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	return db, s
}

func TestSQLStore_RoundTrip(t *testing.T) {
	_, s := openSQLStore(t)
	in := Flag{
		Key:     "new-checkout",
		Enabled: true,
		Rollout: 25,
		Users:   []string{"alice", "bob"},
		Tenants: []string{"acme"},
	}
	if err := s.Set(in); err != nil {
		t.Fatalf("set: %v", err)
	}
	out, err := s.Get(context.Background(), "new-checkout")
	if err != nil || out == nil {
		t.Fatalf("get: %v %v", out, err)
	}
	if out.Key != in.Key || out.Enabled != in.Enabled || out.Rollout != in.Rollout {
		t.Fatalf("scalar mismatch: %+v vs %+v", out, in)
	}
	if !reflect.DeepEqual(out.Users, in.Users) {
		t.Fatalf("users: got %v want %v", out.Users, in.Users)
	}
	if !reflect.DeepEqual(out.Tenants, in.Tenants) {
		t.Fatalf("tenants: got %v want %v", out.Tenants, in.Tenants)
	}
}

func TestSQLStore_GetMissingNil(t *testing.T) {
	_, s := openSQLStore(t)
	got, err := s.Get(context.Background(), "nope")
	if err != nil || got != nil {
		t.Fatalf("missing key: got (%v, %v), want (nil, nil)", got, err)
	}
}

func TestSQLStore_UpsertReplacesExisting(t *testing.T) {
	_, s := openSQLStore(t)
	if err := s.Set(Flag{Key: "x", Enabled: false, Rollout: 0}); err != nil {
		t.Fatal(err)
	}
	if err := s.Set(Flag{Key: "x", Enabled: true, Rollout: 100, Users: []string{"u"}}); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Get(context.Background(), "x")
	if !got.Enabled || got.Rollout != 100 || len(got.Users) != 1 {
		t.Fatalf("upsert: got %+v", got)
	}
}

func TestSQLStore_Delete(t *testing.T) {
	_, s := openSQLStore(t)
	_ = s.Set(Flag{Key: "x", Enabled: true})
	if err := s.Delete("x"); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Get(context.Background(), "x")
	if got != nil {
		t.Fatalf("expected delete to remove row, got %+v", got)
	}
}

func TestSQLStore_All(t *testing.T) {
	_, s := openSQLStore(t)
	_ = s.Set(Flag{Key: "b", Enabled: true})
	_ = s.Set(Flag{Key: "a", Enabled: false})
	all, err := s.All(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 2 || all[0].Key != "a" || all[1].Key != "b" {
		t.Fatalf("All sorted by key: got %+v", all)
	}
}

func TestSQLStore_DriveEvaluator(t *testing.T) {
	_, s := openSQLStore(t)
	_ = s.Set(Flag{Key: "x", Enabled: true, Rollout: 100})
	e := NewEvaluator(s)
	if !e.Bool(context.Background(), "x") {
		t.Fatalf("evaluator should see persisted rollout=100 flag as on")
	}
}

func TestSQLStore_EnvListRequiresJSONArray(t *testing.T) {
	db, s := openSQLStore(t)
	ctx := context.Background()
	if err := s.Set(Flag{Key: "checkout", Enabled: true, Rollout: 100}); err != nil {
		t.Fatal(err)
	}
	e := NewEvaluator(s)
	if !e.BoolDefault(ctx, "checkout", false) {
		t.Fatal("a valid empty environment list should allow every environment")
	}
	for _, raw := range []string{"", "null"} {
		if _, err := db.ExecContext(ctx, "UPDATE feature_flags SET envs = ? WHERE key = 'checkout'", raw); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Get(ctx, "checkout"); err == nil {
			t.Errorf("Get accepted envs=%q", raw)
		}
		if _, err := s.All(ctx); err == nil {
			t.Errorf("All accepted envs=%q", raw)
		}
		if e.BoolDefault(ctx, "checkout", false) {
			t.Errorf("BoolDefault ignored the fallback for envs=%q", raw)
		}
	}
}

func TestSQLStore_UnsafeTableRejected(t *testing.T) {
	db, _ := openSQLStore(t)
	if _, err := NewSQLStore(db, WithSQLTable("not safe")); err == nil {
		t.Fatal("expected unsafe table name to be rejected")
	}
}
