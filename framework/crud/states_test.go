package crud

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/access"
	fwdb "github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/event"
	"github.com/DonaldMurillo/gofastr/framework/filter"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/internal/ownertest"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
	"github.com/DonaldMurillo/gofastr/framework/owner"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
)

const (
	statesInvoiceDDL   = `CREATE TABLE invoices (id TEXT PRIMARY KEY, number TEXT NOT NULL, status TEXT DEFAULT 'draft', amount INTEGER, paid_on TEXT, created_at TEXT, updated_at TEXT)`
	statesNoDefaultDDL = `CREATE TABLE invoices (id TEXT PRIMARY KEY, number TEXT NOT NULL, status TEXT, amount INTEGER, paid_on TEXT, created_at TEXT, updated_at TEXT)`
)

func statesInvoiceFields() []schema.Field {
	return []schema.Field{
		strField("number", true),
		{Name: "status", Type: schema.Enum, Default: "draft", Values: []string{"draft", "open", "paid", "void"}},
		intField("amount"),
		{Name: "paid_on", Type: schema.Date},
	}
}

func statesInvoiceStates() *entity.StatesConfig {
	return &entity.StatesConfig{
		Field:   "status",
		Initial: []string{"draft", "open"},
		Transitions: []entity.Transition{
			{Key: "issue", Label: "Issue", From: []string{"draft"}, To: "open"},
			{Key: "pay", Label: "Record payment", From: []string{"open"}, To: "paid", Stamp: "paid_on"},
			{Key: "void", From: []string{"draft", "open", "paid"}, To: "void"},
			{Key: "mark_overdue", From: []string{"open"}, To: "void", System: true},
		},
	}
}

func invoicesEntity(advisory bool) *entity.Entity {
	return entity.Define("invoices", entity.EntityConfig{
		Name: "invoices", Table: "invoices",
		Fields: []schema.Field{
			strField("number", true), {Name: "amount", Type: schema.Decimal},
			{Name: "status", Type: schema.Enum, Values: []string{"draft", "open", "paid", "void"}, Default: "draft"},
			{Name: "paid_on", Type: schema.Date},
		},
		States: &entity.StatesConfig{
			Field: "status", Initial: []string{"draft", "open"}, Advisory: advisory,
			Transitions: []entity.Transition{
				{Key: "issue", From: []string{"draft"}, To: "open"},
				{Key: "pay", From: []string{"open"}, To: "paid", Stamp: "paid_on"},
				{Key: "void", From: []string{"draft", "open"}, To: "void"},
				{Key: "mark_overdue", From: []string{"open"}, To: "open", System: true},
			},
		},
	})
}

func statesWorld(t *testing.T, mutators ...func(*entity.EntityConfig)) (*CrudHandler, *sql.DB) {
	t.Helper()
	return statesWorldDDL(t, statesInvoiceDDL, mutators...)
}

func statesWorldDDL(t *testing.T, ddl string, mutators ...func(*entity.EntityConfig)) (*CrudHandler, *sql.DB) {
	t.Helper()
	cfg := entity.EntityConfig{
		Name: "invoices", Table: "invoices", Fields: statesInvoiceFields(),
		States: statesInvoiceStates(), Exposure: &entity.ExposureConfig{Public: true},
	}.WithTimestamps(true)
	for _, m := range mutators {
		m(&cfg)
	}
	return setupSecurityTestHandler(t, cfg, ddl)
}

func statesRouter(ch *CrudHandler) *router.Router {
	r := router.New()
	RegisterCrudRoutes(r, ch, "/invoices")
	return r
}

func statesScopedWorld(t *testing.T, scope *entity.ScopeConfig, extraCol string) (*CrudHandler, *sql.DB) {
	t.Helper()
	ddl := `CREATE TABLE invoices (id TEXT PRIMARY KEY, number TEXT NOT NULL, status TEXT DEFAULT 'draft', amount INTEGER, paid_on TEXT, created_at TEXT, updated_at TEXT, ` + extraCol + `)`
	return statesWorldDDL(t, ddl, func(c *entity.EntityConfig) { c.Scope = scope })
}

func statesPermittedWorld(t *testing.T) (*CrudHandler, *sql.DB) {
	t.Helper()
	return statesWorld(t, func(c *entity.EntityConfig) {
		c.Exposure = &entity.ExposureConfig{Access: entity.AccessControl{Update: "invoices:write"}}
		c.States.Transitions[1].Permission = "invoices:pay"
	})
}

func seedStateInvoice(t *testing.T, db *sql.DB, id, status string, paidOn any) {
	t.Helper()
	mustExec(t, db, `INSERT INTO invoices (id, number, status, amount, paid_on, created_at, updated_at) VALUES (?, ?, ?, 7, ?, '2020-01-01T00:00:00.000000Z', '2020-01-01T00:00:00.000000Z')`, id, "row "+id, status, paidOn)
}

func readStateInvoice(t *testing.T, db *sql.DB, id string) (string, sql.NullString) {
	t.Helper()
	var status string
	var paidOn sql.NullString
	mustNoErr(t, db.QueryRow(`SELECT status, paid_on FROM invoices WHERE id = ?`, id).Scan(&status, &paidOn))
	return status, paidOn
}

func countInvoices(t *testing.T, db *sql.DB) int { t.Helper(); return rowCount(t, db, "invoices") }
func decodeStateBody(t *testing.T, rr *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	return decodeJSON[map[string]any](t, rr)
}

func schemaProps(t *testing.T, s map[string]any) map[string]any {
	t.Helper()
	props, ok := s["properties"].(map[string]any)
	if !ok {
		t.Fatalf("tool schema properties is %T, want map[string]any", s["properties"])
	}
	return props
}

func wantErrIs(t testing.TB, err, target error) {
	t.Helper()
	if !errors.Is(err, target) {
		t.Fatalf("err = %v, want %v", err, target)
	}
}

func wantContains(t testing.TB, s, sub string) {
	t.Helper()
	if !strings.Contains(s, sub) {
		t.Fatalf("missing %q in %q", sub, s)
	}
}

func wantNotContains(t testing.TB, s, sub string) {
	t.Helper()
	if strings.Contains(s, sub) {
		t.Fatalf("unexpected %q in %q", sub, s)
	}
}

func seededInvoiceWorld(t *testing.T, mutators ...func(*entity.EntityConfig)) (*CrudHandler, *sql.DB) {
	t.Helper()
	ch, db := statesWorld(t, mutators...)
	seedStateInvoice(t, db, "i1", "open", nil)
	return ch, db
}

func paidInvoiceWorld(t *testing.T) (*CrudHandler, *sql.DB) {
	t.Helper()
	ch, db := seededInvoiceWorld(t)
	mustVal(ch.RunTransition(context.Background(), "i1", "pay"))(t)
	return ch, db
}

func mutateInvoiceField(name string, fn func(*schema.Field)) func(*entity.EntityConfig) {
	return func(cfg *entity.EntityConfig) {
		for i := range cfg.Fields {
			if cfg.Fields[i].Name == name {
				fn(&cfg.Fields[i])
			}
		}
	}
}

func hideStatus(cfg *entity.EntityConfig) {
	mutateInvoiceField("status", func(f *schema.Field) { f.Hidden = true })(cfg)
}
func noStateDefault(cfg *entity.EntityConfig) {
	mutateInvoiceField("status", func(f *schema.Field) { f.Default = nil })(cfg)
}

func wantInvoiceStatus(t *testing.T, db *sql.DB, id, want string) sql.NullString {
	t.Helper()
	status, paidOn := readStateInvoice(t, db, id)
	mustEq(t, "invoice "+id+" status", status, want)
	return paidOn
}

func mustErrAs[T error](t testing.TB, err error) T {
	t.Helper()
	got, ok := errors.AsType[T](err)
	if !ok {
		var zero T
		t.Fatalf("err = %v (%T), want %T", err, err, zero)
	}
	return got
}

func stateErr(t *testing.T, err error) *StateError { t.Helper(); return mustErrAs[*StateError](t, err) }
func conflictErr(t *testing.T, err error) *TransitionConflictError {
	t.Helper()
	return mustErrAs[*TransitionConflictError](t, err)
}

func strSlice(raw any) []string {
	if ss, ok := raw.([]string); ok {
		return ss
	}
	vals, _ := raw.([]any)
	out := make([]string, 0, len(vals))
	for _, v := range vals {
		if s, ok := v.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func assertMovesEqual(t *testing.T, got, want []string) {
	t.Helper()
	mustEq(t, "moves", strings.Join(got, ","), strings.Join(want, ","))
}

func wantField422(t *testing.T, rr *httptest.ResponseRecorder, field string) map[string]any {
	t.Helper()
	wantStatus(t, rr, http.StatusUnprocessableEntity)
	body := decodeStateBody(t, rr)
	fields, _ := body["fields"].(map[string]any)
	if _, ok := fields[field]; !ok {
		t.Fatalf("422 body has no fields.%s: %v", field, body)
	}
	return body
}

func postTransition(t *testing.T, r http.Handler, path string, opts ...reqOpt) *httptest.ResponseRecorder {
	t.Helper()
	return doRouter(t, r, http.MethodPost, path, nil, append([]reqOpt{withHeader("Content-Type", "application/json")}, opts...)...)
}

func readInvoiceStatusByNumber(t *testing.T, db *sql.DB, number string) string {
	t.Helper()
	var status sql.NullString
	mustNoErr(t, db.QueryRow(`SELECT status FROM invoices WHERE number = ?`, number).Scan(&status))
	return status.String
}

func assertDirectStatusWriteRefused(t *testing.T, ch *CrudHandler, db *sql.DB, ctx context.Context) {
	t.Helper()
	_, err := ch.CreateOne(ctx, map[string]any{"number": "INV-9", "status": "paid"})
	stateErr(t, err)
	mustEq(t, "invoice count after refused create", countInvoices(t, db), 1)
	_, err = ch.UpdateOne(ctx, "i1", map[string]any{"status": "paid"})
	stateErr(t, err)
	wantInvoiceStatus(t, db, "i1", "open")
}

// --- LLMMD & MCP Schema ---

func TestLLMMDStatesSectionListsMoves(t *testing.T) {
	md := EntityLLMMD(invoicesEntity(false))
	for _, want := range []string{
		"## States\n",
		"`status` starts at one of: `draft`, `open`.",
		"| `issue` | `POST /invoices/{id}/transitions/issue` | `draft` → `open` | — |",
		"| `pay` | `POST /invoices/{id}/transitions/pay` | `open` → `paid` | `paidOn` |",
		"| `void` | `POST /invoices/{id}/transitions/void` | `draft`, `open` → `void` | — |",
		"`status` and every stamp change only through these moves",
	} {
		wantContains(t, md, want)
	}
	wantNotContains(t, md, "mark_overdue")
}

func TestLLMMDStatesAdvisoryOmitsRule(t *testing.T) {
	md := EntityLLMMD(invoicesEntity(true))
	wantContains(t, md, "POST /invoices/{id}/transitions/pay")
	wantNotContains(t, md, "change only through these moves")
}

func TestLLMMDStatesOmittedOnReadOnly(t *testing.T) {
	wantNotContains(t, EntityLLMMD(invoicesEntity(false), LLMMDOptions{ReadOnly: true}), "## States")
}

func TestLLMMDNoStatesSectionWithoutStates(t *testing.T) {
	posts := entity.Define("posts", entity.EntityConfig{Name: "posts", Table: "posts", Fields: []schema.Field{strField("title", true)}})
	wantNotContains(t, EntityLLMMD(posts), "## States")
}

func TestWriteToolSchemaNarrowsStates(t *testing.T) {
	props := schemaProps(t, writeToolSchema(invoicesEntity(false), nil))
	status, ok := props["status"].(map[string]any)
	mustEq(t, "create status present", ok, true)
	assertMovesEqual(t, strSlice(status["enum"]), []string{"draft", "open"})
	if values, _ := status["enum"].([]any); slices.Contains(values, nil) || status["type"] != "string" {
		t.Errorf("create tool status takes null: %v", status)
	}
	_, hasPaid := props["paid_on"]
	mustEq(t, "create paid_on", hasPaid, false)
	uprops := schemaProps(t, updateToolSchema(invoicesEntity(false), nil, []string{"id"}))
	for _, k := range []string{"status", "paid_on"} {
		_, has := uprops[k]
		mustEq(t, "update "+k, has, false)
	}
	_, hasID := uprops["id"]
	mustEq(t, "update id", hasID, true)
}

func TestWriteToolSchemaUnchangedWithoutEnforcement(t *testing.T) {
	advisory := schemaProps(t, writeToolSchema(invoicesEntity(true), nil))
	mustEq(t, "advisory status enum len", len(strSlice(advisory["status"].(map[string]any)["enum"])), 4)
	plain := entity.Define("posts", entity.EntityConfig{
		Name: "posts", Table: "posts",
		Fields: []schema.Field{strField("title", true), {Name: "status", Type: schema.Enum, Values: []string{"draft", "live"}}},
	})
	plainProps := schemaProps(t, writeToolSchema(plain, nil))
	mustEq(t, "no-states status enum len", len(strSlice(plainProps["status"].(map[string]any)["enum"])), 2)
}

// --- MCP Transition Security ---

func assertMCPMoveAccess(t *testing.T, server *mcp.Server, db *sql.DB, ctx context.Context, dispatched *int, label string, wantMoves []string, idx int) {
	t.Helper()
	visible := map[string]bool{}
	for _, tool := range mustVal(server.ListToolsFor(ctx))(t) {
		visible[tool.Name] = true
	}
	for _, move := range []string{"void", "pay"} {
		want := slices.Contains(wantMoves, move)
		mustEq(t, label+" "+move+" visibility", visible["invoices_"+move], want)
		id := fmt.Sprintf("%s-%s-%d", label, move, idx)
		seedStateInvoice(t, db, id, "open", nil)
		before := *dispatched
		_, err := server.CallTool(ctx, "invoices_"+move, map[string]any{"id": id})
		mustEq(t, label+" "+move+" allowed", err == nil, want)
		if !want {
			mustEq(t, label+" "+move+" dispatched", *dispatched, before)
		}
		state, _ := readStateInvoice(t, db, id)
		mustEq(t, label+" "+move+" moved", state != "open", want)
	}
}

func TestMCPMovesRequireOwnPermission(t *testing.T) {
	crud, db := statesWorld(t)
	crud.Entity.Config.Exposure.Access.Update = "invoices:update"
	for i := range crud.Entity.Config.States.Transitions {
		if m := &crud.Entity.Config.States.Transitions[i]; m.Key == "void" || m.Key == "pay" {
			m.Permission = "invoices:" + m.Key
		}
	}
	policy := access.NewRolePolicy()
	for role, perms := range map[string][]access.Permission{
		"editor": {"invoices:update"}, "voider": {"invoices:update", "invoices:void"},
		"payer": {"invoices:update", "invoices:pay"}, "wildcard": {access.Wildcard},
		"no_update": {"invoices:void"}, "all": {access.Wildcard, "invoices:void", "invoices:pay"},
	} {
		mustNoErr(t, policy.Grant(role, perms...))
	}
	server, router, dispatched := mcp.NewServer(), statesRouter(crud), 0
	mustNoErr(t, RegisterEntityMCPTools(server, crud, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dispatched++
		router.ServeHTTP(w, r)
	})))
	for i, tc := range []struct {
		role   string
		scopes []string
		moves  []string
	}{
		{"editor", nil, nil}, {"voider", nil, []string{"void"}}, {"payer", nil, []string{"pay"}},
		{"wildcard", nil, nil}, {"no_update", nil, nil}, {"all", nil, []string{"void", "pay"}},
		{"all", []string{"invoices:update"}, nil}, {"all", []string{"invoices:update", "invoices:void"}, []string{"void"}},
	} {
		ctx := access.WithRoles(access.WithPolicy(handler.SetUser(context.Background(), struct{ ID string }{ID: "caller"}), policy), []string{tc.role})
		if tc.scopes != nil {
			ctx = access.WithHeldScopes(ctx, tc.scopes)
		}
		assertMCPMoveAccess(t, server, db, ctx, &dispatched, fmt.Sprintf("%s-%v", tc.role, tc.scopes), tc.moves, i)
	}
}

func TestMCPMoveDefersRecordPolicy(t *testing.T) {
	crud, db := statesWorld(t)
	crud.Entity.Config.Exposure.Access.Update = "invoices:update"
	for i := range crud.Entity.Config.States.Transitions {
		crud.Entity.Config.States.Transitions[i].Permission = "invoices:move"
	}
	ctx := access.WithDecider(handler.SetUser(context.Background(), struct{ ID string }{ID: "caller"}), perRecord)
	server := mcp.NewServer()
	mustNoErr(t, RegisterEntityMCPTools(server, crud, statesRouter(crud)))
	tools := mustVal(server.ListToolsFor(ctx))(t)
	mustEq(t, "invoices_void listed", slices.ContainsFunc(tools, func(tool mcp.Tool) bool { return tool.Name == "invoices_void" }), true)
	for _, id := range []string{"shared", "private"} {
		seedStateInvoice(t, db, id, "open", nil)
		_, err := server.CallTool(ctx, "invoices_void", map[string]any{"id": id})
		mustEq(t, "record "+id+" allowed", err == nil, id == "shared")
	}
}

// --- Hidden Refusals, Hook Scope, and Initial Defaults ---

func assertHiddenStateRefusal(t *testing.T, ch *CrudHandler, db *sql.DB, state, method, path, body string, wantCode int) {
	t.Helper()
	rec := doRouter(t, statesRouter(ch), method, path, body)
	wantStatus(t, rec, wantCode)
	parsed := decodeJSON[struct {
		Current string   `json:"current"`
		Moves   []string `json:"moves"`
	}](t, rec)
	if parsed.Current != "" || len(parsed.Moves) != 0 || strings.Contains(rec.Body.String(), `\"`+state+`\"`) {
		t.Fatalf("refusal disclosed hidden state: %s", rec.Body.String())
	}
	wantInvoiceStatus(t, db, "private", state)
}

func TestHiddenStateRefusalsStayPrivate(t *testing.T) {
	reqs := []struct {
		name, method, path, body string
		status                   int
	}{
		{"move", http.MethodPost, "/invoices/private/transitions/issue", "{}", http.StatusConflict},
		{"stamp", http.MethodPatch, "/invoices/private", `{"paid_on":"2024-02-01"}`, http.StatusUnprocessableEntity},
		{"state", http.MethodPatch, "/invoices/private", `{"status":"draft"}`, http.StatusUnprocessableEntity},
	}
	for _, state := range []string{"open", "paid", "void"} {
		t.Run(state, func(t *testing.T) {
			ch, db := statesWorld(t, hideStatus)
			seedStateInvoice(t, db, "private", state, nil)
			for _, rq := range reqs {
				t.Run(rq.name, func(t *testing.T) { assertHiddenStateRefusal(t, ch, db, state, rq.method, rq.path, rq.body, rq.status) })
			}
		})
	}
}

