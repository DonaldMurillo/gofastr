package framework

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

	uiapp "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/core/tracing"
	"github.com/DonaldMurillo/gofastr/framework/cron"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"github.com/DonaldMurillo/gofastr/internal/devstate"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

// devApp is an app as gofastr dev runs it, with a record, a traced database and set applied before its plugins start.
func devApp(t *testing.T, set func(*App)) *App {
	t.Helper()
	record, err := devstate.NewRecorder(t.TempDir(), "127.0.0.1:1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(record.Close)
	t.Setenv("GOFASTR_ENV", "development")
	t.Setenv("GOFASTR_DEV", "1")
	t.Setenv("GOFASTR_DEV_MCP", "")
	t.Setenv("GOFASTR_DEV_MCP_EXPOSE", "")
	t.Setenv(devstate.DirEnv, record.Dir())
	db, err := tracing.OpenDB("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(`CREATE TABLE notes (id INTEGER PRIMARY KEY, body TEXT, api_token TEXT); INSERT INTO notes VALUES (1, 'one', 'tok-1'), (2, 'two', 'tok-2')`); err != nil {
		t.Fatal(err)
	}
	a := NewApp(WithDB(db))
	if set != nil {
		set(a)
	}
	if err := a.InitPlugins(); err != nil {
		t.Fatal(err)
	}
	return a
}

// askMCP posts one request to the app's /mcp, with key unless it is empty.
func askMCP(t *testing.T, a *App, key, method string, params any, result any) *mcp.RPCError {
	t.Helper()
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, "http://localhost:8080/mcp", bytes.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json, text/event-stream")
	if key != "" {
		r.Header.Set(devstate.KeyHeader, key)
	}
	w := httptest.NewRecorder()
	a.MCP.ServeHTTP(w, r)
	var answer struct {
		Result json.RawMessage
		Error  *mcp.RPCError
	}
	if err := json.Unmarshal(w.Body.Bytes(), &answer); err != nil {
		t.Fatalf("%d %s: %v", w.Code, w.Body, err)
	}
	if answer.Error == nil {
		if err := json.Unmarshal(answer.Result, result); err != nil {
			t.Fatal(err)
		}
	}
	return answer.Error
}

type devAnswer struct {
	Content []struct{ Text string }
	IsError bool
}

// text is every block of the answer but the first.
func (d devAnswer) text() string {
	var out []string
	for _, c := range d.Content[1:] {
		out = append(out, c.Text)
	}
	return strings.Join(out, "\n")
}

func callDev(t *testing.T, a *App, tool string, args map[string]any, facts any) devAnswer {
	t.Helper()
	if args == nil {
		args = map[string]any{}
	}
	var out devAnswer
	if err := askMCP(t, a, a.devInspect.key, "tools/call", map[string]any{"name": tool, "arguments": args}, &out); err != nil {
		t.Fatalf("%s: %v", tool, err)
	}
	if facts != nil {
		if out.IsError {
			t.Fatalf("%s: %s", tool, out.Content[0].Text)
		}
		if err := json.Unmarshal([]byte(out.Content[0].Text), facts); err != nil {
			t.Fatalf("%s: %q: %v", tool, out.Content[0].Text, err)
		}
	}
	return out
}

func listDev(t *testing.T, a *App, key string) []string {
	t.Helper()
	var page struct{ Tools []struct{ Name string } }
	if err := askMCP(t, a, key, "tools/list", map[string]any{}, &page); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range page.Tools {
		names = append(names, tool.Name)
	}
	return names
}

func TestDevInspectToolsNeedTheLoopsKey(t *testing.T) {
	a := devApp(t, func(a *App) { a.SetDevPeople(fakePeople{}) })
	keyed := []string{devstate.OutputTool, "dev_request", "dev_requests", "dev_db_schema", "dev_db_query", "dev_users", "dev_user_create", devstate.SessionTool}
	if got := listDev(t, a, a.devInspect.key); !containsAll(got, keyed) {
		t.Errorf("with the key: %v, want %v among them", got, keyed)
	}
	for _, key := range []string{"", "wrong", a.devInspect.key + "x"} {
		open := listDev(t, a, key)
		for _, name := range keyed {
			checkWithheld(t, a, key, name, open)
		}
		if !containsAll(open, []string{devstate.StatusTool, "app_pages", "app_entities", "app_find_route"}) {
			t.Errorf("key %q does not list the shape tools: %v", key, open)
		}
	}
	a.guardDevMCPBind("0.0.0.0:8080", "tcp")
	for _, name := range append(keyed, "app_pages") {
		if a.MCP.HasTool(name) {
			t.Errorf("%s stays on an exposed address", name)
		}
	}
}

func checkWithheld(t *testing.T, a *App, key, name string, listed []string) {
	t.Helper()
	if slices.Contains(listed, name) {
		t.Errorf("key %q lists %s", key, name)
	}
	var out devAnswer
	err := askMCP(t, a, key, "tools/call", map[string]any{"name": name, "arguments": map[string]any{"path": "/", "sql": "SELECT 1", "as": "a", "email": "a"}}, &out)
	if err == nil || !strings.Contains(err.Message, "not found") {
		t.Errorf("key %q calls %s: %+v, %v", key, name, out, err)
	}
}

func containsAll(have, want []string) bool {
	return !slices.ContainsFunc(want, func(w string) bool { return !slices.Contains(have, w) })
}

func TestDevInspectorNeedsTheDevLoop(t *testing.T) {
	record, err := devstate.NewRecorder(t.TempDir(), "127.0.0.1:1")
	if err != nil {
		t.Fatal(err)
	}
	defer record.Close()
	t.Setenv("GOFASTR_ENV", "development")
	for _, tc := range []struct{ name, dev, optOut, dir string }{
		{"not in dev", "", "", record.Dir()},
		{"opted out", "1", "0", record.Dir()},
		{"no record", "1", "", ""},
		{"no key", "1", "", t.TempDir()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GOFASTR_DEV", tc.dev)
			t.Setenv("GOFASTR_DEV_MCP", tc.optOut)
			t.Setenv(devstate.DirEnv, tc.dir)
			a := NewApp()
			a.SetDevPeople(fakePeople{})
			if a.devInspect != nil {
				t.Error("the app records its requests")
			}
		})
	}
}

