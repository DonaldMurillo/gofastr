package crud

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/access"
	fwdb "github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/event"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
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