func TestStateRefusalHidesFromBeforeGetScope(t *testing.T) {
	ch, db := statesWorld(t)
	scope := func(_ context.Context, data any) error {
		data.(interface{ AddWhere(string, ...any) }).AddWhere("status IN ($1, $2)", "draft", "open")
		return nil
	}
	ch.Hooks = hook.NewHookRegistry()
	ch.Hooks.RegisterHook(hook.BeforeGet, scope)
	ch.Hooks.RegisterHook(hook.BeforeList, scope)
	seedStateInvoice(t, db, "hidden", "paid", "2026-01-02")
	seedStateInvoice(t, db, "shown", "open", nil)
	r := statesRouter(ch)
	wantStatus(t, doRouter(t, r, http.MethodGet, "/invoices/hidden", nil), http.StatusNotFound)
	for _, rec := range []*httptest.ResponseRecorder{postTransition(t, r, "/invoices/hidden/transitions/issue"), doRouter(t, r, http.MethodPatch, "/invoices/hidden", `{"status":"draft"}`)} {
		wantStatus(t, rec, http.StatusNotFound)
		wantNotContains(t, rec.Body.String(), "paid")
	}
	mv := postTransition(t, r, "/invoices/shown/transitions/issue")
	wantStatus(t, mv, http.StatusConflict)
	wantContains(t, mv.Body.String(), `"current":"open"`)
	_, err := ch.RunTransition(WithReadHooks(context.Background()), "hidden", "issue")
	wantErrIs(t, err, errNotFound)
	wantNotContains(t, err.Error(), "paid")
	_, err = ch.RunTransition(context.Background(), "hidden", "issue")
	mustEq(t, "unhooked conflict current", conflictErr(t, err).Current, "paid")
}

func TestStateCreateNoDefaultStartsInitial(t *testing.T) {
	muts := map[string]func(*entity.EntityConfig){
		"optional": func(*entity.EntityConfig) {},
		"required": mutateInvoiceField("status", func(f *schema.Field) { f.Required = true }),
		"hidden":   hideStatus,
	}
	for name, mut := range muts {
		t.Run(name, func(t *testing.T) {
			ch, db := statesWorldDDL(t, statesNoDefaultDDL, noStateDefault, mut)
			wantStatus(t, doHTTP(t, ch.Create(), http.MethodPost, "/invoices", `{"number":"INV-1"}`), http.StatusCreated)
			mustEq(t, "stored status", readInvoiceStatusByNumber(t, db, "INV-1"), "draft")
		})
	}
}

func TestStateUpsertNoDefaultStartsInitial(t *testing.T) {
	for name, mut := range map[string]func(*entity.EntityConfig){"optional": func(*entity.EntityConfig) {}, "hidden": hideStatus} {
		t.Run(name, func(t *testing.T) {
			ch, db := statesWorldDDL(t, statesNoDefaultDDL, noStateDefault, mut)
			mustVal(ch.UpsertOne(context.Background(), map[string]any{"id": "i1", "number": "INV-1"}))(t)
			mustEq(t, "upsert insert status", readInvoiceStatusByNumber(t, db, "INV-1"), "draft")
			seedStateInvoice(t, db, "i2", "open", nil)
			mustVal(ch.UpsertOne(context.Background(), map[string]any{"id": "i2", "number": "row i2"}))(t)
			mustEq(t, "upsert conflict status", readInvoiceStatusByNumber(t, db, "row i2"), "open")
		})
	}
}

func TestHiddenNonStateDefaultKeepsDDL(t *testing.T) {
	ddl := `CREATE TABLE invoices (id TEXT PRIMARY KEY, number TEXT NOT NULL, status TEXT, amount INTEGER DEFAULT 7, paid_on TEXT, created_at TEXT, updated_at TEXT)`
	ch, db := statesWorldDDL(t, ddl, noStateDefault, mutateInvoiceField("amount", func(f *schema.Field) { f.Hidden = true; f.Default = 5 }))
	wantStatus(t, doHTTP(t, ch.Create(), http.MethodPost, "/invoices", `{"number":"INV-1"}`), http.StatusCreated)
	mustVal(ch.UpsertOne(context.Background(), map[string]any{"id": "i2", "number": "INV-2"}))(t)
	for _, number := range []string{"INV-1", "INV-2"} {
		var amount int
		mustNoErr(t, db.QueryRow(`SELECT amount FROM invoices WHERE number = ?`, number).Scan(&amount))
		mustEq(t, number+" amount", amount, 7)
	}
}

// --- Create, Update, Batch, Cascade, Upsert, Bulk, Hooks, Advisory, Override ---

func TestStateCreateRefusesNonInitial(t *testing.T) {
	ch, db := statesWorld(t)
	body := wantField422(t, doHTTP(t, ch.Create(), http.MethodPost, "/invoices", `{"number":"INV-1","status":"paid"}`), "status")
	wantContains(t, body["error"].(string), "a new record starts at draft or open")
	assertMovesEqual(t, strSlice(body["moves"]), nil)
	mustEq(t, "refused create row count", countInvoices(t, db), 0)
}

func TestStateCreateStoresInitialAndDefault(t *testing.T) {
	ch, db := statesWorld(t)
	for _, tc := range []struct{ body, want string }{{`{"number":"INV-1","status":"open"}`, "open"}, {`{"number":"INV-2"}`, "draft"}} {
		rr := doHTTP(t, ch.Create(), http.MethodPost, "/invoices", tc.body)
		wantStatus(t, rr, http.StatusCreated)
		mustEq(t, tc.body+" status", decodeStateBody(t, rr)["data"].(map[string]any)["status"], any(tc.want))
	}
	mustEq(t, "open count", rowCount(t, db, "invoices", "status = 'open'"), 1)
	mustEq(t, "draft count", rowCount(t, db, "invoices", "status = 'draft'"), 1)
}

func TestStateCreateRefusesStamp(t *testing.T) {
	ch, db := statesWorld(t)
	body := wantField422(t, doHTTP(t, ch.Create(), http.MethodPost, "/invoices", `{"number":"INV-1","paid_on":"2026-01-01"}`), "paid_on")
	wantContains(t, body["error"].(string), "paid_on is set by a move, not on create")
	mustEq(t, "refused create row count", countInvoices(t, db), 0)
}

func TestStateCreateAcceptsNullStamp(t *testing.T) {
	ch, db := statesWorld(t)
	rr := doHTTP(t, ch.Create(), http.MethodPost, "/invoices", `{"number":"INV-1","status":"open","paid_on":null}`)
	wantStatus(t, rr, http.StatusCreated)
	_, paidOn := readStateInvoice(t, db, decodeStateBody(t, rr)["data"].(map[string]any)["id"].(string))
	mustEq(t, "paid_on valid", paidOn.Valid, false)
}

func TestStateUpdateRefusesStatusChange(t *testing.T) {
	ch, db := seededInvoiceWorld(t)
	body := wantField422(t, doHTTP(t, ch.Update(), http.MethodPatch, "/invoices/i1", `{"status":"paid"}`, withPathID("i1")), "status")
	assertMovesEqual(t, strSlice(body["moves"]), []string{"pay", "void"})
	wantInvoiceStatus(t, db, "i1", "open")
}

func TestStateUpdateSameStatusPasses(t *testing.T) {
	ch, db := seededInvoiceWorld(t)
	wantStatus(t, doHTTP(t, ch.Update(), http.MethodPatch, "/invoices/i1", `{"status":"open","amount":42}`, withPathID("i1")), http.StatusOK)
	var amount int
	mustNoErr(t, db.QueryRow(`SELECT amount FROM invoices WHERE id = 'i1'`).Scan(&amount))
	mustEq(t, "amount", amount, 42)
	wantInvoiceStatus(t, db, "i1", "open")
}

func TestStateUpdatePutRoundTrip(t *testing.T) {
	ch, db := paidInvoiceWorld(t)
	paidOn := wantInvoiceStatus(t, db, "i1", "paid")
	mustEq(t, "paid_on valid", paidOn.Valid, true)
	grr := doHTTP(t, ch.Get(), http.MethodGet, "/invoices/i1", nil, withPathID("i1"))
	wantStatus(t, grr, http.StatusOK)
	rowBody := mustVal(json.Marshal(decodeStateBody(t, grr)["data"]))(t)
	wantStatus(t, doHTTP(t, ch.Update(), http.MethodPut, "/invoices/i1", rowBody, withPathID("i1")), http.StatusOK)
	mustEq(t, "paid_on after PUT", wantInvoiceStatus(t, db, "i1", "paid").String, paidOn.String)
}

func TestStateUpdateRefusesStampChange(t *testing.T) {
	ch, db := paidInvoiceWorld(t)
	wantField422(t, doHTTP(t, ch.Update(), http.MethodPatch, "/invoices/i1", `{"paid_on":"2020-01-01"}`, withPathID("i1")), "paid_on")
	mustEq(t, "paid_on", wantInvoiceStatus(t, db, "i1", "paid").String, time.Now().UTC().Format(time.DateOnly))
	seedStateInvoice(t, db, "i2", "open", nil)
	wantStatus(t, doHTTP(t, ch.Update(), http.MethodPatch, "/invoices/i2", `{"paid_on":"2026-01-01"}`, withPathID("i2")), http.StatusUnprocessableEntity)
	mustEq(t, "i2 paid_on valid", wantInvoiceStatus(t, db, "i2", "open").Valid, false)
}

func wantBatchRolledBack(t *testing.T, rr *httptest.ResponseRecorder) {
	t.Helper()
	wantStatus(t, rr, http.StatusBadRequest)
	committed, _ := decodeStateBody(t, rr)["committed"].(bool)
	mustEq(t, "committed", committed, false)
}

func TestStateBatchCreateRolledBack(t *testing.T) {
	ch, db := statesWorld(t)
	wantBatchRolledBack(t, doHTTP(t, ch.BatchCreate(), http.MethodPost, "/invoices/_batch", `{"items":[{"number":"A"},{"number":"B","status":"paid"}]}`))
	mustEq(t, "row count", countInvoices(t, db), 0)
}

func TestStateBatchUpdateRolledBack(t *testing.T) {
	ch, db := seededInvoiceWorld(t)
	wantBatchRolledBack(t, doHTTP(t, ch.BatchUpdate(), http.MethodPatch, "/invoices/_batch", `{"items":[{"id":"i1","status":"paid"}]}`))
	wantInvoiceStatus(t, db, "i1", "open")
}

func TestStateCascadeRefusesChildState(t *testing.T) {
	h, _, db := newGraphHandlers(t, []entity.EntityConfig{
		entity.EntityConfig{
			Name: "invoices", Table: "invoices", Fields: append(statesInvoiceFields(), strField("customer_id")),
			States: statesInvoiceStates(), Exposure: &entity.ExposureConfig{Public: true},
		}.WithTimestamps(true),
		entity.EntityConfig{
			Name: "customers", Table: "customers", Fields: []schema.Field{strField("name", true)},
			Relations: []entity.Relation{entity.HasMany("invoices", "invoices", "customer_id").WithCascadeWrite(true)},
			Exposure:  &entity.ExposureConfig{Public: true},
		}.WithTimestamps(true),
	}, `CREATE TABLE customers (id TEXT PRIMARY KEY, name TEXT NOT NULL, created_at TEXT, updated_at TEXT)`,
		`CREATE TABLE invoices (id TEXT PRIMARY KEY, number TEXT NOT NULL, status TEXT DEFAULT 'draft', amount INTEGER, paid_on TEXT, created_at TEXT, updated_at TEXT, customer_id TEXT)`)
	ch := h["customers"]
	wantStatus(t, doHTTP(t, ch.Create(), http.MethodPost, "/customers", `{"name":"Acme","invoices":[{"number":"INV-9","status":"paid"}]}`), http.StatusUnprocessableEntity)
	mustEq(t, "customers", rowCount(t, db, "customers"), 0)
	mustEq(t, "invoices", rowCount(t, db, "invoices"), 0)
	seedStateInvoice(t, db, "i1", "open", nil)
	mustExec(t, db, `INSERT INTO customers (id, name) VALUES ('c1', 'Acme')`)
	mustExec(t, db, `UPDATE invoices SET customer_id = 'c1' WHERE id = 'i1'`)
	wantStatus(t, doHTTP(t, ch.Update(), http.MethodPatch, "/customers/c1", `{"name":"Acme Ltd","invoices":[{"id":"i1","status":"paid"}]}`, withPathID("c1")), http.StatusUnprocessableEntity)
	wantInvoiceStatus(t, db, "i1", "open")
	var name string
	mustNoErr(t, db.QueryRow(`SELECT name FROM customers WHERE id = 'c1'`).Scan(&name))
	mustEq(t, "parent name", name, "Acme")
}

func TestStateUpsertInsertArmRefused(t *testing.T) {
	ch, db := statesWorld(t)
	_, err := ch.UpsertOne(context.Background(), map[string]any{"id": "i9", "number": "INV-9", "status": "paid"})
	stateErr(t, err)
	mustEq(t, "row count", countInvoices(t, db), 0)
}

func TestStateUpsertRefusesStatusChange(t *testing.T) {
	ch, db := paidInvoiceWorld(t)
	_, err := ch.UpsertOne(context.Background(), map[string]any{"id": "i1", "number": "renamed", "status": "draft"})
	stateErr(t, err)
	wantInvoiceStatus(t, db, "i1", "paid")
}

func TestStateUpsertKeepsStoredStatus(t *testing.T) {
	ch, db := paidInvoiceWorld(t)
	row := mustVal(ch.UpsertOne(context.Background(), map[string]any{"id": "i1", "number": "renamed"}))(t)
	mustEq(t, "returned status", row["status"], "paid")
	mustEq(t, "paid_on", wantInvoiceStatus(t, db, "i1", "paid").String, time.Now().UTC().Format(time.DateOnly))
	var number string
	mustNoErr(t, db.QueryRow(`SELECT number FROM invoices WHERE id = 'i1'`).Scan(&number))
	mustEq(t, "number", number, "renamed")
	mustVal(ch.UpsertOne(context.Background(), map[string]any{"id": "i1", "number": "again", "status": "paid"}))(t)
	wantInvoiceStatus(t, db, "i1", "paid")
}

func TestStateOverrideUpsertKeepsOmitted(t *testing.T) {
	for _, reason := range []string{"", "ledger import"} {
		ch, db := statesWorld(t)
		ch.Entity.MarkAudited()
		seedStateInvoice(t, db, "i1", "paid", "2026-01-02")
		mustVal(ch.UpsertOne(WithStateOverride(context.Background(), reason), map[string]any{"id": "i1", "number": "renamed"}))(t)
		mustEq(t, "paid_on", wantInvoiceStatus(t, db, "i1", "paid").String, "2026-01-02")
	}
}

func TestStateOverrideUpsertSetGate(t *testing.T) {
	ch, _ := statesWorld(t)
	ch.Entity.MarkAudited()
	reasoned := WithStateOverride(context.Background(), "repair")
	mustEq(t, "reasoned+sent", ch.upsertSetsGuarded(reasoned, "status", true), true)
	for _, c := range []struct {
		ctx  context.Context
		sent bool
	}{{WithStateOverride(context.Background(), ""), true}, {reasoned, false}, {context.Background(), true}} {
		mustEq(t, "guarded settable", ch.upsertSetsGuarded(c.ctx, "status", c.sent), false)
	}
	mustEq(t, "unguarded column", ch.upsertSetsGuarded(context.Background(), "number", false), true)
}

func TestStateBulkUpdateRefusesGuarded(t *testing.T) {
	ch, db := seededInvoiceWorld(t)
	seedStateInvoice(t, db, "i2", "draft", nil)
	for _, tc := range []struct {
		name   string
		fields map[string]any
	}{{"state field", map[string]any{"status": "void"}}, {"stamp", map[string]any{"paid_on": "2026-01-01"}}} {
		t.Run(tc.name, func(t *testing.T) {
			for _, ctx := range []context.Context{context.Background(), WithStateOverride(context.Background(), "backfill")} {
				_, err := NewTypedQuery[map[string]any](ch).UpdateAll(ctx, tc.fields)
				wantErrIs(t, err, ErrBulkStateWrite)
			}
		})
	}
	for id, want := range map[string]string{"i1": "open", "i2": "draft"} {
		mustEq(t, id+" paid_on valid", wantInvoiceStatus(t, db, id, want).Valid, false)
	}
}

func TestStateInProcessRefused(t *testing.T) {
	ch, db := seededInvoiceWorld(t)
	assertDirectStatusWriteRefused(t, ch, db, context.Background())
}

func TestStateHookCannotSetStatus(t *testing.T) {
	ch, db := seededInvoiceWorld(t)
	ch.Hooks = hook.NewHookRegistry()
	setPaid := func(_ context.Context, data any) error { data.(map[string]any)["status"] = "paid"; return nil }
	ch.Hooks.RegisterHook(hook.BeforeCreate, setPaid)
	ch.Hooks.RegisterHook(hook.BeforeUpdate, setPaid)
	_, err := ch.CreateOne(context.Background(), map[string]any{"number": "INV-9"})
	stateErr(t, err)
	mustEq(t, "invoice count", countInvoices(t, db), 1)
	_, err = ch.UpdateOne(context.Background(), "i1", map[string]any{"amount": 9})
	stateErr(t, err)
	wantInvoiceStatus(t, db, "i1", "open")
}

func TestAdvisoryDirectWritesPass(t *testing.T) {
	ch, db := statesWorld(t, func(c *entity.EntityConfig) { c.States.Advisory = true })
	rr := doHTTP(t, ch.Create(), http.MethodPost, "/invoices", `{"number":"INV-1","status":"paid","paid_on":"2026-01-01"}`)
	wantStatus(t, rr, http.StatusCreated)
	id := decodeStateBody(t, rr)["data"].(map[string]any)["id"].(string)
	mustEq(t, "paid_on", wantInvoiceStatus(t, db, id, "paid").String, "2026-01-01")
	wantStatus(t, doHTTP(t, ch.Update(), http.MethodPatch, "/invoices/"+id, `{"status":"void"}`, withPathID(id)), http.StatusOK)
	wantInvoiceStatus(t, db, id, "void")
	seedStateInvoice(t, db, "i2", "draft", nil)
	if n := mustVal(NewTypedQuery[map[string]any](ch).UpdateAll(context.Background(), map[string]any{"status": "void"}))(t); n < 1 {
		t.Fatalf("advisory UpdateAll touched %d rows", n)
	}
	wantInvoiceStatus(t, db, "i2", "void")
}

func TestServerWritesDoesNotReleaseStatus(t *testing.T) {
	ch, db := seededInvoiceWorld(t)
	assertDirectStatusWriteRefused(t, ch, db, WithServerWrites(context.Background()))
}

func TestStateOverrideNeedsReason(t *testing.T) {
	ch, db := statesWorld(t)
	_, err := ch.CreateOne(WithStateOverride(context.Background(), "  "), map[string]any{"number": "INV-9", "status": "paid"})
	wantErrIs(t, err, ErrStateOverrideNoReason)
	mustEq(t, "row count", countInvoices(t, db), 0)
}

func TestStateOverrideNeedsAuditLog(t *testing.T) {
	ch, db := statesWorld(t)
	_, err := ch.CreateOne(WithStateOverride(context.Background(), "seed import"), map[string]any{"number": "INV-9", "status": "paid"})
	wantErrIs(t, err, ErrStateOverrideUnaudited)
	mustEq(t, "row count", countInvoices(t, db), 0)
}

func TestStateOverrideWritesStatus(t *testing.T) {
	ch, db := seededInvoiceWorld(t)
	ch.Entity.MarkAudited()
	ctx := WithStateOverride(context.Background(), "seed import")
	created := mustVal(ch.CreateOne(ctx, map[string]any{"number": "INV-9", "status": "paid"}))(t)
	mustEq(t, "created status", created["status"], "paid")
	wantInvoiceStatus(t, db, created["id"].(string), "paid")
	mustVal(ch.UpdateOne(ctx, "i1", map[string]any{"status": "void", "paid_on": "2026-02-02"}))(t)
	mustEq(t, "paid_on", wantInvoiceStatus(t, db, "i1", "void").String, "2026-02-02")
}

func TestStateOverrideWritesReadOnlyStatus(t *testing.T) {
	ch, db := seededInvoiceWorld(t, mutateInvoiceField("status", func(f *schema.Field) { f.ReadOnly = true }))
	ch.Entity.MarkAudited()
	mustVal(ch.UpdateOne(WithStateOverride(context.Background(), "repair"), "i1", map[string]any{"status": "void"}))(t)
	wantInvoiceStatus(t, db, "i1", "void")
}