func explode() { panic("kaput") }

type devRequestFacts struct {
	Status    any
	Route     string
	SQL       []devStatement
	SQLTotal  int `json:"sql_total"`
	Headers   map[string]string
	Panic     string
	RequestID string `json:"request_id"`
	Reached   map[string]any
}

func explainedApp(t *testing.T) *App {
	return devApp(t, func(a *App) {
		a.Router().Get("/n1", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			for i := range 3 {
				var body string
				if err := a.DB.QueryRowContext(r.Context(), "SELECT body FROM notes WHERE id = ?", i%2+1).Scan(&body); err != nil {
					t.Error(err)
				}
			}
			http.SetCookie(w, &http.Cookie{Name: "sid", Value: "s3cret"})
			_, _ = w.Write([]byte(r.Host + r.Header.Get("X-Test") + r.URL.Query().Get("q")))
		}))
		a.Router().Post("/echo", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = r.ParseForm()
			_, _ = w.Write([]byte(r.Header.Get("Content-Type") + " " + r.PostForm.Get("a")))
		}))
		a.Router().Get("/big", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(strings.Repeat("x", devBodyMax+1000)))
		}))
		a.Router().Get("/long", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			for _, tail := range []string{"1", "2"} {
				if _, err := a.DB.ExecContext(r.Context(), "SELECT 1 /* "+strings.Repeat("x", devStatementText)+" */ + "+tail); err != nil {
					t.Error(err)
				}
			}
		}))
		a.Router().Get("/panic", http.HandlerFunc(func(http.ResponseWriter, *http.Request) { explode() }))
	})
}

