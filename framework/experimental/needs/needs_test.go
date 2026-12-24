package needs_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os/exec"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/framework/experimental/needs"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/internal/testdb"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
	"github.com/DonaldMurillo/gofastr/framework/owner"
)

type order struct {
	Note  string  `json:"note"`
	Total string  `json:"total"`
	Lines []*line `json:"lines"`
}

type line struct {
	OrderID string `json:"orderId"`
	Amount  string `json:"amount"`
}

type totals struct{ Total string }

type amount struct{ Amount *string }

func (amount) SQL() string {
	return `SELECT CAST(amount AS TEXT) AS amount FROM lines WHERE order_id = $1 ORDER BY id`
}

type shop struct {
	*needs.App
	fw *framework.App
	t  *testing.T
}

func newShop(t *testing.T, pool *sql.DB) shop {
	t.Helper()
	was := owner.GetExtractor()
	owner.SetExtractor(func(ctx context.Context) (any, bool) {
		u, ok := handler.GetUser(ctx)
		if !ok {
			return nil, false
		}
		return string(u.(user)), true
	})
	t.Cleanup(func() { owner.SetExtractor(was) })
	fw := framework.NewApp(framework.WithDB(pool), framework.WithoutDefaultMiddleware())
	fw.Entity("orders", framework.EntityConfig{
		Fields: []schema.Field{
			{Name: "user_id", Type: schema.String},
			{Name: "note", Type: schema.String},
			{Name: "total", Type: schema.Decimal, ReadOnly: true, Default: "0"},
		},
		Relations: []framework.Relation{{Type: framework.RelHasMany, Name: "lines", Entity: "lines", ForeignKey: []string{"order_id"}}},
		Scope:     &framework.ScopeConfig{OwnerField: "user_id"},
	})
	fw.Entity("lines", framework.EntityConfig{
		Fields: []schema.Field{
			{Name: "order_id", Type: schema.Relation, To: "orders", Required: true},
			{Name: "amount", Type: schema.Decimal, Required: true},
			{Name: "code", Type: schema.String, Unique: true},
		},
		Exposure: &framework.ExposureConfig{Public: true},
	})
	fw.Entity("prices", framework.EntityConfig{
		Fields:   []schema.Field{{Name: "label", Type: schema.String}},
		Exposure: &framework.ExposureConfig{Access: framework.AccessControl{Read: framework.Anyone, Create: "prices.write", Update: "prices.write"}},
	})
	if err := framework.AutoMigrate(pool, fw.Registry); err != nil {
		t.Fatal(err)
	}
	return shop{needs.New(fw, pool, fw.Registry), fw, t}
}

func (s shop) check() {
	s.t.Helper()
	if err := s.Check(context.Background()); err != nil {
		s.t.Fatal(err)
	}
}

func as(id string) context.Context {
	return handler.SetUser(context.Background(), user(id))
}

type user string

func (s shop) create(ctx context.Context, entity string, body map[string]any) (map[string]any, error) {
	s.t.Helper()
	ch, err := s.fw.CrudHandler(entity)
	if err != nil {
		s.t.Fatal(err)
	}
	return ch.CreateOne(ctx, body)
}

func (s shop) order(ctx context.Context) string {
	s.t.Helper()
	row, err := s.create(ctx, "orders", map[string]any{"note": "hi"})
	if err != nil {
		s.t.Fatal(err)
	}
	return row["id"].(string)
}

func (s shop) count(table string) (n int) {
	s.t.Helper()
	if err := s.fw.DB.QueryRow(`SELECT count(*) FROM ` + table).Scan(&n); err != nil {
		s.t.Fatal(err)
	}
	return n
}

type sums struct {
	Lines  needs.Query[amount]
	Totals needs.Set[totals] `of:"orders"`
}