func TestMCPUpdateRefusesStateChange(t *testing.T) {
	ch, db := seededInvoiceWorld(t)
	srv := mcp.NewServer()
	mustNoErr(t, RegisterEntityMCPTools(srv, ch, statesRouter(ch)))
	_, err := srv.CallTool(ctxWithUser("u1"), "invoices_update", map[string]any{"id": "i1", "status": "paid"})
	mustErr(t, err)
	wantInvoiceStatus(t, db, "i1", "open")
}

// --- RunTransition, Permissions, Scope, Races, Routes, MCP ---

func TestRunTransitionHappyPath(t *testing.T) {
	ch, db := seededInvoiceWorld(t)
	ch.Hooks = hook.NewHookRegistry()
	var hookMove string
	ch.Hooks.RegisterHook(hook.BeforeUpdate, func(ctx context.Context, _ any) error { hookMove = TransitionFromContext(ctx); return nil })
	updates := subscribeBusEvent(t, ch, event.EntityUpdated)
	res := mustVal(ch.RunTransition(context.Background(), "i1", "pay"))(t)
	mustEq(t, "result status", res["status"], "paid")
	mustEq(t, "hookMove", hookMove, "pay")
	today := time.Now().UTC().Format(time.DateOnly)
	mustEq(t, "paid_on", wantInvoiceStatus(t, db, "i1", "paid").String, today)
	var updatedAt string
	mustNoErr(t, db.QueryRow(`SELECT updated_at FROM invoices WHERE id = 'i1'`).Scan(&updatedAt))
	wantContains(t, updatedAt, today)
	select {
	case ev := <-updates:
		mustEq(t, "event record status", ev.Data.(map[string]any)[eventKeyRecord].(map[string]any)["status"], "paid")
	case <-time.After(time.Second):
		t.Fatal("entity.updated not emitted")
	}
	select {
	case ev := <-updates:
		t.Fatalf("entity.updated emitted twice: %v", ev.Data)
	default:
	}
}

func TestRunTransitionTimestampStamp(t *testing.T) {
	ch, db := seededInvoiceWorld(t, mutateInvoiceField("paid_on", func(f *schema.Field) { f.Type = schema.Timestamp }))
	before := time.Now().UTC().Add(-time.Second)
	mustVal(ch.RunTransition(context.Background(), "i1", "pay"))(t)
	after := time.Now().UTC().Add(time.Second)
	_, paidOn := readStateInvoice(t, db, "i1")
	at := mustVal(time.Parse(time.RFC3339Nano, paidOn.String))(t)
	if at.Before(before) || at.After(after) {
		t.Fatalf("paid_on = %v, want between %v and %v", at, before, after)
	}
}

func TestRunTransitionConflictNamesOpenMoves(t *testing.T) {
	ch, db := statesWorld(t)
	seedStateInvoice(t, db, "i1", "paid", nil)
	_, err := ch.RunTransition(context.Background(), "i1", "issue")
	tce := conflictErr(t, err)
	mustEq(t, "conflict current", tce.Current, "paid")
	assertMovesEqual(t, tce.Moves, []string{"void"})
	wantInvoiceStatus(t, db, "i1", "paid")
	rr := postTransition(t, statesRouter(ch), "/invoices/i1/transitions/issue")
	wantStatus(t, rr, http.StatusConflict)
	body := decodeStateBody(t, rr)
	mustEq(t, "409 current", body["current"], "paid")
	assertMovesEqual(t, strSlice(body["moves"]), []string{"void"})
}

func TestRunTransitionUnknownAndSystemKeys(t *testing.T) {
	ch, db := seededInvoiceWorld(t)
	_, err := ch.RunTransition(context.Background(), "i1", "bogus")
	wantErrIs(t, err, ErrUnknownTransition)
	mustEq(t, "system move status", mustVal(ch.RunTransition(context.Background(), "i1", "mark_overdue"))(t)["status"], "void")
	seedStateInvoice(t, db, "i2", "open", nil)
	r := statesRouter(ch)
	for _, key := range []string{"bogus", "mark_overdue"} {
		wantStatus(t, postTransition(t, r, "/invoices/i2/transitions/"+key), http.StatusNotFound)
	}
	wantInvoiceStatus(t, db, "i2", "open")
}

func TestRunTransitionWildcardNoMove(t *testing.T) {
	ch, db := statesPermittedWorld(t)
	seedStateInvoice(t, db, "i1", "open", nil)
	policy := access.NewRolePolicy()
	mustNoErr(t, policy.Grant("root", access.Wildcard))
	root := access.WithRoles(access.WithPolicy(ctxWithUser("u1"), policy), []string{"root"})
	_, err := ch.RunTransition(root, "i1", "pay")
	mustErr(t, err)
	wantContains(t, err.Error(), "missing permission invoices:pay")
	wantInvoiceStatus(t, db, "i1", "open")
	allow := access.WithDecider(root, func(_ context.Context, _ []string, p access.Permission, ref access.Ref) access.Decision {
		if p == "invoices:pay" && ref.ID == "i1" {
			return access.DecisionAllow
		}
		return access.DecisionAbstain
	})
	mustVal(ch.RunTransition(allow, "i1", "pay"))(t)
}

func TestRunTransitionPermissionDenied(t *testing.T) {
	ch, db := statesPermittedWorld(t)
	seedStateInvoice(t, db, "i1", "open", nil)
	seedStateInvoice(t, db, "i2", "open", nil)
	policy := access.NewRolePolicy()
	mustNoErr(t, policy.Grant("member", "invoices:write"))
	updOnly := access.WithRoles(access.WithPolicy(ctxWithUser("u1"), policy), []string{"member"})
	for _, d := range []struct {
		ctx  context.Context
		want string
	}{{context.Background(), "invoices:write"}, {updOnly, "invoices:pay"}, {WithServerWrites(context.Background()), "invoices:write"}} {
		_, err := ch.RunTransition(d.ctx, "i1", "pay")
		mustErr(t, err)
		wantContains(t, err.Error(), "missing permission "+d.want)
		wantInvoiceStatus(t, db, "i1", "open")
	}
	mustNoErr(t, policy.Grant("member", "invoices:pay"))
	mustVal(ch.RunTransition(updOnly, "i1", "pay"))(t)
	wantInvoiceStatus(t, db, "i1", "paid")
	denied := access.WithDecider(updOnly, func(_ context.Context, _ []string, _ access.Permission, ref access.Ref) access.Decision {
		if ref.Type == "invoices" && ref.ID == "i2" {
			return access.DecisionDeny
		}
		return access.DecisionAbstain
	})
	_, err := ch.RunTransition(denied, "i2", "pay")
	mustErr(t, err)
	wantInvoiceStatus(t, db, "i2", "open")
	mustVal(ch.RunTransition(access.WithDecider(updOnly, func(context.Context, []string, access.Permission, access.Ref) access.Decision {
		return access.DecisionAbstain
	}), "i2", "pay"))(t)
}

func TestRunTransitionOwnerIsolation(t *testing.T) {
	ch, db := statesScopedWorld(t, &entity.ScopeConfig{OwnerField: "user_id"}, "user_id TEXT")
	for _, id := range []string{"i1", "i2"} {
		seedStateInvoice(t, db, id, "open", nil)
		mustExec(t, db, `UPDATE invoices SET user_id = 'alice' WHERE id = ?`, id)
	}
	_, err := ch.RunTransition(ctxWithUser("bob"), "i1", "pay")
	wantErrIs(t, err, errNotFound)
	wantInvoiceStatus(t, db, "i1", "open")
	mustVal(ch.RunTransition(ctxWithUser("alice"), "i1", "pay"))(t)
	wantStatus(t, postTransition(t, statesRouter(ch), "/invoices/i2/transitions/pay", asUser("bob")), http.StatusNotFound)
	wantInvoiceStatus(t, db, "i2", "open")
}

func TestRunTransitionTenantIsolation(t *testing.T) {
	ch, db := statesScopedWorld(t, &entity.ScopeConfig{MultiTenant: true}, "tenant_id TEXT")
	seedStateInvoice(t, db, "i1", "open", nil)
	mustExec(t, db, `UPDATE invoices SET tenant_id = 't2' WHERE id = 'i1'`)
	_, err := ch.RunTransition(tenant.SetTenantID(context.Background(), "t1"), "i1", "pay")
	wantErrIs(t, err, errNotFound)
	wantInvoiceStatus(t, db, "i1", "open")
	mustVal(ch.RunTransition(tenant.SetTenantID(context.Background(), "t2"), "i1", "pay"))(t)
}

func TestRunTransitionSoftDeletedHidden(t *testing.T) {
	ch, db := statesScopedWorld(t, &entity.ScopeConfig{SoftDelete: true}, "deleted_at TEXT")
	seedStateInvoice(t, db, "i1", "open", nil)
	mustExec(t, db, `UPDATE invoices SET deleted_at = '2026-01-01T00:00:00Z' WHERE id = 'i1'`)
	_, err := ch.RunTransition(context.Background(), "i1", "pay")
	wantErrIs(t, err, errNotFound)
	wantInvoiceStatus(t, db, "i1", "open")
}

func TestRunTransitionRaceConflict(t *testing.T) {
	ch, db := seededInvoiceWorld(t)
	ch.Hooks = hook.NewHookRegistry()
	ch.Hooks.RegisterHook(hook.BeforeUpdate, func(ctx context.Context, _ any) error {
		if TransitionFromContext(ctx) != "pay" {
			return nil
		}
		tx, ok := fwdb.TxFromContext(ctx)
		if !ok {
			return errors.New("no tx on hook context")
		}
		_, err := tx.Exec(`UPDATE invoices SET status = 'void' WHERE id = 'i1'`)
		return err
	})
	tx := mustBeginTx(t, db)
	_, err := ch.RunTransition(fwdb.WithTx(context.Background(), tx), "i1", "pay")
	mustEq(t, "conflict current", conflictErr(t, err).Current, "void")
	mustNoErr(t, tx.Commit())
	mustEq(t, "paid_on valid", wantInvoiceStatus(t, db, "i1", "open").Valid, false)
}

func TestTransitionRouteContract(t *testing.T) {
	ch, db := seededInvoiceWorld(t)
	r := statesRouter(ch)
	wantStatus(t, doRouter(t, r, http.MethodPost, "/invoices/i1/transitions/pay", nil), http.StatusUnsupportedMediaType)
	rr := postTransition(t, r, "/invoices/i1/transitions/pay")
	wantStatus(t, rr, http.StatusOK)
	mustEq(t, "Cache-Control", rr.Header().Get("Cache-Control"), "no-store")
	mustEq(t, "body status", decodeStateBody(t, rr)["data"].(map[string]any)["status"], "paid")
	wantInvoiceStatus(t, db, "i1", "paid")
}

func TestTransitionRouteNotMountedWithoutMoves(t *testing.T) {
	for _, mut := range []func(*entity.EntityConfig){
		func(c *entity.EntityConfig) { c.States.Transitions = []entity.Transition{c.States.Transitions[3]} },
		func(c *entity.EntityConfig) { c.States = nil },
	} {
		ch, _ := statesWorld(t, mut)
		r := statesRouter(ch)
		for _, rt := range r.Routes() {
			wantNotContains(t, rt.Pattern, "transitions")
		}
		wantStatus(t, postTransition(t, r, "/invoices/i1/transitions/pay"), http.StatusNotFound)
	}
}

func TestMCPTransitionTools(t *testing.T) {
	ch, db := seededInvoiceWorld(t)
	srv := mcp.NewServer()
	mustNoErr(t, RegisterEntityMCPTools(srv, ch, statesRouter(ch)))
	for _, name := range []string{"invoices_issue", "invoices_pay", "invoices_void"} {
		mustEq(t, "HasTool "+name, srv.HasTool(name), true)
	}
	mustEq(t, "HasTool system move", srv.HasTool("invoices_mark_overdue"), false)
	mustVal(srv.CallTool(ctxWithUser("u1"), "invoices_pay", map[string]any{"id": "i1"}))(t)
	mustEq(t, "paid_on valid", wantInvoiceStatus(t, db, "i1", "paid").Valid, true)
}

func TestRunTransitionRefusesReentry(t *testing.T) {
	ch, db := seededInvoiceWorld(t)
	seedStateInvoice(t, db, "i2", "draft", nil)
	var same, other, fromEdit error
	editing := false
	ch.Hooks = hook.NewHookRegistry()
	ch.Hooks.RegisterHook(hook.AfterUpdate, func(ctx context.Context, _ any) error {
		if TransitionFromContext(ctx) == "pay" {
			_, same = ch.RunTransition(ctx, "i1", "void")
			_, other = ch.RunTransition(ctx, "i2", "issue")
		}
		return nil
	})
	ch.Hooks.RegisterHook(hook.BeforeUpdate, func(ctx context.Context, _ any) error {
		if editing {
			editing = false
			_, fromEdit = ch.RunTransition(ctx, "i1", "void")
		}
		return nil
	})
	row := mustVal(ch.RunTransition(context.Background(), "i1", "pay"))(t)
	wantErrIs(t, same, ErrReentrantMove)
	mustNoErr(t, other)
	mustEq(t, "outer status", row["status"], "paid")
	wantInvoiceStatus(t, db, "i1", "paid")
	wantInvoiceStatus(t, db, "i2", "open")
	editing = true
	mustVal(ch.UpdateOne(context.Background(), "i1", map[string]any{"amount": 9}))(t)
	wantErrIs(t, fromEdit, ErrReentrantMove)
	wantInvoiceStatus(t, db, "i1", "paid")
}

func TestReentrantMoveRouteIs409(t *testing.T) {
	for name, phase := range map[string]hook.HookType{"before": hook.BeforeUpdate, "after": hook.AfterUpdate} {
		t.Run(name, func(t *testing.T) {
			ch, db := seededInvoiceWorld(t)
			ch.Hooks = hook.NewHookRegistry()
			ch.Hooks.RegisterHook(phase, func(ctx context.Context, _ any) error { _, err := ch.RunTransition(ctx, "i1", "void"); return err })
			wantStatus(t, postTransition(t, statesRouter(ch), "/invoices/i1/transitions/pay"), http.StatusConflict)
			wantInvoiceStatus(t, db, "i1", "open")
		})
	}
}

func TestStateRefusalHidesFromReadScope(t *testing.T) {
	ch, db := statesWorld(t, func(c *entity.EntityConfig) {
		c.Exposure.ReadScope = &entity.ReadScopeConfig{Filter: []entity.RowPredicate{{Field: "status", Op: "in", Values: []string{"draft", "open"}}}}
	})
	seedStateInvoice(t, db, "hidden", "paid", "2026-01-02")
	seedStateInvoice(t, db, "shown", "open", nil)
	ctx := context.Background()
	_, err := ch.RunTransition(ctx, "hidden", "issue")
	tce := conflictErr(t, err)
	if tce.Current != "" || len(tce.Moves) != 0 || strings.Contains(tce.Error(), "from") {
		t.Fatalf("hidden conflict disclosed state: %+v %q", tce, tce.Error())
	}
	_, err = ch.UpdateOne(ctx, "hidden", map[string]any{"status": "draft"})
	se := stateErr(t, err)
	if se.Current != "" || len(se.Moves) != 0 || strings.Contains(se.Error(), "from") {
		t.Fatalf("hidden state error disclosed state: %+v %q", se, se.Error())
	}
	_, err = ch.RunTransition(ctx, "shown", "issue")
	if tce2 := conflictErr(t, err); tce2.Current != "open" || len(tce2.Moves) == 0 {
		t.Fatalf("visible conflict = %+v, want open with moves", tce2)
	}
}

func TestRunTransitionSQLiteBusyConflict(t *testing.T) {
	db := mustVal(sql.Open("sqlite3", filepath.Join(t.TempDir(), "race.db")))(t)
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(2)
	for _, stmt := range []string{"PRAGMA journal_mode = WAL", "PRAGMA busy_timeout = 2000", statesInvoiceDDL} {
		mustExec(t, db, stmt)
	}
	ent := entity.Define("invoices", entity.EntityConfig{
		Name: "invoices", Table: "invoices", Fields: statesInvoiceFields(),
		States: statesInvoiceStates(), Exposure: &entity.ExposureConfig{Public: true},
	}.WithTimestamps(true))
	ent.SetDB(db)
	ch := NewCrudHandler(ent, db).WithJSONCase(CaseSnake)
	seedStateInvoice(t, db, "i1", "open", nil)
	var calls atomic.Int32
	ch.Hooks = hook.NewHookRegistry()
	ch.Hooks.RegisterHook(hook.BeforeUpdate, func(context.Context, any) error { calls.Add(1); time.Sleep(50 * time.Millisecond); return nil })
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Go(func() { _, errs[i] = ch.RunTransition(context.Background(), "i1", "pay") })
	}
	wg.Wait()
	if errs[0] != nil && errs[1] != nil {
		t.Fatalf("both payments failed: %v / %v", errs[0], errs[1])
	}
	lost := errs[0]
	if lost == nil {
		lost = errs[1]
	}
	mustEq(t, "losing conflict current", conflictErr(t, lost).Current, "paid")
	mustEq(t, "BeforeUpdate calls", calls.Load(), int32(1))
}

type testUser struct{ id string }

func (u *testUser) GetID() string { return u.id }

func withTestUser(r *http.Request, id string) *http.Request {
	return r.WithContext(handler.SetUser(r.Context(), &testUser{id: id}))
}

func ctxWithUser(uid string) context.Context {
	return handler.SetUser(context.Background(), &testUser{id: uid})
}

func signedIn(id string) context.Context {
	return handler.SetUser(context.Background(), &testUser{id: id})
}

var installOwnerExtractor = ownertest.Install[*testUser]

func setupOwnerScopedHandler(t *testing.T) (*CrudHandler, *sql.DB) {
	t.Helper()
	db := openTestDB(t, `CREATE TABLE logs (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, notes TEXT)`)
	ent := entity.Define("logs", makeEntityConfig("logs", "logs", "user_id", []schema.Field{strField("user_id", true), strField("notes")}))
	ent.SetDB(db)
	return NewCrudHandler(ent, db).WithJSONCase(CaseSnake), db
}

func seedRow(t *testing.T, db *sql.DB, id, userID, notes string) {
	t.Helper()
	mustExec(t, db, `INSERT INTO logs (id, user_id, notes) VALUES (?, ?, ?)`, id, userID, notes)
}

func setupCrossOwnerReadHandler(t *testing.T) (*CrudHandler, *sql.DB) {
	t.Helper()
	cfg := makeEntityConfig("ctickets", "ctickets", "user_id", []schema.Field{strField("user_id"), strField("subject")},
		func(c *entity.EntityConfig) { c.Scope.CrossOwnerRead = "tickets:read:all" })
	ch, db := newTestHandler(t, cfg, `CREATE TABLE ctickets (id TEXT PRIMARY KEY, user_id TEXT, subject TEXT)`)
	seedRows(t, db, "ctickets", []map[string]any{
		{"id": "t-a", "user_id": "alice", "subject": "Alpha"},
		{"id": "t-b", "user_id": "bob", "subject": "Beta"},
	})
	return ch, db
}

func ctxWithGrant(ctx context.Context, perm string) context.Context {
	policy := access.NewRolePolicy()
	policy.Grant("staff", access.Permission(perm))
	return access.WithRoles(access.WithPolicy(ctx, policy), []string{"staff"})
}

func reqWithGrant(r *http.Request, uid, perm string) *http.Request {
	r = withTestUser(r, uid)
	return r.WithContext(ctxWithGrant(r.Context(), perm))
}

func reqWithRolesOnly(r *http.Request, uid string) *http.Request {
	r = withTestUser(r, uid)
	ctx := access.WithRoles(access.WithPolicy(r.Context(), access.NewRolePolicy()), []string{"staff"})
	return r.WithContext(ctx)
}