func TestDevRequestExplainsTheResponse(t *testing.T) {
	a := explainedApp(t)
	var got devRequestFacts
	out := callDev(t, a, "dev_request", map[string]any{"path": "/n1?q=z&token=abc", "headers": map[string]any{"X-Test": "h"}}, &got)
	if got.Status != 200.0 || got.Route != "GET /n1" || got.SQLTotal != 3 || len(got.SQL) != 1 || got.SQL[0].Count != 3 {
		t.Errorf("facts = %+v", got)
	}
	if out.text() != "body:\nlocalhost:8080hz" {
		t.Errorf("text = %q", out.text())
	}
	if c := got.Headers["Set-Cookie"]; !strings.HasPrefix(c, "sid=hidden") {
		t.Errorf("cookie = %q", c)
	}

	var kept devRequest
	callDev(t, a, "dev_requests", map[string]any{"id": got.RequestID}, &kept)
	if kept.Path != "/n1?q=z&token=hidden" || len(kept.SQL) != 1 {
		t.Errorf("kept = %+v", kept)
	}

	if out = callDev(t, a, "dev_request", map[string]any{"path": "/echo", "form": map[string]any{"a": "b"}}, nil); out.text() != "body:\napplication/x-www-form-urlencoded b" {
		t.Errorf("form = %q", out.text())
	}

}

func TestDevRequestExplainsAFailure(t *testing.T) {
	a := explainedApp(t)
	var got devRequestFacts
	out := callDev(t, a, "dev_request", map[string]any{"path": "/panic"}, &got)
	if got.Status != 500.0 || got.Panic != "kaput" || !strings.Contains(out.text(), "framework.explode") {
		t.Errorf("panic = %+v\n%s", got, out.text())
	}

	got = devRequestFacts{}
	callDev(t, a, "dev_request", map[string]any{"path": "/echo", "method": "GET"}, &got)
	if got.Status != 405.0 || got.Reached["matched"] != "nothing" {
		t.Errorf("wrong method = %+v", got)
	}

	var list struct{ Requests []devRequest }
	callDev(t, a, "dev_requests", map[string]any{"min_status": 500}, &list)
	if len(list.Requests) != 1 || list.Requests[0].Path != "/panic" || list.Requests[0].Stack != "" {
		t.Errorf("failures = %+v", list.Requests)
	}
	for _, args := range []map[string]any{{"path": "http://elsewhere/"}, {"path": "//elsewhere"}, {"path": "/", "json": 1, "body": "x"}, {"path": "/", "as": "someone"}} {
		if out := callDev(t, a, "dev_request", args, nil); !out.IsError {
			t.Errorf("%v was sent", args)
		}
	}
}

func TestDevRequestKeepsLongStatementsApart(t *testing.T) {
	var got devRequestFacts
	callDev(t, explainedApp(t), "dev_request", map[string]any{"path": "/long"}, &got)
	if len(got.SQL) != 2 || got.SQL[0].Query != got.SQL[1].Query || len(got.SQL[0].Query) > devStatementText {
		t.Errorf("two texts that differ past the cut = %+v", got.SQL)
	}
}

