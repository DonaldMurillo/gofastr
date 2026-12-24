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
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/experimental/needs"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/internal/testdb"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
)

type newOrder struct{ Note *string }

type newLine struct{ OrderID, Amount string }

type label struct{ Label string }

type copies struct {
	Old   needs.Read[order]      `of:"orders" with:"lines"`
	Order needs.Create[newOrder] `of:"orders"`
	Line  needs.Create[newLine]  `of:"lines"`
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

func (s shop) status(err error, want int) *handler.Error {
	s.t.Helper()
	got, ok := err.(*handler.Error)
	if !ok || got.Code != want {
		s.t.Fatalf("err = %#v, want a %d", err, want)
	}
	return got
}

func TestAnActionWritesAsItsCaller(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, pool *sql.DB, _ migrate.Dialect) {
		s := newShop(t, pool)
		hooked := 0
		s.AfterCreate("lines", func(context.Context, struct{}, needs.Change[line]) error {
			hooked++
			return nil
		})
		again := s.Action("order again", copyOrder)
		s.check()
		id := s.order(as("ann"))
		if _, err := s.create(as("ann"), "lines", map[string]any{"orderId": id, "amount": "3"}); err != nil {
			t.Fatal(err)
		}
		made, err := again(as("ann"), id)
		if err != nil {
			t.Fatal(err)
		}
		var owner, note string
		var lines int
		if err := pool.QueryRow(`SELECT user_id, note, (SELECT count(*) FROM lines WHERE order_id = orders.id) FROM orders WHERE id = $1`, made).
			Scan(&owner, &note, &lines); err != nil || owner != "ann" || note != "hi" || lines != 1 {
			t.Errorf("the copy = %s, %q, %d lines, %v", owner, note, lines, err)
		}
		if hooked != 2 {
			t.Errorf("the lines' hook ran %d times, want 2: a write as the caller runs hooks", hooked)
		}
		for who, ctx := range map[string]context.Context{"bob": as("bob"), "nobody": context.Background()} {
			_, err := again(ctx, id)
			s.status(err, http.StatusNotFound)
			if n := s.count("orders"); n != 2 {
				t.Errorf("%s copied ann's order", who)
			}
		}
	})
}

func TestAnActionThatFailsLeavesNothing(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, pool *sql.DB, _ migrate.Dialect) {
		s := newShop(t, pool)
		add := s.Action("add", func(ctx context.Context, n copies, lost bool) (id string, err error) {
			id, err = n.Order.Row(ctx, newOrder{})
			to := id
			if lost {
				to = ""
			}
			_, lineErr := n.Line.Row(ctx, newLine{OrderID: to, Amount: "3"})
			return id, errors.Join(err, lineErr)
		})
		s.check()
		out, err := add(as("ann"), true)
		refusal := s.status(err, http.StatusBadRequest)
		if len(refusal.Violations["orderId"]) == 0 || refusal.Reason != handler.ReasonValidationFailed {
			t.Errorf("the refusal does not name the field as a client does: %+v", refusal)
		}
		if out != "" || s.count("orders") != 0 {
			t.Errorf("a refused line left an order behind (%q)", out)
		}
		_, err = add(as("ann"), false)
		if err != nil || s.count("orders") != 1 {
			t.Errorf("a good line = %v", err)
		}
	})
}

type noted struct {
	Order needs.Update[newOrder] `of:"orders"`
}

func TestAnUpdateReachesOnlyTheCallersRow(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, pool *sql.DB, _ migrate.Dialect) {
		s := newShop(t, pool)
		var was []string
		s.AfterUpdate("orders", func(_ context.Context, _ struct{}, c needs.Change[order]) error {
			was = append(was, c.Was.Note)
			return nil
		})
		note := s.Action("note", func(ctx context.Context, n noted, in [2]string) (struct{}, error) {
			if in[1] == "" {
				return struct{}{}, n.Order.Row(ctx, in[0], newOrder{})
			}
			return struct{}{}, n.Order.Row(ctx, in[0], newOrder{Note: &in[1]})
		})
		s.check()
		id := s.order(as("ann"))
		if _, err := note(as("ann"), [2]string{id, "bye"}); err != nil || !slices.Equal(was, []string{"hi"}) {
			t.Errorf("the owner's update = %v, the hook saw %v", err, was)
		}
		_, err := note(as("ann"), [2]string{id, ""})
		s.status(err, http.StatusBadRequest)
		_, err = note(as("bob"), [2]string{id, "mine"})
		s.status(err, http.StatusNotFound)
		_, err = note(context.Background(), [2]string{id, "mine"})
		s.status(err, http.StatusUnauthorized)
		var stored string
		if err := pool.QueryRow(`SELECT note FROM orders`).Scan(&stored); err != nil || stored != "bye" {
			t.Errorf("note = %q, %v", stored, err)
		}
	})
}