func TestNoCapabilityConvertsToAnother(t *testing.T) {
	types := []reflect.Type{
		reflect.TypeFor[needs.Query[amount]](), reflect.TypeFor[needs.Query[secret]](),
		reflect.TypeFor[needs.Set[totals]](), reflect.TypeFor[needs.Set[label]](),
		reflect.TypeFor[needs.Read[totals]](), reflect.TypeFor[needs.Read[label]](),
		reflect.TypeFor[needs.Create[totals]](), reflect.TypeFor[needs.Create[label]](),
		reflect.TypeFor[needs.Update[totals]](), reflect.TypeFor[needs.Update[label]](),
		reflect.TypeFor[needs.Enqueue[totals]](), reflect.TypeFor[needs.Enqueue[label]](),
		reflect.TypeFor[needs.Send[totals]](), reflect.TypeFor[needs.Send[label]](),
	}
	for _, from := range types {
		for _, to := range types {
			if from != to && from.ConvertibleTo(to) {
				t.Errorf("%s converts to %s, which its row does not name", from, to)
			}
		}
	}
}

func noop[N, T any](context.Context, N, needs.Change[T]) error { return nil }

func TestTheCompilerRefusesWhatARowDoesNotList(t *testing.T) {
	for name, want := range map[string]string{
		"undeclared":    "n.Totals undefined",
		"othercolumn":   "unknown field Status",
		"readonly":      "n.Order.Row undefined",
		"notastatement": "string does not satisfy needs.Statement",
		"forged":        "cannot refer to unexported field lent",
		"unnameable":    "undefined: shop.totals",
		"otherjob":      "cannot use shop.Order{} (value of struct type shop.Order) as shop.Bill value",
		"converted":     "cannot convert n.Order (variable of struct type needs.Read[shop.Order]) to type needs.Set[shop.Order]",
	} {
		out, err := exec.Command("go", "build", "./testdata/refused/"+name).CombinedOutput()
		if err == nil || !strings.Contains(string(out), want) {
			t.Errorf("%s: want the compiler to say %q, got %v\n%s", name, want, err, out)
		}
	}
	if out, err := exec.Command("go", "build", "./testdata/shop").CombinedOutput(); err != nil {
		t.Errorf("the package they share does not build: %v\n%s", err, out)
	}
}

type notReadOnly struct{ Note string }
type noColumn struct{ Missing string }
type otherTotals struct{ Total string }
type embedded struct{ totals }
type floatTotal struct{ Total float64 }
type hiddenColumn struct{ total string }
type missingField struct{ ID string }

func (missingField) SQL() string { return `SELECT id, note FROM orders` }

type extraField struct{ ID, Note, Total string }

func (extraField) SQL() string { return `SELECT id, note FROM orders` }

type badSQL struct{ ID string }

func (badSQL) SQL() string { return `SELECT id FROM nowhere` }

type broken struct {
	add  func(shop)
	want string
}