func TestDevRequestLogHoldsWhatTheClientGot(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	a := devApp(t, func(a *App) {
		a.Router().Get("/slow", http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	})
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	w := httptest.NewRecorder()
	a.Router().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/slow", nil).WithContext(ctx))
	seen, ok := a.devInspect.requests.byID(w.Header().Get("X-Request-ID"))
	if !ok || w.Code < http.StatusInternalServerError || seen.Status != w.Code || seen.Route != "GET /slow" {
		t.Errorf("the client got %d and the log holds %+v, %v", w.Code, seen, ok)
	}
}

func TestDevToolsBoundWhatAClientAsksFor(t *testing.T) {
	for _, tc := range []struct {
		n    float64
		want int
	}{{-3, 1}, {0, 1}, {1, 1}, {7, 7}, {500, 500}, {501, 500}, {1e300, 500}} {
		if got := within(tc.n, 1, 500); got != tc.want {
			t.Errorf("within(%v) = %d, want %d", tc.n, got, tc.want)
		}
	}
	a := explainedApp(t)
	var got struct {
		Rows     [][]any
		More     bool
		Requests []devRequest
	}
	callDev(t, a, "dev_db_query", map[string]any{"sql": "SELECT id FROM notes", "limit": -1}, &got)
	if len(got.Rows) != 1 || !got.More {
		t.Errorf("rows for limit -1 = %+v", got)
	}
	for _, most := range []int{-1, 0} {
		if out := callDev(t, a, "dev_request", map[string]any{"path": "/n1?q=body", "max_body": most}, nil); strings.Contains(out.text(), "body:") {
			t.Errorf("max_body %d = %q", most, out.text())
		}
	}
	if out := callDev(t, a, "dev_request", map[string]any{"path": "/big", "max_body": 1e9}, nil).text(); len(out) < devBodyMax || len(out) > devBodyMax+100 {
		t.Errorf("max_body 1e9 answered %d bytes", len(out))
	}
	callDev(t, a, "dev_requests", map[string]any{"limit": -1}, &got)
	if len(got.Requests) != 1 {
		t.Errorf("requests for limit -1 = %+v", got.Requests)
	}
}

func TestDevRequestLogIsBounded(t *testing.T) {
	var log devRequestLog
	for i := range devKeptRequests + 5 {
		log.add(devRequest{ID: string(rune('a' + i))})
	}
	if len(log.kept) != devKeptRequests || log.kept[0].ID != string(rune('a'+5)) {
		t.Errorf("%d kept, oldest %q", len(log.kept), log.kept[0].ID)
	}
	var sql devSQL
	for i := range devKeptStatements + 3 {
		sql.add(tracing.Statement{Query: strings.Repeat("x", i+1)})
	}
	if list, total, unlisted := sql.read(); len(list) != devKeptStatements || total != devKeptStatements+3 || unlisted != 3 {
		t.Errorf("%d listed, %d in all, %d not listed", len(list), total, unlisted)
	}
}

func TestDevDBQueryOnlyReads(t *testing.T) {
	a := devApp(t, nil)
	var got struct {
		Columns []string
		Rows    [][]any
		More    bool
	}
	callDev(t, a, "dev_db_query", map[string]any{"sql": "SELECT id, body, api_token FROM notes WHERE id > ? ORDER BY id", "args": []any{0}, "limit": 1}, &got)
	if len(got.Rows) != 1 || got.Rows[0][1] != "one" || got.Rows[0][2] != "hidden" || !got.More {
		t.Errorf("rows = %+v", got)
	}
	for _, sql := range []string{
		"DELETE FROM notes", "WITH x AS (SELECT 1) DELETE FROM notes", "SELECT 1; DELETE FROM notes", "SELECT 1; PRAGMA query_only=0; DELETE FROM notes", "COMMIT", "PRAGMA writable_schema=1", "",
	} {
		if out := callDev(t, a, "dev_db_query", map[string]any{"sql": sql}, nil); !out.IsError {
			t.Errorf("%q ran: %+v", sql, out)
		}
	}
	var n int
	if err := a.DB.QueryRow("SELECT COUNT(*) FROM notes").Scan(&n); err != nil || n != 2 {
		t.Errorf("%d notes left, %v", n, err)
	}
	if _, err := a.DB.Exec("INSERT INTO notes VALUES (3, 'three', '')"); err != nil {
		t.Errorf("the app cannot write after a read: %v", err)
	}

	var schema struct {
		Dialect string
		Tables  []devTable
	}
	callDev(t, a, "dev_db_schema", map[string]any{"table": "NOTES"}, &schema)
	if len(schema.Tables) != 1 || !strings.Contains(schema.Tables[0].Definition, "api_token") {
		t.Errorf("schema = %+v", schema)
	}
}

// The engine must stop a write by itself, so devQuery is handed what oneReadStatement would refuse.
func TestDevQueryLeavesTheEngineNoWrite(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		mustExec(t, db, `CREATE TABLE notes (id INTEGER PRIMARY KEY, body TEXT)`)
		mustExec(t, db, `INSERT INTO notes VALUES (1, 'one')`)
		a := NewApp(WithDB(db))
		for _, text := range []string{"DELETE FROM notes", "SELECT 1; COMMIT; DELETE FROM notes", "COMMIT; DELETE FROM notes"} {
			_, ran := a.devQuery(t.Context(), text, nil, 5)
			var n int
			if err := db.QueryRow("SELECT COUNT(*) FROM notes").Scan(&n); err != nil || n != 1 {
				t.Fatalf("after %q (%v): %d notes, %v", text, ran, n, err)
			}
		}
		mustExec(t, db, `INSERT INTO notes VALUES (2, 'two')`)
	})
}