func tenantItemsConfig() entity.EntityConfig {
	return scopedEntity("items", "", true, false, strField("tenant_id"), strField("name"))
}

const tenantItemsDDL = `CREATE TABLE items (id TEXT PRIMARY KEY, tenant_id TEXT, name TEXT)`

func w2QueryStr(t testing.TB, db *sql.DB, q string, args ...any) string {
	t.Helper()
	var s string
	mustNoErr(t, db.QueryRow(q, args...).Scan(&s))
	return s
}

func w2ContainsAll(t testing.TB, body string, want ...string) {
	t.Helper()
	for _, s := range want {
		if !strings.Contains(body, s) {
			t.Fatalf("body missing %q: %s", s, body)
		}
	}
}

func setupTenantOwnerItems(t *testing.T) (*CrudHandler, *sql.DB) {
	t.Helper()
	cfg := scopedEntity("items", "user_id", true, false, strField("tenant_id"), strField("name"))
	cfg.Fields = []schema.Field{strField("tenant_id"), strField("user_id", true), strField("name")}
	return newTestHandler(t, cfg, `CREATE TABLE items (id TEXT PRIMARY KEY, tenant_id TEXT, user_id TEXT, name TEXT)`)
}

func setupSeededTenantItems(t *testing.T, rows ...map[string]any) (*CrudHandler, *sql.DB) {
	t.Helper()
	ch, db := newTestHandler(t, tenantItemsConfig(), tenantItemsDDL)
	seedRows(t, db, "items", rows)
	return ch, db
}

func assertCrossOwnerHTTPNotGranted(t *testing.T, ch *CrudHandler, uid, route string, spoofHeaders [][2]string, queryRoute, ownID, foreignID, foreignLabel string) {
	t.Helper()
	opts := []reqOpt{asUser(uid)}
	for _, h := range spoofHeaders {
		opts = append(opts, withHeader(h[0], h[1]))
	}
	rec := doHTTP(t, ch.List(), http.MethodGet, route, nil, opts...)
	wantStatus(t, rec, http.StatusOK)
	body := rec.Body.String()
	if strings.Contains(body, foreignID) || strings.Contains(body, foreignLabel) {
		t.Fatalf("spoofed grant leaked foreign row: %s", body)
	}
	if !strings.Contains(body, ownID) {
		t.Fatalf("HTTP List() missing owner row: %s", body)
	}
	rec2 := doHTTP(t, ch.List(), http.MethodGet, queryRoute, nil, asUser(uid))
	wantStatus(t, rec2, http.StatusBadRequest)
	if b := rec2.Body.String(); strings.Contains(b, foreignID) || strings.Contains(b, foreignLabel) {
		t.Fatalf("rejected request leaked foreign row: %s", b)
	}
}

func TestCrossOwnerReadHTTPCannotSpoof(t *testing.T) {
	installOwnerExtractor(t)
	ch, _ := setupCrossOwnerReadHandler(t)
	assertCrossOwnerHTTPNotGranted(t, ch, "alice", "/api/ctickets",
		[][2]string{{"X-Cross-Owner-Read", "tickets:read:all"}, {"X-Role", "staff"}},
		"/api/ctickets?cross_owner_read=tickets:read:all&role=staff", "t-a", "t-b", "Beta")
}

func TestCrossOwnerReadNoPolicyFailsClosed(t *testing.T) {
	installOwnerExtractor(t)
	ch, _ := setupCrossOwnerReadHandler(t)

	rec := httptest.NewRecorder()
	ch.List()(rec, reqWithRolesOnly(httptest.NewRequest(http.MethodGet, "/api/ctickets", nil), "alice"))
	wantStatus(t, rec, http.StatusOK)
	assertBodyNotContains(t, rec, "Beta", "cross-owner-read", "ungranted role leaked bob's row")

	rec2 := doHTTP(t, ch.List(), http.MethodGet, "/api/ctickets", nil, asUser("alice"),
		withCtx(func(ctx context.Context) context.Context { return access.WithPolicy(ctx, access.NewRolePolicy()) }))
	assertBodyNotContains(t, rec2, "Beta", "cross-owner-read", "policy-without-roles leaked bob's row")
}

func checkCrossOwnerReadHTTP(t *testing.T, ch *CrudHandler, grant reqOpt) {
	t.Helper()
	rec := doHTTP(t, ch.List(), http.MethodGet, "/api/ctickets", nil, grant)
	wantStatus(t, rec, http.StatusOK)
	if lr := decodeListResponse(t, rec.Body.String()); len(lr.Data) != 2 || lr.Total != 2 {
		t.Fatalf("granted List len=%d total=%d, want 2/2", len(lr.Data), lr.Total)
	}
	wantStatus(t, doHTTP(t, ch.Get(), http.MethodGet, "/api/ctickets/t-b", nil, grant, withPathID("t-b")), http.StatusOK)

	recCur := doHTTP(t, ch.List(), http.MethodGet, "/api/ctickets?cursor=&limit=10", nil, grant)
	wantStatus(t, recCur, http.StatusOK)
	w2ContainsAll(t, recCur.Body.String(), "cursor", "t-a", "t-b")

	recStream := doHTTP(t, ch.List(), http.MethodGet, "/api/ctickets?stream=true&limit=10", nil, grant)
	wantStatus(t, recStream, http.StatusOK)
	w2ContainsAll(t, recStream.Body.String(), "t-a", "t-b")
}

func TestCrossOwnerReadGrantSpansOwners(t *testing.T) {
	installOwnerExtractor(t)
	ch, _ := setupCrossOwnerReadHandler(t)
	grant := func(r *http.Request) { *r = *reqWithGrant(r, "alice", "tickets:read:all") }
	checkCrossOwnerReadHTTP(t, ch, grant)

	ctx := ctxWithGrant(signedIn("alice"), "tickets:read:all")
	rows, err := ch.ListAll(ctx, ListOptions{})
	mustNoErr(t, err)
	if len(rows) != 2 {
		t.Fatalf("granted ListAll = %d rows, want 2", len(rows))
	}
	n, err := ch.CountAll(ctx, ListOptions{})
	mustNoErr(t, err)
	if n != 2 {
		t.Fatalf("granted CountAll = %d, want 2", n)
	}
	row, err := ch.GetOne(ctx, "t-b", nil)
	mustNoErr(t, err)
	if row["subject"] != "Beta" {
		t.Fatalf("granted GetOne subject=%v, want Beta", row["subject"])
	}
}

func TestCrossOwnerReadWildcardOptInOnly(t *testing.T) {
	installOwnerExtractor(t)
	chOptedIn, _ := setupCrossOwnerReadHandler(t)
	chSib, db2 := newTestHandler(t, scopedEntity("snote", "user_id", false, false, strField("body")),
		`CREATE TABLE snote (id TEXT PRIMARY KEY, user_id TEXT, body TEXT)`)
	seedRows(t, db2, "snote", []map[string]any{
		{"id": "s-a", "user_id": "alice", "body": "SA"},
		{"id": "s-b", "user_id": "bob", "body": "SB"},
	})
	policy := access.NewRolePolicy()
	policy.Grant("admin", access.Wildcard)
	ctx := access.WithRoles(access.WithPolicy(signedIn("alice"), policy), []string{"admin"})

	rows, err := chOptedIn.ListAll(ctx, ListOptions{})
	mustNoErr(t, err)
	if len(rows) != 2 {
		t.Fatalf("opted-in wildcard ListAll = %d rows, want 2", len(rows))
	}
	rowsSib, err := chSib.ListAll(ctx, ListOptions{})
	mustNoErr(t, err)
	if len(rowsSib) != 1 {
		t.Fatalf("sibling wildcard ListAll = %d rows, want 1", len(rowsSib))
	}
}

func TestCrossOwnerReadWritesStayScoped(t *testing.T) {
	installOwnerExtractor(t)
	ch, _ := setupCrossOwnerReadHandler(t)
	grant := func(r *http.Request) { *r = *reqWithGrant(r, "alice", "tickets:read:all") }

	wantStatus(t, doHTTP(t, ch.Update(), http.MethodPut, "/api/ctickets/t-b", `{"subject":"pwned"}`, grant, withPathID("t-b")), http.StatusNotFound)
	wantStatus(t, doHTTP(t, ch.Delete(), http.MethodDelete, "/api/ctickets/t-b", nil, grant, withPathID("t-b")), http.StatusNotFound)

	recCreate := doHTTP(t, ch.Create(), http.MethodPost, "/api/ctickets", `{"subject":"new"}`, grant)
	if recCreate.Code != http.StatusCreated && recCreate.Code != http.StatusOK {
		t.Fatalf("Create status=%d body=%s", recCreate.Code, recCreate.Body.String())
	}
	if created := decodeSingleResponse(t, recCreate.Body.Bytes()); created["user_id"] != "alice" {
		t.Fatalf("Create stamped user_id=%v, want alice", created["user_id"])
	}
}

func TestCrossOwnerReadTenantScopeHolds(t *testing.T) {
	installOwnerExtractor(t)
	cfg := scopedEntity("cdocs", "user_id", true, false, strField("body"), strField("tenant_id"))
	cfg.Scope.CrossOwnerRead = "docs:read:all"
	ch, db := newTestHandler(t, cfg, `CREATE TABLE cdocs (id TEXT PRIMARY KEY, user_id TEXT, body TEXT, tenant_id TEXT)`)
	seedRows(t, db, "cdocs", []map[string]any{
		{"id": "d-a1", "user_id": "alice", "body": "A1", "tenant_id": "ta"},
		{"id": "d-b1", "user_id": "bob", "body": "B1", "tenant_id": "ta"},
		{"id": "d-a2", "user_id": "alice", "body": "A2", "tenant_id": "tb"},
	})
	ctx := tenant.SetTenantID(ctxWithGrant(signedIn("alice"), "docs:read:all"), "ta")
	rows, err := ch.ListAll(ctx, ListOptions{})
	mustNoErr(t, err)
	if len(rows) != 2 {
		t.Fatalf("granted tenant-A ListAll = %d rows, want 2", len(rows))
	}
	for _, r := range rows {
		if r["tenant_id"] == "tb" {
			t.Fatalf("tenant-B row leaked into tenant-A scope: %+v", r)
		}
	}
}

func TestCrossOwnerReadAnonymousStill401(t *testing.T) {
	installOwnerExtractor(t)
	ch, _ := setupCrossOwnerReadHandler(t)
	rec := doHTTP(t, ch.List(), http.MethodGet, "/api/ctickets", nil,
		withCtx(func(ctx context.Context) context.Context { return ctxWithGrant(ctx, "tickets:read:all") }))
	wantStatus(t, rec, http.StatusUnauthorized)
}

func TestDefineCrossOwnerReadRequiresOwnerField(t *testing.T) {
	defer func() {
		r := recover()
		msg, ok := r.(string)
		if r == nil || !ok || !strings.Contains(msg, "CrossOwnerRead") || !strings.Contains(msg, "OwnerField") {
			t.Fatalf("expected CrossOwnerRead/OwnerField panic, got: %v", r)
		}
	}()
	entity.Define("bad", entity.EntityConfig{
		Fields: []schema.Field{strField("n")},
		Scope:  &entity.ScopeConfig{CrossOwnerRead: "x:read:all"},
	}.WithTimestamps(false))
}

func TestCrossOwner_ListSpansOwners(t *testing.T) {
	installOwnerExtractor(t)
	ch, _ := setupOwnerReadInProcHandler(t)
	ctx := signedIn("alice")
	scoped, err := ch.ListAll(ctx, ListOptions{})
	mustNoErr(t, err)
	if len(scoped) != 1 {
		t.Fatalf("default ListAll = %d, want 1", len(scoped))
	}
	all, err := ch.ListAll(owner.AllowCrossOwner(ctx), ListOptions{})
	mustNoErr(t, err)
	if len(all) != 2 {
		t.Fatalf("cross-owner ListAll = %d, want 2", len(all))
	}
}

func TestCrossOwner_CountSpansOwners(t *testing.T) {
	installOwnerExtractor(t)
	ch, _ := setupOwnerReadInProcHandler(t)
	ctx := signedIn("alice")
	scoped, err := ch.CountAll(ctx, ListOptions{})
	mustNoErr(t, err)
	if scoped != 1 {
		t.Fatalf("default CountAll = %d, want 1", scoped)
	}
	all, err := ch.CountAll(owner.AllowCrossOwner(ctx), ListOptions{})
	mustNoErr(t, err)
	if all != 2 {
		t.Fatalf("cross-owner CountAll = %d, want 2", all)
	}
}

func TestCrossOwner_GetOtherOwnersRow(t *testing.T) {
	installOwnerExtractor(t)
	ch, _ := setupOwnerReadInProcHandler(t)
	ctx := signedIn("alice")
	_, err := ch.GetOne(ctx, "note-b", nil)
	w2WantErrIs(t, err, errNotFound, "scoped GetOne of foreign row")
	row, err := ch.GetOne(owner.AllowCrossOwner(ctx), "note-b", nil)
	mustNoErr(t, err)
	if row["title"] != "Beta" {
		t.Fatalf("cross-owner GetOne title=%v, want Beta", row["title"])
	}
}

func TestCrossOwner_AnonymousStillAllowed(t *testing.T) {
	installOwnerExtractor(t)
	ch, _ := setupOwnerReadInProcHandler(t)
	rows, err := ch.ListAll(owner.AllowCrossOwner(context.Background()), ListOptions{})
	mustNoErr(t, err)
	if len(rows) != 2 {
		t.Fatalf("cross-owner anonymous ListAll = %d, want 2", len(rows))
	}
}

func TestCrossOwner_HTTPCannotBypass(t *testing.T) {
	installOwnerExtractor(t)
	ch, _ := setupOwnerReadInProcHandler(t)
	assertCrossOwnerHTTPNotGranted(t, ch, "alice", "/api/onotes",
		[][2]string{{"X-Cross-Owner", "true"}, {"X-All-Owners", "true"}},
		"/api/onotes?all_owners=true&cross_owner=1", "note-a", "note-b", "Beta")
}

func TestCrudAPI_GetOneScopesByOwner(t *testing.T) {
	installOwnerExtractor(t)
	ch, db := setupOwnerScopedHandler(t)
	seedRow(t, db, "log-a1", "alice", "alice secret")
	seedRow(t, db, "log-b1", "bob", "bob secret")
	got, err := ch.GetOne(ctxWithUser("bob"), "log-a1", nil)
	if err == nil {
		t.Fatalf("PROGRAMMATIC BYPASS: bob.GetOne returned alice's row: %+v", got)
	}
	w2WantErrIs(t, err, errNotFound, "cross-user GetOne")
}

func TestCrudAPI_ListAllScopesByOwner(t *testing.T) {
	installOwnerExtractor(t)
	ch, db := setupOwnerScopedHandler(t)
	seedRow(t, db, "log-a1", "alice", "alice row")
	seedRow(t, db, "log-b1", "bob", "bob row")
	rows, err := ch.ListAll(ctxWithUser("alice"), ListOptions{})
	mustNoErr(t, err)
	if len(rows) != 1 || rows[0]["user_id"] != "alice" {
		t.Fatalf("ListAll leaked rows: %+v", rows)
	}
}

func TestCrudAPI_CountAllScopesByOwner(t *testing.T) {
	installOwnerExtractor(t)
	ch, db := setupOwnerScopedHandler(t)
	seedRow(t, db, "log-a1", "alice", "x")
	seedRow(t, db, "log-a2", "alice", "y")
	seedRow(t, db, "log-b1", "bob", "z")
	n, err := ch.CountAll(ctxWithUser("alice"), ListOptions{})
	mustNoErr(t, err)
	if n != 2 {
		t.Errorf("CountAll = %d, want 2", n)
	}
}

func TestUpdate_OwnerIDTamperRejected(t *testing.T) {
	t.Parallel()
	cfg := makeEntityConfig("notes", "notes", "user_id", []schema.Field{strField("user_id", true), strField("title")})
	ch, db := newTestHandler(t, cfg, `CREATE TABLE notes (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, title TEXT)`)
	seedRows(t, db, "notes", []map[string]any{{"id": "n1", "user_id": "alice", "title": "alice note"}})
	rr := doHTTP(t, ch.Update(), http.MethodPut, "/notes/n1", `{"user_id":"bob","title":"updated"}`, asUser("alice"), withPathID("n1"))
	if rr.Code != http.StatusOK && rr.Code != http.StatusNoContent {
		t.Fatalf("update failed: %d %s", rr.Code, rr.Body.String())
	}
	if stored := w2QueryStr(t, db, "SELECT user_id FROM notes WHERE id = ?", "n1"); stored != "alice" {
		t.Errorf("SECURITY: [crud-owner-tamper] owner_id changed from alice to %q", stored)
	}
}

func TestUpdate_InternalErrorNotLeaked(t *testing.T) {
	t.Parallel()
	cfg := makeEntityConfig("things", "things", "user_id", []schema.Field{strField("user_id", true), strField("title")})
	ch, _ := newTestHandler(t, cfg, `CREATE TABLE things_real (id TEXT PRIMARY KEY)`)
	rr := doHTTP(t, ch.Update(), http.MethodPut, "/things/n1", `{"title":"x"}`, asUser("alice"), withPathID("n1"))
	wantStatus(t, rr, http.StatusInternalServerError)
	for _, leak := range []string{"no such table", "things", "sqlite", "syntax"} {
		assertBodyNotContains(t, rr, leak, "crud-error-leak", "internal DB error leaked on PUT")
	}
}

func TestOwnerScope_ListExcludesOtherUsersRows(t *testing.T) {
	installOwnerExtractor(t)
	ch, db := setupOwnerScopedHandler(t)
	seedRow(t, db, "log-a1", "alice", "alice's row")
	seedRow(t, db, "log-b1", "bob", "bob's row")
	rec := doHTTP(t, ch.List(), http.MethodGet, "/api/logs", nil, asUser("alice"))
	wantStatus(t, rec, http.StatusOK)
	resp := decodeListResponse(t, rec.Body.String())
	if resp.Total != 1 || len(resp.Data) != 1 || resp.Data[0]["user_id"] != "alice" {
		t.Fatalf("owner list leaked: total=%d data=%+v", resp.Total, resp.Data)
	}
}

func TestOwnerScope_GetByIdReturns404ForOtherUsersRow(t *testing.T) {
	installOwnerExtractor(t)
	ch, db := setupOwnerScopedHandler(t)
	seedRow(t, db, "log-a1", "alice", "alice secret")
	wantStatus(t, doHTTP(t, ch.Get(), http.MethodGet, "/api/logs/log-a1", nil, asUser("bob"), withPathID("log-a1")), http.StatusNotFound)
}

func TestOwnerScope_CreateAutoStampsOwner(t *testing.T) {
	installOwnerExtractor(t)
	ch, db := setupOwnerScopedHandler(t)
	rec := doHTTP(t, ch.Create(), http.MethodPost, "/api/logs", `{"notes":"hello world"}`, asUser("carol"))
	wantStatus(t, rec, http.StatusCreated)
	got := decodeSingleResponse(t, rec.Body.Bytes())
	if got["user_id"] != "carol" {
		t.Errorf("user_id not auto-stamped: %+v", got)
	}
	if uid := w2QueryStr(t, db, "SELECT user_id FROM logs WHERE id = ?", got["id"]); uid != "carol" {
		t.Errorf("stored user_id = %q, want carol", uid)
	}
}