func TestCheckRefuses(t *testing.T) {
	_ = hiddenColumn{total: ""}
	refuses(t, map[string]broken{
		"a write set on a column clients may write": {func(s shop) {
			s.AfterCreate("orders", noop[struct {
				N needs.Set[notReadOnly] `of:"orders"`
			}, order])
		}, "a client can write orders.note too"},
		"two writers of one column": {func(s shop) {
			s.AfterCreate("orders", noop[sums, order])
			s.AfterUpdate("orders", noop[struct {
				N needs.Set[otherTotals] `of:"orders"`
			}, order])
		}, "orders.total has two writers: needs_test.totals and needs_test.otherTotals"},
		"a write set naming no column": {func(s shop) {
			s.AfterCreate("orders", noop[struct {
				N needs.Set[noColumn] `of:"orders"`
			}, order])
		}, "needs_test.noColumn.Missing names no one column of orders"},
		"a decimal held in a float": {func(s shop) {
			s.AfterCreate("orders", noop[struct {
				N needs.Set[floatTotal] `of:"orders"`
			}, order])
		}, "orders.total is a decimal; make needs_test.floatTotal.Total a string"},
		"a write set with an unexported field": {func(s shop) {
			s.AfterCreate("orders", noop[struct {
				N needs.Set[hiddenColumn] `of:"orders"`
			}, order])
		}, "needs_test.hiddenColumn.total names no one column of orders"},
		"a write set that embeds another": {func(s shop) {
			s.AfterCreate("orders", noop[struct {
				N needs.Set[embedded] `of:"orders"`
			}, order])
		}, "needs_test.embedded.totals names no one column of orders"},
		"a write set with no entity": {func(s shop) {
			s.AfterCreate("orders", noop[struct{ N needs.Set[totals] }, order])
		}, `an of:"entity" tag must name the entity`},
		"an entity nobody registered": {func(s shop) {
			s.AfterCreate("order", noop[struct{}, order])
		}, "order"},
		"a field that is no capability": {func(s shop) {
			s.AfterCreate("orders", noop[struct{ DB *sql.DB }, order])
		}, "a *sql.DB is not something a call can be lent"},
		"an unexported field": {func(s shop) {
			s.AfterCreate("orders", noop[struct{ lines needs.Query[amount] }, order])
		}, "an unexported field cannot be filled"},
		"a row that is no struct": {func(s shop) {
			s.AfterCreate("orders", noop[int, order])
		}, "its row int is not a struct"},
		"a column with no field": {func(s shop) {
			s.AfterCreate("orders", noop[struct{ Q needs.Query[missingField] }, order])
		}, `no field for the column "note"`},
		"a field with no column": {func(s shop) {
			s.AfterCreate("orders", noop[struct{ Q needs.Query[extraField] }, order])
		}, "needs_test.extraField.Total is a field its statement does not return"},
		"a statement the database refuses": {func(s shop) {
			s.AfterCreate("orders", noop[struct{ Q needs.Query[badSQL] }, order])
		}, "nowhere"},
		"a relation the entity lacks": {func(s shop) {
			page[struct {
				O needs.Read[order] `of:"orders" with:"items"`
			}](s)
		}, `orders has no relation "items"`},
		"a page that writes": {func(s shop) {
			page[struct {
				N needs.Set[totals] `of:"orders"`
			}](s)
		}, "a page may not write orders through needs_test.totals; a hook or a job may"},
		"a page that reads every owner's rows": {func(s shop) {
			page[struct{ Q needs.Query[everyNote] }](s)
		}, "a page may not read orders through needs_test.everyNote: not every caller may read it"},
		"a page that reads a table no entity owns": {func(s shop) {
			if _, err := s.fw.DB.Exec(`CREATE TABLE secrets (note TEXT)`); err != nil {
				s.t.Fatal(err)
			}
			page[struct{ Q needs.Query[secret] }](s)
		}, "a page may not read secrets through needs_test.secret: not every caller may read it"},
	})
}

type everyTip struct{ Body string }

func (everyTip) SQL() string { return `SELECT body FROM tips` }

type tipNeeds struct{ Q needs.Query[everyTip] }

func (s shop) tips(mask func(context.Context, any) any) {
	s.t.Helper()
	s.fw.Entity("tips", framework.EntityConfig{
		Fields:   []schema.Field{{Name: "body", Type: schema.String, Mask: mask}},
		Exposure: &framework.ExposureConfig{Public: true},
	})
	if err := framework.AutoMigrate(s.fw.DB, s.fw.Registry); err != nil {
		s.t.Fatal(err)
	}
}

func TestCheckRefusesAPageOnATableWhoseRows(t *testing.T) {
	hooked := func(on hook.HookType) func(shop) {
		return func(s shop) {
			s.tips(nil)
			s.fw.HookRegistry("tips").RegisterHook(on, func(context.Context, any) error { return nil })
			page[tipNeeds](s)
		}
	}
	const want = "a page may not read tips through needs_test.everyTip: not every caller may read it"
	refuses(t, map[string]broken{
		"a list hook picks":   {hooked(hook.BeforeList), want},
		"a list hook changes": {hooked(hook.AfterList), want},
		"a get hook picks":    {hooked(hook.BeforeGet), want},
		"a get hook changes":  {hooked(hook.AfterGet), want},
		"are masked": {func(s shop) {
			s.tips(func(context.Context, any) any { return "***" })
			page[tipNeeds](s)
		}, want},
	})
}