// A sequence keeps its new value through a rollback, so only the read-only transaction stops this one.
func TestDevQueryMovesNoSequence(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, dialect Dialect) {
		if dialect != DialectPostgres {
			t.Skip("SQLite has no sequences")
		}
		mustExec(t, db, `CREATE SEQUENCE ticket`)
		a := NewApp(WithDB(db))
		for _, text := range []string{"SELECT setval('ticket', 99)", "SELECT nextval('ticket')"} {
			if _, err := a.devQuery(t.Context(), text, nil, 5); err == nil {
				t.Errorf("SECURITY: [dev-query-writes] %s ran", text)
			}
		}
		var last int
		var called bool
		if err := db.QueryRow("SELECT last_value, is_called FROM ticket").Scan(&last, &called); err != nil || last != 1 || called {
			t.Errorf("the sequence is at %d, called %v, %v", last, called, err)
		}
	})
}

func TestDevQueryLeavesTheAppsSessionsAlone(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, dialect Dialect) {
		if dialect != DialectPostgres {
			t.Skip("only a Postgres read can change its session")
		}
		db.SetMaxOpenConns(1)
		mustExec(t, db, `CREATE TABLE notes (id INTEGER PRIMARY KEY)`)
		a := NewApp(WithDB(db))
		for _, text := range []string{"SELECT set_config('search_path', 'nowhere', false)", "SELECT pg_advisory_lock(7)"} {
			if _, err := a.devQuery(t.Context(), text, nil, 5); err != nil {
				t.Fatalf("%s: %v", text, err)
			}
		}
		mustExec(t, db, `INSERT INTO notes VALUES (1)`)
		var locks int
		if err := db.QueryRow(`SELECT COUNT(*) FROM pg_locks WHERE locktype = 'advisory' AND pid = pg_backend_pid()`).Scan(&locks); err != nil || locks != 0 {
			t.Errorf("SECURITY: [session-leak] the app's connection holds %d advisory locks, %v", locks, err)
		}
	})
}

func TestDevQueryStopsAtItsBudget(t *testing.T) {
	old := devQueryBudget
	devQueryBudget = 200 * time.Millisecond
	defer func() { devQueryBudget = old }()
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		defer cancel()
		_, err := NewApp(WithDB(db)).devQuery(ctx, "WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n) SELECT COUNT(*) FROM n", nil, 5)
		if !errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
			t.Errorf("an endless query ended with %v, the caller's own limit with %v", err, ctx.Err())
		}
	})
}

// The panic that a rollback beside the read can cause needs a gap too short to hit here, so this looks for the rollback.
func TestDevReadEndsOnlyWhenItReturns(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, dialect Dialect) {
		if dialect != DialectPostgres {
			t.Skip("only the Postgres read retires its connection")
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		err := NewApp(WithDB(db)).inDevReadTx(ctx, func(_ context.Context, tx devReadTx) error {
			cancel()
			time.Sleep(100 * time.Millisecond)
			stmt, err := tx.PrepareContext(t.Context(), "SELECT 1")
			if err != nil {
				return err
			}
			return stmt.Close()
		})
		if err != nil {
			t.Errorf("the read ended beside its function: %v", err)
		}
	})
}

func TestDevQueryIsLimitedByTheServerToo(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, dialect Dialect) {
		if dialect != DialectPostgres {
			t.Skip("SQLite runs in the app and has no request to lose")
		}
		db.SetMaxOpenConns(1)
		a := NewApp(WithDB(db))
		limit := func() int64 {
			got, err := a.devQuery(t.Context(), "SELECT setting::bigint FROM pg_settings WHERE name = 'statement_timeout'", nil, 5)
			if err != nil {
				t.Fatal(err)
			}
			return got["rows"].([][]any)[0][0].(int64)
		}
		if ms, most := limit(), (devQueryBudget + time.Second).Milliseconds(); ms < 1000 || ms > most {
			t.Errorf("the server stops the query after %d ms, want 1000 to %d", ms, most)
		}
		mustExec(t, db, `SET statement_timeout = 500`)
		if ms := limit(); ms != 500 {
			t.Errorf("the app's own limit of 500 ms became %d", ms)
		}
	})
}

func TestDevQueryStopsAtItsLimit(t *testing.T) {
	old := devQueryBudget
	devQueryBudget = 5 * time.Second
	defer func() { devQueryBudget = old }()
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		start := time.Now()
		got, err := NewApp(WithDB(db)).devQuery(t.Context(), "WITH RECURSIVE endless(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM endless) SELECT i FROM endless", nil, 3)
		if took := time.Since(start); took >= devQueryBudget {
			t.Errorf("three rows took %v, the whole budget", took)
		}
		if err != nil || fmt.Sprint(got["rows"], got["more"]) != "[[1] [2] [3]] true" {
			t.Errorf("got %v, %v", got, err)
		}
	})
}