func TestOwnerScope_HiddenOwnerColumnPersistedOnCreate(t *testing.T) {
	installOwnerExtractor(t)
	cfg := makeEntityConfig("logs", "logs", "user_id", []schema.Field{{Name: "user_id", Type: schema.String, Hidden: true}, strField("notes")})
	ch, db := newTestHandler(t, cfg, `CREATE TABLE logs (id TEXT PRIMARY KEY, user_id TEXT, notes TEXT)`)

	rec := doHTTP(t, ch.Create(), http.MethodPost, "/api/logs", `{"notes":"hidden owner row"}`, asUser("carol"))
	wantStatus(t, rec, http.StatusCreated)
	got := decodeSingleResponse(t, rec.Body.Bytes())
	if _, leaked := got["user_id"]; leaked {
		t.Errorf("hidden owner column leaked into API response: %+v", got)
	}
	if uid := w2QueryStr(t, db, "SELECT user_id FROM logs WHERE id = ?", got["id"]); uid != "carol" {
		t.Fatalf("stored user_id = %q, want carol", uid)
	}
	if resp := decodeListResponse(t, doHTTP(t, ch.List(), http.MethodGet, "/api/logs", nil, asUser("carol")).Body.String()); resp.Total != 1 {
		t.Fatalf("owner sees %d rows, want 1", resp.Total)
	}
	if resp := decodeListResponse(t, doHTTP(t, ch.List(), http.MethodGet, "/api/logs", nil, asUser("mallory")).Body.String()); resp.Total != 0 {
		t.Fatalf("non-owner sees %d rows, want 0", resp.Total)
	}
}

func TestOwnerScope_UpdateRejectsOtherUsersRow(t *testing.T) {
	installOwnerExtractor(t)
	ch, db := setupOwnerScopedHandler(t)
	seedRow(t, db, "log-a1", "alice", "alice original")
	wantStatus(t, doHTTP(t, ch.Update(), http.MethodPut, "/api/logs/log-a1", `{"notes":"bob's edit"}`, asUser("bob"), withPathID("log-a1")), http.StatusNotFound)
	if notes := w2QueryStr(t, db, "SELECT notes FROM logs WHERE id = ?", "log-a1"); notes != "alice original" {
		t.Errorf("row mutated by cross-user PUT: %q", notes)
	}
}

func TestOwnerScope_AnonymousVariantListsAreRejected(t *testing.T) {
	for _, tc := range []struct{ name, path string }{
		{"cursor list", "/api/logs?cursor="},
		{"stream list", "/api/logs?stream=true"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			installOwnerExtractor(t)
			ch, db := setupOwnerScopedHandler(t)
			seedRow(t, db, "log-a1", "alice", "alice secret")
			rec := doHTTP(t, ch.List(), http.MethodGet, tc.path, nil)
			wantStatus(t, rec, http.StatusUnauthorized)
			assertBodyNotContains(t, rec, "alice secret", "owner", "anonymous variant list leaked row")
		})
	}
}

func TestOwnerScope_AnonymousListIsRejected(t *testing.T) {
	installOwnerExtractor(t)
	ch, db := setupOwnerScopedHandler(t)
	seedRow(t, db, "log-a1", "alice", "alice's row")
	seedRow(t, db, "log-b1", "bob", "bob's row")
	rec := doHTTP(t, ch.List(), http.MethodGet, "/api/logs", nil)
	wantStatus(t, rec, http.StatusUnauthorized)
	assertBodyNotContains(t, rec, "alice", "owner", "anonymous list leaked alice")
	assertBodyNotContains(t, rec, "bob", "owner", "anonymous list leaked bob")
}

func TestOwnerScope_AnonymousGetByIdIsRejected(t *testing.T) {
	installOwnerExtractor(t)
	ch, db := setupOwnerScopedHandler(t)
	seedRow(t, db, "log-a1", "alice", "alice secret")
	rec := doHTTP(t, ch.Get(), http.MethodGet, "/api/logs/log-a1", nil, withPathID("log-a1"))
	wantStatus(t, rec, http.StatusUnauthorized)
	assertBodyNotContains(t, rec, "alice secret", "owner", "anonymous get leaked row")
}

func TestOwnerScope_AnonymousCreateIsRejected(t *testing.T) {
	installOwnerExtractor(t)
	ch, _ := setupOwnerScopedHandler(t)
	wantStatus(t, doHTTP(t, ch.Create(), http.MethodPost, "/api/logs", `{"notes":"anonymous attempt"}`), http.StatusUnauthorized)
}

func TestOwnerScope_AnonymousUpdateIsRejected(t *testing.T) {
	installOwnerExtractor(t)
	ch, db := setupOwnerScopedHandler(t)
	seedRow(t, db, "log-a1", "alice", "alice original")
	wantStatus(t, doHTTP(t, ch.Update(), http.MethodPut, "/api/logs/log-a1", `{"notes":"hijack"}`, withPathID("log-a1")), http.StatusUnauthorized)
	if notes := w2QueryStr(t, db, "SELECT notes FROM logs WHERE id = ?", "log-a1"); notes != "alice original" {
		t.Errorf("anonymous PUT mutated row: %q", notes)
	}
}

func TestOwnerScope_AnonymousDeleteIsRejected(t *testing.T) {
	installOwnerExtractor(t)
	ch, db := setupOwnerScopedHandler(t)
	seedRow(t, db, "log-a1", "alice", "alice's row")
	wantStatus(t, doHTTP(t, ch.Delete(), http.MethodDelete, "/api/logs/log-a1", nil, withPathID("log-a1")), http.StatusUnauthorized)
	w2RowCount(t, db, "logs", "id = 'log-a1'", 1)
}

func TestOwnerScope_NoExtractorRegisteredIsRejected(t *testing.T) {
	prev := owner.GetExtractor()
	owner.SetExtractor(nil)
	t.Cleanup(func() { owner.SetExtractor(prev) })
	ch, db := setupOwnerScopedHandler(t)
	seedRow(t, db, "log-a1", "alice", "alice")
	wantStatus(t, doHTTP(t, ch.List(), http.MethodGet, "/api/logs", nil), http.StatusUnauthorized)
}

func TestOwnerScope_DeleteRejectsOtherUsersRow(t *testing.T) {
	installOwnerExtractor(t)
	ch, db := setupOwnerScopedHandler(t)
	seedRow(t, db, "log-a1", "alice", "alice's row")
	wantStatus(t, doHTTP(t, ch.Delete(), http.MethodDelete, "/api/logs/log-a1", nil, asUser("bob"), withPathID("log-a1")), http.StatusNotFound)
	w2RowCount(t, db, "logs", "id = 'log-a1'", 1)
}

func setupUndeclaredOwnerWorld(t *testing.T) (*CrudHandler, *sql.DB) {
	t.Helper()
	db := openTestDB(t)
	ent := entity.Define("ulogs", entity.EntityConfig{
		Table: "ulogs", Fields: []schema.Field{strField("notes")}, Scope: &entity.ScopeConfig{OwnerField: "user_id"},
	}.WithTimestamps(false))
	mustNoErr(t, migrate.AutoMigrate(db, stubRegistry{byName: map[string]*entity.Entity{"ulogs": ent}}))
	ent.SetDB(db)
	installOwnerExtractor(t)
	return NewCrudHandler(ent, db).WithJSONCase(CaseSnake), db
}

func TestOwnerScope_UndeclaredOwnerColumnAutoCreated(t *testing.T) {
	_, db := setupUndeclaredOwnerWorld(t)
	rows, err := db.Query("PRAGMA table_info(ulogs)")
	mustNoErr(t, err)
	defer rows.Close()
	cols := map[string]bool{}
	for rows.Next() {
		var cid, notNull, pk int
		var name, colType string
		var dflt sql.NullString
		mustNoErr(t, rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk))
		cols[name] = true
	}
	mustNoErr(t, rows.Err())
	if !cols["user_id"] {
		t.Fatalf("user_id column missing from AutoMigrate'd table: %v", cols)
	}
}

func TestOwnerScope_UndeclaredOwnerPersistedOnCreate(t *testing.T) {
	ch, db := setupUndeclaredOwnerWorld(t)
	rec := doHTTP(t, ch.Create(), http.MethodPost, "/api/ulogs", `{"notes":"hello"}`, asUser("carol"))
	wantStatus(t, rec, http.StatusCreated)
	got := decodeSingleResponse(t, rec.Body.Bytes())
	if _, leaked := got["user_id"]; leaked {
		t.Errorf("injected owner column leaked into API response: %+v", got)
	}
	if uid := w2QueryStr(t, db, "SELECT user_id FROM ulogs WHERE id = ?", got["id"]); uid != "carol" {
		t.Fatalf("stored user_id = %q, want carol", uid)
	}
}

func TestOwnerScope_UndeclaredOwnerScopesReads(t *testing.T) {
	ch, _ := setupUndeclaredOwnerWorld(t)
	post := func(user, notes string) string {
		rec := doHTTP(t, ch.Create(), http.MethodPost, "/api/ulogs", `{"notes":"`+notes+`"}`, asUser(user))
		wantStatus(t, rec, http.StatusCreated)
		id, _ := decodeSingleResponse(t, rec.Body.Bytes())["id"].(string)
		return id
	}
	bobID := post("bob", "bob row")
	post("alice", "alice row")

	listRec := doHTTP(t, ch.List(), http.MethodGet, "/api/ulogs", nil, asUser("alice"))
	wantStatus(t, listRec, http.StatusOK)
	resp := decodeListResponse(t, listRec.Body.String())
	if resp.Total != 1 || len(resp.Data) != 1 {
		t.Fatalf("alice sees total=%d len=%d, want 1", resp.Total, len(resp.Data))
	}
	if _, leaked := resp.Data[0]["user_id"]; leaked {
		t.Errorf("injected owner column leaked into list response: %+v", resp.Data[0])
	}
	wantStatus(t, doHTTP(t, ch.Get(), http.MethodGet, "/api/ulogs/"+bobID, nil, asUser("alice"), withPathID(bobID)), http.StatusNotFound)
}

func TestTenant_SpoofedHeaderIgnored(t *testing.T) {
	ch, db := setupTenantOwnerItems(t)
	seedRows(t, db, "items", []map[string]any{
		{"id": "item-1", "tenant_id": "tenant-A", "user_id": "alice", "name": "Tenant A data"},
		{"id": "item-2", "tenant_id": "tenant-B", "user_id": "alice", "name": "Tenant B data"},
	})
	rr := doHTTP(t, ch.List(), http.MethodGet, "/items", nil, asUser("alice"), inTenant("tenant-A"), withHeader("X-Tenant-ID", "tenant-B"))
	assertBodyNotContains(t, rr, "Tenant B data", "tenant", "spoofed X-Tenant-ID header overrides server-set tenant context")
}

func TestTenant_MissingTenantOnCreateHandled(t *testing.T) {
	ch, _ := setupTenantOwnerItems(t)
	rr := doHTTP(t, ch.Create(), http.MethodPost, "/items", `{"name":"orphan record"}`, asUser("alice"))
	if rr.Code == http.StatusCreated || rr.Code == http.StatusOK {
		t.Errorf("SECURITY: [tenant] create without tenant succeeded (status %d)", rr.Code)
	}
}

func TestTenant_CrossTenantBatchDeleteRejected(t *testing.T) {
	ch, db := setupTenantOwnerItems(t)
	seedRows(t, db, "items", []map[string]any{
		{"id": "item-A1", "tenant_id": "tenant-A", "user_id": "alice", "name": "A data"},
		{"id": "item-B1", "tenant_id": "tenant-B", "user_id": "alice", "name": "B data"},
	})
	doHTTP(t, ch.Delete(), http.MethodDelete, "/items/item-B1", nil, asUser("alice"), inTenant("tenant-A"), withPathID("item-B1"))
	w2RowCount(t, db, "items", "id = 'item-B1'", 1)
}

func TestTenant_TenantOwnerComboEnforced(t *testing.T) {
	ch, db := setupTenantOwnerItems(t)
	seedRows(t, db, "items", []map[string]any{
		{"id": "item-A", "tenant_id": "tenant-A", "user_id": "alice", "name": "A secret"},
		{"id": "item-B", "tenant_id": "tenant-B", "user_id": "alice", "name": "B secret"},
	})
	rr := doHTTP(t, ch.List(), http.MethodGet, "/items", nil, asUser("alice"), inTenant("tenant-A"))
	assertBodyNotContains(t, rr, "B secret", "tenant", "same-owner cross-tenant data leaked")
}

func TestTenant_ListWithoutContextIsRejected(t *testing.T) {
	ch, _ := setupSeededTenantItems(t,
		map[string]any{"id": "item-a", "tenant_id": "tenant-A", "name": "A data"},
		map[string]any{"id": "item-b", "tenant_id": "tenant-B", "name": "B data"})
	rr := doHTTP(t, ch.List(), http.MethodGet, "/items", nil)
	wantStatus(t, rr, http.StatusUnauthorized)
	if strings.Contains(rr.Body.String(), "data") && strings.Contains(rr.Body.String(), "tenant-") {
		t.Fatalf("rejected list still leaked tenant rows: %s", rr.Body.String())
	}
}

func TestTenant_GetWithoutContextIsRejected(t *testing.T) {
	ch, _ := setupSeededTenantItems(t, map[string]any{"id": "item-a", "tenant_id": "tenant-A", "name": "A data"})
	rr := doHTTP(t, ch.Get(), http.MethodGet, "/items/item-a", nil, withPathID("item-a"))
	wantStatus(t, rr, http.StatusUnauthorized)
	assertBodyNotContains(t, rr, "A data", "tenant", "rejected get still leaked row")
}

func TestTenant_UpdateWithoutContextIsRejected(t *testing.T) {
	ch, db := setupSeededTenantItems(t, map[string]any{"id": "item-a", "tenant_id": "tenant-A", "name": "A data"})
	rr := doHTTP(t, ch.Update(), http.MethodPut, "/items/item-a", `{"name":"changed by empty tenant"}`, withPathID("item-a"))
	wantStatus(t, rr, http.StatusUnauthorized)
	if name := w2QueryStr(t, db, `SELECT name FROM items WHERE id = ?`, "item-a"); name != "A data" {
		t.Fatalf("rejected cross-tenant update mutated row to %q", name)
	}
}

func TestTenant_DeleteWithoutContextIsRejected(t *testing.T) {
	ch, db := setupSeededTenantItems(t, map[string]any{"id": "item-a", "tenant_id": "tenant-A", "name": "A data"})
	wantStatus(t, doHTTP(t, ch.Delete(), http.MethodDelete, "/items/item-a", nil, withPathID("item-a")), http.StatusUnauthorized)
	w2RowCount(t, db, "items", "id = 'item-a'", 1)
}

func TestTenant_CrossTenantOptInAllowsAccess(t *testing.T) {
	ch, _ := setupSeededTenantItems(t,
		map[string]any{"id": "item-a", "tenant_id": "tenant-A", "name": "A data"},
		map[string]any{"id": "item-b", "tenant_id": "tenant-B", "name": "B data"})
	rr := doHTTP(t, ch.List(), http.MethodGet, "/items", nil, asUser("u1"), withCrossTenant())
	wantStatus(t, rr, http.StatusOK)
	if resp := decodeListResponse(t, rr.Body.String()); resp.Total != 2 || len(resp.Data) != 2 {
		t.Fatalf("cross-tenant List: want 2 rows, got total=%d len=%d", resp.Total, len(resp.Data))
	}
}

type (
	sweepItem struct {
		ID  string `json:"id"`
		Seq int    `json:"seq"`
	}
	typedLog struct {
		ID     string `json:"id"`
		UserID string `json:"userId"`
		Notes  string `json:"notes"`
	}
	dateSelf struct {
		*dateSelf
		When time.Time
	}
	dateLeft struct {
		*dateRight
		When time.Time
	}
	dateRight struct {
		*dateLeft
		Other time.Time
	}
	fakeOutbox struct {
		appended []string
		nudged   int
	}
)

func (f *fakeOutbox) AppendFor(_ context.Context, _ DBExecutor, _, ev string, _ any) (string, error) {
	f.appended = append(f.appended, ev)
	return "1", nil
}
func (f *fakeOutbox) Nudge() { f.nudged++ }

const (
	copyID    = "0b9f1f4e-7d4b-4c53-9c1e-5a0f6a1c2d3e"
	otherID   = "11111111-2222-4333-8444-555555555555"
	copyStamp = "2020-02-03T04:05:06.123456Z"
)

func seedAggregateInvoices(t *testing.T) *CrudHandler {
	t.Helper()
	ch, db := setupInvoiceWorld(t)
	seedInvoices(t, db, map[string]any{"id": "a1", "user_id": "alice", "status": "open", "amount": 10}, map[string]any{"id": "a2", "user_id": "alice", "status": "open", "amount": 20}, map[string]any{"id": "a3", "user_id": "alice", "status": "closed", "amount": 40}, map[string]any{"id": "a4", "user_id": "alice", "status": "closed", "amount": 80, "deleted_at": "2026-01-01"}, map[string]any{"id": "b1", "user_id": "bob", "status": "open", "amount": 1000})
	return ch
}

func TestSumAllHonorsListScopes(t *testing.T) {
	ch, ctx := seedAggregateInvoices(t), WithReadHooks(ctxWithUser("alice"))
	check := func(opts ListOptions, want string) {
		if got, err := ch.SumAll(ctx, "amount", opts); err != nil || got != want {
			t.Fatalf("SumAll = %q, %v; want %q", got, err, want)
		}
	}
	check(ListOptions{}, "70")
	check(ListOptions{Where: &filter.Predicate{Field: "status", Op: filter.OpEq, Value: "open"}}, "30")
	scopeToOpen(ch)
	check(ListOptions{}, "30")
	check(ListOptions{Where: &filter.Predicate{Field: "status", Op: filter.OpEq, Value: "void"}}, "0")
}

func TestSumAllWideIntParity(t *testing.T) {
	for _, d := range []struct {
		name string
		open func(*testing.T) *sql.DB
	}{{"sqlite", openBooleanReadDB}, {"postgres", pgtest.DB}} {
		t.Run(d.name, func(t *testing.T) {
			db := d.open(t)
			mustExec(t, db, `CREATE TABLE ledger (id TEXT PRIMARY KEY, kind TEXT, amount_cents BIGINT)`)
			mustExec(t, db, `INSERT INTO ledger (id, kind, amount_cents) VALUES ('1','positive',9223372036854775807),('2','positive',1),('3','negative',-9223372036854775808),('4','negative',-1),('5','empty',NULL)`)
			ch := NewCrudHandler(entity.Define("ledger", entity.EntityConfig{Fields: []schema.Field{strField("kind"), intField("amount_cents")}}.WithTimestamps(false)), db)
			for _, tc := range [][3]string{{"amount_cents", "positive", "9223372036854775808"}, {"amountCents", "negative", "-9223372036854775809"}, {"amount_cents", "empty", "0"}, {"amountCents", "missing", "0"}} {
				if got, err := ch.SumAll(t.Context(), tc[0], ListOptions{Where: &filter.Predicate{Field: "kind", Op: filter.OpEq, Value: tc[1]}}); err != nil || got != tc[2] {
					t.Errorf("%s: got %q (%v), want %q", tc[1], got, err, tc[2])
				}
			}
		})
	}
}

func TestGroupCountAllUsesHandlerWireKey(t *testing.T) {
	ch, ctx := seedAggregateInvoices(t).WithJSONCase(CaseCamel), ctxWithUser("alice")
	if got, err := ch.GroupCountAll(ctx, "userId", ListOptions{}, 0); err != nil || !slices.Equal(got, []GroupCount{{Value: "alice", Count: 3}}) {
		t.Fatalf("GroupCountAll(userId) = %v, %v", got, err)
	}
	_, err := ch.WithJSONCase(CaseSnake).GroupCountAll(ctx, "userId", ListOptions{}, 0)
	mustErr(t, err)
}