type adder struct {
	Order needs.Update[newOrder] `of:"orders"`
	Line  needs.Create[newLine]  `of:"lines"`
}

func TestAWriteHonoursReadHooks(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, pool *sql.DB, _ migrate.Dialect) {
		s := newShop(t, pool)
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
		row, err := s.create(as("ann"), "orders", map[string]any{"note": "locked"})
		if err != nil {
			t.Fatal(err)
		}
		for _, act := range []func(context.Context, string) (string, error){change, add} {
			_, err := act(as("ann"), row["id"].(string))
			s.status(err, http.StatusNotFound)
		}
		if n := s.count("lines"); n != 0 {
			t.Errorf("%d lines on an order its caller cannot read", n)
		}
	})
}

func TestATokenWritesOnlyWhatItsScopesGrant(t *testing.T) {
	s := newShop(t, testdb.Open(t, migrate.DialectSQLite))
	again := s.Action("order again", copyOrder)
	s.check()
	id := s.order(as("ann"))
	for scopes, want := range map[string]int{"lines:read": 403, "orders:read lines:read": 403, "orders:read orders:write lines:read": 0} {
		_, err := again(access.WithHeldScopes(as("ann"), strings.Fields(scopes)), id)
		if want != 0 {
			s.status(err, want)
		} else if err != nil {
			t.Errorf("a token with %s = %v", scopes, err)
		}
	}
	if n := s.count("orders"); n != 2 {
		t.Errorf("%d orders, want the first and one copy", n)
	}
}

func TestAnIgnoredRefusalStillFailsTheAction(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, pool *sql.DB, _ migrate.Dialect) {
		s := newShop(t, pool)
		s.fw.HookRegistry("orders").RegisterHook(framework.AfterCreate, func(context.Context, any) error { return errors.New("not this one") })
		add := s.Action("add", func(ctx context.Context, n copies, _ string) (string, error) {
			_, _ = n.Order.Row(ctx, newOrder{})
			return "done", nil
		})
		s.check()
		if out, err := add(as("ann"), ""); err == nil || out != "" || s.count("orders") != 0 {
			t.Errorf("an action that ignored a refused write = %q, %v, %d orders", out, err, s.count("orders"))
		}
	})
}

func TestAnActionWaitsForAWriteItLeftRunning(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, pool *sql.DB, _ migrate.Dialect) {
		s := newShop(t, pool)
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
		if _, err := leave(as("ann"), ""); err == nil || s.count("orders") != 0 {
			t.Errorf("the action = %v, %d orders: it returned past a write still running", err, s.count("orders"))
		}
	})
}