func TestDevDBToolsReadBothEngines(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		mustExec(t, db, `CREATE TABLE notes (id INTEGER PRIMARY KEY, body TEXT)`)
		mustExec(t, db, `INSERT INTO notes VALUES (1, 'one')`)
		a := NewApp(WithDB(db))
		got, err := a.devQuery(t.Context(), "SELECT body FROM notes WHERE id = $1", []any{1}, 5)
		if rows, ok := got["rows"].([][]any); err != nil || !ok || len(rows) != 1 || rows[0][0] != "one" {
			t.Errorf("rows = %v, %v", got, err)
		}
		shape, err := a.toolDevDBSchema(t.Context(), map[string]any{"table": "notes"})
		if err != nil || !strings.Contains(fmt.Sprint(shape), "body") {
			t.Errorf("schema = %v, %v", shape, err)
		}
	})
}

func TestOneReadStatement(t *testing.T) {
	for _, tc := range []struct {
		sql                string
		sqlite, onPostgres bool
	}{
		{"select 1", true, true},
		{" -- why\n /* x */ (SELECT 1);  -- done\n", true, true},
		{"SELECT ';', \"a;b\" FROM t", true, true},
		{"SELECT 1; COMMIT", false, false},
		{"SELECT '\\'; COMMIT; --'", false, false},
		{"SELECT E'\\'; COMMIT; --'", false, true},
		{"SELECT '\\'; COMMIT", false, false},
		{"SELECT 'a' LIKE'a\\'; COMMIT; --'", false, false},
		{"SELECT 1 AS a$x$; COMMIT; SELECT 1 AS b$x$", false, false},
		{"SELECT $$;$$", false, true},
		{"SELECT $a$ $$ $a$; COMMIT", false, false},
		{"SELECT 1 /* /* */ ; COMMIT --*/", false, true},
		{"SELECT `a;b`", true, false},
		{"SELECT [a;b]", true, false},
		{"UPDATE t SET a = 1", false, false},
		{"'x'; SELECT 1", false, false},
		{"", false, false},
	} {
		if err := oneReadStatement(tc.sql, false); (err == nil) != tc.sqlite {
			t.Errorf("sqlite %q: %v", tc.sql, err)
		}
		if err := oneReadStatement(tc.sql, true); (err == nil) != tc.onPostgres {
			t.Errorf("postgres %q: %v", tc.sql, err)
		}
	}
}

func TestDevSchemaListsNoTriggerAsAnIndex(t *testing.T) {
	a := devApp(t, nil)
	if _, err := a.DB.Exec(`CREATE INDEX notes_body ON notes (body); CREATE TRIGGER notes_watch AFTER INSERT ON notes BEGIN SELECT 1; END`); err != nil {
		t.Fatal(err)
	}
	var got struct{ Tables []devTable }
	callDev(t, a, "dev_db_schema", map[string]any{"table": "notes"}, &got)
	if len(got.Tables) != 1 || len(got.Tables[0].Indexes) != 1 || !strings.HasPrefix(got.Tables[0].Indexes[0], "CREATE INDEX") {
		t.Errorf("schema = %+v", got)
	}
}

func TestShapeToolsDescribeTheApp(t *testing.T) {
	a := devApp(t, func(a *App) {
		a.Entity("posts", entity.EntityConfig{
			Fields:   []schema.Field{{Name: "title", Type: schema.String, Required: true}},
			Scope:    &entity.ScopeConfig{OwnerField: "user_id"},
			Exposure: &entity.ExposureConfig{Public: true},
		})
		a.Router().Get("/found/{id}", http.HandlerFunc(foundHandler))
	})
	var list struct{ Entities []map[string]any }
	callDev(t, a, "app_entities", nil, &list)
	if len(list.Entities) != 1 || list.Entities[0]["name"] != "posts" {
		t.Errorf("entities = %+v", list)
	}
	var one struct {
		Fields []map[string]any
		Scope  map[string]any
	}
	callDev(t, a, "app_entities", map[string]any{"name": "Posts"}, &one)
	title := slices.IndexFunc(one.Fields, func(f map[string]any) bool { return f["name"] == "title" })
	if title < 0 || one.Fields[title]["type"] != "string" || one.Fields[title]["required"] != true || one.Scope["OwnerField"] != "user_id" {
		t.Errorf("posts = %+v", one)
	}
	var route map[string]string
	callDev(t, a, "app_find_route", map[string]any{"path": "/found/4"}, &route)
	if route["pattern"] != "/found/{id}" || !strings.HasSuffix(route["handler"], "foundHandler") || !strings.HasPrefix(route["source"], "mcp_dev_inspect_test.go:") {
		t.Errorf("route = %v", route)
	}
}