func TestGroupCountAllHonorsListScopes(t *testing.T) {
	ch, ctx := seedAggregateInvoices(t), WithReadHooks(ctxWithUser("alice"))
	got, err := ch.GroupCountAll(ctx, "status", ListOptions{}, 0)
	limited, _ := ch.GroupCountAll(ctx, "status", ListOptions{}, 1)
	if err != nil || !slices.Equal(got, []GroupCount{{Value: "closed", Count: 1}, {Value: "open", Count: 2}}) || len(limited) != 1 {
		t.Fatalf("GroupCountAll = %v (%v) limited=%v", got, err, limited)
	}
	scopeToOpen(ch)
	if got, err := ch.GroupCountAll(ctx, "status", ListOptions{}, 0); err != nil || !slices.Equal(got, []GroupCount{{Value: "open", Count: 2}}) {
		t.Fatalf("BeforeList ignored: %v, %v", got, err)
	}
}

func TestAggregatesOnPostgres(t *testing.T) {
	ch, db := pgCrudSetup(t, entity.EntityConfig{Name: "ledger", Table: "ledger", Fields: []schema.Field{strField("kind"), {Name: "amount", Type: schema.Decimal}}}.WithTimestamps(false), `CREATE TABLE ledger (id TEXT PRIMARY KEY, kind TEXT, amount DECIMAL(19,4))`)
	mustExec(t, db, `INSERT INTO ledger (id, kind, amount) SELECT 'r' || x, CASE WHEN x % 2 = 0 THEN 'a' ELSE 'b' END, 0.1 FROM generate_series(1, 30) AS x`)
	ctx := WithReadHooks(context.Background())
	sum, sErr := ch.SumAll(ctx, "amount", ListOptions{Where: &filter.Predicate{Field: "kind", Op: filter.OpEq, Value: "a"}})
	g, gErr := ch.GroupCountAll(ctx, "kind", ListOptions{Where: &filter.Predicate{Field: "amount", Op: filter.OpGt, Value: "0"}}, 0)
	if sErr != nil || sum != "1.5000" || gErr != nil || !slices.Equal(g, []GroupCount{{Value: "a", Count: 15}, {Value: "b", Count: 15}}) {
		t.Fatalf("pg aggregates: sum=%q(%v) group=%v(%v)", sum, sErr, g, gErr)
	}
}

func TestGroupCountAllNormalizesBool(t *testing.T) {
	db := openBooleanReadDB(t)
	mustExec(t, db, `CREATE TABLE flags (id TEXT, active INTEGER)`)
	mustExec(t, db, `INSERT INTO flags (id, active) VALUES ('f1', 1), ('f2', 0), ('f3', 1)`)
	ent := entity.Define("flags", entity.EntityConfig{Fields: []schema.Field{boolField("active")}}.WithTimestamps(false))
	if got, err := NewCrudHandler(ent, db).GroupCountAll(context.Background(), "active", ListOptions{}, 0); err != nil || !slices.Equal(got, []GroupCount{{Value: false, Count: 1}, {Value: true, Count: 2}}) {
		t.Fatalf("GroupCountAll = %#v, %v", got, err)
	}
}

func TestAggregateRefusals(t *testing.T) {
	ch, ctx := seedAggregateInvoices(t), WithReadHooks(ctxWithUser("alice"))
	for _, fn := range []func() error{
		func() error { _, e := ch.SumAll(ctx, "internal_score", ListOptions{}); return e },
		func() error { _, e := ch.GroupCountAll(ctx, "nope", ListOptions{}, 0); return e },
		func() error { _, e := ch.SumAll(ctx, "status", ListOptions{}); return e },
		func() error { _, e := ch.SumAll(ctx, "amount", ListOptions{Limit: 2}); return e },
		func() error { _, e := ch.GroupCountAll(ctx, "internal_score", ListOptions{}, 0); return e },
	} {
		mustErr(t, fn())
	}
	ch.Hooks.RegisterHook(hook.AfterList, func(_ context.Context, d any) error {
		for _, r := range d.(*hook.ListPayload).Results {
			r["amount"] = 0
		}
		return nil
	})
	_, sErr := ch.SumAll(ctx, "amount", ListOptions{})
	_, gErr := ch.GroupCountAll(ctx, "status", ListOptions{}, 0)
	if got, err := ch.SumAll(ctxWithUser("alice"), "amount", ListOptions{}); !errors.Is(sErr, ErrAggregateMasked) || !errors.Is(gErr, ErrAggregateMasked) || err != nil || got != "70" {
		t.Fatalf("masked/plain mismatch: s=%v g=%v plain=%q(%v)", sErr, gErr, got, err)
	}
}

func forCopies(t *testing.T, fn func(t *testing.T, ch *CrudHandler, conn *sql.DB)) {
	run := func(t *testing.T, conn *sql.DB) {
		ent := entity.Define("copies", entity.EntityConfig{
			Scope: &entity.ScopeConfig{SoftDelete: true, OwnerField: "user_id"},
			Fields: []schema.Field{
				strField("user_id"), strField("title", true), {Name: "dueOn", Type: schema.Date}, {Name: "rank", Type: schema.Int, Max: new(5.0)},
				{Name: "price", Type: schema.Decimal}, boolField("done"), {Name: "extra", Type: schema.JSON},
				{Name: "secret", Type: schema.String, Required: true, Hidden: true}, {Name: "order", Type: schema.String, WireName: "sortKey"},
			},
		}.WithTimestamps(true))
		mustNoErr(t, migrate.MigrateEntity(conn, ent))
		ent.SetDB(conn)
		fn(t, NewCrudHandler(ent, conn), conn)
	}
	t.Run("sqlite", func(t *testing.T) { run(t, openTestDB(t)) })
	t.Run("postgres", func(t *testing.T) { run(t, pgtest.DB(t)) })
}

func copyRow() map[string]any {
	row := map[string]any{}
	_ = json.Unmarshal([]byte(`{"id":"`+copyID+`","userId":"ana","title":"first","dueOn":"2026-01-02","rank":9007199254740993,"price":"12.3456","done":true,"extra":{"a":[1,"b"]},"sortKey":"m","createdAt":"`+copyStamp+`","updatedAt":"`+copyStamp+`"}`), &row)
	row["rank"] = json.Number("9007199254740993")
	return row
}

func putAndRead(t *testing.T, ch *CrudHandler, row map[string]any) {
	t.Helper()
	put, err := ch.Copy().Put(t.Context(), row)
	mustNoErr(t, err)
	got, ok, err := ch.Copy().Get(t.Context(), copyID)
	asJ := func(m map[string]any) map[string]any {
		b, e := json.Marshal(m)
		mustNoErr(t, e)
		return decodeBodyJSON[map[string]any](t, string(b))
	}
	if err != nil || !ok || !reflect.DeepEqual(got, put) || !reflect.DeepEqual(asJ(got), asJ(row)) {
		t.Fatalf("put=%v got=%v ok=%v err=%v", put, got, ok, err)
	}
}

func TestCopyKeepsTheRowAsGiven(t *testing.T) {
	forCopies(t, func(t *testing.T, ch *CrudHandler, _ *sql.DB) {
		ch.Hooks = hook.NewHookRegistry()
		for _, typ := range []hook.HookType{hook.BeforeCreate, hook.AfterCreate, hook.BeforeUpdate, hook.AfterUpdate, hook.BeforeDelete, hook.AfterDelete} {
			ch.Hooks.RegisterHook(typ, func(context.Context, any) error { return errors.New("a hook ran") })
		}
		putAndRead(t, ch, copyRow())
		changed := copyRow()
		changed["title"], changed["extra"] = "second", nil
		putAndRead(t, ch, changed)
		mustNoErr(t, ch.Copy().Delete(t.Context(), copyID))
		mustNoErr(t, ch.Copy().Delete(t.Context(), copyID))
		if _, ok, err := ch.Copy().Get(t.Context(), copyID); ok || err != nil {
			t.Errorf("after Delete: ok=%v err=%v", ok, err)
		}
	})
}

func TestCopyFillsWhatTheRowLacks(t *testing.T) {
	forCopies(t, func(t *testing.T, ch *CrudHandler, conn *sql.DB) {
		row := copyRow()
		row["addedNextYear"] = "unknown"
		_, err := ch.Copy().Put(context.Background(), row)
		var secret string
		if mustNoErr(t, err); conn.QueryRow(`SELECT secret FROM copies`).Scan(&secret) != nil || secret != "" {
			t.Errorf("secret = %q", secret)
		}
	})
}

func TestCopyPutBlanksRequiredColumnsByType(t *testing.T) {
	eachDialect(t, func(t *testing.T, conn *sql.DB) {
		installSecurityOwnerExtractor(t)
		ent := entity.Define("blankcopies", entity.EntityConfig{
			Scope: &entity.ScopeConfig{OwnerField: "user_id"},
			Fields: []schema.Field{
				strField("user_id", true), intField("qty", true), {Name: "ratio", Type: schema.Float, Required: true}, {Name: "flag", Type: schema.Bool, Required: true},
				{Name: "extra", Type: schema.JSON, Required: true}, {Name: "at", Type: schema.Timestamp, Required: true}, {Name: "day", Type: schema.Date, Required: true},
				{Name: "price", Type: schema.Decimal, Required: true}, strField("label", true), strField("note"),
			},
		}.WithTimestamps(false))
		mustNoErr(t, migrate.MigrateEntity(conn, ent))
		ch := NewCrudHandler(ent, conn)
		got := mustOK(ch.Copy().Put(ctxWithUser("ana"), map[string]any{"id": copyID}))(t)
		price, _ := got["price"].(string)
		delete(got, "price")
		raw := mustOK(json.Marshal(got))(t)
		want := `{"at":"1970-01-01T00:00:00Z","day":"1970-01-01","extra":null,"flag":false,"id":"` + copyID + `","label":"","note":null,"qty":0,"ratio":0,"userId":"ana"}`
		if string(raw) != want || strings.TrimRight(price, "0.") != "" || price == "" {
			t.Errorf("blank copy = %s price=%q\nwant         %s", raw, price, want)
		}
		if _, err := ch.Copy().Put(ctxWithUser("ana"), map[string]any{"qty": 1}); err == nil || !strings.Contains(err.Error(), "the row has no id") {
			t.Errorf("a keyless row: %v", err)
		}
		keyOnly := entity.Define("keycopies", entity.EntityConfig{}.WithTimestamps(false))
		mustNoErr(t, migrate.MigrateEntity(conn, keyOnly))
		for range 2 {
			again := mustOK(NewCrudHandler(keyOnly, conn).Copy().Put(t.Context(), map[string]any{"id": copyID}))(t)
			wantEq(t, again["id"], any(copyID), "key-only copy")
		}
		wantEq(t, rowCount(t, conn, "keycopies"), 1, "key-only rows")
	})
}

func TestGuardedValuesCompareByInstantAndDay(t *testing.T) {
	at := time.Date(2024, 1, 2, 3, 4, 5, 0, time.UTC)
	for _, tc := range []struct {
		typ           schema.FieldType
		stored, given any
		want          bool
	}{
		{schema.Timestamp, at, "2024-01-02T03:04:05Z", true},
		{schema.Timestamp, "2024-01-02 03:04:05+00:00", "2024-01-02T04:04:05+01:00", true},
		{schema.Timestamp, []byte("2024-01-02 03:04:05"), "2024-01-02T03:04:05", true},
		{schema.Timestamp, at, "2024-01-02T03:04:06Z", false},
		{schema.Timestamp, at, "soon", false},
		{schema.Timestamp, at, 42, false},
		{schema.Date, at, "2024-01-02", true},
		{schema.Date, "2024-01-02T00:00:00Z", "2024-01-02", true},
		{schema.Date, "2024-01-03", "2024-01-02", false},
		{schema.Date, "2024", "2024-01-02", false},
		{schema.Date, "2024-13-45", "2024-13-45", false},
		{schema.Date, at, 7, false},
		{schema.String, []byte("open"), "open", true},
		{schema.String, "open", "shut", false},
		{schema.String, nil, nil, true},
		{schema.String, nil, "open", false},
	} {
		if got := sameGuardedValue(schema.Field{Type: tc.typ}, tc.stored, tc.given); got != tc.want {
			t.Errorf("%v: stored %v vs given %v = %v, want %v", tc.typ, tc.stored, tc.given, got, tc.want)
		}
	}
	if p, params := (&StateError{Field: "status", Current: "done"}).Phrased(); p != reasonStateNoMoves || params["current"] != `"done"` {
		t.Errorf("a state with no moves phrased as %v %v", p.Code(), params)
	}
	if p, params := (&TransitionConflictError{Key: "ship", Current: "done"}).Phrased(); p != reasonMoveNoneOpen || params["key"] != `"ship"` {
		t.Errorf("a move with none open phrased as %v %v", p.Code(), params)
	}
	plain, _ := newTestHandler(t, notesEntity(), `CREATE TABLE notes (id TEXT PRIMARY KEY, title TEXT, body TEXT)`)
	if _, err := plain.RunTransition(context.Background(), "n1", "ship"); !errors.Is(err, ErrNoStates) {
		t.Errorf("a move on an entity without states: %v", err)
	}
}

func TestSumAllAddsFloatsAndToolDataUnwrapsOnlyAnEnvelope(t *testing.T) {
	eachDialect(t, func(t *testing.T, conn *sql.DB) {
		ent := entity.Define("weights", entity.EntityConfig{Fields: []schema.Field{{Name: "kg", Type: schema.Float}}}.WithTimestamps(false))
		mustNoErr(t, migrate.MigrateEntity(conn, ent))
		ch := NewCrudHandler(ent, conn)
		wantEq(t, mustOK(ch.SumAll(context.Background(), "kg", ListOptions{}))(t), "0", "empty sum")
		for _, kg := range []float64{1.5, 2.25} {
			mustOK(ch.CreateOne(context.Background(), map[string]any{"kg": kg}))(t)
		}
		wantEq(t, mustOK(ch.SumAll(context.Background(), "kg", ListOptions{}))(t), "3.75", "float sum")
	})
	failed := errors.New("tool failed")
	for _, tc := range []struct {
		in   any
		err  error
		want any
	}{
		{map[string]any{"data": "row", "success": true}, nil, "row"},
		{map[string]any{"success": true}, nil, map[string]any{"success": true}},
		{[]any{"bare"}, nil, []any{"bare"}},
		{map[string]any{"data": "row"}, failed, nil},
	} {
		got, err := unwrapToolData(tc.in, tc.err)
		if !reflect.DeepEqual(got, tc.want) || !errors.Is(err, tc.err) {
			t.Errorf("unwrapToolData(%v, %v) = %v, %v; want %v", tc.in, tc.err, got, err, tc.want)
		}
	}
	hookErr := &childHookError{rel: "comments", chain: "before-list", err: failed}
	layoutErr := &timestampLayoutError{table: "orders", field: "paid_at"}
	if hookErr.Error() != "relation comments: before-list hook: tool failed" || !errors.Is(hookErr, failed) ||
		!errors.Is(layoutErr, errTimestampLayout) || !strings.HasPrefix(layoutErr.Error(), "orders.paid_at: ") {
		t.Errorf("error texts: %q, %q", hookErr, layoutErr)
	}
}

func TestCopyPutBringsBackASoftDeletedRow(t *testing.T) {
	forCopies(t, func(t *testing.T, ch *CrudHandler, conn *sql.DB) {
		ctx := context.Background()
		_, err := ch.Copy().Put(ctx, copyRow())
		mustNoErr(t, err)
		mustExec(t, conn, `UPDATE copies SET deleted_at = '`+copyStamp+`'`)
		_, ok1, _ := ch.Copy().Get(ctx, copyID)
		_, pErr := ch.Copy().Put(ctx, copyRow())
		_, ok2, _ := ch.Copy().Get(ctx, copyID)
		if ok1 || pErr != nil || !ok2 {
			t.Fatalf("soft-delete restore mismatch: before=%v putErr=%v after=%v", ok1, pErr, ok2)
		}
	})
}

func TestCopyPutTakesTheTenantFromContext(t *testing.T) {
	conn := openTestDB(t)
	ent := entity.Define("tcopies", entity.EntityConfig{Scope: &entity.ScopeConfig{MultiTenant: true}, Fields: []schema.Field{strField("title")}})
	mustNoErr(t, migrate.MigrateEntity(conn, ent))
	_, err := NewCrudHandler(ent, conn).Copy().Put(tenant.SetTenantID(context.Background(), "acme"), map[string]any{"id": copyID, "title": "x"})
	var tid string
	if mustNoErr(t, err); conn.QueryRow(`SELECT tenant_id FROM tcopies`).Scan(&tid) != nil || tid != "acme" {
		t.Errorf("tenant_id = %q", tid)
	}
}

func idNotes(t *testing.T) (*CrudHandler, *sql.DB) {
	t.Helper()
	conn := openTestDB(t)
	ent := entity.Define("idnotes", entity.EntityConfig{Fields: []schema.Field{{Name: "title", Type: schema.String, Unique: true}}})
	mustNoErr(t, migrate.MigrateEntity(conn, ent))
	return NewCrudHandler(ent, conn), conn
}

func TestCreateWithIDKeepsTheID(t *testing.T) {
	ch, conn := idNotes(t)
	nested := false
	ch.Hooks = hook.NewHookRegistry()
	ch.Hooks.RegisterHook(hook.AfterCreate, func(ctx context.Context, _ any) error {
		if nested {
			return nil
		}
		nested = true
		_, err := ch.CreateOne(ctx, map[string]any{"title": "from the hook"})
		_, many := ch.BatchCreateMany(ctx, []map[string]any{{"title": "one of many"}})
		return errors.Join(err, many)
	})
	var n int
	if row, err := ch.CreateWithID(context.Background(), copyID, map[string]any{"title": "a"}); err != nil || row["id"] != copyID || conn.QueryRow(`SELECT COUNT(DISTINCT id) FROM idnotes`).Scan(&n) != nil || n != 3 {
		t.Fatalf("CreateWithID = %v (%v), rows=%d", row, err, n)
	}
}

func TestCreateWithIDRefusals(t *testing.T) {
	ctx := context.Background()
	ch, _ := idNotes(t)
	_, err := ch.CreateWithID(ctx, copyID, map[string]any{"title": "a"})
	mustNoErr(t, err)
	check := func(id string, body map[string]any, wantCode int, field string) {
		_, err := ch.CreateWithID(ctx, id, body)
		mustErr(t, err)
		if code, text, fields := ch.Refusal(ctx, err, body); code != wantCode || text == "" || (field != "" && len(fields[field]) != 1) {
			t.Errorf("id=%q: code=%d text=%q fields=%v", id, code, text, fields)
		}
	}
	check(copyID, map[string]any{"title": "b"}, http.StatusConflict, "")
	check(otherID, map[string]any{"title": "a"}, http.StatusConflict, "title")
	for _, id := range []string{"", "not-a-uuid", "0B9F1F4E-7D4B-4C53-9C1E-5A0F6A1C2D3E", "{" + otherID + "}"} {
		check(id, map[string]any{"title": "c"}, http.StatusBadRequest, "id")
	}
}

func TestCreateWithIDGivesTheIDToNoOtherRow(t *testing.T) {
	ch, _ := idNotes(t)
	ch.Events = event.NewEventBus()
	done, body := make(chan error, 1), map[string]any{"title": "a"}
	var once sync.Once
	ch.Events.On(event.EntityCreated, func(ctx context.Context, _ event.Event) error {
		once.Do(func() { _, err := ch.CreateOne(ctx, map[string]any{"title": "from subscriber"}); done <- err })
		return nil
	})
	if _, err := ch.CreateWithID(context.Background(), copyID, body); err != nil || len(body) != 1 {
		t.Fatalf("CreateWithID err=%v body=%v", err, body)
	}
	select {
	case err := <-done:
		mustNoErr(t, err)
	case <-time.After(10 * time.Second):
		t.Fatal("no event")
	}
}