func TestAReadHookAddedAfterCheckClosesTheTable(t *testing.T) {
	s := newShop(t, testdb.Open(t, migrate.DialectSQLite))
	s.tips(nil)
	tips := s.Page("tips", func(ctx context.Context, n tipNeeds, _ string) ([]everyTip, error) { return n.Q.All(ctx) })
	s.check()
	if _, err := s.create(as("ann"), "tips", map[string]any{"body": "secret"}); err != nil {
		t.Fatal(err)
	}
	if got, err := tips(as("ann"), ""); err != nil || len(got) != 1 {
		t.Errorf("tips = %v, %v", got, err)
	}
	framework.OnBeforeList(s.fw, "tips", func(_ context.Context, p *hook.ListPayload) error {
		p.AddWhere("1 = 0")
		return nil
	})
	if got, err := tips(as("ann"), ""); err == nil || got != nil {
		t.Errorf("tips behind a hook that hides them = %v, %v, want a refusal", got, err)
	}
}

func refuses(t *testing.T, cases map[string]broken) {
	t.Helper()
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			s := newShop(t, testdb.Open(t, migrate.DialectSQLite))
			tc.add(s)
			err := s.Check(context.Background())
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want a refusal holding %q, got %v", tc.want, err)
			}
			if len(s.Sites()) != 0 {
				t.Error("a refused app lists sites as if they were checked")
			}
		})
	}
}

type everyNote struct{ Note string }

func (everyNote) SQL() string { return `SELECT note FROM orders` }

type secret struct{ Note string }

func (secret) SQL() string { return `SELECT note FROM secrets` }

func page[N any](s shop) func(context.Context, string) (string, error) {
	return s.Page("a page", func(context.Context, N, string) (string, error) { return "", nil })
}

func TestAHookSumsAndTheResponseShowsIt(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, pool *sql.DB, _ migrate.Dialect) {
		s := newShop(t, pool)
		var seen needs.Change[order]
		s.AfterCreate("orders", func(ctx context.Context, n sums, c needs.Change[order]) error {
			seen = c
			if _, ok := db.TxFromContext(ctx); ok {
				t.Error("the hook's context carries the transaction its row should be the only way to")
			}
			return n.Totals.Row(ctx, c.ID, totals{Total: "12.5000"})
		})
		s.check()
		row, err := s.create(as("ann"), "orders", map[string]any{"note": "hi"})
		if err != nil {
			t.Fatal(err)
		}
		if row["total"] != "12.5000" {
			t.Errorf("the response's total = %v, want the 12.5000 the hook stored", row["total"])
		}
		if seen.ID != row["id"] || seen.Row.Note != "hi" || seen.Was != nil {
			t.Errorf("change = %+v", seen)
		}
		var stored string
		if err := pool.QueryRow(`SELECT CAST(total AS TEXT) FROM orders`).Scan(&stored); err != nil || !strings.HasPrefix(stored, "12.5") {
			t.Errorf("stored total = %s, %v", stored, err)
		}
	})
}

type stock struct{ Total, Margin string }

func TestAnotherRowsWriteStaysOutOfTheResponse(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, pool *sql.DB, _ migrate.Dialect) {
		s := newShop(t, pool)
		var ids []string
		s.AfterCreate("orders", func(ctx context.Context, n sums, c needs.Change[order]) error {
			ids = append(ids, c.ID)
			return n.Totals.Row(ctx, ids[0], totals{Total: "9"})
		})
		s.check()
		s.order(as("ann"))
		row, err := s.create(as("ann"), "orders", map[string]any{"note": "hi"})
		if err != nil || row["total"] == "9" {
			t.Errorf("the second order's response = %v (%v): the 9 is the first order's", row, err)
		}
	})
}

func TestAHookFindsItsRowByTheEntitysKey(t *testing.T) {
	t.Run("renamed", func(t *testing.T) {
		stockByKey(t, schema.Field{Name: "code", Type: schema.String, Required: true, WireName: "sku"}, "7")
	})
	t.Run("integer", func(t *testing.T) {
		stockByKey(t, schema.Field{Name: "code", Type: schema.Int, Required: true}, 7)
	})
}

