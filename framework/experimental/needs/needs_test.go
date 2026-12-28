package needs_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/framework/experimental/needs"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/internal/testdb"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
	"github.com/DonaldMurillo/gofastr/framework/owner"
)

type (
	user  string
	order struct {
		Note  string  `json:"note"`
		Total string  `json:"total"`
		Lines []*line `json:"lines"`
	}
	line struct {
		OrderID string `json:"orderId"`
		Amount  string `json:"amount"`
	}
	totals     struct{ Total string }
	amount     struct{ Amount *string }
	stock      struct{ Total, Margin string }
	maybeTotal struct{ Total *string }
	newOrder   struct{ Note *string }
	newLine    struct{ OrderID, Amount string }
	label      struct{ Label string }
	ownerNamed struct{ UserID, Note string }
	totalNamed struct{ Total string }
	halfLine   struct{ Amount string }
	floatLine  struct {
		OrderID string
		Amount  float64
	}
	codeNamed    struct{ Code string }
	statusNamed  struct{ Status string }
	closedNamed  struct{ ClosedAt *time.Time }
	notReadOnly  struct{ Note string }
	noColumn     struct{ Missing string }
	otherTotals  struct{ Total string }
	embedded     struct{ totals }
	floatTotal   struct{ Total float64 }
	hiddenColumn struct{ total string }
	missingField struct{ ID string }
	extraField   struct{ ID, Note, Total string }
	badSQL       struct{ ID string }
	everyTip     struct{ Body string }
	everyNote    struct{ Note string }
	secret       struct{ Note string }
	openPrice    struct{ Label string }
	bill         struct{ OrderID string }
	mail         struct{ To, Text string }
	partial      struct{ id string }
	dropped      struct {
		ID string `json:"-"`
	}
	twice struct {
		From string `json:"To"`
		To   string
	}
	level  int
	half   struct{ OrderID string }
	shy    struct{ OrderID string }
	memo   struct{ OrderID string }
	base   struct{ ID string }
	nested struct {
		When   time.Time
		Next   *nested
		Orders map[string][]bill
	}
	coded struct {
		OrderID, Amount string
		Code            *string
	}
	both interface {
		json.Marshaler
		json.Unmarshaler
	}
	setOrd[C any] struct {
		N needs.Set[C] `of:"orders"`
	}
	creOrd[C any] struct {
		N needs.Create[C] `of:"orders"`
	}
	updOrd[C any] struct {
		N needs.Update[C] `of:"orders"`
	}
	readOrd[C any] struct {
		N needs.Read[C] `of:"orders"`
	}
	creLine[C any] struct {
		N needs.Create[C] `of:"lines"`
	}
	creTkt[C any] struct {
		N needs.Create[C] `of:"tickets"`
	}
	updTkt[C any] struct {
		N needs.Update[C] `of:"tickets"`
	}
	readTkt[C any] struct {
		N needs.Read[C] `of:"tickets"`
	}
	qryRow[R needs.Statement] struct{ Q needs.Query[R] }
	enqRow[J any]             struct{ N needs.Enqueue[J] }
	sndRow[M any]             struct{ N needs.Send[M] }
	sums                      struct {
		Lines  needs.Query[amount]
		Totals needs.Set[totals] `of:"orders"`
	}
	copies struct {
		Old   needs.Read[order]      `of:"orders" with:"lines"`
		Order needs.Create[newOrder] `of:"orders"`
		Line  needs.Create[newLine]  `of:"lines"`
	}
	adder struct {
		Order needs.Update[newOrder] `of:"orders"`
		Line  needs.Create[newLine]  `of:"lines"`
	}
	bills struct {
		Order needs.Create[newOrder] `of:"orders"`
		Bill  needs.Enqueue[bill]
	}
	mailer struct {
		Notes needs.Query[everyNote]
		Mail  needs.Send[mail]
	}
	broken struct {
		add  func(shop)
		want string
	}
	tableQueue struct {
		pool *sql.DB
		run  map[string]func(context.Context, []byte) error
	}
	shop struct {
		*needs.App
		fw *framework.App
		t  *testing.T
	}
)