func TestAWriteNeedsTheCallersPermission(t *testing.T) {
	s := newShop(t, testdb.Open(t, migrate.DialectSQLite))
	type prices struct {
		Add    needs.Create[label] `of:"prices"`
		Change needs.Update[label] `of:"prices"`
	}
	add := s.Action("add price", func(ctx context.Context, n prices, l label) (string, error) { return n.Add.Row(ctx, l) })
	change := s.Action("change price", func(ctx context.Context, n prices, id string) (string, error) {
		return "", n.Change.Row(ctx, id, label{"free"})
	})
	s.check()
	row, err := s.create(context.Background(), "prices", map[string]any{"label": "ten"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = add(as("ann"), label{"free"})
	if s.status(err, http.StatusForbidden); !errors.Is(err, crud.ErrForbidden) {
		t.Errorf("%v does not say it is forbidden", err)
	}
	_, err = change(as("ann"), row["id"].(string))
	s.status(err, http.StatusForbidden)
	_, err = add(context.Background(), label{"free"})
	s.status(err, http.StatusForbidden)
	if n := s.count("prices"); n != 1 {
		t.Errorf("%d prices stored, want the 1 the test made", n)
	}
}

// What an action's own error says is what its route answers.
func TestAnActionsOwnRefusalStands(t *testing.T) {
	s := newShop(t, testdb.Open(t, migrate.DialectSQLite))
	plain := errors.New("plain")
	fail := s.Action("fail", func(ctx context.Context, n copies, why string) (string, error) {
		switch _, err := n.Line.Row(ctx, newLine{Amount: "many"}); why {
		case "closed":
			if err == nil {
				t.Error("a line with a bad amount was stored")
			}
			return "", handler.WrapError(http.StatusConflict, i18n.StatusPhrase(http.StatusConflict), err)
		case "gone":
			return "", needs.Refuse(http.StatusGone, i18n.StatusPhrase(http.StatusGone))
		case "invalid":
			return "", crud.NewValidationError(map[string][]schema.Violation{"why": {{Reason: handler.ReasonValidationFailed}}})
		}
		return "", plain
	})
	s.check()
	_, err := fail(as("ann"), "closed")
	s.status(err, http.StatusConflict)
	_, err = fail(as("ann"), "gone")
	s.status(err, http.StatusGone)
	_, err = fail(as("ann"), "invalid")
	if refusal := s.status(err, http.StatusBadRequest); len(refusal.Violations["why"]) != 1 {
		t.Errorf("the refusal names no field: %+v", refusal)
	}
	if _, err = fail(as("ann"), "plain"); err != plain {
		t.Errorf("err = %v, want the action's own", err)
	}
}

type coded struct {
	OrderID, Amount string
	Code            *string
}

func (s shop) send(ctx context.Context, method, url string, body any) string {
	s.t.Helper()
	sent, err := json.Marshal(body)
	if err != nil {
		s.t.Fatal(err)
	}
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

func TestARefusedCallerIsAnsweredAsByTheRoute(t *testing.T) {
	s := newShop(t, testdb.Open(t, migrate.DialectSQLite))
	labelled := func(name string, tenants bool, may framework.AccessControl) {
		s.fw.Entity(name, framework.EntityConfig{
			Fields:   []schema.Field{{Name: "label", Type: schema.String}},
			Scope:    &framework.ScopeConfig{MultiTenant: tenants},
			Exposure: &framework.ExposureConfig{Access: may},
		})
	}
	labelled("rooms", true, framework.AccessControl{})
	labelled("rules", false, framework.AccessControl{Read: framework.Anyone})
	labelled("bans", false, framework.AccessControl{Read: framework.Anyone, Create: "bans.add", Update: "bans.edit"})
	if err := framework.AutoMigrate(s.fw.DB, s.fw.Registry); err != nil {
		t.Fatal(err)
	}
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
		for who, ctx := range map[string]context.Context{"ann": as("ann"), "nobody": context.Background()} {
			_, added := add(ctx, to)
			_, changed := change(ctx, to)
			body := map[string]any{"label": "x"}
			if got, want := said(added), s.send(ctx, "POST", "/"+to, body); got != want {
				t.Errorf("%s adds to %s: the action answers\n%s\nand the route\n%s", who, to, got, want)
			}
			if got, want := said(changed), s.send(ctx, "PATCH", "/"+to+"/r1", body); got != want {
				t.Errorf("%s changes %s: the action answers\n%s\nand the route\n%s", who, to, got, want)
			}
			if !errors.Is(added, crud.ErrForbidden) {
				t.Errorf("%s on %s = %v, want crud.ErrForbidden inside", who, to, added)
			}
		}
	}
}

func TestARefusedWriteAnswersAsItsRoute(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, pool *sql.DB, _ migrate.Dialect) {
		s := newShop(t, pool)
		type row struct {
			Line needs.Create[coded] `of:"lines"`
		}
		add := s.Action("add", func(ctx context.Context, n row, l coded) (string, error) { return n.Line.Row(ctx, l) })
		s.fw.HookRegistry("lines").RegisterHook(framework.BeforeCreate, func(_ context.Context, payload any) error {
			switch fmt.Sprint(payload.(map[string]any)["code"]) {
			case "own":
				return handler.Fail(http.StatusConflict, handler.ReasonAuthenticationRequired)
			case "own fields":
				return handler.ValidationError(map[string][]schema.Violation{"order_id": {{Reason: schema.ReasonNotInteger}}})
			case "plain":
				return errors.New("not today")
			case "field":
				return crud.NewValidationError(map[string][]schema.Violation{"order_id": {{Reason: schema.ReasonRequired}}})
			}
			return nil
		})
		s.check()
		id, taken := s.order(as("ann")), "taken"
		if _, err := add(as("ann"), coded{id, "1", &taken}); err != nil {
			t.Fatal(err)
		}
		for _, code := range []string{"own", "own fields", "plain", "field", "taken", "no order", "bad amount", "no amount"} {
			l := coded{id, "1", &code}
			switch code {
			case "no order":
				l.OrderID = "gone"
			case "bad amount":
				l.Amount = "many"
			case "no amount":
				l.Amount = ""
			}
			route := s.send(as("ann"), "POST", "/lines", map[string]any{"orderId": l.OrderID, "amount": l.Amount, "code": code})
			_, err := add(as("ann"), l)
			if got := said(err); got != route {
				t.Errorf("%s: the action answers\n%s\nand the route\n%s", code, got, route)
			}
		}
	})
}