func stockByKey(t *testing.T, key schema.Field, code any) {
	testdb.ForEachDialect(t, func(t *testing.T, pool *sql.DB, _ migrate.Dialect) {
		s := newShop(t, pool)
		s.fw.Entity("stock", framework.EntityConfig{PrimaryKey: []string{"code"}, Fields: []schema.Field{key,
			{Name: "total", Type: schema.Decimal, ReadOnly: true, WireName: "sum"},
			{Name: "margin", Type: schema.Decimal, ReadOnly: true, Hidden: true},
		}})
		if err := framework.AutoMigrate(pool, s.fw.Registry); err != nil {
			t.Fatal(err)
		}
		s.AfterCreate("stock", func(ctx context.Context, n struct {
			Stock needs.Set[stock] `of:"stock"`
		}, c needs.Change[struct{}]) error {
			return n.Stock.Row(ctx, c.ID, stock{"2", "1.5"})
		})
		s.check()
		row, err := s.create(as("ann"), "stock", map[string]any{"code": code})
		if err != nil {
			t.Fatal(err)
		}
		_, twice := row["total"]
		if _, shown := row["margin"]; row["sum"] != "2" || twice || shown {
			t.Errorf("the response = %v, want the sum of 2 the hook stored, once, and no margin", row)
		}
		var margin string
		if err := pool.QueryRow(`SELECT CAST(margin AS TEXT) FROM stock`).Scan(&margin); err != nil || !strings.HasPrefix(margin, "1.5") {
			t.Errorf("stored margin = %q, %v, want 1.5", margin, err)
		}
	})
}

func TestWritesAtOnceLeaveTheResponseRight(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, pool *sql.DB, _ migrate.Dialect) {
		s := newShop(t, pool)
		s.AfterCreate("orders", func(ctx context.Context, n sums, c needs.Change[order]) error {
			var all sync.WaitGroup
			for i := range 40 {
				all.Go(func() { _ = n.Totals.Row(ctx, c.ID, totals{Total: strconv.Itoa(i)}) })
			}
			all.Wait()
			return nil
		})
		s.check()
		row, err := s.create(as("ann"), "orders", map[string]any{"note": "hi"})
		if err != nil {
			t.Fatal(err)
		}
		var stored string
		if err := pool.QueryRow(`SELECT CAST(CAST(total AS INTEGER) AS TEXT) FROM orders`).Scan(&stored); err != nil || row["total"] != stored {
			t.Errorf("the response's total = %v, and %s is stored (%v)", row["total"], stored, err)
		}
	})
}

func TestAMissingRowIsNotFound(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, pool *sql.DB, _ migrate.Dialect) {
		s := newShop(t, pool)
		s.AfterCreate("orders", func(ctx context.Context, n sums, c needs.Change[order]) error {
			for id, want := range map[string]bool{c.ID: true, "nobody": false} {
				if found, err := n.Totals.Lock(ctx, id); err != nil || found != want {
					t.Errorf("lock of %q = %v, %v, want %v", id, found, err, want)
				}
			}
			if _, found, err := n.Lines.One(ctx, c.ID); err != nil || found {
				t.Errorf("a line of an order with none = %v, %v", found, err)
			}
			return nil
		})
		s.check()
		s.order(as("ann"))
	})
}

func TestAHookThatIgnoresAFailedWriteFails(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, pool *sql.DB, _ migrate.Dialect) {
		s := newShop(t, pool)
		s.AfterCreate("orders", func(ctx context.Context, n sums, _ needs.Change[order]) error {
			_ = n.Totals.Row(ctx, "nobody", totals{Total: "1"})
			return nil
		})
		s.check()
		_, err := s.create(as("ann"), "orders", map[string]any{"note": "hi"})
		if err == nil || !strings.Contains(err.Error(), `orders has no row "nobody" to write`) || s.count("orders") != 0 {
			t.Errorf("a hook that ignored its write to a missing row = %v, %d orders", err, s.count("orders"))
		}
	})
}