func foundHandler(http.ResponseWriter, *http.Request) {}

func TestDevCronRunsAJobNow(t *testing.T) {
	ran := 0
	a := devApp(t, func(a *App) {
		s := cron.NewScheduler()
		if err := s.Register(cron.CronJob{Name: "nightly", Spec: "0 3 * * *", Run: func(context.Context) error { ran++; return errors.New("no disk") }}); err != nil {
			t.Fatal(err)
		}
		a.AddCron(s)
	})
	var list struct{ Jobs []map[string]string }
	callDev(t, a, "dev_cron", nil, &list)
	if len(list.Jobs) != 1 || list.Jobs[0]["name"] != "nightly" || list.Jobs[0]["next"] == "" {
		t.Errorf("jobs = %+v", list)
	}
	var done map[string]any
	callDev(t, a, "dev_cron", map[string]any{"run": "nightly"}, &done)
	if ran != 1 || done["ok"] != false || done["error"] != "no disk" {
		t.Errorf("ran %d times: %v", ran, done)
	}
	if out := callDev(t, a, "dev_cron", map[string]any{"run": "nope"}, nil); !out.IsError {
		t.Errorf("unknown job = %+v", out)
	}
}

type fakePeople struct{}

func (fakePeople) DevUsers(_ context.Context, limit int) ([]DevUser, int, error) {
	return []DevUser{{ID: "1", Email: "ada@example.com", Roles: []string{"admin"}}}, limit, nil
}
func (fakePeople) DevCreateUser(_ context.Context, email, _ string, roles []string) (DevUser, error) {
	return DevUser{ID: "2", Email: email, Roles: roles}, nil
}
func (fakePeople) DevSession(context.Context, string) (*http.Cookie, error) {
	return &http.Cookie{Name: "s", Value: "v"}, nil
}

func TestDevPeopleTools(t *testing.T) {
	a := devApp(t, func(a *App) {
		a.SetDevPeople(fakePeople{})
		a.Router().Get("/me", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(r.Header.Get("Cookie")))
		}))
	})
	var list struct {
		Users []DevUser
		Total int
	}
	callDev(t, a, "dev_users", map[string]any{"limit": 7}, &list)
	if len(list.Users) != 1 || list.Users[0].Email != "ada@example.com" || list.Total != 7 {
		t.Errorf("users = %+v", list)
	}
	var made DevUser
	callDev(t, a, "dev_user_create", map[string]any{"email": "bob@example.com", "roles": []any{"admin", "staff"}}, &made)
	if made.Email != "bob@example.com" || !slices.Equal(made.Roles, []string{"admin", "staff"}) {
		t.Errorf("made = %+v", made)
	}
	for want, args := range map[string]map[string]any{
		`"roles":[]`:   {"email": "none@example.com", "roles": []any{}},
		`"roles":null`: {"email": "default@example.com"},
	} {
		if out := callDev(t, a, "dev_user_create", args, nil); !strings.Contains(out.Content[0].Text, want) {
			t.Errorf("%v = %s, want %s passed on", args, out.Content[0].Text, want)
		}
	}
	if out := callDev(t, a, "dev_user_create", map[string]any{"email": "c@example.com", "roles": []any{1}}, nil); !out.IsError {
		t.Errorf("a numeric role was taken: %+v", out)
	}
	var session devstate.Session
	callDev(t, a, devstate.SessionTool, map[string]any{"as": "1"}, &session)
	if session.Name != "s" || session.Value != "v" {
		t.Errorf("session = %+v", session)
	}
	if out := callDev(t, a, "dev_request", map[string]any{"path": "/me", "as": "1"}, nil); out.text() != "body:\ns=v" {
		t.Errorf("as = %q", out.text())
	}
}