func (amount) SQL() string {
	return `SELECT CAST(amount AS TEXT) AS amount FROM lines WHERE order_id = $1 ORDER BY id`
}
func (missingField) SQL() string                               { return `SELECT id, note FROM orders` }
func (extraField) SQL() string                                 { return `SELECT id, note FROM orders` }
func (badSQL) SQL() string                                     { return `SELECT id FROM nowhere` }
func (everyTip) SQL() string                                   { return `SELECT body FROM tips` }
func (everyNote) SQL() string                                  { return `SELECT note FROM orders` }
func (secret) SQL() string                                     { return `SELECT note FROM secrets` }
func (openPrice) SQL() string                                  { return `SELECT label FROM prices` }
func (b bill) Key() string                                     { return b.OrderID }
func (m *memo) Key() string                                    { return m.OrderID }
func (l level) MarshalText() ([]byte, error)                   { return []byte([]string{"low", "high"}[l]), nil }
func (h half) MarshalJSON() ([]byte, error)                    { return []byte(`{"id":"` + h.OrderID + `"}`), nil }
func (s *shy) MarshalJSON() ([]byte, error)                    { return half(*s).MarshalJSON() }
func elsewhere(context.Context, any) error                     { return nil }
func noop[N, T any](context.Context, N, needs.Change[T]) error { return nil }
func as(id string) context.Context                             { return handler.SetUser(context.Background(), user(id)) }
func act[N any](s shop) {
	s.Action("an action", func(context.Context, N, string) (string, error) { return "", nil })
}
func onCreate[N any](s shop) { s.AfterCreate("orders", noop[N, order]) }
func page[N any](s shop) func(context.Context, string) (string, error) {
	return s.Page("a page", func(context.Context, N, string) (string, error) { return "", nil })
}
func job[N, J any](name string) func(shop) {
	return func(s shop) { s.Job(name, func(context.Context, N, J) error { return nil }) }
}
func jobs(fns ...func(shop)) func(shop) {
	return func(s shop) {
		s.withQueue()
		for _, fn := range fns {
			fn(s)
		}
	}
}
func register[N any]() map[string]func(shop) {
	return map[string]func(shop){
		"hook": onCreate[N], "page": func(s shop) { page[N](s) }, "action": act[N], "job": job[N, mail]("do"),
	}
}
func (q *tableQueue) Put(ctx context.Context, tx *sql.Tx, j needs.Queued) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO jobs (name, payload, unique_key, caller) VALUES ($1, $2, $3, $4)`, j.Name, string(j.Payload), j.Key, j.Caller)
	return err
}
func (q *tableQueue) Run(name string, fn func(context.Context, []byte) error) { q.run[name] = fn }

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func check(t *testing.T, ok bool, format string, args ...any) {
	t.Helper()
	if !ok {
		t.Errorf(format, args...)
	}
}

func newShop(t *testing.T, pool *sql.DB) shop {
	t.Helper()
	was := owner.GetExtractor()
	owner.SetExtractor(func(ctx context.Context) (any, bool) {
		if u, ok := handler.GetUser(ctx); ok {
			return string(u.(user)), true
		}
		return nil, false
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
	must(t, framework.AutoMigrate(pool, fw.Registry))
	return shop{needs.New(fw, pool, fw.Registry), fw, t}
}

func sqliteShop(t *testing.T) shop {
	t.Helper()
	return newShop(t, testdb.Open(t, migrate.DialectSQLite))
}

func forEachShop(t *testing.T, fn func(*testing.T, shop, *sql.DB, migrate.Dialect)) {
	t.Helper()
	testdb.ForEachDialect(t, func(t *testing.T, pool *sql.DB, d migrate.Dialect) { fn(t, newShop(t, pool), pool, d) })
}

func (s shop) check() {
	s.t.Helper()
	must(s.t, s.Check(context.Background()))
}

func (s shop) create(ctx context.Context, ent string, body map[string]any) (map[string]any, error) {
	s.t.Helper()
	ch, err := s.fw.CrudHandler(ent)
	must(s.t, err)
	return ch.CreateOne(ctx, body)
}

func (s shop) mustCreate(ctx context.Context, ent string, body map[string]any) map[string]any {
	s.t.Helper()
	row, err := s.create(ctx, ent, body)
	must(s.t, err)
	return row
}

func (s shop) order(ctx context.Context) string {
	s.t.Helper()
	return s.mustCreate(ctx, "orders", map[string]any{"note": "hi"})["id"].(string)
}

func (s shop) queryStr(q string, args ...any) (v string) {
	s.t.Helper()
	must(s.t, s.fw.DB.QueryRow(q, args...).Scan(&v))
	return v
}

func (s shop) queryFloat(q string, args ...any) (v float64) {
	s.t.Helper()
	must(s.t, s.fw.DB.QueryRow(q, args...).Scan(&v))
	return v
}

func (s shop) count(table string) (n int) {
	s.t.Helper()
	must(s.t, s.fw.DB.QueryRow(`SELECT count(*) FROM `+table).Scan(&n))
	return n
}

func (s shop) withQueue() *tableQueue {
	s.t.Helper()
	_, err := s.fw.DB.Exec(`CREATE TABLE jobs (name TEXT, payload TEXT, unique_key TEXT, caller TEXT)`)
	must(s.t, err)
	q := &tableQueue{pool: s.fw.DB, run: map[string]func(context.Context, []byte) error{}}
	s.UseQueue(q)
	return q
}

func (s shop) tips(mask func(context.Context, any) any) {
	s.t.Helper()
	s.fw.Entity("tips", framework.EntityConfig{
		Fields:   []schema.Field{{Name: "body", Type: schema.String, Mask: mask}},
		Exposure: &framework.ExposureConfig{Public: true},
	})
	must(s.t, framework.AutoMigrate(s.fw.DB, s.fw.Registry))
}

func (s shop) status(err error, want int) *handler.Error {
	s.t.Helper()
	got, ok := err.(*handler.Error)
	if !ok || got.Code != want {
		s.t.Fatalf("err = %#v, want %d", err, want)
	}
	return got
}

func (s shop) send(ctx context.Context, method, url string, body any) string {
	s.t.Helper()
	sent, err := json.Marshal(body)
	must(s.t, err)
	w := httptest.NewRecorder()
	r := httptest.NewRequest(method, url, bytes.NewReader(sent)).WithContext(ctx)
	r.Header.Set("Content-Type", "application/json")
	s.fw.Router().ServeHTTP(w, r)
	return fmt.Sprintf("%d %s", w.Code, bytes.TrimSpace(w.Body.Bytes()))
}

func said(err error) string {
	w := httptest.NewRecorder()
	handler.WriteError(w, nil, err)
	return fmt.Sprintf("%d %s", w.Code, bytes.TrimSpace(w.Body.Bytes()))
}

func copyOrder(ctx context.Context, n copies, id string) (string, error) {
	old, err := n.Old.One(ctx, id)
	if err != nil {
		return "", err
	}
	made, err := n.Order.Row(ctx, newOrder{Note: &old.Note})
	if err != nil {
		return "", err
	}
	for _, l := range old.Lines {
		if _, err := n.Line.Row(ctx, newLine{OrderID: made, Amount: l.Amount}); err != nil {
			return "", err
		}
	}
	return made, nil
}

func buy(ctx context.Context, n bills, fail error) (string, error) {
	id, err := n.Order.Row(ctx, newOrder{})
	if err != nil {
		return "", err
	}
	return id, errors.Join(n.Bill.Put(ctx, bill{id}), fail)
}

func refuses(t *testing.T, cases map[string]broken) {
	t.Helper()
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			s := sqliteShop(t)
			tc.add(s)
			err := s.Check(context.Background())
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want refusal holding %q, got %v", tc.want, err)
			}
			check(t, len(s.Sites()) == 0, "refused app lists sites")
		})
	}
}

func tickets(on bool, add func(shop)) func(shop) {
	return func(s shop) {
		s.fw.Entity("tickets", framework.EntityConfig{
			PrimaryKey: []string{"code"},
			Fields: []schema.Field{
				{Name: "code", Type: schema.String, Required: true},
				{Name: "status", Type: schema.Enum, Default: "open", Values: []string{"open", "done"}},
				{Name: "closed_at", Type: schema.Timestamp},
			},
			States: &framework.StatesConfig{Field: "status", Initial: []string{"open"},
				Transitions: []framework.Transition{{Key: "close", From: []string{"open"}, To: "done", Stamp: "closed_at"}}},
			Exposure: &framework.ExposureConfig{Public: true, CRUD: &on},
		})
		must(s.t, framework.AutoMigrate(s.fw.DB, s.fw.Registry))
		add(s)
	}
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
			check(t, from == to || !from.ConvertibleTo(to), "%s converts to %s", from, to)
		}
	}
}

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
		check(t, err != nil && strings.Contains(string(out), want), "%s: want %q, got %v\n%s", name, want, err, out)
	}
	out, err := exec.Command("go", "build", "./testdata/shop").CombinedOutput()
	check(t, err == nil, "shop does not build: %v\n%s", err, out)
}

func TestCheckRefuses(t *testing.T) {
	_ = hiddenColumn{total: ""}
	refuses(t, map[string]broken{
		"a write set on a column clients may write": {onCreate[setOrd[notReadOnly]], "a client can write orders.note too"},
		"two writers of one column": {func(s shop) {
			onCreate[sums](s)
			s.AfterUpdate("orders", noop[setOrd[otherTotals], order])
		}, "orders.total has two writers: needs_test.totals and needs_test.otherTotals"},
		"a write set naming no column":         {onCreate[setOrd[noColumn]], "needs_test.noColumn.Missing names no one column of orders"},
		"a decimal held in a float":            {onCreate[setOrd[floatTotal]], "orders.total is a decimal; make needs_test.floatTotal.Total a string"},
		"a write set with an unexported field": {onCreate[setOrd[hiddenColumn]], "needs_test.hiddenColumn.total names no one column of orders"},
		"a write set that embeds another":      {onCreate[setOrd[embedded]], "needs_test.embedded.totals names no one column of orders"},
		"a write set with no entity":           {onCreate[struct{ N needs.Set[totals] }], `an of:"entity" tag must name the entity`},
		"an entity nobody registered":          {func(s shop) { s.AfterCreate("order", noop[struct{}, order]) }, "order"},
		"a field that is no capability":        {onCreate[struct{ DB *sql.DB }], "a *sql.DB is not something a call can be lent"},
		"an unexported field":                  {onCreate[struct{ lines needs.Query[amount] }], "an unexported field cannot be filled"},
		"a row that is no struct":              {onCreate[int], "its row int is not a struct"},
		"a column with no field":               {onCreate[qryRow[missingField]], `no field for the column "note"`},
		"a field with no column":               {onCreate[qryRow[extraField]], "needs_test.extraField.Total is a field its statement does not return"},
		"a statement the database refuses":     {onCreate[qryRow[badSQL]], "nowhere"},
		"a relation the entity lacks": {func(s shop) {
			page[struct {
				O needs.Read[order] `of:"orders" with:"items"`
			}](s)
		}, `orders has no relation "items"`},
		"a page that writes":                   {func(s shop) { page[setOrd[totals]](s) }, "a page may not write orders through needs_test.totals; a hook or a job may"},
		"a page that reads every owner's rows": {func(s shop) { page[qryRow[everyNote]](s) }, "a page may not read orders through needs_test.everyNote: not every caller may read it"},
		"a page that reads a table no entity owns": {func(s shop) {
			_, err := s.fw.DB.Exec(`CREATE TABLE secrets (note TEXT)`)
			must(s.t, err)
			page[qryRow[secret]](s)
		}, "a page may not read secrets through needs_test.secret: not every caller may read it"},
	})
}

func TestCheckRefusesAPageOnATableWhoseRows(t *testing.T) {
	hooked := func(on hook.HookType) func(shop) {
		return func(s shop) {
			s.tips(nil)
			s.fw.HookRegistry("tips").RegisterHook(on, func(context.Context, any) error { return nil })
			page[qryRow[everyTip]](s)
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
			page[qryRow[everyTip]](s)
		}, want},
	})
}

func TestAReadHookAddedAfterCheckClosesTheTable(t *testing.T) {
	s := sqliteShop(t)
	s.tips(nil)
	tips := s.Page("tips", func(ctx context.Context, n qryRow[everyTip], _ string) ([]everyTip, error) { return n.Q.All(ctx) })
	s.check()
	s.mustCreate(as("ann"), "tips", map[string]any{"body": "secret"})
	got, err := tips(as("ann"), "")
	check(t, err == nil && len(got) == 1, "tips = %v, %v", got, err)
	framework.OnBeforeList(s.fw, "tips", func(_ context.Context, p *hook.ListPayload) error {
		p.AddWhere("1 = 0")
		return nil
	})
	got, err = tips(as("ann"), "")
	check(t, err != nil && got == nil, "tips behind hook = %v, %v", got, err)
}

func TestAHookSumsAndTheResponseShowsIt(t *testing.T) {
	forEachShop(t, func(t *testing.T, s shop, _ *sql.DB, _ migrate.Dialect) {
		var seen needs.Change[order]
		s.AfterCreate("orders", func(ctx context.Context, n sums, c needs.Change[order]) error {
			seen = c
			_, hasTx := db.TxFromContext(ctx)
			check(t, !hasTx, "hook context carries transaction")
			return n.Totals.Row(ctx, c.ID, totals{Total: "12.5000"})
		})
		s.check()
		row := s.mustCreate(as("ann"), "orders", map[string]any{"note": "hi"})
		check(t, row["total"] == "12.5000" && seen.ID == row["id"] && seen.Row.Note == "hi" && seen.Was == nil, "row=%v change=%+v", row, seen)
		check(t, strings.HasPrefix(s.queryStr(`SELECT CAST(total AS TEXT) FROM orders`), "12.5"), "stored total mismatch")
	})
}

func TestAnotherRowsWriteStaysOutOfTheResponse(t *testing.T) {
	forEachShop(t, func(t *testing.T, s shop, _ *sql.DB, _ migrate.Dialect) {
		var ids []string
		s.AfterCreate("orders", func(ctx context.Context, n sums, c needs.Change[order]) error {
			ids = append(ids, c.ID)
			return n.Totals.Row(ctx, ids[0], totals{Total: "9"})
		})
		s.check()
		s.order(as("ann"))
		row, err := s.create(as("ann"), "orders", map[string]any{"note": "hi"})
		check(t, err == nil && row["total"] != "9", "second response = %v (%v)", row, err)
	})
}

func TestAHookFindsItsRowByTheEntitysKey(t *testing.T) {
	stockByKey := func(t *testing.T, key schema.Field, code any) {
		forEachShop(t, func(t *testing.T, s shop, pool *sql.DB, _ migrate.Dialect) {
			s.fw.Entity("stock", framework.EntityConfig{PrimaryKey: []string{"code"}, Fields: []schema.Field{key,
				{Name: "total", Type: schema.Decimal, ReadOnly: true, WireName: "sum"},
				{Name: "margin", Type: schema.Decimal, ReadOnly: true, Hidden: true},
			}})
			must(t, framework.AutoMigrate(pool, s.fw.Registry))
			s.AfterCreate("stock", func(ctx context.Context, n struct {
				Stock needs.Set[stock] `of:"stock"`
			}, c needs.Change[struct{}]) error {
				return n.Stock.Row(ctx, c.ID, stock{"2", "1.5"})
			})
			s.check()
			row := s.mustCreate(as("ann"), "stock", map[string]any{"code": code})
			_, twice := row["total"]
			_, shown := row["margin"]
			check(t, row["sum"] == "2" && !twice && !shown, "response = %v", row)
			check(t, strings.HasPrefix(s.queryStr(`SELECT CAST(margin AS TEXT) FROM stock`), "1.5"), "stored margin mismatch")
		})
	}
	t.Run("renamed", func(t *testing.T) {
		stockByKey(t, schema.Field{Name: "code", Type: schema.String, Required: true, WireName: "sku"}, "7")
	})
	t.Run("integer", func(t *testing.T) { stockByKey(t, schema.Field{Name: "code", Type: schema.Int, Required: true}, 7) })
}

func TestWritesAtOnceLeaveTheResponseRight(t *testing.T) {
	forEachShop(t, func(t *testing.T, s shop, _ *sql.DB, _ migrate.Dialect) {
		s.AfterCreate("orders", func(ctx context.Context, n sums, c needs.Change[order]) error {
			var all sync.WaitGroup
			for i := range 40 {
				all.Go(func() { _ = n.Totals.Row(ctx, c.ID, totals{Total: strconv.Itoa(i)}) })
			}
			all.Wait()
			return nil
		})
		s.check()
		row := s.mustCreate(as("ann"), "orders", map[string]any{"note": "hi"})
		check(t, row["total"] == s.queryStr(`SELECT CAST(CAST(total AS INTEGER) AS TEXT) FROM orders`), "response total mismatch")
	})
}

func TestAMissingRowIsNotFound(t *testing.T) {
	forEachShop(t, func(t *testing.T, s shop, _ *sql.DB, _ migrate.Dialect) {
		s.AfterCreate("orders", func(ctx context.Context, n sums, c needs.Change[order]) error {
			for id, want := range map[string]bool{c.ID: true, "nobody": false} {
				found, err := n.Totals.Lock(ctx, id)
				check(t, err == nil && found == want, "lock %q = %v, %v", id, found, err)
			}
			_, found, err := n.Lines.One(ctx, c.ID)
			check(t, err == nil && !found, "empty order line = %v, %v", found, err)
			return nil
		})
		s.check()
		s.order(as("ann"))
	})
}

func TestAHookThatIgnoresAFailedWriteFails(t *testing.T) {
	forEachShop(t, func(t *testing.T, s shop, _ *sql.DB, _ migrate.Dialect) {
		s.AfterCreate("orders", func(ctx context.Context, n sums, _ needs.Change[order]) error {
			_ = n.Totals.Row(ctx, "nobody", totals{Total: "1"})
			return nil
		})
		s.check()
		_, err := s.create(as("ann"), "orders", map[string]any{"note": "hi"})
		check(t, err != nil && strings.Contains(err.Error(), `orders has no row "nobody" to write`) && s.count("orders") == 0, "got %v", err)
	})
}

func TestAWriteRollsBackWithItsHook(t *testing.T) {
	forEachShop(t, func(t *testing.T, s shop, _ *sql.DB, _ migrate.Dialect) {
		s.AfterCreate("lines", func(ctx context.Context, n sums, c needs.Change[line]) error {
			if err := n.Totals.Row(ctx, c.Row.OrderID, totals{Total: "9"}); err != nil {
				return err
			}
			lines, err := n.Lines.All(ctx, c.Row.OrderID)
			check(t, err == nil && len(lines) == 1 && lines[0].Amount != nil, "hook reads %v, %v", lines, err)
			return errors.New("no")
		})
		s.check()
		id := s.order(as("ann"))
		_, err := s.create(as("ann"), "lines", map[string]any{"orderId": id, "amount": "3"})
		check(t, err != nil && s.queryFloat(`SELECT total FROM orders`) == 0 && s.count("lines") == 0, "rollback failed: %v", err)
	})
}

func TestUpdateAndDeleteSeeTheRowBefore(t *testing.T) {
	s := sqliteShop(t)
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
	must(t, err)
	_, err = ch.UpdateOne(as("ann"), id, map[string]any{"note": "bye"})
	must(t, err)
	check(t, updated.Was != nil && updated.Was.Note == "hi" && updated.Row.Note == "bye", "update = %+v", updated)
	must(t, ch.DeleteOne(as("ann"), id))
	check(t, deleted.ID == id && deleted.Was != nil && deleted.Was.Note == "bye", "delete = %+v", deleted)
}

func TestALoanEndsWithItsCall(t *testing.T) {
	s := sqliteShop(t)
	var kept sums
	s.AfterCreate("orders", func(_ context.Context, n sums, _ needs.Change[order]) error {
		kept = n
		return nil
	})
	s.check()
	id, ctx := s.order(as("ann")), context.Background()
	check(t, errors.Is(kept.Totals.Row(ctx, id, totals{Total: "1"}), needs.ErrOver), "post-return write")
	_, err := kept.Lines.All(ctx, id)
	check(t, errors.Is(err, needs.ErrOver), "post-return read")
	var zero sums
	_, lockErr := zero.Totals.Lock(ctx, id)
	_, readErr := needs.Read[order]{}.One(ctx, id)
	for name, err := range map[string]error{"write": zero.Totals.Row(ctx, id, totals{}), "lock": lockErr, "read": readErr} {
		check(t, errors.Is(err, needs.ErrNotLent), "zero %s = %v", name, err)
	}
}

func TestAPageReadsAsItsCaller(t *testing.T) {
	s := sqliteShop(t)
	show := s.Page("order", func(ctx context.Context, n struct {
		Order needs.Read[order] `of:"orders" with:"lines"`
	}, id string) (order, error) {
		return n.Order.One(handler.SetUser(ctx, user("ann")), id)
	})
	s.check()
	id := s.order(as("ann"))
	s.mustCreate(as("ann"), "lines", map[string]any{"orderId": id, "amount": "3"})
	got, err := show(as("ann"), id)
	check(t, err == nil && got.Note == "hi" && len(got.Lines) == 1, "owner reads %+v, %v", got, err)
	_, err = show(as("bob"), id)
	check(t, crud.IsNotFound(err), "bob err=%v", err)
	_, err = show(context.Background(), id)
	check(t, err != nil, "signed-out caller read order")
}

func TestAWriteNeedsATransaction(t *testing.T) {
	s := sqliteShop(t)
	s.AfterCreate("orders", func(ctx context.Context, n sums, c needs.Change[order]) error {
		return n.Totals.Row(ctx, c.ID, totals{Total: "1"})
	})
	s.check()
	err := s.fw.HookRegistry("orders").ExecuteHooks(context.Background(), framework.AfterCreate, map[string]any{"id": "o1"})
	check(t, err != nil && strings.Contains(err.Error(), "needs the transaction"), "got %v", err)
}

func TestNothingRunsBeforeCheck(t *testing.T) {
	s := sqliteShop(t)
	s.AfterCreate("orders", func(context.Context, sums, needs.Change[order]) error {
		t.Error("ran unchecked")
		return nil
	})
	_, err := s.create(as("ann"), "orders", map[string]any{"note": "hi"})
	check(t, err != nil && strings.Contains(err.Error(), "has not passed Check") && s.count("orders") == 0, "create = %v", err)
	_, err = page[struct{}](s)(context.Background(), "")
	check(t, err != nil, "page ran unchecked")
	check(t, needs.New(s.fw, nil, s.fw.Registry).Check(context.Background()) != nil, "no-db Check passed")
}

func TestCheckStopsWithItsContext(t *testing.T) {
	fw := framework.NewApp(framework.WithDB(testdb.Open(t, migrate.DialectSQLite)))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	check(t, errors.Is(needs.New(fw, fw.DB, fw.Registry).Check(ctx), context.Canceled), "cancelled Check")
}

func TestSQLiteRefusesADecimalItCannotStore(t *testing.T) {
	forEachShop(t, func(t *testing.T, s shop, _ *sql.DB, dialect migrate.Dialect) {
		s.AfterCreate("orders", func(ctx context.Context, n sums, c needs.Change[order]) error {
			return n.Totals.Row(ctx, c.ID, totals{Total: "99999999999999.9999"})
		})
		s.check()
		_, err := s.create(as("ann"), "orders", map[string]any{"note": "hi"})
		if dialect == migrate.DialectPostgres {
			must(t, err)
			return
		}
		refused, ok := errors.AsType[*crud.ValidationError](err)
		check(t, ok && len(refused.Fields()["total"]) > 0, "create = %v", err)
	})
}

func TestASetMayHoldAPointer(t *testing.T) {
	forEachShop(t, func(t *testing.T, s shop, pool *sql.DB, _ migrate.Dialect) {
		var next *string
		s.AfterCreate("orders", func(ctx context.Context, n setOrd[maybeTotal], c needs.Change[order]) error {
			return n.N.Row(ctx, c.ID, maybeTotal{next})
		})
		s.check()
		for _, total := range []*string{new("12.5"), nil} {
			next = total
			row := s.mustCreate(as("ann"), "orders", map[string]any{"note": "hi"})
			var stored sql.NullString
			must(t, pool.QueryRow(`SELECT CAST(total AS TEXT) FROM orders WHERE id = '`+row["id"].(string)+`'`).Scan(&stored))
			ok := (total == nil && row["total"] == nil && !stored.Valid) || (total != nil && row["total"] == *total && strings.HasPrefix(stored.String, *total))
			check(t, ok, "total=%v stored=%v resp=%v", total, stored, row["total"])
		}
	})
}

func wantTool(t *testing.T, server *mcp.Server, when string, want bool) {
	t.Helper()
	tools, err := server.ListToolsFor(t.Context())
	must(t, err)
	check(t, slices.ContainsFunc(tools, func(tool mcp.Tool) bool { return tool.Name == "app_needs" }) == want, "%s listed mismatch", when)
	_, err = server.CallTool(t.Context(), "app_needs", nil)
	check(t, (err == nil) == want, "%s call=%v want ok=%v", when, err, want)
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
		dev        string
		opts       []framework.AppOption
		want, kept bool
	}{
		"left out":     {},
		"namesakes":    {opts: []framework.AppOption{framework.WithMCPTools(namesakes)}},
		"with it":      {opts: []framework.AppOption{framework.WithMCPIntrospection()}, want: true, kept: true},
		"the dev loop": {dev: "1", want: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("GOFASTR_DEV", tc.dev)
			fw := framework.NewApp(append(tc.opts, framework.WithDB(testdb.Open(t, migrate.DialectSQLite)))...)
			must(t, errors.Join(needs.New(fw, fw.DB, fw.Registry).AddTool(fw.MCP), fw.InitPlugins()))
			wantTool(t, fw.MCP, "at the start", tc.want)
			fw.MCP.UnregisterDevImpliedTools()
			wantTool(t, fw.MCP, "without the dev loop's tools", tc.kept)
		})
	}
}

func TestSitesListWhatEachRowReaches(t *testing.T) {
	s := sqliteShop(t)
	s.AfterCreate("lines", noop[struct{ Parent sums }, line])
	s.Page("order", func(context.Context, struct {
		Order needs.Read[order] `of:"orders" with:"lines"`
	}, string) (order, error) {
		return order{}, nil
	})
	s.check()
	s.check()
	framework.WithMCPIntrospection()(s.fw)
	must(t, errors.Join(s.AddTool(s.fw.MCP), s.fw.InitPlugins()))
	out, err := s.fw.MCP.CallTool(context.Background(), "app_needs", nil)
	must(t, err)
	b, err := json.Marshal(out)
	must(t, err)
	for _, want := range []string{
		`"effects":[{"verb":"read","table":"lines","with":"needs_test.amount"},{"verb":"write","table":"orders","columns":["total"],"with":"needs_test.totals"}]`,
		`"effects":[{"verb":"read as caller","table":"orders","with":"needs_test.order"},{"verb":"read as caller","table":"lines","with":"needs_test.order"}]`,
	} {
		check(t, strings.Contains(string(b), want), "app_needs lacks %s\n%s", want, b)
	}
	first := s.Sites()
	first[0].Effects[0].Table, first[0].Effects[1].Columns[0] = "changed", "changed"
	check(t, !slices.ContainsFunc(s.Sites(), func(site needs.Site) bool { return site.Effects[0].Table == "changed" }) && s.Sites()[0].Effects[1].Columns[0] == "total", "caller mutated Sites()")
}

func TestAnActionWritesAsItsCaller(t *testing.T) {
	forEachShop(t, func(t *testing.T, s shop, pool *sql.DB, _ migrate.Dialect) {
		hooked := 0
		s.AfterCreate("lines", func(context.Context, struct{}, needs.Change[line]) error {
			hooked++
			return nil
		})
		again := s.Action("order again", copyOrder)
		s.check()
		id := s.order(as("ann"))
		s.mustCreate(as("ann"), "lines", map[string]any{"orderId": id, "amount": "3"})
		made, err := again(as("ann"), id)
		must(t, err)
		var own, note string
		var lines int
		err = pool.QueryRow(`SELECT user_id, note, (SELECT count(*) FROM lines WHERE order_id = orders.id) FROM orders WHERE id = $1`, made).Scan(&own, &note, &lines)
		check(t, err == nil && own == "ann" && note == "hi" && lines == 1 && hooked == 2, "copy=%s,%q,%d hooked=%d err=%v", own, note, lines, hooked, err)
		for _, ctx := range []context.Context{as("bob"), context.Background()} {
			_, err := again(ctx, id)
			s.status(err, http.StatusNotFound)
			check(t, s.count("orders") == 2, "unauthorized copy")
		}
	})
}

func TestAnActionThatFailsLeavesNothing(t *testing.T) {
	forEachShop(t, func(t *testing.T, s shop, _ *sql.DB, _ migrate.Dialect) {
		add := s.Action("add", func(ctx context.Context, n copies, lost bool) (string, error) {
			id, err := n.Order.Row(ctx, newOrder{})
			to := id
			if lost {
				to = ""
			}
			_, lerr := n.Line.Row(ctx, newLine{OrderID: to, Amount: "3"})
			return id, errors.Join(err, lerr)
		})
		s.check()
		out, err := add(as("ann"), true)
		r := s.status(err, http.StatusBadRequest)
		check(t, len(r.Violations["orderId"]) > 0 && r.Reason == handler.ReasonValidationFailed && out == "" && s.count("orders") == 0, "refusal=%+v", r)
		_, err = add(as("ann"), false)
		check(t, err == nil && s.count("orders") == 1, "good line=%v", err)
	})
}

func TestAnUpdateReachesOnlyTheCallersRow(t *testing.T) {
	forEachShop(t, func(t *testing.T, s shop, _ *sql.DB, _ migrate.Dialect) {
		var was []string
		s.AfterUpdate("orders", func(_ context.Context, _ struct{}, c needs.Change[order]) error {
			was = append(was, c.Was.Note)
			return nil
		})
		note := s.Action("note", func(ctx context.Context, n updOrd[newOrder], in [2]string) (struct{}, error) {
			var u newOrder
			if in[1] != "" {
				u.Note = &in[1]
			}
			return struct{}{}, n.N.Row(ctx, in[0], u)
		})
		s.check()
		id := s.order(as("ann"))
		_, err := note(as("ann"), [2]string{id, "bye"})
		check(t, err == nil && slices.Equal(was, []string{"hi"}), "update=%v was=%v", err, was)
		for _, tc := range []struct {
			ctx  context.Context
			val  string
			want int
		}{{as("ann"), "", http.StatusBadRequest}, {as("bob"), "mine", http.StatusNotFound}, {context.Background(), "mine", http.StatusUnauthorized}} {
			_, err := note(tc.ctx, [2]string{id, tc.val})
			s.status(err, tc.want)
		}
		check(t, s.queryStr(`SELECT note FROM orders`) == "bye", "note not bye")
	})
}

func TestAWriteHonoursReadHooks(t *testing.T) {
	forEachShop(t, func(t *testing.T, s shop, _ *sql.DB, _ migrate.Dialect) {
		framework.OnBeforeGet(s.fw, "orders", func(_ context.Context, p *hook.GetPayload) error {
			p.AddWhere("note <> 'locked'")
			return nil
		})
		change := s.Action("change", func(ctx context.Context, n adder, id string) (string, error) {
			return "", n.Order.Row(ctx, id, newOrder{Note: new("open")})
		})
		add := s.Action("add", func(ctx context.Context, n adder, id string) (string, error) {
			return n.Line.Row(ctx, newLine{OrderID: id, Amount: "1"})
		})
		s.check()
		id := s.mustCreate(as("ann"), "orders", map[string]any{"note": "locked"})["id"].(string)
		for _, fn := range []func(context.Context, string) (string, error){change, add} {
			_, err := fn(as("ann"), id)
			s.status(err, http.StatusNotFound)
		}
		check(t, s.count("lines") == 0, "lines written on locked order")
	})
}

func TestATokenWritesOnlyWhatItsScopesGrant(t *testing.T) {
	s := sqliteShop(t)
	again := s.Action("order again", copyOrder)
	s.check()
	id := s.order(as("ann"))
	for scopes, want := range map[string]int{"lines:read": 403, "orders:read lines:read": 403, "orders:read orders:write lines:read": 0} {
		_, err := again(access.WithHeldScopes(as("ann"), strings.Fields(scopes)), id)
		if want != 0 {
			s.status(err, want)
		} else {
			must(t, err)
		}
	}
	check(t, s.count("orders") == 2, "orders=%d want 2", s.count("orders"))
}

func TestAnIgnoredRefusalStillFailsTheAction(t *testing.T) {
	forEachShop(t, func(t *testing.T, s shop, _ *sql.DB, _ migrate.Dialect) {
		s.fw.HookRegistry("orders").RegisterHook(framework.AfterCreate, func(context.Context, any) error { return errors.New("not this one") })
		add := s.Action("add", func(ctx context.Context, n copies, _ string) (string, error) {
			_, _ = n.Order.Row(ctx, newOrder{})
			return "done", nil
		})
		s.check()
		out, err := add(as("ann"), "")
		check(t, err != nil && out == "" && s.count("orders") == 0, "got %q, %v", out, err)
	})
}

func TestAnActionWaitsForAWriteItLeftRunning(t *testing.T) {
	forEachShop(t, func(t *testing.T, s shop, _ *sql.DB, _ migrate.Dialect) {
		inHook := make(chan struct{})
		s.fw.HookRegistry("orders").RegisterHook(framework.AfterCreate, func(context.Context, any) error {
			close(inHook)
			time.Sleep(20 * time.Millisecond)
			return errors.New("not this one")
		})
		leave := s.Action("leave", func(ctx context.Context, n copies, _ string) (string, error) {
			go func() { _, _ = n.Order.Row(ctx, newOrder{}) }()
			<-inHook
			return "", nil
		})
		s.check()
		_, err := leave(as("ann"), "")
		check(t, err != nil && s.count("orders") == 0, "got %v, %d orders", err, s.count("orders"))
	})
}

func TestAWriteNeedsTheCallersPermission(t *testing.T) {
	s := sqliteShop(t)
	type prices struct {
		Add    needs.Create[label] `of:"prices"`
		Change needs.Update[label] `of:"prices"`
	}
	add := s.Action("add price", func(ctx context.Context, n prices, l label) (string, error) { return n.Add.Row(ctx, l) })
	change := s.Action("change price", func(ctx context.Context, n prices, id string) (string, error) {
		return "", n.Change.Row(ctx, id, label{"free"})
	})
	s.check()
	id := s.mustCreate(context.Background(), "prices", map[string]any{"label": "ten"})["id"].(string)
	_, err := add(as("ann"), label{"free"})
	s.status(err, http.StatusForbidden)
	check(t, errors.Is(err, crud.ErrForbidden), "err=%v want ErrForbidden", err)
	_, err = change(as("ann"), id)
	s.status(err, http.StatusForbidden)
	_, err = add(context.Background(), label{"free"})
	s.status(err, http.StatusForbidden)
	check(t, s.count("prices") == 1, "prices=%d", s.count("prices"))
}

func TestAnActionsOwnRefusalStands(t *testing.T) {
	s := sqliteShop(t)
	plain := errors.New("plain")
	fail := s.Action("fail", func(ctx context.Context, n copies, why string) (string, error) {
		switch _, err := n.Line.Row(ctx, newLine{Amount: "many"}); why {
		case "closed":
			return "", handler.WrapError(http.StatusConflict, i18n.StatusPhrase(http.StatusConflict), err)
		case "gone":
			return "", needs.Refuse(http.StatusGone, i18n.StatusPhrase(http.StatusGone))
		case "invalid":
			return "", crud.NewValidationError(map[string][]schema.Violation{"why": {{Reason: handler.ReasonValidationFailed}}})
		}
		return "", plain
	})
	s.check()
	for why, want := range map[string]int{"closed": http.StatusConflict, "gone": http.StatusGone} {
		_, err := fail(as("ann"), why)
		s.status(err, want)
	}
	_, err := fail(as("ann"), "invalid")
	check(t, len(s.status(err, http.StatusBadRequest).Violations["why"]) == 1, "missing violation")
	_, err = fail(as("ann"), "plain")
	check(t, err == plain, "err=%v want plain", err)
}

func TestARefusedCallerIsAnsweredAsByTheRoute(t *testing.T) {
	s := sqliteShop(t)
	for _, spec := range []struct {
		name    string
		tenants bool
		may     framework.AccessControl
	}{
		{"rooms", true, framework.AccessControl{}},
		{"rules", false, framework.AccessControl{Read: framework.Anyone}},
		{"bans", false, framework.AccessControl{Read: framework.Anyone, Create: "bans.add", Update: "bans.edit"}},
	} {
		s.fw.Entity(spec.name, framework.EntityConfig{
			Fields:   []schema.Field{{Name: "label", Type: schema.String}},
			Scope:    &framework.ScopeConfig{MultiTenant: spec.tenants},
			Exposure: &framework.ExposureConfig{Access: spec.may},
		})
	}
	must(t, framework.AutoMigrate(s.fw.DB, s.fw.Registry))
	type row struct {
		Room  needs.Create[label] `of:"rooms"`
		Rule  needs.Create[label] `of:"rules"`
		Ban   needs.Create[label] `of:"bans"`
		Room2 needs.Update[label] `of:"rooms"`
		Rule2 needs.Update[label] `of:"rules"`
		Ban2  needs.Update[label] `of:"bans"`
	}
	add := s.Action("add", func(ctx context.Context, n row, to string) (string, error) {
		return map[string]needs.Create[label]{"rooms": n.Room, "rules": n.Rule, "bans": n.Ban}[to].Row(ctx, label{"x"})
	})
	change := s.Action("change", func(ctx context.Context, n row, to string) (string, error) {
		return "", map[string]needs.Update[label]{"rooms": n.Room2, "rules": n.Rule2, "bans": n.Ban2}[to].Row(ctx, "r1", label{"x"})
	})
	s.check()
	for _, to := range []string{"rooms", "rules", "bans"} {
		for _, ctx := range []context.Context{as("ann"), context.Background()} {
			_, added := add(ctx, to)
			_, changed := change(ctx, to)
			body := map[string]any{"label": "x"}
			check(t, said(added) == s.send(ctx, "POST", "/"+to, body) && errors.Is(added, crud.ErrForbidden), "POST %s mismatch", to)
			check(t, said(changed) == s.send(ctx, "PATCH", "/"+to+"/r1", body), "PATCH %s mismatch", to)
		}
	}
}

func TestARefusedWriteAnswersAsItsRoute(t *testing.T) {
	forEachShop(t, func(t *testing.T, s shop, _ *sql.DB, _ migrate.Dialect) {
		add := s.Action("add", func(ctx context.Context, n creLine[coded], l coded) (string, error) { return n.N.Row(ctx, l) })
		s.fw.HookRegistry("lines").RegisterHook(framework.BeforeCreate, func(_ context.Context, payload any) error {
			return map[string]error{
				"own":        handler.Fail(http.StatusConflict, handler.ReasonAuthenticationRequired),
				"own fields": handler.ValidationError(map[string][]schema.Violation{"order_id": {{Reason: schema.ReasonNotInteger}}}),
				"plain":      errors.New("not today"),
				"field":      crud.NewValidationError(map[string][]schema.Violation{"order_id": {{Reason: schema.ReasonRequired}}}),
			}[fmt.Sprint(payload.(map[string]any)["code"])]
		})
		s.check()
		id, taken := s.order(as("ann")), "taken"
		_, err := add(as("ann"), coded{id, "1", &taken})
		must(t, err)
		for _, tc := range []struct{ code, oid, amt string }{
			{"own", id, "1"}, {"own fields", id, "1"}, {"plain", id, "1"}, {"field", id, "1"},
			{"taken", id, "1"}, {"no order", "gone", "1"}, {"bad amount", id, "many"}, {"no amount", id, ""},
		} {
			code := tc.code
			route := s.send(as("ann"), "POST", "/lines", map[string]any{"orderId": tc.oid, "amount": tc.amt, "code": code})
			_, err := add(as("ann"), coded{tc.oid, tc.amt, &code})
			check(t, said(err) == route, "%s: action=%s route=%s", code, said(err), route)
		}
	})
}

func TestCheckRefusesATicketActionThat(t *testing.T) {
	refuses(t, map[string]broken{
		"changes the key":             {tickets(true, act[updTkt[codeNamed]]), "an update cannot change tickets.code"},
		"changes the state":           {tickets(true, act[updTkt[statusNamed]]), "an update cannot change tickets.status"},
		"writes a move's stamp":       {tickets(true, act[updTkt[closedNamed]]), "needs_test.closedNamed names tickets.closed_at, which a caller cannot write"},
		"creates where no route does": {tickets(false, act[creTkt[codeNamed]]), "tickets has no CRUD routes that write, so nothing says which callers may"},
		"updates where no route does": {tickets(false, act[updTkt[codeNamed]]), "tickets has no CRUD routes that write, so nothing says which callers may"},
		"adds to a view": {func(s shop) {
			s.fw.View(migrate.View{Name: "notes", Select: "SELECT id, note FROM orders",
				Columns: []migrate.Column{{Name: "id", Type: schema.String, PrimaryKey: true}, {Name: "note", Type: schema.String}}})
			act[struct {
				N needs.Create[newOrder] `of:"notes"`
			}](s)
		}, "notes has no CRUD routes that write, so nothing says which callers may"},
		"reads where no route does": {tickets(false, act[readTkt[codeNamed]]), "tickets has its CRUD routes off, so it needs Exposure.Reader"},
	})
}

func TestCheckRefusesAnActionThat(t *testing.T) {
	refuses(t, map[string]broken{
		"creates with a column the server stamps": {act[creOrd[ownerNamed]], "needs_test.ownerNamed names orders.user_id, which a caller cannot write"},
		"updates a read-only column":              {act[updOrd[totalNamed]], "needs_test.totalNamed names orders.total, which a caller cannot write"},
		"creates without a required column":       {act[creLine[halfLine]], "lines.order_id is required, and needs_test.halfLine has no field for it"},
		"holds a decimal in a float":              {act[creLine[floatLine]], "lines.amount is a decimal"},
		"reads every owner's rows":                {act[qryRow[everyNote]], "an action may not read orders through needs_test.everyNote: not every caller may read it"},
	})
}

func TestAJobIsQueuedWithTheWriteThatAsksForIt(t *testing.T) {
	forEachShop(t, func(t *testing.T, s shop, pool *sql.DB, _ migrate.Dialect) {
		q := s.withQueue()
		var ran []bill
		s.Job("bill", func(_ context.Context, _ struct{}, b bill) error {
			ran = append(ran, b)
			return nil
		})
		buyAct := s.Action("buy", buy)
		s.check()
		_, err := buyAct(as("ann"), errors.New("no"))
		check(t, err != nil && s.count("jobs") == 0, "failed action left job")
		id, err := buyAct(as("ann"), nil)
		must(t, err)
		var name, payload, key, caller string
		must(t, pool.QueryRow(`SELECT name, payload, unique_key, caller FROM jobs`).Scan(&name, &payload, &key, &caller))
		check(t, [3]string{name, key, caller} == [3]string{"bill", id, "ann"}, "queued %q %q %q", name, key, caller)
		check(t, q.run[name](context.Background(), []byte(payload)) == nil && slices.Equal(ran, []bill{{id}}), "job ran=%v", ran)
		check(t, q.run[name](context.Background(), []byte("[")) != nil, "bad JSON ran")
	})
}

func TestAJobIsOneTransaction(t *testing.T) {
	forEachShop(t, func(t *testing.T, s shop, _ *sql.DB, _ migrate.Dialect) {
		q := s.withQueue()
		var fail error
		s.Job("bill", func(ctx context.Context, n setOrd[totals], b bill) error {
			return errors.Join(n.N.Row(ctx, b.OrderID, totals{"5"}), fail)
		})
		s.check()
		payload := []byte(`{"OrderID":"` + s.order(as("ann")) + `"}`)
		fail = errors.New("no")
		check(t, errors.Is(q.run["bill"](context.Background(), payload), fail) && s.queryFloat(`SELECT total FROM orders`) == 0, "failed job committed")
		fail = nil
		check(t, q.run["bill"](context.Background(), payload) == nil && s.queryFloat(`SELECT total FROM orders`) == 5, "job did not store 5")
	})
}

func TestAJobSendsOutsideATransaction(t *testing.T) {
	s := sqliteShop(t)
	q := s.withQueue()
	var sent []mail
	s.Sender("email", func(ctx context.Context, m mail) error {
		_, inTx := db.TxFromContext(ctx)
		check(t, !inTx, "sent inside tx")
		sent = append(sent, m)
		return nil
	})
	var kept mailer
	s.Job("bill", func(ctx context.Context, n mailer, _ bill) error {
		kept = n
		note, _, err := n.Notes.One(ctx)
		if err != nil {
			return err
		}
		return n.Mail.Now(ctx, mail{"ann", note.Note})
	})
	s.check()
	s.order(as("ann"))
	check(t, q.run["bill"](context.Background(), []byte(`{}`)) == nil && slices.Equal(sent, []mail{{"ann", "hi"}}), "sent=%v", sent)
	check(t, errors.Is(kept.Mail.Now(context.Background(), mail{}), needs.ErrOver) && len(sent) == 1, "post-return send")
	check(t, errors.Is(needs.Send[mail]{}.Now(context.Background(), mail{}), needs.ErrNotLent) && errors.Is(needs.Enqueue[bill]{}.Put(context.Background(), bill{}), needs.ErrNotLent), "zero caps")
}

func TestWhatEachKindMayHold(t *testing.T) {
	for name, tc := range map[string]struct {
		as  map[string]func(shop)
		may []string
	}{
		"read":           {register[qryRow[openPrice]](), []string{"action", "hook", "job", "page"}},
		"read a lock":    {register[qryRow[everyNote]](), []string{"hook", "job"}},
		"read as caller": {register[readOrd[order]](), []string{"action", "hook", "page"}},
		"write":          {register[setOrd[totals]](), []string{"hook", "job"}},
		"create":         {register[creOrd[newOrder]](), []string{"action"}},
		"update":         {register[updOrd[newOrder]](), []string{"action"}},
		"enqueue":        {register[enqRow[bill]](), []string{"action", "hook", "job"}},
		"send":           {register[sndRow[mail]](), []string{"job"}},
	} {
		for kind, add := range tc.as {
			s := sqliteShop(t)
			s.withQueue()
			s.Sender("email", func(context.Context, mail) error { return nil })
			s.Job("bill", func(context.Context, struct{}, bill) error { return nil })
			add(s)
			check(t, (s.Check(context.Background()) == nil) == slices.Contains(tc.may, kind), "%s in %s", name, kind)
		}
	}
}

func TestAKeyOnThePointerCounts(t *testing.T) {
	s := sqliteShop(t)
	s.withQueue()
	job[struct{}, memo]("memo")(s)
	put := s.Action("put", func(ctx context.Context, n enqRow[memo], id string) (string, error) {
		return "", n.N.Put(ctx, memo{id})
	})
	s.check()
	_, err := put(as("ann"), "o1")
	must(t, err)
	check(t, s.queryStr(`SELECT unique_key FROM jobs`) == "o1", "key mismatch")
}

func TestAPayloadMayNest(t *testing.T) {
	s := sqliteShop(t)
	q := s.withQueue()
	var got nested
	s.Job("nested", func(_ context.Context, _ struct{}, n nested) error {
		got = n
		return nil
	})
	s.check()
	want := nested{time.Unix(1, 5).UTC(), &nested{}, map[string][]bill{"a": {{"1"}}}}
	payload, err := json.Marshal(want)
	must(t, err)
	check(t, q.run["nested"](context.Background(), payload) == nil && reflect.DeepEqual(got, want), "got=%+v want=%+v", got, want)
}

func TestCheckRefusesAJobThat(t *testing.T) {
	_ = partial{id: ""}
	mailbox := func(s shop) { s.Sender("email", func(context.Context, mail) error { return nil }) }
	refuses(t, map[string]broken{
		"nobody runs":         {jobs(act[enqRow[bill]]), "no job runs a needs_test.bill"},
		"has no queue":        {job[struct{}, bill]("bill"), "the app has jobs and no queue"},
		"shares its payload":  {jobs(job[struct{}, bill]("one"), job[struct{}, bill]("two")), "needs_test.bill is run by two jobs, one and two"},
		"shares its name":     {jobs(job[struct{}, bill]("one"), job[struct{}, mail]("one")), "two jobs are named one"},
		"loses a field":       {jobs(job[struct{}, partial]("part")), "needs_test.partial.id is not stored with the job"},
		"hides a field":       {jobs(job[struct{}, dropped]("part")), "needs_test.dropped.ID is not stored with the job"},
		"loses a field below": {jobs(job[struct{}, struct{ All []partial }]("part")), "needs_test.partial.id is not stored with the job"},
		"embeds a struct":     {jobs(job[struct{}, struct{ base }]("part")), "embeds needs_test.base; name its fields instead"},
		"stores two as one":   {jobs(job[struct{}, twice]("part")), `needs_test.twice has two fields stored as "To"`},
		"cannot read a field": {jobs(job[struct{}, struct{ L level }]("part")), "needs_test.level does not come back from JSON"},
		"cannot be read":      {jobs(job[struct{}, half]("part")), "needs_test.half does not come back from JSON"},
		"may write itself":    {jobs(job[struct{}, struct{ All []shy }]("part")), "needs_test.shy does not come back from JSON"},
		"holds an interface":  {jobs(job[struct{}, struct{ V both }]("part")), "needs_test.both does not come back from JSON"},
		"has an array as key": {jobs(job[struct{}, struct{ M map[[2]int]string }]("part")), "map[[2]int]string does not come back from JSON"},
		"takes anything":      {jobs(job[struct{}, struct{ V any }]("part")), "interface {} does not come back from JSON"},
		"takes no struct":     {jobs(job[struct{}, string]("part")), "its payload string is not a struct"},
		"has no sender":       {jobs(job[sndRow[mail], bill]("bill")), "0 functions deliver a needs_test.mail"},
		"has two senders":     {jobs(mailbox, mailbox, job[sndRow[mail], bill]("bill")), "2 functions deliver a needs_test.mail"},
		"sends and writes": {jobs(mailbox, job[struct {
			Mail needs.Send[mail]
			N    needs.Set[totals] `of:"orders"`
		}, bill]("bill")), "a job that sends may not write orders through needs_test.totals"},
		"sends and queues": {jobs(mailbox, job[struct {
			Mail needs.Send[mail]
			N    needs.Enqueue[bill]
		}, bill]("bill")), "a job that sends may not enqueue bill through needs_test.bill"},
	})
}

func TestTheListSaysWhatFollows(t *testing.T) {
	s := sqliteShop(t)
	s.withQueue()
	s.fw.HookRegistry("orders").RegisterHook(framework.BeforeCreate, elsewhere)
	s.AfterCreate("orders", noop[enqRow[bill], order])
	s.AfterUpdate("orders", noop[struct{}, order])
	s.Job("bill", func(context.Context, struct{}, bill) error { return nil })
	act[bills](s)
	act[updOrd[newOrder]](s)
	s.check()
	const ours = "github.com/DonaldMurillo/gofastr/framework/experimental/needs"
	s.fw.HookRegistry("orders").RegisterHook(framework.AfterCreate, elsewhere)
	needs.New(s.fw, s.fw.DB, s.fw.Registry).AfterCreate("orders", noop[struct{}, order])
	want := map[string][]string{
		"create orders as its caller through needs_test.newOrder": {"after create orders", "hook " + ours + "_test.elsewhere", "hook " + ours + "_test.elsewhere", "hook " + ours + ".(*App).after[...].func1"},
		"update orders as its caller through needs_test.newOrder": {"after update orders"},
		"enqueue bill through needs_test.bill":                    {"job bill"},
	}
	seen := 0
	for _, site := range s.Sites() {
		for _, e := range site.Effects {
			seen++
			check(t, slices.Equal(e.Then, want[e.String()]), "%s -> %v want %v", e, e.Then, want[e.String()])
		}
	}
	check(t, seen == 4, "seen=%d want 4", seen)
}
