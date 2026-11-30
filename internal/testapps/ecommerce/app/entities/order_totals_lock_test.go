package entities

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
)

// Two line items added to one order in concurrent transactions each
// recompute the order's totals. On Postgres (read committed) a
// recompute that reads the items before it locks the order sums a
// stale set: the second writer waits on the first one's UPDATE, then
// writes a total missing the first item. The recompute locks the
// order before it reads.
func TestOrderTotalsLockBeforeRead(t *testing.T) {
	ctx := context.Background()
	pool := orderLockDB(t)

	addItem := func(id, price string) (*sql.Tx, context.Context) {
		tx, err := pool.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO order_items VALUES ($1, 'o1', $2, 1)`, id, price); err != nil {
			t.Fatal(err)
		}
		return tx, db.WithTx(ctx, tx)
	}
	txA, ctxA := addItem("i1", "10")
	if err := recomputeOrderTotals(ctxA, "o1"); err != nil {
		t.Fatal(err)
	}
	txB, ctxB := addItem("i2", "5")
	done := make(chan error, 1)
	go func() { done <- recomputeOrderTotals(ctxB, "o1") }()

	// Commit A once B is parked on A's row lock.
	waitForLockWaiter(t, pool)
	if err := txA.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := txB.Commit(); err != nil {
		t.Fatal(err)
	}
	var total string
	if err := pool.QueryRowContext(ctx, `SELECT CAST(total AS TEXT) FROM orders WHERE id = 'o1'`).Scan(&total); err != nil {
		t.Fatal(err)
	}
	if total != "15.0000" && total != "15" {
		t.Fatalf("order total = %s after two concurrent items of 10 and 5, want 15: the second recompute summed a stale item set", total)
	}
}

// A status move holds the order's row while an item write recomputes
// it. The item write's closed-order check reads the status after the
// recompute's UPDATE, which waits for the move, so it sees the status
// the move committed and refuses the item.
func TestOpenOrderCheckReadsTheStatusAfterTheLock(t *testing.T) {
	ctx := context.Background()
	pool := orderLockDB(t)
	move, err := pool.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer move.Rollback()
	if _, err := move.ExecContext(ctx, `UPDATE orders SET status = 'shipped' WHERE id = 'o1'`); err != nil {
		t.Fatal(err)
	}
	item, err := pool.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer item.Rollback()
	if _, err := item.ExecContext(ctx, `INSERT INTO order_items VALUES ('i1', 'o1', 10, 1)`); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- recomputeOpenOrder(db.WithTx(ctx, item), "o1") }()

	waitForLockWaiter(t, pool)
	if err := move.Commit(); err != nil {
		t.Fatal(err)
	}
	var refused *crud.ValidationError
	if err := <-done; !errors.As(err, &refused) || len(refused.Fields()["order_id"]) == 0 {
		t.Fatalf("item write racing a move to shipped = %v, want the closed-order refusal: the status was read before the recompute's lock", err)
	}
}

func orderLockDB(t *testing.T) *sql.DB {
	t.Helper()
	// pgtest scopes the pool to a fresh schema through the DSN's options,
	// so every pooled connection sees it, and drops it on cleanup. Two
	// open transactions and the pg_stat_activity poll each hold a
	// session, so the pool needs at least three.
	pool := pgtest.DB(t)
	pool.SetMaxOpenConns(4)
	for _, ddl := range []string{
		`CREATE TABLE orders (id TEXT PRIMARY KEY, status TEXT, tax NUMERIC, shipping_cost NUMERIC, subtotal NUMERIC, total NUMERIC)`,
		`CREATE TABLE order_items (id TEXT PRIMARY KEY, order_id TEXT NOT NULL REFERENCES orders(id), unit_price NUMERIC, quantity INT)`,
		`INSERT INTO orders VALUES ('o1', 'pending', 0, 0, 0, 0)`,
	} {
		if _, err := pool.ExecContext(context.Background(), ddl); err != nil {
			t.Fatal(err)
		}
	}
	return pool
}

func waitForLockWaiter(t *testing.T, pool *sql.DB) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		var waiting int
		if err := pool.QueryRowContext(context.Background(), `SELECT count(*) FROM pg_stat_activity WHERE wait_event_type = 'Lock' AND datname = current_database()`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no transaction waited on the order's row lock")
		}
		time.Sleep(20 * time.Millisecond)
	}
}