type ownerNamed struct{ UserID, Note string }

type totalNamed struct{ Total string }

type halfLine struct{ Amount string }

type floatLine struct {
	OrderID string
	Amount  float64
}

func act[N any](s shop) {
	s.Action("an action", func(context.Context, N, string) (string, error) { return "", nil })
}

type codeNamed struct{ Code string }

type statusNamed struct{ Status string }

type closedNamed struct{ ClosedAt *time.Time }

// tickets are keyed by a code, move by their states, and have CRUD routes when on says so.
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
		if err := framework.AutoMigrate(s.fw.DB, s.fw.Registry); err != nil {
			s.t.Fatal(err)
		}
		add(s)
	}
}

func TestCheckRefusesATicketActionThat(t *testing.T) {
	refuses(t, map[string]broken{
		"changes the key": {tickets(true, act[struct {
			N needs.Update[codeNamed] `of:"tickets"`
		}]), "an update cannot change tickets.code"},
		"changes the state": {tickets(true, act[struct {
			N needs.Update[statusNamed] `of:"tickets"`
		}]), "an update cannot change tickets.status"},
		"writes a move's stamp": {tickets(true, act[struct {
			N needs.Update[closedNamed] `of:"tickets"`
		}]), "needs_test.closedNamed names tickets.closed_at, which a caller cannot write"},
		"creates where no route does": {tickets(false, act[struct {
			N needs.Create[codeNamed] `of:"tickets"`
		}]), "tickets has no CRUD routes that write, so nothing says which callers may"},
		"updates where no route does": {tickets(false, act[struct {
			N needs.Update[codeNamed] `of:"tickets"`
		}]), "tickets has no CRUD routes that write, so nothing says which callers may"},
		"adds to a view": {func(s shop) {
			s.fw.View(migrate.View{Name: "notes", Select: "SELECT id, note FROM orders",
				Columns: []migrate.Column{{Name: "id", Type: schema.String, PrimaryKey: true}, {Name: "note", Type: schema.String}}})
			act[struct {
				N needs.Create[newOrder] `of:"notes"`
			}](s)
		}, "notes has no CRUD routes that write, so nothing says which callers may"},
		"reads where no route does": {tickets(false, act[struct {
			N needs.Read[codeNamed] `of:"tickets"`
		}]), "tickets has its CRUD routes off, so it needs Exposure.Reader"},
	})
}

func TestCheckRefusesAnActionThat(t *testing.T) {
	refuses(t, map[string]broken{
		"creates with a column the server stamps": {act[struct {
			N needs.Create[ownerNamed] `of:"orders"`
		}], "needs_test.ownerNamed names orders.user_id, which a caller cannot write"},
		"updates a read-only column": {act[struct {
			N needs.Update[totalNamed] `of:"orders"`
		}], "needs_test.totalNamed names orders.total, which a caller cannot write"},
		"creates without a required column": {act[struct {
			N needs.Create[halfLine] `of:"lines"`
		}], "lines.order_id is required, and needs_test.halfLine has no field for it"},
		"holds a decimal in a float": {act[struct {
			N needs.Create[floatLine] `of:"lines"`
		}], "lines.amount is a decimal"},
		"reads every owner's rows": {act[struct{ Q needs.Query[everyNote] }],
			"an action may not read orders through needs_test.everyNote: not every caller may read it"},
	})
}
