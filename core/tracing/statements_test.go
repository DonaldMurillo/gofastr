package tracing_test

import (
	"context"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/tracing"
)

func TestStatementsReachTheContextThatRanThem(t *testing.T) {
	db, err := tracing.OpenDB("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	var seen []tracing.Statement
	ctx := tracing.WithStatements(context.Background(), func(s tracing.Statement) { seen = append(seen, s) })
	var n int
	if err := db.QueryRowContext(ctx, "SELECT 41 + ?", 1).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, "DELETE FROM missing"); err == nil {
		t.Fatal("the statement did not fail")
	}
	if _, err := db.ExecContext(context.Background(), "SELECT 2"); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 2 {
		t.Fatalf("statements = %+v", seen)
	}
	if seen[0].Query != "SELECT 41 + ?" || seen[0].Err != nil {
		t.Errorf("first = %+v", seen[0])
	}
	if seen[1].Query != "DELETE FROM missing" || seen[1].Err == nil {
		t.Errorf("second = %+v", seen[1])
	}
}
