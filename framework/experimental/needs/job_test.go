package needs_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/framework/experimental/needs"
	"github.com/DonaldMurillo/gofastr/framework/internal/testdb"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
)

type bill struct{ OrderID string }

func (b bill) Key() string { return b.OrderID }

type mail struct{ To, Text string }

type tableQueue struct {
	pool *sql.DB
	run  map[string]func(context.Context, []byte) error
}

func (q *tableQueue) Put(ctx context.Context, tx *sql.Tx, j needs.Queued) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO jobs (name, payload, unique_key, caller) VALUES ($1, $2, $3, $4)`, j.Name, string(j.Payload), j.Key, j.Caller)
	return err
}

func (q *tableQueue) Run(name string, fn func(context.Context, []byte) error) { q.run[name] = fn }

func (s shop) withQueue() *tableQueue {
	s.t.Helper()
	if _, err := s.fw.DB.Exec(`CREATE TABLE jobs (name TEXT, payload TEXT, unique_key TEXT, caller TEXT)`); err != nil {
		s.t.Fatal(err)
	}
	q := &tableQueue{pool: s.fw.DB, run: map[string]func(context.Context, []byte) error{}}
	s.UseQueue(q)
	return q
}

type bills struct {
	Order needs.Create[newOrder] `of:"orders"`
	Bill  needs.Enqueue[bill]
}

func buy(ctx context.Context, n bills, fail error) (string, error) {
	id, err := n.Order.Row(ctx, newOrder{})
	if err != nil {
		return "", err
	}
	return id, errors.Join(n.Bill.Put(ctx, bill{id}), fail)
}

func TestAJobIsQueuedWithTheWriteThatAsksForIt(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, pool *sql.DB, _ migrate.Dialect) {
		s := newShop(t, pool)
		q := s.withQueue()
		var ran []bill
		s.Job("bill", func(_ context.Context, _ struct{}, b bill) error {
			ran = append(ran, b)
			return nil
		})
		buy := s.Action("buy", buy)
		s.check()
		if _, err := buy(as("ann"), errors.New("no")); err == nil || s.count("jobs") != 0 {
			t.Errorf("an action that failed left a job: %v", err)
		}
		id, err := buy(as("ann"), nil)
		if err != nil {
			t.Fatal(err)
		}
		var name, payload, key, caller string
		if err := pool.QueryRow(`SELECT name, payload, unique_key, caller FROM jobs`).Scan(&name, &payload, &key, &caller); err != nil {
			t.Fatal(err)
		}
		if got := [3]string{name, key, caller}; got != [3]string{"bill", id, "ann"} {
			t.Errorf("queued %q, want the bill of %s by ann", got, id)
		}
		if err := q.run[name](context.Background(), []byte(payload)); err != nil || !slices.Equal(ran, []bill{{id}}) {
			t.Errorf("the job ran with %v, %v", ran, err)
		}
		if err := q.run[name](context.Background(), []byte("[")); err == nil {
			t.Error("a payload that is no JSON ran")
		}
	})
}

func TestAJobIsOneTransaction(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, pool *sql.DB, _ migrate.Dialect) {
		s := newShop(t, pool)
		q := s.withQueue()
		var fail error
		s.Job("bill", func(ctx context.Context, n struct {
			Totals needs.Set[totals] `of:"orders"`
		}, b bill) error {
			return errors.Join(n.Totals.Row(ctx, b.OrderID, totals{"5"}), fail)
		})
		s.check()
		payload := []byte(`{"OrderID":"` + s.order(as("ann")) + `"}`)
		stored := func() (total float64) {
			if err := pool.QueryRow(`SELECT total FROM orders`).Scan(&total); err != nil {
				t.Fatal(err)
			}
			return total
		}
		fail = errors.New("no")
		if err := q.run["bill"](context.Background(), payload); !errors.Is(err, fail) || stored() != 0 {
			t.Errorf("a job that failed = %v, and left the total at %v", err, stored())
		}
		fail = nil
		if err := q.run["bill"](context.Background(), payload); err != nil || stored() != 5 {
			t.Errorf("the job = %v, total %v", err, stored())
		}
	})
}

type mailer struct {
	Notes needs.Query[everyNote]
	Mail  needs.Send[mail]
}

func TestAJobSendsOutsideATransaction(t *testing.T) {
	s := newShop(t, testdb.Open(t, migrate.DialectSQLite))
	q := s.withQueue()
	var sent []mail
	s.Sender("email", func(ctx context.Context, m mail) error {
		if _, ok := db.TxFromContext(ctx); ok {
			t.Error("a message goes out while a transaction is held")
		}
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
	if err := q.run["bill"](context.Background(), []byte(`{}`)); err != nil || !slices.Equal(sent, []mail{{"ann", "hi"}}) {
		t.Errorf("sent %v, %v", sent, err)
	}
	if err := kept.Mail.Now(context.Background(), mail{}); !errors.Is(err, needs.ErrOver) || len(sent) != 1 {
		t.Errorf("a send after the job returned = %v", err)
	}
	for name, err := range map[string]error{
		"send":    needs.Send[mail]{}.Now(context.Background(), mail{}),
		"enqueue": needs.Enqueue[bill]{}.Put(context.Background(), bill{}),
	} {
		if !errors.Is(err, needs.ErrNotLent) {
			t.Errorf("a zero %s = %v, want ErrNotLent", name, err)
		}
	}
}

type openPrice struct{ Label string }

func (openPrice) SQL() string { return `SELECT label FROM prices` }

func register[N any]() map[string]func(shop) {
	return map[string]func(shop){
		"hook":   func(s shop) { s.AfterCreate("orders", noop[N, order]) },
		"page":   func(s shop) { page[N](s) },
		"action": act[N],
		"job":    func(s shop) { s.Job("do", func(context.Context, N, mail) error { return nil }) },
	}
}

func TestWhatEachKindMayHold(t *testing.T) {
	for name, tc := range map[string]struct {
		as  map[string]func(shop)
		may []string
	}{
		"read":        {register[struct{ N needs.Query[openPrice] }](), []string{"action", "hook", "job", "page"}},
		"read a lock": {register[struct{ N needs.Query[everyNote] }](), []string{"hook", "job"}},
		"read as caller": {register[struct {
			N needs.Read[order] `of:"orders"`
		}](), []string{"action", "hook", "page"}},
		"write": {register[struct {
			N needs.Set[totals] `of:"orders"`
		}](), []string{"hook", "job"}},
		"create": {register[struct {
			N needs.Create[newOrder] `of:"orders"`
		}](), []string{"action"}},
		"update": {register[struct {
			N needs.Update[newOrder] `of:"orders"`
		}](), []string{"action"}},
		"enqueue": {register[struct{ N needs.Enqueue[bill] }](), []string{"action", "hook", "job"}},
		"send":    {register[struct{ N needs.Send[mail] }](), []string{"job"}},
	} {
		for kind, add := range tc.as {
			s := newShop(t, testdb.Open(t, migrate.DialectSQLite))
			s.withQueue()
			s.Sender("email", func(context.Context, mail) error { return nil })
			s.Job("bill", func(context.Context, struct{}, bill) error { return nil })
			add(s)
			if err := s.Check(context.Background()); (err == nil) != slices.Contains(tc.may, kind) {
				t.Errorf("%s in a %s: %v", name, kind, err)
			}
		}
	}
}

type partial struct{ id string }

type dropped struct {
	ID string `json:"-"`
}

type twice struct {
	From string `json:"To"`
	To   string
}

type level int

func (l level) MarshalText() ([]byte, error) { return []byte([]string{"low", "high"}[l]), nil }

// half writes itself as JSON its fields do not read back.
type half struct{ OrderID string }

func (h half) MarshalJSON() ([]byte, error) { return []byte(`{"id":"` + h.OrderID + `"}`), nil }

// shy does so only where Go can take its address, as in a slice.
type shy struct{ OrderID string }

func (s *shy) MarshalJSON() ([]byte, error) { return half(*s).MarshalJSON() }

type both interface {
	json.Marshaler
	json.Unmarshaler
}

type memo struct{ OrderID string }

func (m *memo) Key() string { return m.OrderID }

type nested struct {
	When   time.Time
	Next   *nested
	Orders map[string][]bill
}

type base struct{ ID string }

func jobs(fns ...func(shop)) func(shop) {
	return func(s shop) {
		s.withQueue()
		for _, fn := range fns {
			fn(s)
		}
	}
}

func job[N, J any](name string) func(shop) {
	return func(s shop) { s.Job(name, func(context.Context, N, J) error { return nil }) }
}

func TestAKeyOnThePointerCounts(t *testing.T) {
	s := newShop(t, testdb.Open(t, migrate.DialectSQLite))
	s.withQueue()
	job[struct{}, memo]("memo")(s)
	put := s.Action("put", func(ctx context.Context, n struct{ M needs.Enqueue[memo] }, id string) (string, error) {
		return "", n.M.Put(ctx, memo{id})
	})
	s.check()
	if _, err := put(as("ann"), "o1"); err != nil {
		t.Fatal(err)
	}
	var key string
	if err := s.fw.DB.QueryRow(`SELECT unique_key FROM jobs`).Scan(&key); err != nil || key != "o1" {
		t.Errorf("key = %q, %v", key, err)
	}
}

func TestAPayloadMayNest(t *testing.T) {
	s := newShop(t, testdb.Open(t, migrate.DialectSQLite))
	q := s.withQueue()
	var got nested
	s.Job("nested", func(_ context.Context, _ struct{}, n nested) error {
		got = n
		return nil
	})
	s.check()
	want := nested{time.Unix(1, 5).UTC(), &nested{}, map[string][]bill{"a": {{"1"}}}}
	payload, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	if err := q.run["nested"](context.Background(), payload); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("the job got %+v, %v, want %+v", got, err, want)
	}
}

func TestCheckRefusesAJobThat(t *testing.T) {
	_ = partial{id: ""}
	mailbox := func(s shop) { s.Sender("email", func(context.Context, mail) error { return nil }) }
	refuses(t, map[string]broken{
		"nobody runs":         {jobs(act[struct{ N needs.Enqueue[bill] }]), "no job runs a needs_test.bill"},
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
		"has no sender":       {jobs(job[struct{ N needs.Send[mail] }, bill]("bill")), "0 functions deliver a needs_test.mail"},
		"has two senders":     {jobs(mailbox, mailbox, job[struct{ N needs.Send[mail] }, bill]("bill")), "2 functions deliver a needs_test.mail"},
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

// The list says what a write sets off, hooks this package does not run included.
func TestTheListSaysWhatFollows(t *testing.T) {
	s := newShop(t, testdb.Open(t, migrate.DialectSQLite))
	s.withQueue()
	s.fw.HookRegistry("orders").RegisterHook(framework.BeforeCreate, elsewhere)
	s.AfterCreate("orders", noop[struct{ Bill needs.Enqueue[bill] }, order])
	s.AfterUpdate("orders", noop[struct{}, order])
	s.Job("bill", func(context.Context, struct{}, bill) error { return nil })
	act[bills](s)
	act[noted](s)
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
			if !slices.Equal(e.Then, want[e.String()]) {
				t.Errorf("%s %s: %s sets off %v, want %v", site.Kind, site.Name, e, e.Then, want[e.String()])
			}
		}
	}
	if seen != 4 {
		t.Errorf("%d effects listed, want 4", seen)
	}
}

func elsewhere(context.Context, any) error { return nil }