func TestCreateWithIDSplitsACompositeKey(t *testing.T) {
	conn := openTestDB(t)
	gen := func(name string) schema.Field {
		return schema.Field{Name: name, Type: schema.UUID, AutoGenerate: schema.AutoUUID}
	}
	ent := entity.Define("pairs", entity.EntityConfig{PrimaryKey: []string{"a", "b"}, Fields: []schema.Field{gen("a"), gen("b"), strField("title")}})
	mustNoErr(t, migrate.MigrateEntity(conn, ent))
	if row, err := NewCrudHandler(ent, conn).CreateWithID(context.Background(), entity.JoinKey([]string{copyID, otherID}), map[string]any{"title": "x"}); err != nil || row["a"] != copyID || row["b"] != otherID {
		t.Errorf("CreateWithID = %v, %v", row, err)
	}
}

func TestCreateWithIDRefusesAKeyTheDatabaseNumbers(t *testing.T) {
	conn := openTestDB(t)
	ent := entity.Define("rows", entity.EntityConfig{Fields: []schema.Field{{Name: "id", Type: schema.Int, AutoGenerate: schema.AutoIncrement}, strField("title")}})
	mustNoErr(t, migrate.MigrateEntity(conn, ent))
	if row, err := NewCrudHandler(ent, conn).CreateWithID(context.Background(), "7", map[string]any{"title": "x"}); err == nil {
		t.Errorf("CreateWithID took db-numbered key: %v", row)
	}
}

func TestRefusalHidesWhatItDoesNotKnow(t *testing.T) {
	ch, _ := idNotes(t)
	if code, text, _ := ch.Refusal(context.Background(), errors.New("dial tcp 10.0.0.7: refused"), nil); code != http.StatusInternalServerError || strings.Contains(text, "10.0.0.7") {
		t.Errorf("Refusal = %d %q", code, text)
	}
}

func redactHandler(fn func(context.Context, any) error) *CrudHandler {
	reg := hook.NewHookRegistry()
	reg.RegisterHook(hook.AfterGet, fn)
	return &CrudHandler{Entity: entity.Define("rows", entity.EntityConfig{Fields: []schema.Field{strField("id")}}), PrimaryKey: []string{"id"}, Hooks: reg}
}

func redactEvent(typ string, rec map[string]any) event.Event {
	return event.Event{Type: typ, Data: map[string]any{"entity": "rows", "ownerId": "u1", "record": rec}}
}

func TestRedactEventRecordIsolatesEachSubscriber(t *testing.T) {
	ch := redactHandler(func(_ context.Context, d any) error {
		if p, _ := d.(*hook.GetPayload); p != nil && p.Result != nil {
			p.Result["profile"].(map[string]any)["ssn"] = "***-**-****"
		}
		return nil
	})
	rec := map[string]any{"id": "r1", "profile": map[string]any{"ssn": "111-22-3333"}}
	ev, req := redactEvent(event.EntityUpdated, rec), httptest.NewRequest(http.MethodGet, "/rows/_events", nil)
	for i, out := range []event.Event{ch.redactEventRecord(req, ev), ch.redactEventRecord(req, ev)} {
		data := out.Data.(map[string]any)
		if prof, _ := data["record"].(map[string]any)["profile"].(map[string]any); prof == nil || prof["ssn"] != "***-**-****" || data["ownerId"] != "u1" || data["entity"] != "rows" {
			t.Fatalf("delivery %d = %#v", i, out.Data)
		}
	}
	if rec["profile"].(map[string]any)["ssn"] != "111-22-3333" {
		t.Errorf("redaction mutated source record")
	}
}

func TestRedactEventRecordOmitsTheRecordOnHookError(t *testing.T) {
	ch := redactHandler(func(context.Context, any) error { return errors.New("redactor unavailable") })
	out := ch.redactEventRecord(httptest.NewRequest(http.MethodGet, "/rows/_events", nil), redactEvent(event.EntityUpdated, map[string]any{"id": "r1", "secret": "S"}))
	body, err := json.Marshal(out)
	if rec, _ := out.Data.(map[string]any)["record"].(map[string]any); rec != nil || err != nil || !strings.Contains(string(body), `"record":null`) {
		t.Errorf("hook error redaction: rec=%#v body=%s err=%v", rec, body, err)
	}
}

func TestRedactEventRecordSurvivesANilRequest(t *testing.T) {
	ch := redactHandler(func(_ context.Context, d any) error { d.(*hook.GetPayload).Result["secret"] = "***"; return nil })
	out := ch.redactEventRecord(nil, redactEvent(event.EntityUpdated, map[string]any{"id": "r1", "secret": "S"}))
	if rec, _ := out.Data.(map[string]any)["record"].(map[string]any); rec == nil || rec["secret"] != "***" {
		t.Fatalf("nil req did not redact: %#v", out.Data)
	}
}

func TestRedactEventRecordPassesDeleteStubsThrough(t *testing.T) {
	ch := redactHandler(func(_ context.Context, d any) error { d.(*hook.GetPayload).Result["id"] = "REDACTED"; return nil })
	out := ch.redactEventRecord(nil, redactEvent(event.EntityDeleted, map[string]any{"id": "r1"}))
	if rec, _ := out.Data.(map[string]any)["record"].(map[string]any); rec == nil || rec["id"] != "r1" {
		t.Fatalf("delete stub lost: %#v", out.Data)
	}
}

func TestStageEventWithoutOutbox(t *testing.T) {
	mustNoErr(t, (&CrudHandler{}).StageEvent(context.Background(), "created", map[string]any{"id": "1"}))
}

func TestStageEventWritesToOutbox(t *testing.T) {
	fo, ch := &fakeOutbox{}, maskedRowHandler(t, hook.AfterGet)
	ch.Outbox = fo
	if mustNoErr(t, ch.StageEvent(context.Background(), "created", map[string]any{"id": "1"})); !slices.Equal(fo.appended, []string{"created"}) {
		t.Fatalf("appended = %v", fo.appended)
	}
	if ch.EmitEvent(context.Background(), "created", map[string]any{"id": "1"}); fo.nudged == 0 {
		t.Error("EmitEvent did not nudge outbox")
	}
}

func TestReadQueryRepeatedQOwnership(t *testing.T) {
	for _, tc := range []struct {
		cfg     func(*entity.EntityConfig)
		refused bool
	}{
		{func(c *entity.EntityConfig) { c.AllowedFilterParams = []string{"q"} }, false},
		{func(c *entity.EntityConfig) { c.AllowedFilterParams = []string{"q"}; c.SearchFields = []string{"name"} }, true},
		{func(c *entity.EntityConfig) {
			c.AllowedFilterParams = []string{"q"}
			c.Fields = append(c.Fields, strField("q"))
		}, true},
	} {
		ch, _ := covItems(t, tc.cfg, 0)
		if _, err := ch.readQuery(httptest.NewRequest("GET", "/items?q=a&q=b", nil)); (err != nil) != tc.refused {
			t.Fatalf("repeated q: err=%v want refused=%v", err, tc.refused)
		}
	}
}

func TestSoftDeleteHelpersFailClosed(t *testing.T) {
	ch, _ := covItems(t, func(c *entity.EntityConfig) { c.Scope = &entity.ScopeConfig{SoftDelete: true} }, 0)
	hidesTrashed := func(raw string) bool {
		qb := query.Select("id").From("items")
		ch.ApplySoftDeleteFilter(qb, withTestUser(httptest.NewRequest("GET", "/items?"+raw, nil), "u1"))
		s, _ := qb.Build()
		return strings.Contains(s, "deleted_at IS NULL")
	}
	if hidesTrashed("trashed=true") || !hidesTrashed("trashed=true&trashed=true") || !hidesTrashed("trashed=true&x=%ZZ") {
		t.Fatal("ApplySoftDeleteFilter fail-closed check failed")
	}
}

func TestRegisteredLLMMDRouteIsReadGated(t *testing.T) {
	r := router.New()
	RegisterCrudRoutes(r, ordersHandlerWithReadPermission(t), "/orders")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, reqWithRolesOnly(httptest.NewRequest(http.MethodGet, "/orders/llm.md", nil), "u1"))
	wantStatus(t, rec, http.StatusForbidden)
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, reqWithGrant(httptest.NewRequest(http.MethodGet, "/orders/llm.md", nil), "u1", "orders:read"))
	wantStatus(t, rec, http.StatusOK)
}

func TestRegisteredRoutesNameTheirMount(t *testing.T) {
	ent := entity.Define("orders", entity.EntityConfig{Name: "orders", Table: "orders", Fields: []schema.Field{intField("total")}}.WithTimestamps(false))
	r, resource := router.New(), ""
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			resource, _ = router.RouteResource(req.Context())
			next.ServeHTTP(w, req)
		})
	})
	RegisterCrudRoutes(r, &CrudHandler{Entity: ent, BasePath: "/api/v1"}, "/shop")
	if rec := doRouter(t, r, http.MethodGet, "/shop/llm.md", nil, asUser("u1")); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Resource: `/api/v1/orders`") || resource != "orders" {
		t.Fatalf("code=%d resource=%q body=%.200s", rec.Code, resource, rec.Body.String())
	}
}

func TestTypedOffsetOrdersByKey(t *testing.T) {
	ch, _ := covItems(t, nil, 0)
	qb, err := NewTypedQuery[sweepItem](ch).Offset(1).buildSelect(context.Background())
	mustNoErr(t, err)
	if s, _ := qb.Build(); !strings.Contains(s, "ORDER BY") || !strings.Contains(s[strings.Index(s, "ORDER BY"):], "id") {
		t.Fatalf("offset query lacks key order: %s", s)
	}
}

func TestMarshalEntityKeepsHugeInt(t *testing.T) {
	if m, err := MarshalEntity(struct {
		N int64 `json:"n"`
	}{N: 9007199254740993}); err != nil || fmt.Sprint(m["n"]) != "9007199254740993" {
		t.Fatalf("MarshalEntity = %v, %v", m, err)
	}
}

func TestUpdateAllRefusesInexactInt(t *testing.T) {
	ch, _ := covItems(t, nil, 1)
	_, err := NewTypedQuery[sweepItem](ch).UpdateAll(context.Background(), map[string]any{"seq": float64(1 << 60)})
	mustErr(t, err)
	_, err = NewTypedQuery[sweepItem](ch).UpdateAll(context.Background(), map[string]any{"seq": float64(7)})
	mustNoErr(t, err)
}

func TestTypedIncludeKeepsReadHooks(t *testing.T) {
	hs, _, db := newGraphHandlers(t, []entity.EntityConfig{
		entity.EntityConfig{Name: "users", Table: "users", Fields: []schema.Field{{Name: "name", Type: schema.String, Mask: func(context.Context, any) any { return "***" }}}}.WithTimestamps(false),
		entity.EntityConfig{Name: "posts", Table: "posts", Fields: []schema.Field{strField("author_id")}, Relations: []entity.Relation{entity.BelongsTo("author", "users", "author_id")}}.WithTimestamps(false),
	}, `CREATE TABLE users (id TEXT PRIMARY KEY, name TEXT)`, `CREATE TABLE posts (id TEXT PRIMARY KEY, author_id TEXT)`)
	seedRows(t, db, "users", []map[string]any{{"id": "u1", "name": "secret"}})
	seedRows(t, db, "posts", []map[string]any{{"id": "p1", "author_id": "u1"}})
	if rows, err := NewTypedQuery[struct {
		Author map[string]any `json:"author"`
	}](hs["posts"]).Include("author").Find(WithReadHooks(ctxWithUser("u1"))); err != nil || len(rows) != 1 || rows[0].Author["name"] != "***" {
		t.Fatalf("included author = %v, %v", rows, err)
	}
}

func issueEvent(ch *CrudHandler, id, own, tenantID, status string) event.Event {
	return event.Event{Type: event.EntityUpdated, Data: ch.eventData(context.Background(), map[string]any{"id": id, "owner": own, "tenant_id": tenantID, "status": status, "secret": "s"})}
}

func assertReaderGate(t *testing.T, d, a *Reader, ev event.Event) {
	t.Helper()
	if _, err := d.Get("i1"); !IsNotFound(err) {
		t.Errorf("denied Get=%v", err)
	}
	for _, fn := range []func() error{
		func() error { _, e := d.List(ListOptions{}); return e }, func() error { _, e := d.Count(ListOptions{}); return e },
		func() error { _, e := d.Exists(ListOptions{}); return e }, func() error { _, e := d.CountRelated("blocks", nil, ListOptions{}); return e },
		func() error { _, e := d.CountRelated("blocks", []string{"i1"}, ListOptions{}); return e },
		func() error { _, e := d.CountRelated("blocked_by", []string{"i1"}, ListOptions{}); return e },
	} {
		if err := fn(); !errors.Is(err, ErrForbidden) {
			t.Errorf("denied op: %v", err)
		}
	}
	_, gErr := a.Get("i1")
	n, cErr := a.Count(ListOptions{})
	ex, eErr := a.Exists(ListOptions{})
	m, rErr := a.CountRelated("blocks", []string{"i1"}, ListOptions{})
	_, dOK := d.ProjectEvent(ev)
	if _, ok := a.ProjectEvent(ev); dOK || gErr != nil || cErr != nil || n == 0 || eErr != nil || !ex || rErr != nil || m["i1"] == 0 || !ok {
		t.Errorf("reader gate mismatch: dOK=%v g=%v c=(%d,%v) ex=(%v,%v) cr=(%v,%v) ev=%v", dOK, gErr, n, cErr, ex, eErr, m, rErr, ok)
	}
}

func TestReaderRefusesWhatTheRouteRefuses(t *testing.T) {
	withMut := func(mut func(*entity.EntityConfig)) func() entity.EntityConfig {
		return func() entity.EntityConfig { c := readerIssuesConfig(); mut(&c); return c }
	}
	for _, tc := range []struct {
		cfg             func() entity.EntityConfig
		denied, allowed context.Context
	}{
		{readerIssuesConfig, context.Background(), ctxWithUser("alice")},
		{withMut(func(c *entity.EntityConfig) { c.Exposure.Access = entity.AccessControl{Read: "issues:read"} }), ctxWithUser("alice"), withPermission(ctxWithUser("alice"), "issues:read")},
		{withMut(func(c *entity.EntityConfig) { c.Scope = &entity.ScopeConfig{OwnerField: "owner"} }), context.Background(), ctxWithUser("alice")},
		{withMut(func(c *entity.EntityConfig) { c.Scope = &entity.ScopeConfig{MultiTenant: true} }), ctxWithUser("alice"), aliceT1()},
	} {
		f := newReaderFixture(t, tc.cfg(), readerLinksConfig())
		f.seedTracker(t)
		ch := f.handler(f.issues)
		assertReaderGate(t, ch.Reader(tc.denied), ch.Reader(tc.allowed), issueEvent(ch, "i1", "alice", "t1", "open"))
	}
}

func TestReaderHidesEveryScopedRow(t *testing.T) {
	f := newReaderFixture(t, scopedIssuesConfig(), readerLinksConfig())
	f.seedTracker(t)
	f.hideClosed()
	ch := f.handler(f.issues)
	r := ch.Reader(aliceT1())
	_, missingErr := r.Get("no-such-issue")
	if !IsNotFound(missingErr) {
		t.Fatalf("Get missing: %v", missingErr)
	}
	for id, why := range map[string]string{"i3": "hook", "i4": "owner", "i5": "soft delete", "i6": "tenant", "i7": "read scope"} {
		eq := ListOptions{Filters: []filter.ParsedFilter{{Field: "id", Op: filter.OpEq, Value: id}}}
		_, gErr := r.Get(id)
		ex, eErr := r.Exists(eq)
		if n, cErr := r.Count(eq); !IsNotFound(gErr) || gErr.Error() != missingErr.Error() || eErr != nil || ex || cErr != nil || n != 0 {
			t.Errorf("%s (%s): get=%v exists=(%v,%v) count=(%d,%v)", id, why, gErr, ex, eErr, n, cErr)
		}
	}
	rows, err := r.List(ListOptions{Sorts: []filter.ParsedSort{{Field: "id"}}})
	n, cErr := r.Count(ListOptions{})
	_, gErr := r.Get("i2")
	if _, ok := r.ProjectEvent(issueEvent(ch, "i2", "alice", "t1", "open")); err != nil || joinedIDs(rows) != "i1,i2,i8" || cErr != nil || n != 3 || gErr != nil || !ok {
		t.Errorf("visible reads: list=%s(%v) count=%d(%v) get=%v ev=%v", joinedIDs(rows), err, n, cErr, gErr, ok)
	}
	for id, ev := range map[string]event.Event{"i3": issueEvent(ch, "i3", "alice", "t1", "closed"), "i4": issueEvent(ch, "i4", "bob", "t1", "open"), "i6": issueEvent(ch, "i6", "alice", "t2", "open"), "i7": issueEvent(ch, "i7", "alice", "t1", "draft")} {
		if _, ok := r.ProjectEvent(ev); ok {
			t.Errorf("ProjectEvent(%s) projected", id)
		}
	}
}

func TestReaderEmptyEntity(t *testing.T) {
	f := newReaderFixture(t, scopedIssuesConfig(), readerLinksConfig())
	r := f.handler(f.issues).Reader(aliceT1())
	n, cErr := r.Count(ListOptions{})
	ex, eErr := r.Exists(ListOptions{})
	m1, err1 := r.CountRelated("blocks", []string{"i1", "i1", ""}, ListOptions{})
	if m2, err2 := r.CountRelated("blocks", nil, ListOptions{}); cErr != nil || n != 0 || eErr != nil || ex || err1 != nil || !maps.Equal(m1, map[string]int{"i1": 0, "": 0}) || err2 != nil || len(m2) != 0 {
		t.Fatalf("empty entity: count=(%d,%v) exists=(%v,%v) rel=(%v,%v) nil=(%v,%v)", n, cErr, ex, eErr, m1, err1, m2, err2)
	}
}

func tagRows(phase string, sawMark *bool) func(context.Context, any) error {
	return func(ctx context.Context, data any) error {
		if readHooksEnabled(ctx) || inScopedReader(ctx) {
			*sawMark = true
		}
		switch p := data.(type) {
		case *hook.GetPayload:
			p.Result["seen"] = phase
		case *hook.ListPayload:
			for _, row := range p.Results {
				row["seen"] = phase
			}
		}
		return nil
	}
}

func TestReaderRunsMasksAndAfterHooks(t *testing.T) {
	cfg := readerIssuesConfig()
	cfg.Fields[2].Mask = func(context.Context, any) any { return "***" }
	f, sawMark := newReaderFixture(t, cfg, readerLinksConfig()), false
	f.seedTracker(t)
	f.hooks["issues"].RegisterHook(hook.AfterGet, tagRows("get", &sawMark))
	f.hooks["issues"].RegisterHook(hook.AfterList, tagRows("list", &sawMark))
	ch := f.handler(f.issues)
	r := ch.Reader(ctxWithUser("alice"))
	if row, err := r.Get("i1"); err != nil || row["secret"] != "***" || row["seen"] != "get" {
		t.Errorf("Get = %v, %v", row, err)
	}
	rows, err := r.List(ListOptions{})
	for mustNoErr(t, err); len(rows) > 0; rows = rows[1:] {
		if rows[0]["secret"] != "***" || rows[0]["seen"] != "list" {
			t.Errorf("List row = %v", rows[0])
		}
	}
	if seen, ok := r.ProjectEvent(issueEvent(ch, "i1", "alice", "", "open")); !ok || seen.Data.(map[string]any)["record"].(map[string]any)["secret"] != "***" || seen.Data.(map[string]any)["record"].(map[string]any)["seen"] != "get" || sawMark {
		t.Errorf("projected ok=%v data=%v sawMark=%v", ok, seen.Data, sawMark)
	}
}