func TestAWriteRollsBackWithItsHook(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, pool *sql.DB, _ migrate.Dialect) {
		s := newShop(t, pool)
		s.AfterCreate("lines", func(ctx context.Context, n sums, c needs.Change[line]) error {
			if err := n.Totals.Row(ctx, c.Row.OrderID, totals{Total: "9"}); err != nil {
				return err
			}
			lines, err := n.Lines.All(ctx, c.Row.OrderID)
			if err != nil || len(lines) != 1 || lines[0].Amount == nil {
				t.Errorf("the hook reads %v, %v, want the line being written", lines, err)
			}
			return errors.New("no")
		})
		s.check()
		id := s.order(as("ann"))
		if _, err := s.create(as("ann"), "lines", map[string]any{"orderId": id, "amount": "3"}); err == nil {
			t.Fatal("the hook's error did not fail the write")
		}
		var total float64
		if err := pool.QueryRow(`SELECT total FROM orders`).Scan(&total); err != nil || total != 0 {
			t.Errorf("total = %v, %v, want 0: the write outlived its transaction", total, err)
		}
		if n := s.count("lines"); n != 0 {
			t.Errorf("%d lines stored, want 0", n)
		}
	})
}

func TestUpdateAndDeleteSeeTheRowBefore(t *testing.T) {
	s := newShop(t, testdb.Open(t, migrate.DialectSQLite))
	var updated, deleted needs.Change[order]
	s.AfterUpdate("orders", func(_ context.Context, _ struct{}, c needs.Change[order]) error {
		updated = c
		return nil
	})
	s.AfterDelete("orders", func(_ context.Context, _ struct{}, c needs.Change[order]) error {
		deleted = c
		return nil
	})
	s.check()
	id := s.order(as("ann"))
	ch, err := s.fw.CrudHandler("orders")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ch.UpdateOne(as("ann"), id, map[string]any{"note": "bye"}); err != nil {
		t.Fatal(err)
	}
	if updated.Was == nil || updated.Was.Note != "hi" || updated.Row.Note != "bye" {
		t.Errorf("update = %+v", updated)
	}
	if err := ch.DeleteOne(as("ann"), id); err != nil {
		t.Fatal(err)
	}
	if deleted.ID != id || deleted.Was == nil || deleted.Was.Note != "bye" {
		t.Errorf("delete = %+v", deleted)
	}
}

func TestALoanEndsWithItsCall(t *testing.T) {
	s := newShop(t, testdb.Open(t, migrate.DialectSQLite))
	var kept sums
	s.AfterCreate("orders", func(_ context.Context, n sums, _ needs.Change[order]) error {
		kept = n
		return nil
	})
	s.check()
	id := s.order(as("ann"))
	ctx := context.Background()
	if err := kept.Totals.Row(ctx, id, totals{Total: "1"}); !errors.Is(err, needs.ErrOver) {
		t.Errorf("a write after the hook returned = %v, want ErrOver", err)
	}
	if _, err := kept.Lines.All(ctx, id); !errors.Is(err, needs.ErrOver) {
		t.Errorf("a read after the hook returned = %v, want ErrOver", err)
	}
	var zero sums
	_, lockErr := zero.Totals.Lock(ctx, id)
	_, readErr := needs.Read[order]{}.One(ctx, id)
	for name, err := range map[string]error{"write": zero.Totals.Row(ctx, id, totals{}), "lock": lockErr, "read": readErr} {
		if !errors.Is(err, needs.ErrNotLent) {
			t.Errorf("a %s through a zero value = %v, want ErrNotLent", name, err)
		}
	}
}

// The call's own user decides, whatever context the function passes on.
func TestAPageReadsAsItsCaller(t *testing.T) {
	s := newShop(t, testdb.Open(t, migrate.DialectSQLite))
	type reads struct {
		Order needs.Read[order] `of:"orders" with:"lines"`
	}
	show := s.Page("order", func(ctx context.Context, n reads, id string) (order, error) {
		return n.Order.One(handler.SetUser(ctx, user("ann")), id)
	})
	s.check()
	id := s.order(as("ann"))
	if _, err := s.create(as("ann"), "lines", map[string]any{"orderId": id, "amount": "3"}); err != nil {
		t.Fatal(err)
	}
	if got, err := show(as("ann"), id); err != nil || got.Note != "hi" || len(got.Lines) != 1 {
		t.Errorf("the owner reads %+v, %v", got, err)
	}
	if got, err := show(as("bob"), id); !crud.IsNotFound(err) {
		t.Errorf("another user reads %+v, %v, want not found", got, err)
	}
	if _, err := show(context.Background(), id); err == nil {
		t.Error("a signed-out caller reads the order")
	}
}

