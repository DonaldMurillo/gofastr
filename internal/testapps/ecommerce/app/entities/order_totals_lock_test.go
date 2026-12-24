package entities

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/framework"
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
	pool, afterCreate := orderLockDB(t)

	txA := addLockItem(t, pool, "i1", "p10")
	if err := afterCreate(txA, "i1"); err != nil {
		t.Fatal(err)
	}
	txB := addLockItem(t, pool, "i2", "p5")
	done := make(chan error, 1)
	go func() { done <- afterCreate(txB, "i2") }()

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
	pool, afterCreate := orderLockDB(t)
	move, err := pool.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer move.Rollback()
	if _, err := move.ExecContext(ctx, `UPDATE orders SET status = 'shipped' WHERE id = 'o1'`); err != nil {
		t.Fatal(err)
	}
	item := addLockItem(t, pool, "i1", "p10")
	defer item.Rollback()
	done := make(chan error, 1)
	go func() { done <- afterCreate(item, "i1") }()

	waitForLockWaiter(t, pool)
	if err := move.Commit(); err != nil {
		t.Fatal(err)
	}
	var refused *crud.ValidationError
	if err := <-done; !errors.As(err, &refused) || len(refused.Fields()["order_id"]) == 0 {
		t.Fatalf("item write racing a move to shipped = %v, want the closed-order refusal: the status was read before the recompute's lock", err)
	}
}

// orderLockDB returns a pool holding order o1 and products p10 and p5, and
// the order_items after-create hook the app registers.
func orderLockDB(t *testing.T) (*sql.DB, func(tx *sql.Tx, id string) error) {
	t.Helper()
	ctx := context.Background()
	// pgtest scopes the pool to a fresh schema through the DSN's options,
	// so every pooled connection sees it, and drops it on cleanup. Two
	// open transactions and the pg_stat_activity poll each hold a
	// session, so the pool needs at least three.
	pool := pgtest.DB(t)
	pool.SetMaxOpenConns(4)
	app := framework.NewApp(framework.WithDB(pool))
	RegisterAll(app)
	if err := framework.AutoMigrate(pool, app.Registry); err != nil {
		t.Fatal(err)
	}
	if err := auth.NewEntityUserStore(pool, "auth_users").EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if err := Needs.Check(ctx); err != nil {
		t.Fatal(err)
	}
	for _, row := range []string{
		`INSERT INTO products (id, name, slug, price, stock, status) VALUES ('p10', 'Ten', 'ten', 10, 1, 'active'), ('p5', 'Five', 'five', 5, 1, 'active')`,
		`INSERT INTO orders (id, order_number, status, customer_name, customer_email, subtotal, total) VALUES ('o1', 'n1', 'pending', 'c', 'c@shop.test', 0, 0)`,
	} {
		if _, err := pool.ExecContext(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	return pool, func(tx *sql.Tx, id string) error {
		return app.HookRegistry("order_items").ExecuteHooks(db.WithTx(ctx, tx), framework.AfterCreate, map[string]any{"id": id, "orderId": "o1"})
	}
}

func addLockItem(t *testing.T, pool *sql.DB, id, product string) *sql.Tx {
	t.Helper()
	tx, err := pool.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`INSERT INTO order_items (id, order_id, product_id, quantity, unit_price, total_price) VALUES ($1, 'o1', $2, 1, 0, 0)`, id, product); err != nil {
		t.Fatal(err)
	}
	return tx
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