func TestReaderProjectEventRefusesOtherEvents(t *testing.T) {
	f := newReaderFixture(t, readerIssuesConfig(), readerLinksConfig())
	ch := f.handler(f.issues)
	r, good := ch.Reader(ctxWithUser("alice")), issueEvent(ch, "i1", "alice", "", "open")
	if _, ok := r.ProjectEvent(good); !ok {
		t.Fatal("ProjectEvent refused own event")
	}
	withData := func(k string, v any) event.Event {
		d := maps.Clone(good.Data.(map[string]any))
		d[k] = v
		return event.Event{Type: good.Type, Data: d}
	}
	for _, ev := range []event.Event{withData(event.DataKeyEntity, "issue_links"), withData(event.DataKeyVersion, "v2"), withData(event.DataKeyEntity, ""), {Type: "issues.archived", Data: good.Data}, {Type: event.EntityUpdated}} {
		if _, ok := r.ProjectEvent(ev); ok {
			t.Errorf("projected %+v", ev)
		}
	}
}

func TestReaderIncludesAndNestedFiltersCheckTheTarget(t *testing.T) {
	links := readerLinksConfig()
	links.Exposure.Access = entity.AccessControl{Read: "links:read"}
	f := newReaderFixture(t, scopedIssuesConfig(), links)
	f.seedTracker(t)
	f.hideClosed()
	ch := f.handler(f.issues)
	nested, incl, d := ListOptions{NestedFilters: []NestedFilter{{Relation: "outgoing", Field: "blocked_id", Value: "i1"}}}, ListOptions{Includes: []string{"outgoing"}}, ch.Reader(aliceT1())
	for _, fn := range []func() error{
		func() error { _, e := d.Get("i1", "outgoing"); return e }, func() error { _, e := d.List(nested); return e },
		func() error { _, e := d.List(incl); return e }, func() error { _, e := d.Count(incl); return e }, func() error { _, e := d.Exists(incl); return e },
	} {
		mustErr(t, fn())
	}
	for _, rel := range []string{"outgoing", "blocks"} {
		if _, err := d.CountRelated(rel, []string{"i1"}, ListOptions{}); !errors.Is(err, ErrForbidden) {
			t.Errorf("CountRelated(%s): %v", rel, err)
		}
	}
	r := ch.Reader(withPermission(aliceT1(), "links:read"))
	row, gErr := r.Get("i1", "blocks")
	if rows, lErr := r.List(nested); gErr != nil || len(row["blocks"].([]map[string]any)) != 1 || row["blocks"].([]map[string]any)[0]["id"] != "i2" || lErr != nil || joinedIDs(rows) != "i2" {
		t.Errorf("allowed target read: blocks=%v(%v) nested=%s(%v)", row["blocks"], gErr, joinedIDs(rows), lErr)
	}
}

func TestTypedDatesAllowEmbeddedCycles(t *testing.T) {
	if os.Getenv("GOFASTR_TEST_EMBED_CYCLE") != "1" {
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestTypedDatesAllowEmbeddedCycles$")
		cmd.WaitDelay, cmd.Env = time.Second, append(os.Environ(), "GOFASTR_TEST_EMBED_CYCLE=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("recursive typed decode: %v\n%.300s", err, out)
		}
		return
	}
	debug.SetMaxStack(128 << 10)
	want := time.Date(2026, 11, 5, 0, 0, 0, 0, time.UTC)
	for _, target := range []any{&dateSelf{}, &dateLeft{dateRight: &dateRight{}}} {
		row := map[string]any{"When": "2026-11-05", "Other": "2026-11-05"}
		if mustNoErr(t, UnmarshalEntity(row, target)); reflect.ValueOf(target).Elem().FieldByName("When").Interface().(time.Time) != want || row["When"] != "2026-11-05" || row["Other"] != "2026-11-05" {
			t.Fatalf("decoded/mutated mismatch: %#v %v", target, row)
		}
		if mutual, ok := target.(*dateLeft); ok && mutual.Other != want {
			t.Fatalf("promoted date = %v", mutual.Other)
		}
	}
}

func runNilBodyCheck(t *testing.T, ch *CrudHandler, extra ...func(context.Context, map[string]any) error) {
	t.Helper()
	ops := append([]func(context.Context, map[string]any) error{
		func(ctx context.Context, b map[string]any) error { _, e := ch.CreateOne(ctx, b); return e },
		func(ctx context.Context, b map[string]any) error {
			_, e := ch.BatchCreateMany(ctx, []map[string]any{b})
			return e
		},
		func(ctx context.Context, b map[string]any) error { _, e := ch.UpdateOne(ctx, "d1", b); return e },
		func(ctx context.Context, b map[string]any) error {
			_, e := ch.BatchUpdateMany(ctx, []string{"d1"}, []map[string]any{b})
			return e
		},
	}, extra...)
	for i, write := range ops {
		want, got := write(t.Context(), map[string]any{}), error(nil)
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("op %d panicked: %v", i, r)
				}
			}()
			got = write(t.Context(), nil)
		}()
		if (got == nil) != (want == nil) {
			t.Errorf("op %d: nil=%v empty=%v", i, got, want)
		}
	}
}

func TestTypedWritesTreatNilBodyAsEmpty(t *testing.T) {
	mk := func() *CrudHandler {
		ch, db := setupCamelDocsHandler(t)
		mustExec(t, db, `INSERT INTO reddocs (id, body_text) VALUES ('d1','orig')`)
		return ch
	}
	ch1, ch2 := mk(), mk()
	runNilBodyCheck(t, ch1, func(ctx context.Context, b map[string]any) error { _, e := ch1.UpsertOne(ctx, b); return e })
	ch2.Hooks = hook.NewHookRegistry()
	w := func(_ context.Context, d any) error { d.(map[string]any)["body_text"] = "hook"; return nil }
	ch2.Hooks.RegisterHook(hook.BeforeCreate, w)
	ch2.Hooks.RegisterHook(hook.BeforeUpdate, w)
	runNilBodyCheck(t, ch2)
}

func ownerLogsFixture(t *testing.T, rows ...[3]string) (*CrudHandler, *sql.DB) {
	t.Helper()
	installOwnerExtractor(t)
	ch, db := setupOwnerScopedHandler(t)
	for _, r := range rows {
		seedRow(t, db, r[0], r[1], r[2])
	}
	return ch, db
}

func softLogsFixture(t *testing.T, insertSQL string) (*CrudHandler, *sql.DB) {
	t.Helper()
	installOwnerExtractor(t)
	ch, db := newTestHandler(t, entity.EntityConfig{Name: "softlogs", Table: "softlogs", Fields: []schema.Field{strField("user_id", true), strField("notes")}, Scope: &entity.ScopeConfig{OwnerField: "user_id", SoftDelete: true}}.WithTimestamps(false), `CREATE TABLE softlogs (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, notes TEXT, deleted_at TEXT)`)
	mustExec(t, db, insertSQL)
	return ch, db
}

func TestTypedQuery_FindScopesByOwner(t *testing.T) {
	ch, _ := ownerLogsFixture(t, [3]string{"log-a1", "alice", "a"}, [3]string{"log-b1", "bob", "b"})
	if out, err := NewTypedQuery[typedLog](ch).Find(ctxWithUser("alice")); err != nil || len(out) != 1 || out[0].UserID != "alice" {
		t.Fatalf("Find = %+v, %v", out, err)
	}
}

func TestTypedQuery_CountScopesByOwner(t *testing.T) {
	ch, _ := ownerLogsFixture(t, [3]string{"log-a1", "alice", "x"}, [3]string{"log-a2", "alice", "y"}, [3]string{"log-b1", "bob", "z"})
	if n, err := NewTypedQuery[typedLog](ch).Count(ctxWithUser("alice")); err != nil || n != 2 {
		t.Fatalf("Count = %d, %v", n, err)
	}
}

func TestTypedQuery_UpdateAllScopesByOwner(t *testing.T) {
	ch, db := ownerLogsFixture(t, [3]string{"log-a1", "alice", "alice"}, [3]string{"log-b1", "bob", "bob_original"})
	var notes string
	if n, err := NewTypedQuery[typedLog](ch).UpdateAll(ctxWithUser("bob"), map[string]any{"notes": "bob_updated"}); err != nil || n != 1 || db.QueryRow(`SELECT notes FROM logs WHERE id='log-a1'`).Scan(&notes) != nil || notes != "alice" {
		t.Fatalf("UpdateAll n=%d err=%v alice=%q", n, err, notes)
	}
}

func TestTypedQuery_DeleteAllScopesByOwner(t *testing.T) {
	ch, db := ownerLogsFixture(t, [3]string{"log-a1", "alice", "a"}, [3]string{"log-b1", "bob", "b"})
	if n, err := NewTypedQuery[typedLog](ch).DeleteAll(ctxWithUser("bob")); err != nil || n != 1 || rowCount(t, db, "logs", "id = 'log-a1'") != 1 {
		t.Fatalf("DeleteAll = %d (%v)", n, err)
	}
}

func TestTypedQuery_AdminCallerWithoutOwnerSeesAll(t *testing.T) {
	ch, _ := ownerLogsFixture(t, [3]string{"log-a1", "alice", "x"}, [3]string{"log-b1", "bob", "y"})
	if out, err := NewTypedQuery[typedLog](ch).Find(owner.AllowCrossOwner(context.Background())); err != nil || len(out) != 2 {
		t.Fatalf("cross-owner Find = %d, %v", len(out), err)
	}
}

func TestTypedQuery_MissingOwnerFailsClosed(t *testing.T) {
	ch, db := ownerLogsFixture(t, [3]string{"log-a1", "alice", "alice_orig"}, [3]string{"log-b1", "bob", "bob_orig"})
	bare := context.Background()
	q := NewTypedQuery[typedLog](ch)

	if _, err := q.Find(bare); !errors.Is(err, errOwnerRequired) {
		t.Errorf("SECURITY: Find without owner = %v, want errOwnerRequired", err)
	}
	if _, err := q.First(bare); !errors.Is(err, errOwnerRequired) {
		t.Errorf("SECURITY: First without owner = %v, want errOwnerRequired", err)
	}
	if _, err := q.Count(bare); !errors.Is(err, errOwnerRequired) {
		t.Errorf("SECURITY: Count without owner = %v, want errOwnerRequired", err)
	}
	if _, err := q.Exists(bare); !errors.Is(err, errOwnerRequired) {
		t.Errorf("SECURITY: Exists without owner = %v, want errOwnerRequired", err)
	}
	if n, err := q.UpdateAll(bare, map[string]any{"notes": "pwned"}); !errors.Is(err, errOwnerRequired) || n != 0 {
		t.Errorf("SECURITY: UpdateAll without owner = (%d, %v), want (0, errOwnerRequired)", n, err)
	}
	if n, err := q.DeleteAll(bare); !errors.Is(err, errOwnerRequired) || n != 0 {
		t.Errorf("SECURITY: DeleteAll without owner = (%d, %v), want (0, errOwnerRequired)", n, err)
	}
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM logs WHERE notes IN ('alice_orig', 'bob_orig')`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 2 {
		t.Errorf("SECURITY: ownerless TypedQuery mutated rows; only %d of 2 untouched", count)
	}
}

func TestTypedQuery_FirstScopesByOwner(t *testing.T) {
	ch, _ := ownerLogsFixture(t, [3]string{"log-a1", "alice", "a"}, [3]string{"log-b1", "bob", "b"})
	if out, err := NewTypedQuery[typedLog](ch).First(ctxWithUser("bob")); err != nil || out.UserID != "bob" {
		t.Fatalf("First = %+v, %v", out, err)
	}
}

func TestTypedQuery_ExistsScopesByOwner(t *testing.T) {
	ch, _ := ownerLogsFixture(t, [3]string{"log-b1", "bob", "b"})
	if exists, err := NewTypedQuery[typedLog](ch).Exists(ctxWithUser("alice")); err != nil || exists {
		t.Fatalf("Exists = %v, %v", exists, err)
	}
}

func TestTypedQuery_DeleteAllSoftDeleteRespectsOwner(t *testing.T) {
	ch, db := softLogsFixture(t, `INSERT INTO softlogs (id, user_id, notes) VALUES ('s-a','alice','a'),('s-b','bob','b')`)
	var aliceDel, bobDel any
	n, err := NewTypedQuery[typedLog](ch).DeleteAll(ctxWithUser("bob"))
	_ = db.QueryRow(`SELECT deleted_at FROM softlogs WHERE id='s-a'`).Scan(&aliceDel)
	_ = db.QueryRow(`SELECT deleted_at FROM softlogs WHERE id='s-b'`).Scan(&bobDel)
	if err != nil || n != 1 || aliceDel != nil || bobDel == nil {
		t.Fatalf("soft DeleteAll n=%d err=%v alice=%v bob=%v", n, err, aliceDel, bobDel)
	}
}

func TestTypedQuery_UpdateAllSkipsSoftDeleted(t *testing.T) {
	ch, db := softLogsFixture(t, `INSERT INTO softlogs (id, user_id, notes, deleted_at) VALUES ('s-dead','alice','original','2020-01-01T00:00:00Z'),('s-live','alice','original',NULL)`)
	var deadNotes string
	if n, err := NewTypedQuery[typedLog](ch).Where(entity.NewStringColumn("notes").Eq("original")).UpdateAll(ctxWithUser("alice"), map[string]any{"notes": "touched"}); err != nil || n != 1 || db.QueryRow(`SELECT notes FROM softlogs WHERE id='s-dead'`).Scan(&deadNotes) != nil || deadNotes != "original" {
		t.Fatalf("UpdateAll n=%d err=%v dead=%q", n, err, deadNotes)
	}
}

func TestTypedQuery_DeleteAllSkipsSoftDeleted(t *testing.T) {
	ch, db := softLogsFixture(t, `INSERT INTO softlogs (id, user_id, notes, deleted_at) VALUES ('s-dead','alice','original','2020-01-01T00:00:00Z'),('s-live','alice','original',NULL)`)
	var deadDel string
	if n, err := NewTypedQuery[typedLog](ch).Where(entity.NewStringColumn("notes").Eq("original")).DeleteAll(ctxWithUser("alice")); err != nil || n != 1 || db.QueryRow(`SELECT deleted_at FROM softlogs WHERE id='s-dead'`).Scan(&deadDel) != nil || deadDel != "2020-01-01T00:00:00Z" {
		t.Fatalf("DeleteAll n=%d err=%v dead=%q", n, err, deadDel)
	}
}

func TestTypedQuery_UpdateAllBelongsToScopeEnforced(t *testing.T) {
	installOwnerExtractor(t)
	hs, _, db := newGraphHandlers(t, []entity.EntityConfig{
		entity.EntityConfig{Name: "parents", Table: "parents", Fields: []schema.Field{strField("id"), strField("user_id"), strField("name")}, Scope: &entity.ScopeConfig{OwnerField: "user_id"}}.WithTimestamps(false),
		entity.EntityConfig{Name: "items", Table: "items", Fields: []schema.Field{strField("id"), strField("user_id"), strField("parent_id"), {Name: "title", Type: schema.String, Min: new(10.0)}}, Scope: &entity.ScopeConfig{OwnerField: "user_id"}, Relations: []entity.Relation{{Name: "parent", Type: entity.RelManyToOne, Entity: "parents", ForeignKey: []string{"parent_id"}}}}.WithTimestamps(false),
	}, `CREATE TABLE parents (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, name TEXT)`, `CREATE TABLE items (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, parent_id TEXT, title TEXT)`)
	mustExec(t, db, `INSERT INTO parents (id, user_id, name) VALUES ('p-alice','alice','a'),('p-bob','bob','b')`)
	mustExec(t, db, `INSERT INTO items (id, user_id, parent_id, title) VALUES ('item-a1','alice','p-alice','item 1')`)
	q := NewTypedQuery[typedLog](hs["items"].WithJSONCase(CaseCamel))
	for _, bad := range []map[string]any{{"parent_id": "p-bob"}, {"parentId": "p-bob"}, {"title": "short"}} {
		mustErr(t, covErr(q.UpdateAll(ctxWithUser("alice"), bad)))
	}
	if n, err := q.UpdateAll(ctxWithUser("alice"), map[string]any{"parent_id": "p-alice"}); err != nil || n != 1 {
		t.Fatalf("own parent_id = %d, %v", n, err)
	}
}

func TestTypedQuery_UpdateAllNoSettableFields(t *testing.T) {
	ch, _ := ownerLogsFixture(t)
	q := NewTypedQuery[typedLog](ch)
	for _, m := range []map[string]any{{"unknownField": "val"}, {"id": "log-a1"}} {
		if _, err := q.UpdateAll(ctxWithUser("alice"), m); !errors.Is(err, errNoFieldsToUpdate) {
			t.Fatalf("%v: got %v", m, err)
		}
	}
}

func setupTenantScopedHandlerTQ(t *testing.T, rows ...[3]string) (*CrudHandler, *sql.DB) {
	t.Helper()
	ch, db := newTestHandler(t, entity.EntityConfig{Name: "tnotes", Table: "tnotes", Fields: []schema.Field{strField("tenant_id", true), strField("notes")}, Scope: &entity.ScopeConfig{MultiTenant: true}}.WithTimestamps(false), `CREATE TABLE tnotes (id TEXT PRIMARY KEY, tenant_id TEXT NOT NULL, notes TEXT)`)
	for _, r := range rows {
		mustExec(t, db, `INSERT INTO tnotes (id, tenant_id, notes) VALUES (?, ?, ?)`, r[0], r[1], r[2])
	}
	return ch, db
}

func TestTypedQuery_FindFailsClosedNoTenant(t *testing.T) {
	ch, _ := setupTenantScopedHandlerTQ(t, [3]string{"n1", "t1", "a"})
	mustErr(t, covErr(NewTypedQuery[typedLog](ch).Find(context.Background())))
}

func TestTypedQuery_CountFailsClosedNoTenant(t *testing.T) {
	ch, _ := setupTenantScopedHandlerTQ(t)
	mustErr(t, covErr(NewTypedQuery[typedLog](ch).Count(context.Background())))
}

func TestTypedQuery_DeleteAllFailsClosedNoTenant(t *testing.T) {
	ch, db := setupTenantScopedHandlerTQ(t, [3]string{"n1", "t1", "keep"})
	if _, err := NewTypedQuery[typedLog](ch).DeleteAll(context.Background()); err == nil || rowCount(t, db, "tnotes", "id = 'n1'") != 1 {
		t.Fatalf("DeleteAll without tenant: err=%v", err)
	}
}

func TestTypedQuery_UpdateAllFailsClosedNoTenant(t *testing.T) {
	ch, _ := setupTenantScopedHandlerTQ(t)
	mustErr(t, covErr(NewTypedQuery[typedLog](ch).UpdateAll(context.Background(), map[string]any{"notes": "x"})))
}

func TestTypedQuery_FindScopedWithTenant(t *testing.T) {
	ch, _ := setupTenantScopedHandlerTQ(t, [3]string{"n1", "t1", "mine"}, [3]string{"n2", "t2", "theirs"})
	if got, err := NewTypedQuery[typedLog](ch).Find(tenant.SetTenantID(context.Background(), "t1")); err != nil || len(got) != 1 || got[0].ID != "n1" {
		t.Fatalf("tenant Find = %+v, %v", got, err)
	}
}

func TestTypedQuery_FindCrossTenantOptIn(t *testing.T) {
	ch, _ := setupTenantScopedHandlerTQ(t, [3]string{"n1", "t1", "a"}, [3]string{"n2", "t2", "b"})
	if got, err := NewTypedQuery[typedLog](ch).Find(tenant.AllowCrossTenant(context.Background())); err != nil || len(got) != 2 {
		t.Fatalf("cross-tenant Find = %d, %v", len(got), err)
	}
}