func TestAWriteNeedsATransaction(t *testing.T) {
	s := newShop(t, testdb.Open(t, migrate.DialectSQLite))
	s.AfterCreate("orders", func(ctx context.Context, n sums, c needs.Change[order]) error {
		return n.Totals.Row(ctx, c.ID, totals{Total: "1"})
	})
	s.check()
	data := map[string]any{"id": "o1"}
	if err := s.fw.HookRegistry("orders").ExecuteHooks(context.Background(), framework.AfterCreate, data); err == nil || !strings.Contains(err.Error(), "needs the transaction") {
		t.Errorf("a hook run with no transaction wrote: %v", err)
	}
}

func TestNothingRunsBeforeCheck(t *testing.T) {
	s := newShop(t, testdb.Open(t, migrate.DialectSQLite))
	s.AfterCreate("orders", func(context.Context, sums, needs.Change[order]) error {
		t.Error("the hook ran unchecked")
		return nil
	})
	if _, err := s.create(as("ann"), "orders", map[string]any{"note": "hi"}); err == nil || !strings.Contains(err.Error(), "has not passed Check") {
		t.Errorf("create = %v, want the unchecked hook's refusal", err)
	}
	if n := s.count("orders"); n != 0 {
		t.Errorf("%d orders stored, want 0", n)
	}
	if _, err := page[struct{}](s)(context.Background(), ""); err == nil {
		t.Error("the page ran unchecked")
	}
	if err := needs.New(s.fw, nil, s.fw.Registry).Check(context.Background()); err == nil {
		t.Error("an app with no database passed Check")
	}
}

func TestCheckStopsWithItsContext(t *testing.T) {
	fw := framework.NewApp(framework.WithDB(testdb.Open(t, migrate.DialectSQLite)))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := needs.New(fw, fw.DB, fw.Registry).Check(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("Check with a cancelled context = %v", err)
	}
}

func TestSQLiteRefusesADecimalItCannotStore(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, pool *sql.DB, dialect migrate.Dialect) {
		s := newShop(t, pool)
		s.AfterCreate("orders", func(ctx context.Context, n sums, c needs.Change[order]) error {
			return n.Totals.Row(ctx, c.ID, totals{Total: "99999999999999.9999"})
		})
		s.check()
		_, err := s.create(as("ann"), "orders", map[string]any{"note": "hi"})
		refused, ok := errors.AsType[*crud.ValidationError](err)
		if dialect == migrate.DialectPostgres {
			if err != nil {
				t.Errorf("Postgres stores the value exactly, got %v", err)
			}
			return
		}
		if !ok || len(refused.Fields()["total"]) == 0 {
			t.Errorf("create = %v, want a validation error on total", err)
		}
	})
}

type maybeTotal struct{ Total *string }

func TestASetMayHoldAPointer(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, pool *sql.DB, _ migrate.Dialect) {
		s := newShop(t, pool)
		var next *string
		s.AfterCreate("orders", func(ctx context.Context, n struct {
			Total needs.Set[maybeTotal] `of:"orders"`
		}, c needs.Change[order]) error {
			return n.Total.Row(ctx, c.ID, maybeTotal{next})
		})
		s.check()
		for _, total := range []*string{new("12.5"), nil} {
			next = total
			row, err := s.create(as("ann"), "orders", map[string]any{"note": "hi"})
			if err != nil {
				t.Fatal(err)
			}
			var stored sql.NullString
			if err := pool.QueryRow(`SELECT CAST(total AS TEXT) FROM orders WHERE id = '` + row["id"].(string) + `'`).Scan(&stored); err != nil {
				t.Fatal(err)
			}
			if total == nil && (row["total"] != nil || stored.Valid) || total != nil && (row["total"] != *total || !strings.HasPrefix(stored.String, *total)) {
				t.Errorf("a total set to %v is stored as %v, and the response says %v", total, stored, row["total"])
			}
		}
	})
}