type aboutScreen struct{}

func (aboutScreen) Render() render.HTML                { return "<h1>About</h1>" }
func (aboutScreen) ScreenTitle(context.Context) string { return "About us" }

func TestPageToolsNameTheScreen(t *testing.T) {
	a := devApp(t, func(a *App) {
		site := uiapp.NewApp("site")
		site.Register("/about", aboutScreen{}, nil)
		site.Redirect("/old", "/about")
		a.Mount(uihost.New(site))
		a.Router().Post("/about", http.HandlerFunc(foundHandler))
		a.Router().Get("/files/", http.HandlerFunc(foundHandler))
	})
	var list struct{ Pages []map[string]any }
	callDev(t, a, "app_pages", nil, &list)
	old := slices.IndexFunc(list.Pages, func(p map[string]any) bool { return p["path"] == "/old" })
	if len(list.Pages) != 2 || old < 0 || list.Pages[old]["redirect_to"] != "/about" {
		t.Errorf("pages = %+v", list.Pages)
	}
	callDev(t, a, "app_pages", map[string]any{"contains": "ABOUT US"}, &list)
	if len(list.Pages) != 1 || list.Pages[0]["type"] != "framework.aboutScreen" {
		t.Errorf("filtered = %+v", list.Pages)
	}
	var found map[string]any
	callDev(t, a, "app_find_route", map[string]any{"path": "/about"}, &found)
	if source, ok := found["source"].(string); !ok || found["matched"] != "page" || !strings.HasPrefix(source, "mcp_dev_inspect_test.go:") {
		t.Errorf("found = %+v", found)
	}
	for _, tc := range []struct{ method, path, want string }{
		{"HEAD", "/about", `"matched":"page"`},
		{"POST", "/about", `"matched":"route"`},
		{"PUT", "/about", `"allowed":["GET","HEAD","POST"]`},
		{"GET", "/old", `"redirect_to":"/about"`},
		{"GET", "/files", `"redirect_to":"/files/"`},
		{"GET", "/nowhere", "no route or page"},
	} {
		if out := callDev(t, a, "app_find_route", map[string]any{"path": tc.path, "method": tc.method}, nil); !strings.Contains(out.Content[0].Text, tc.want) {
			t.Errorf("%s %s = %s, want %s", tc.method, tc.path, out.Content[0].Text, tc.want)
		}
	}
	if got := methodSource(&aboutScreen{}, "Render"); !strings.HasPrefix(got, "mcp_dev_inspect_test.go:") {
		t.Errorf("a value's method behind a pointer is at %q", got)
	}
}

func TestEntityToolShowsEveryRule(t *testing.T) {
	low, high := 1.0, 9.0
	a := devApp(t, func(a *App) {
		a.Entity("authors", entity.EntityConfig{Fields: []schema.Field{{Name: "name", Type: schema.String}}})
		a.Entity("books", entity.EntityConfig{
			Fields: []schema.Field{
				{Name: "title", Type: schema.String},
				{Name: "state", Type: schema.Enum, Values: []string{"new", "old"}, Default: "new"},
				{Name: "stars", Type: schema.Int, Min: &low, Max: &high},
				{Name: "author_id", Type: schema.UUID},
			},
			Relations:    []entity.Relation{{Type: entity.RelManyToOne, Name: "author", Entity: "authors", ForeignKey: []string{"author_id"}}},
			Indices:      []entity.Index{{Columns: []string{"stars"}}},
			SearchFields: []string{"title"},
		})
	})
	var one map[string]any
	out := callDev(t, a, "app_entities", map[string]any{"name": "books"}, &one)
	for _, want := range []string{`"values":["new","old"]`, `"default":"new"`, `"min":1`, `"max":9`, `"relations":[{`, `"indexes":[{`, `"search_fields":["title"]`} {
		if !strings.Contains(out.Content[0].Text, want) {
			t.Errorf("no %s in %s", want, out.Content[0].Text)
		}
	}
	if out := callDev(t, a, "app_entities", map[string]any{"name": "films"}, nil); !out.IsError || !strings.Contains(out.Content[0].Text, "authors, books") {
		t.Errorf("unknown entity = %+v", out)
	}
}