func wantTool(t *testing.T, server *mcp.Server, when string, want bool) {
	t.Helper()
	tools, err := server.ListToolsFor(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if got := slices.ContainsFunc(tools, func(tool mcp.Tool) bool { return tool.Name == "app_needs" }); got != want {
		t.Errorf("%s, app_needs is listed: %v, want %v", when, got, want)
	}
	if _, err := server.CallTool(t.Context(), "app_needs", nil); (err == nil) != want {
		t.Errorf("%s, a call to app_needs = %v, want it to work: %v", when, err, want)
	}
}

func TestTheToolFollowsIntrospection(t *testing.T) {
	namesakes := func(server *mcp.Server) (err error) {
		for _, name := range []string{"app_routes", "app_config", "app_readiness"} {
			err = errors.Join(err, server.RegisterTool(name, "The app's own.", map[string]any{"type": "object"},
				func(context.Context, map[string]any) (any, error) { return "mine", nil }))
		}
		return err
	}
	for name, tc := range map[string]struct {
		dev  string
		opts []framework.AppOption
		want bool
		// kept is whether it stays when the dev loop's own tools are withdrawn, as on an address others can reach.
		kept bool
	}{
		"left out":     {},
		"namesakes":    {opts: []framework.AppOption{framework.WithMCPTools(namesakes)}},
		"with it":      {opts: []framework.AppOption{framework.WithMCPIntrospection()}, want: true, kept: true},
		"the dev loop": {dev: "1", want: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("GOFASTR_DEV", tc.dev)
			fw := framework.NewApp(append(tc.opts, framework.WithDB(testdb.Open(t, migrate.DialectSQLite)))...)
			if err := errors.Join(needs.New(fw, fw.DB, fw.Registry).AddTool(fw.MCP), fw.InitPlugins()); err != nil {
				t.Fatal(err)
			}
			wantTool(t, fw.MCP, "at the start", tc.want)
			fw.MCP.UnregisterDevImpliedTools()
			wantTool(t, fw.MCP, "without the dev loop's tools", tc.kept)
		})
	}
}

func TestSitesListWhatEachRowReaches(t *testing.T) {
	s := newShop(t, testdb.Open(t, migrate.DialectSQLite))
	s.AfterCreate("lines", noop[struct{ Parent sums }, line])
	s.Page("order", func(context.Context, struct {
		Order needs.Read[order] `of:"orders" with:"lines"`
	}, string) (order, error) {
		return order{}, nil
	})
	s.check()
	s.check() // a second Check lists nothing twice
	framework.WithMCPIntrospection()(s.fw)
	if err := errors.Join(s.AddTool(s.fw.MCP), s.fw.InitPlugins()); err != nil {
		t.Fatal(err)
	}
	out, err := s.fw.MCP.CallTool(context.Background(), "app_needs", nil)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`"effects":[{"verb":"read","table":"lines","with":"needs_test.amount"},{"verb":"write","table":"orders","columns":["total"],"with":"needs_test.totals"}]`,
		`"effects":[{"verb":"read as caller","table":"orders","with":"needs_test.order"},{"verb":"read as caller","table":"lines","with":"needs_test.order"}]`,
	} {
		if !strings.Contains(string(b), want) {
			t.Errorf("app_needs lacks %s\n%s", want, b)
		}
	}
	first := s.Sites()
	first[0].Effects[0].Table = "changed"
	if slices.ContainsFunc(s.Sites(), func(site needs.Site) bool { return site.Effects[0].Table == "changed" }) {
		t.Error("a caller can change what Sites lists")
	}
	first[0].Effects[1].Columns[0] = "changed"
	if got := s.Sites()[0].Effects[1].Columns[0]; got != "total" {
		t.Errorf("a caller changed the column a Set writes to %s", got)
	}
}
