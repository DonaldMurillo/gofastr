package entityui

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	stdhtml "html"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

// Shared bulk, export, undo, and queued-job test fixtures.

func postEntityBulkRaw(x *testUI, entityName string, ctx context.Context, ct, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/"+entityName+"/_bulk", strings.NewReader(body)).WithContext(ctx)
	if ct != "" {
		req.Header.Set("Content-Type", ct)
	}
	rec := httptest.NewRecorder()
	x.ui.BulkHandler(entityName).ServeHTTP(rec, req)
	return rec
}

func postEntityBulkJSON(t *testing.T, x *testUI, entityName string, ctx context.Context, body map[string]any, checkNoStore bool) (int, map[string]any) {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	rec := postEntityBulkRaw(x, entityName, ctx, "application/json", string(raw))
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("bulk answered non-JSON (%d): %s", rec.Code, rec.Body.String())
	}
	if checkNoStore && rec.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("bulk Cache-Control = %q, want no-store", rec.Header().Get("Cache-Control"))
	}
	return rec.Code, out
}

func postBulk(t *testing.T, x *testUI, ctx context.Context, body map[string]any) (int, map[string]any) {
	t.Helper()
	return postEntityBulkJSON(t, x, "invoices", ctx, body, true)
}

func postNotesBulkJSON(t *testing.T, x *testUI, ctx context.Context, body map[string]any) (int, map[string]any) {
	t.Helper()
	return postEntityBulkJSON(t, x, "notes", ctx, body, false)
}

func postNotesBulk(t *testing.T, x *testUI, ctx context.Context, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return postNotesBulkRaw(x, ctx, string(raw))
}

func postNotesBulkRaw(x *testUI, ctx context.Context, body string) *httptest.ResponseRecorder {
	return postEntityBulkRaw(x, "notes", ctx, "application/json", body)
}

func bulkCtx(u string, policy *access.RolePolicy, roles ...string) context.Context {
	ctx := handler.SetUser(context.Background(), &testUser{id: u})
	if policy != nil {
		ctx = access.WithRoles(access.WithPolicy(ctx, policy), roles)
	}
	return ctx
}

func invoiceIDs(t *testing.T, x *testUI) []string {
	t.Helper()
	return sqltest.Column(t, x.db, `SELECT id FROM invoices ORDER BY id`)
}

func invoiceStatus(t *testing.T, x *testUI, id string) string {
	t.Helper()
	var s string
	if err := x.db.QueryRow(`SELECT status FROM invoices WHERE id = ?`, id).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

func liveNoteIDs(t *testing.T, x *testUI) []string {
	t.Helper()
	return sqltest.Column(t, x.db, `SELECT id FROM notes WHERE deleted_at IS NULL ORDER BY id`)
}

func ownedInvoices(t *testing.T, ext Extensions, opts ...testUIOption) *testUI {
	t.Helper()
	installOwnerExtractor(t)
	ents := invoiceEntities()
	inv := ents["invoices"]
	inv.Fields = append(inv.Fields, schema.Field{Name: "owner_id", Type: schema.String, Hidden: true})
	inv.Scope = &entity.ScopeConfig{OwnerField: "owner_id"}
	ents["invoices"] = inv
	rows := invoiceRows()
	rows["invoices"] = []map[string]any{
		{"id": "a1", "number": "A-1", "status": "draft", "owner_id": "u1"},
		{"id": "a2", "number": "A-2", "status": "draft", "owner_id": "u1"},
		{"id": "b1", "number": "B-1", "status": "draft", "owner_id": "u2"},
		{"id": "b2", "number": "B-2", "status": "draft", "owner_id": "u2"},
	}
	return newTestUIExt(t, ents, rows, ext, append([]testUIOption{withAPI(map[string]string{"invoices": "/api/invoices"})}, opts...)...)
}

func guardedInvoices(t *testing.T, ac entity.AccessControl, n int, ext Extensions, edit func(map[string]entity.EntityConfig, map[string][]map[string]any)) (*testUI, *memBulk, *access.RolePolicy) {
	t.Helper()
	ents := invoiceEntities()
	inv := ents["invoices"]
	inv.Exposure = &entity.ExposureConfig{Access: ac}
	ents["invoices"] = inv
	rows := invoiceRows()
	for i := range n {
		id := fmt.Sprintf("q%03d", i)
		rows["invoices"] = append(rows["invoices"], map[string]any{"id": id, "number": "Q-" + id, "status": "draft"})
	}
	if edit != nil {
		edit(ents, rows)
	}
	x := newTestHost(t, ents, rows, withAPI(map[string]string{"invoices": "/api/invoices"}))
	mb := newMemBulk()
	ext.Jobs = mb
	u, err := New(bulkTestHost{x.host, mb}, ext)
	if err != nil {
		t.Fatal(err)
	}
	x.ui = u
	policy := access.NewRolePolicy()
	for _, p := range []string{ac.Read, ac.Create, ac.Update, ac.Delete} {
		if p != "" {
			policy.Register(access.Permission(p))
		}
	}
	return x, mb, policy
}

func grant(t *testing.T, policy *access.RolePolicy, role string, perms ...access.Permission) {
	t.Helper()
	if err := policy.Grant(role, perms...); err != nil {
		t.Fatal(err)
	}
}

func lastAudit(t *testing.T, mb *memBulk) map[string]any {
	t.Helper()
	mb.mu.Lock()
	defer mb.mu.Unlock()
	if len(mb.audits) == 0 {
		t.Fatal("no bulk audit row")
	}
	return mb.audits[len(mb.audits)-1]["detail"].(map[string]any)
}

func newQueuedUI(t *testing.T, n int) (*testUI, *memBulk, *access.RolePolicy) {
	t.Helper()
	x, mb, policy := guardedInvoices(t, entity.AccessControl{Delete: "invoices:delete"}, n, Extensions{}, nil)
	grant(t, policy, "clerk", "invoices:delete")
	return x, mb, policy
}

func liveNotesUI(t *testing.T, ids ...string) *testUI {
	t.Helper()
	installOwnerExtractor(t)
	rows := make([]map[string]any, len(ids))
	for i, id := range ids {
		rows[i] = map[string]any{"id": id, "name": "note " + id, "status": "open", "deleted_at": nil}
	}
	return newTestUI(t, map[string]entity.EntityConfig{"notes": notesConfig()},
		map[string][]map[string]any{"notes": rows},
		withAPI(map[string]string{"notes": "/api/notes"}), withSingleConn())
}

func toastUndo(t *testing.T, rec *httptest.ResponseRecorder) *interactive.ToastAction {
	t.Helper()
	var toasts []ui.ToastTrigger
	if err := json.Unmarshal([]byte(rec.Header().Get("X-Gofastr-Toast")), &toasts); err != nil || len(toasts) != 1 {
		t.Fatalf("want one toast, got %q (%v)", rec.Header().Get("X-Gofastr-Toast"), err)
	}
	return toasts[0].Action
}

func deleteBody(ids ...string) map[string]any {
	return map[string]any{"action": "delete", "scope": "selected", "ids": ids, "undo": "1", "back": "/notes?sort=name"}
}

func getExport(t *testing.T, x *testUI, ctx context.Context, query string) (*httptest.ResponseRecorder, [][]string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/invoices/_export.csv?"+query, nil).WithContext(ctx)
	rec := httptest.NewRecorder()
	x.ui.ExportHandler("invoices").ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		return rec, nil
	}
	rows, err := csv.NewReader(strings.NewReader(rec.Body.String())).ReadAll()
	if err != nil {
		t.Fatalf("export is not CSV: %v\n%s", err, rec.Body.String())
	}
	return rec, rows
}

func viewInvoices(t *testing.T, def bool) *testUI {
	t.Helper()
	ents := invoiceEntities()
	inv := ents["invoices"]
	inv.Display.Views = []entity.ListView{{Key: "open", Where: `status = "open"`, Default: def}}
	ents["invoices"] = inv
	rows := invoiceRows()
	rows["invoices"] = append(rows["invoices"],
		map[string]any{"id": "o1", "number": "O-1", "status": "open"},
		map[string]any{"id": "o2", "number": "O-2", "status": "open"},
		map[string]any{"id": "p1", "number": "P-1", "status": "paid"})
	return newTestUI(t, ents, rows, withAPI(map[string]string{"invoices": "/api/invoices"}))
}

func hiddenValue(t *testing.T, page, name string) string {
	t.Helper()
	m := regexp.MustCompile(`<input name="` + name + `" type="hidden"(?: value="([^"]*)")?>`).FindStringSubmatch(page)
	if m == nil {
		t.Fatalf("no hidden %q input:\n%s", name, page)
	}
	return stdhtml.UnescapeString(m[1])
}

func exportLinkQuery(t *testing.T, page string) string {
	t.Helper()
	m := regexp.MustCompile(`href="/api/invoices/_export\.csv\?([^"]*)"`).FindStringSubmatch(page)
	if m == nil {
		t.Fatalf("no export link:\n%s", page)
	}
	return stdhtml.UnescapeString(m[1])
}

// memBulk is an in-memory BulkHost + JobRunner with lease and fencing rules.
type memBulk struct {
	mu             sync.Mutex
	jobs           map[string]BulkJob
	ids            map[string][]string
	settled        map[string]map[string]string
	enqueued       map[string]bool
	created        map[string]time.Time
	finished       map[string]time.Time
	holder         map[string]string
	until          map[string]time.Time
	queued         []BulkJob
	audits         []map[string]any
	principal      func(BulkJob) (context.Context, error)
	failPending    func(call int) bool
	pendingCalls   int
	failEnqueue    error
	panicEnqueue   bool
	failAudit      error
	onSettle       func(id string)
	claimDeadlines []bool
}

func newMemBulk() *memBulk {
	return &memBulk{
		jobs: map[string]BulkJob{}, ids: map[string][]string{}, settled: map[string]map[string]string{},
		enqueued: map[string]bool{}, created: map[string]time.Time{}, finished: map[string]time.Time{},
		holder: map[string]string{}, until: map[string]time.Time{},
	}
}

func (b *memBulk) BulkStore() BulkStore { return b }

func (b *memBulk) AuditEvent(ctx context.Context, _, op, id string, detail map[string]any) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.failAudit != nil {
		return b.failAudit
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	b.audits = append(b.audits, map[string]any{"op": op, "id": id, "detail": detail, "actor": access.UserID(ctx)})
	return nil
}

func (b *memBulk) Create(_ context.Context, job BulkJob, ids []string) (BulkJob, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, j := range b.jobs {
		if j.Key != "" && j.Key == job.Key && j.Status == BulkQueued {
			return j, nil
		}
	}
	b.jobs[job.ID], b.ids[job.ID], b.settled[job.ID], b.created[job.ID] = job, slices.Clone(ids), map[string]string{}, time.Now()
	return job, nil
}

func (b *memBulk) Enqueued(_ context.Context, id string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.enqueued[id] = true
	return nil
}

func (b *memBulk) Job(_ context.Context, id string) (BulkJob, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	j, ok := b.jobs[id]
	if !ok {
		return BulkJob{}, errors.New("no such job")
	}
	return j, nil
}

func (b *memBulk) Claim(ctx context.Context, id, runner string, now, until time.Time) (bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	_, bounded := ctx.Deadline()
	b.claimDeadlines = append(b.claimDeadlines, bounded)
	if j, ok := b.jobs[id]; !ok || j.Status != BulkQueued {
		return false, nil
	}
	if h := b.holder[id]; h != "" && h != runner && b.until[id].After(now) {
		return false, nil
	}
	b.holder[id], b.until[id] = runner, until
	return true, nil
}

func (b *memBulk) Pending(_ context.Context, id string, limit int) ([]string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.pendingCalls++
	if b.failPending != nil && b.failPending(b.pendingCalls) {
		return nil, errors.New("worker died")
	}
	var out []string
	for _, rid := range b.ids[id] {
		if _, done := b.settled[id][rid]; !done {
			out = append(out, rid)
			if len(out) == limit {
				break
			}
		}
	}
	return out, nil
}

func (b *memBulk) Settle(ctx context.Context, id, runner string, outcomes map[string]string) error {
	if b.onSettle != nil {
		b.onSettle(id)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.holder[id] != runner || b.jobs[id].Status != BulkQueued {
		return ErrBulkLeaseLost
	}
	for rid, o := range outcomes {
		if _, done := b.settled[id][rid]; !done {
			b.settled[id][rid] = o
		}
	}
	return nil
}

func (b *memBulk) Tally(_ context.Context, id string) (map[string]int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := map[string]int{}
	for _, o := range b.settled[id] {
		out[o]++
	}
	return out, nil
}

func (b *memBulk) Finish(_ context.Context, id, runner, status string, at time.Time) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	j := b.jobs[id]
	if b.holder[id] != runner || j.Status != BulkQueued {
		return ErrBulkLeaseLost
	}
	for _, o := range b.settled[id] {
		switch o {
		case BulkRowDone:
			j.Done++
		case BulkRowSkipped:
			j.Skipped++
		default:
			j.Failed++
		}
	}
	j.Status = status
	b.jobs[id], b.finished[id] = j, at
	delete(b.ids, id)
	delete(b.settled, id)
	return nil
}

func (b *memBulk) Unenqueued(_ context.Context, before time.Time) ([]BulkJob, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []BulkJob
	for _, id := range slices.Sorted(maps.Keys(b.jobs)) {
		expired := !b.until[id].IsZero() && b.until[id].Before(before)
		if j := b.jobs[id]; j.Status == BulkQueued && (!b.enqueued[id] || expired) && b.created[id].Before(before) {
			out = append(out, j)
		}
	}
	return out, nil
}

func (b *memBulk) Prune(_ context.Context, before time.Time) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := 0
	for id, j := range b.jobs {
		if j.Status != BulkQueued && b.finished[id].Before(before) {
			delete(b.jobs, id)
			n++
		}
	}
	return n, nil
}

func (b *memBulk) Enqueue(_ context.Context, job BulkJob) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.panicEnqueue {
		panic("enqueue")
	}
	if b.failEnqueue != nil {
		return b.failEnqueue
	}
	b.queued = append(b.queued, job)
	return nil
}

func (b *memBulk) Principal(_ context.Context, job BulkJob) (context.Context, error) {
	return b.principal(job)
}

type bulkTestHost struct {
	*testHost
	*memBulk
}

// Core bulk tests.

func TestDedupeIDsKeepsPaddedKeys(t *testing.T) {
	if got := dedupeIDs([]string{" x ", "x", "", "x", " x "}); !slices.Equal(got, []string{" x ", "x"}) {
		t.Fatalf("dedupeIDs = %q", got)
	}
}

func TestBulkForeignOwnerIDDropsOut(t *testing.T) {
	x := ownedInvoices(t, Extensions{})
	code, out := postBulk(t, x, bulkCtx("u1", nil), map[string]any{"_csrf": "tok", "action": "delete", "scope": "selected", "ids": []string{"a1", "b1"}})
	if code != http.StatusOK || out["done"] != float64(1) || !slices.Equal(invoiceIDs(t, x), []string{"a2", "b1", "b2"}) {
		t.Fatalf("status=%d out=%v rows=%v", code, out, invoiceIDs(t, x))
	}
}

func TestBulkSingleIDAsString(t *testing.T) {
	x := ownedInvoices(t, Extensions{})
	if code, out := postBulk(t, x, bulkCtx("u1", nil), map[string]any{"action": "delete", "scope": "selected", "ids": "a1"}); code != http.StatusOK || out["done"] != float64(1) {
		t.Fatalf("status=%d out=%v", code, out)
	}
}

func TestBulkRefusesUnknownKey(t *testing.T) {
	x := ownedInvoices(t, Extensions{})
	if code, _ := postBulk(t, x, bulkCtx("u1", nil), map[string]any{"action": "delete", "scope": "selected", "ids": "a1", "owner_id": "u2"}); code != http.StatusBadRequest || len(invoiceIDs(t, x)) != 4 {
		t.Fatalf("status=%d rows=%v", code, invoiceIDs(t, x))
	}
}

func TestBulkLockedAndStateNeverSettable(t *testing.T) {
	ents := invoiceEntities()
	inv := ents["invoices"]
	inv.Fields = append(inv.Fields, schema.Field{Name: "priority", Type: schema.Enum, Values: []string{"low", "high"}}, schema.Field{Name: "tier", Type: schema.Enum, Values: []string{"a", "b"}})
	inv.Display.Fields["tier"] = entity.FieldDisplay{Locked: true}
	ents["invoices"] = inv
	x := newTestUI(t, ents, invoiceRows(), withAPI(map[string]string{"invoices": "/api/invoices"}))
	for _, key := range []string{"set:status:paid", "set:tier:b", "set:number:X"} {
		if code, out := postBulk(t, x, bulkCtx("u1", nil), map[string]any{"action": key, "scope": "selected", "ids": "inv-1"}); code != http.StatusForbidden {
			t.Errorf("%s: status %d (%v), want 403", key, code, out)
		}
	}
	if invoiceStatus(t, x, "inv-1") != "draft" {
		t.Fatal("status mutated after refused sets")
	}
	if code, out := postBulk(t, x, bulkCtx("u1", nil), map[string]any{"action": "set:priority:high", "scope": "selected", "ids": "inv-1"}); code != http.StatusOK || out["done"] != float64(1) {
		t.Fatalf("set:priority:high = %d %v", code, out)
	}
}

func TestBulkMoveSkipsWrongState(t *testing.T) {
	rows := invoiceRows()
	rows["invoices"] = append(rows["invoices"], map[string]any{"id": "inv-2", "number": "INV-2", "status": "paid", "customer_id": "cus-1"})
	x := newTestUI(t, invoiceEntities(), rows, withAPI(map[string]string{"invoices": "/api/invoices"}))
	code, out := postBulk(t, x, bulkCtx("u1", nil), map[string]any{"action": "move:send", "scope": "selected", "ids": []string{"inv-1", "inv-2"}})
	if code != http.StatusOK || out["done"] != float64(1) || out["skipped"] != float64(1) || out["failed"] != float64(0) || invoiceStatus(t, x, "inv-1") != "open" || invoiceStatus(t, x, "inv-2") != "paid" {
		t.Fatalf("move = %d %v statuses=(%s,%s)", code, out, invoiceStatus(t, x, "inv-1"), invoiceStatus(t, x, "inv-2"))
	}
}

func TestBulkMoveNeedsMovePermission(t *testing.T) {
	x, _, policy := guardedInvoices(t, entity.AccessControl{Update: "invoices:update"}, 0, Extensions{}, func(ents map[string]entity.EntityConfig, _ map[string][]map[string]any) {
		ents["invoices"].States.Transitions[0].Permission = "invoices:send"
	})
	policy.Register("invoices:send")
	grant(t, policy, "editor", "invoices:update")
	grant(t, policy, "sender", "invoices:update", access.Permission("invoices:send"))
	if page := listHTML(t, x.ui.List("invoices").Bulk(), pageCtx("/invoices", policy, "u1", "editor")); strings.Contains(page, `value="move:send"`) {
		t.Errorf("bar offered unauthorized move:\n%s", page)
	}
	if code, out := postBulk(t, x, bulkCtx("u1", policy, "editor"), map[string]any{"action": "move:send", "scope": "selected", "ids": "inv-1"}); code != http.StatusForbidden {
		t.Fatalf("status %d: %v, want 403", code, out)
	}
	if page := listHTML(t, x.ui.List("invoices").Bulk(), pageCtx("/invoices", policy, "u1", "sender")); !strings.Contains(page, `value="move:send"`) {
		t.Errorf("bar hid authorized move:\n%s", page)
	}
}

func TestBulkActionPermissionExact(t *testing.T) {
	var ran []string
	ext := Extensions{Entities: map[string]Extension{"invoices": {Actions: []Action{{
		Key: "remind", Permission: "invoices:remind", Bulk: true,
		Run: func(_ context.Context, ac ActionContext) error { ran = append(ran, ac.IDs...); return nil },
	}}}}}
	policy := access.NewRolePolicy()
	grant(t, policy, "root", access.Wildcard)
	grant(t, policy, "clerk", "invoices:remind")
	x := newTestUIExt(t, invoiceEntities(), invoiceRows(), ext, withAPI(map[string]string{"invoices": "/api/invoices"}))
	if code, out := postBulk(t, x, bulkCtx("u1", policy, "root"), map[string]any{"action": "run:remind", "scope": "selected", "ids": "inv-1"}); code != http.StatusForbidden || len(ran) != 0 {
		t.Fatalf("Wildcard = %d %v ran=%v", code, out, ran)
	}
	if code, out := postBulk(t, x, bulkCtx("u1", policy, "clerk"), map[string]any{"action": "run:remind", "scope": "selected", "ids": "inv-1"}); code != http.StatusOK || out["done"] != float64(1) || !slices.Equal(ran, []string{"inv-1"}) {
		t.Fatalf("named grant = %d %v ran=%v", code, out, ran)
	}
}

func TestBulkRunSeesOnlyReadableIDs(t *testing.T) {
	var ran []string
	ext := Extensions{Entities: map[string]Extension{"invoices": {Actions: []Action{{
		Key: "remind", Bulk: true, Run: func(_ context.Context, ac ActionContext) error { ran = append(ran, ac.IDs...); return nil },
	}}}}}
	x := ownedInvoices(t, ext)
	if code, out := postBulk(t, x, bulkCtx("u1", nil), map[string]any{"action": "run:remind", "scope": "selected", "ids": []string{"a1", "b1", "b2"}}); code != http.StatusOK || !slices.Equal(ran, []string{"a1"}) {
		t.Fatalf("status=%d out=%v ran=%v", code, out, ran)
	}
}

func TestBulkActionPanicContained(t *testing.T) {
	ext := Extensions{Entities: map[string]Extension{"invoices": {Actions: []Action{{
		Key: "boom", Bulk: true, Run: func(context.Context, ActionContext) error { panic("secret row text") },
	}}}}}
	x := newTestUIExt(t, invoiceEntities(), invoiceRows(), ext, withAPI(map[string]string{"invoices": "/api/invoices"}))
	if code, out := postBulk(t, x, bulkCtx("u1", nil), map[string]any{"action": "run:boom", "scope": "selected", "ids": "inv-1"}); code != http.StatusOK || out["failed"] != float64(1) {
		t.Fatalf("status=%d out=%v", code, out)
	}
}

func TestSweepBulkActionPanicLogsTypeOnly(t *testing.T) {
	buf := captureLogs(t, slog.LevelDebug)
	ext := Extensions{Entities: map[string]Extension{"invoices": {Actions: []Action{{
		Key: "boom", Bulk: true, Run: func(context.Context, ActionContext) error { panic("secret row text") },
	}}}}}
	x := newTestUIExt(t, invoiceEntities(), invoiceRows(), ext, withAPI(map[string]string{"invoices": "/api/invoices"}))
	if code, out := postBulk(t, x, bulkCtx("u1", nil), map[string]any{"action": "run:boom", "scope": "selected", "ids": "inv-1"}); code != http.StatusOK {
		t.Fatalf("status=%d out=%v", code, out)
	}
	if strings.Contains(buf.String(), "secret row text") || !strings.Contains(buf.String(), "action panicked") {
		t.Fatalf("unexpected panic log: %s", buf.String())
	}
}

func TestBulkOverCapRefusedWithoutJobs(t *testing.T) {
	rows := invoiceRows()
	ids := make([]string, 0, InRequestCap+1)
	for i := range InRequestCap + 1 {
		id := fmt.Sprintf("n%03d", i)
		ids = append(ids, id)
		rows["invoices"] = append(rows["invoices"], map[string]any{"id": id, "number": "N-" + id, "status": "draft"})
	}
	x := newTestUI(t, invoiceEntities(), rows, withAPI(map[string]string{"invoices": "/api/invoices"}))
	code, out := postBulk(t, x, bulkCtx("u1", nil), map[string]any{"action": "delete", "scope": "selected", "ids": ids})
	if code != http.StatusUnprocessableEntity || !strings.Contains(fmt.Sprint(out["error"]), "100") || len(invoiceIDs(t, x)) != InRequestCap+2 {
		t.Fatalf("status=%d out=%v left=%d", code, out, len(invoiceIDs(t, x)))
	}
}

func TestBulkEveryMatchFollowsQuery(t *testing.T) {
	rows := invoiceRows()
	rows["invoices"] = append(rows["invoices"], map[string]any{"id": "inv-2", "number": "INV-2", "status": "paid"})
	x := newTestUI(t, invoiceEntities(), rows, withAPI(map[string]string{"invoices": "/api/invoices"}))
	if code, out := postBulk(t, x, bulkCtx("u1", nil), map[string]any{"action": "delete", "scope": "every", "query": `filter=status+%3D+%22draft%22`, "match": matchDigest([]string{"inv-1"})}); code != http.StatusOK || !slices.Equal(invoiceIDs(t, x), []string{"inv-2"}) {
		t.Fatalf("status=%d out=%v rows=%v", code, out, invoiceIDs(t, x))
	}
}

func TestBulkEveryMatchBadFilterRefused(t *testing.T) {
	x := newTestUI(t, invoiceEntities(), invoiceRows(), withAPI(map[string]string{"invoices": "/api/invoices"}))
	if code, _ := postBulk(t, x, bulkCtx("u1", nil), map[string]any{"action": "delete", "scope": "every", "query": `filter=token+%3D+%22x%22`, "match": "x"}); code != http.StatusUnprocessableEntity || len(invoiceIDs(t, x)) != 1 {
		t.Fatalf("status=%d rows=%v", code, invoiceIDs(t, x))
	}
}

func TestBulkNoBulkIsNotFound(t *testing.T) {
	ents := invoiceEntities()
	inv := ents["invoices"]
	inv.Display.NoBulk = true
	ents["invoices"] = inv
	x := newTestUI(t, ents, invoiceRows(), withAPI(map[string]string{"invoices": "/api/invoices"}))
	if code, _ := postBulk(t, x, bulkCtx("u1", nil), map[string]any{"action": "delete", "scope": "selected", "ids": "inv-1"}); code != http.StatusNotFound {
		t.Fatalf("status %d, want 404", code)
	}
}

func TestBulkQueuedRunsUnderCreator(t *testing.T) {
	x, mb, policy := newQueuedUI(t, 150)
	mb.principal = func(job BulkJob) (context.Context, error) {
		if job.Creator != "u1" {
			return nil, errors.New("wrong creator")
		}
		return bulkCtx("u1", policy, "clerk"), nil
	}
	if code, out := postBulk(t, x, bulkCtx("u1", policy, "clerk"), map[string]any{"action": "delete", "scope": "every", "match": matchDigest(invoiceIDs(t, x))}); code != http.StatusAccepted || len(invoiceIDs(t, x)) != 151 || len(mb.queued) != 1 || mb.queued[0].Count != 151 {
		t.Fatalf("queue = %d %v rows=%d queued=%+v", code, out, len(invoiceIDs(t, x)), mb.queued)
	}
	if err := x.ui.RunBulkJob(context.Background(), mb.queued[0].ID); err != nil || len(invoiceIDs(t, x)) != 0 {
		t.Fatalf("RunBulkJob err=%v rows=%d", err, len(invoiceIDs(t, x)))
	}
	if j, _ := mb.Job(context.Background(), mb.queued[0].ID); j.Status != BulkDone {
		t.Fatalf("status %q, want done", j.Status)
	}
}

func TestBulkQueuedStopsWhenRoleRevoked(t *testing.T) {
	x, mb, policy := newQueuedUI(t, 150)
	calls := 0
	mb.principal = func(BulkJob) (context.Context, error) {
		calls++
		if calls == 1 {
			return bulkCtx("u1", policy, "clerk"), nil
		}
		return bulkCtx("u1", policy), nil
	}
	if code, out := postBulk(t, x, bulkCtx("u1", policy, "clerk"), map[string]any{"action": "delete", "scope": "every", "match": matchDigest(invoiceIDs(t, x))}); code != http.StatusAccepted {
		t.Fatalf("status=%d out=%v", code, out)
	}
	for range 2 {
		if err := x.ui.RunBulkJob(context.Background(), mb.queued[0].ID); err != nil {
			t.Fatal(err)
		}
		if got := len(invoiceIDs(t, x)); got != 151-InRequestCap {
			t.Fatalf("%d rows left, want %d", got, 151-InRequestCap)
		}
	}
	if j, _ := mb.Job(context.Background(), mb.queued[0].ID); j.Status != BulkStopped {
		t.Fatalf("status %q, want stopped", j.Status)
	}
}

func TestBulkQueuedStopsWithoutPrincipal(t *testing.T) {
	x, mb, policy := newQueuedUI(t, 150)
	mb.principal = func(BulkJob) (context.Context, error) { return nil, errors.New("user deleted") }
	if code, out := postBulk(t, x, bulkCtx("u1", policy, "clerk"), map[string]any{"action": "delete", "scope": "every", "match": matchDigest(invoiceIDs(t, x))}); code != http.StatusAccepted {
		t.Fatalf("status=%d out=%v", code, out)
	}
	if err := x.ui.RunBulkJob(context.Background(), mb.queued[0].ID); err != nil || len(invoiceIDs(t, x)) != 151 {
		t.Fatalf("err=%v rows=%d", err, len(invoiceIDs(t, x)))
	}
}

func TestNewRefusesJobsWithoutBulkHost(t *testing.T) {
	if _, err := New(newTestHost(t, invoiceEntities(), invoiceRows()).host, Extensions{Jobs: newMemBulk()}); err == nil {
		t.Fatal("New accepted Jobs without BulkHost")
	}
}

func TestBulkDeciderDeniesOneRecord(t *testing.T) {
	ents := invoiceEntities()
	inv := ents["invoices"]
	inv.Exposure = &entity.ExposureConfig{Access: entity.AccessControl{Delete: "invoices:delete", Update: "invoices:update"}}
	ents["invoices"] = inv
	rows := invoiceRows()
	for _, id := range []string{"inv-2", "inv-3", "inv-4"} {
		rows["invoices"] = append(rows["invoices"], map[string]any{"id": id, "number": strings.ToUpper(id), "status": "draft"})
	}
	x := newTestUI(t, ents, rows, withAPI(map[string]string{"invoices": "/api/invoices"}))
	policy := access.NewRolePolicy()
	policy.Register("invoices:delete", "invoices:update")
	grant(t, policy, "clerk", "invoices:delete", "invoices:update")
	deny := func(_ context.Context, _ []string, _ access.Permission, r access.Ref) access.Decision {
		if r.ID == "inv-1" || r.ID == "inv-3" {
			return access.DecisionDeny
		}
		return access.DecisionAbstain
	}
	ctx := access.WithDecider(bulkCtx("u1", policy, "clerk"), deny)
	for _, c := range []struct{ action, a, b string }{{"move:send", "inv-3", "inv-4"}, {"delete", "inv-1", "inv-2"}} {
		if code, out := postBulk(t, x, ctx, map[string]any{"action": c.action, "scope": "selected", "ids": []string{c.a, c.b}}); code != http.StatusOK || out["done"] != float64(1) || out["skipped"] != float64(1) {
			t.Fatalf("%s: %d %v", c.action, code, out)
		}
	}
	if !slices.Equal(invoiceIDs(t, x), []string{"inv-1", "inv-3", "inv-4"}) || invoiceStatus(t, x, "inv-3") != "draft" || invoiceStatus(t, x, "inv-4") != "open" {
		t.Fatalf("rows=%v statuses=(%s,%s)", invoiceIDs(t, x), invoiceStatus(t, x, "inv-3"), invoiceStatus(t, x, "inv-4"))
	}
}

// Bulk guards & view integration tests.

func TestBulkResumedRunTalliesAll(t *testing.T) {
	x, mb, policy := guardedInvoices(t, entity.AccessControl{Delete: "invoices:delete"}, 150, Extensions{}, nil)
	grant(t, policy, "clerk", "invoices:delete")
	mb.principal = func(BulkJob) (context.Context, error) { return bulkCtx("u1", policy, "clerk"), nil }
	if code, out := postBulk(t, x, bulkCtx("u1", policy, "clerk"), map[string]any{"action": "delete", "scope": "every", "match": matchDigest(invoiceIDs(t, x))}); code != http.StatusAccepted {
		t.Fatalf("status=%d out=%v", code, out)
	}
	mb.failPending = func(call int) bool { return call == 2 }
	if err := x.ui.RunBulkJob(context.Background(), mb.queued[0].ID); err == nil {
		t.Fatal("dying worker returned nil")
	}
	mb.failPending = nil
	if err := x.ui.RunBulkJob(context.Background(), mb.queued[0].ID); err != nil {
		t.Fatal(err)
	}
	if d := lastAudit(t, mb); d["done"] != 151 || d["status"] != BulkDone {
		t.Fatalf("summary = %v", d)
	}
}

func TestBulkRefusesWriterWithoutRead(t *testing.T) {
	x, _, policy := guardedInvoices(t, entity.AccessControl{Read: "invoices:read", Update: "invoices:update", Delete: "invoices:delete"}, 0, Extensions{}, nil)
	grant(t, policy, "writer", "invoices:update", "invoices:delete")
	ctx := bulkCtx("u1", policy, "writer")
	if code, out := postBulk(t, x, ctx, map[string]any{"action": "delete", "scope": "selected", "ids": "inv-1"}); code != http.StatusForbidden {
		t.Fatalf("bulk = %d %v, want 403", code, out)
	}
	if rec, _ := getExport(t, x, ctx, ""); rec.Code != http.StatusForbidden || len(invoiceIDs(t, x)) != 1 {
		t.Fatalf("export=%d rows=%v", rec.Code, invoiceIDs(t, x))
	}
}

func TestBulkJobStopsWhenReadRevoked(t *testing.T) {
	x, mb, policy := guardedInvoices(t, entity.AccessControl{Read: "invoices:read", Delete: "invoices:delete"}, 150, Extensions{}, nil)
	grant(t, policy, "clerk", "invoices:read", "invoices:delete")
	grant(t, policy, "deleter", "invoices:delete")
	mb.principal = func(BulkJob) (context.Context, error) { return bulkCtx("u1", policy, "deleter"), nil }
	if code, out := postBulk(t, x, bulkCtx("u1", policy, "clerk"), map[string]any{"action": "delete", "scope": "every", "match": matchDigest(invoiceIDs(t, x))}); code != http.StatusAccepted {
		t.Fatalf("status=%d out=%v", code, out)
	}
	if err := x.ui.RunBulkJob(context.Background(), mb.queued[0].ID); err != nil || len(invoiceIDs(t, x)) != 151 {
		t.Fatalf("err=%v rows=%d", err, len(invoiceIDs(t, x)))
	}
	if j, _ := mb.Job(context.Background(), mb.queued[0].ID); j.Status != BulkStopped {
		t.Fatalf("status %q, want stopped", j.Status)
	}
}

func TestBulkJobRereadsEachChunk(t *testing.T) {
	installOwnerExtractor(t)
	var mu sync.Mutex
	var ran []string
	ext := Extensions{Entities: map[string]Extension{"invoices": {Actions: []Action{{
		Key: "remind", Bulk: true,
		Run: func(_ context.Context, ac ActionContext) error {
			mu.Lock()
			ran = append(ran, ac.IDs...)
			mu.Unlock()
			return nil
		},
	}}}}}
	x, mb, _ := guardedInvoices(t, entity.AccessControl{}, 150, ext, func(ents map[string]entity.EntityConfig, rows map[string][]map[string]any) {
		inv := ents["invoices"]
		inv.Fields = append(inv.Fields, schema.Field{Name: "owner_id", Type: schema.String, Hidden: true})
		inv.Scope = &entity.ScopeConfig{OwnerField: "owner_id"}
		ents["invoices"] = inv
		for _, r := range rows["invoices"] {
			r["owner_id"] = "u1"
		}
	})
	mb.principal = func(BulkJob) (context.Context, error) { return bulkCtx("u1", nil), nil }
	if code, out := postBulk(t, x, bulkCtx("u1", nil), map[string]any{"action": "run:remind", "scope": "every", "match": matchDigest(invoiceIDs(t, x))}); code != http.StatusAccepted {
		t.Fatalf("status=%d out=%v", code, out)
	}
	if _, err := x.db.Exec(`UPDATE invoices SET owner_id = 'u2' WHERE id IN ('q000', 'q149')`); err != nil {
		t.Fatal(err)
	}
	if err := x.ui.RunBulkJob(context.Background(), mb.queued[0].ID); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(ran, "q000") || slices.Contains(ran, "q149") || len(ran) != 149 {
		t.Fatalf("SECURITY: ran len=%d contains moved rows", len(ran))
	}
}

func TestBulkSetAndMoveNeedUpdate(t *testing.T) {
	x, _, policy := guardedInvoices(t, entity.AccessControl{Update: "invoices:update", Delete: "invoices:delete"}, 0, Extensions{}, func(ents map[string]entity.EntityConfig, _ map[string][]map[string]any) {
		inv := ents["invoices"]
		inv.Fields = append(inv.Fields, schema.Field{Name: "priority", Type: schema.Enum, Values: []string{"low", "high"}})
		ents["invoices"] = inv
	})
	grant(t, policy, "deleter", "invoices:delete")
	for _, action := range []string{"set:priority:high", "move:send"} {
		if code, out := postBulk(t, x, bulkCtx("u1", policy, "deleter"), map[string]any{"action": action, "scope": "selected", "ids": "inv-1"}); code != http.StatusForbidden {
			t.Errorf("%s: status %d %v, want 403", action, code, out)
		}
	}
	if invoiceStatus(t, x, "inv-1") != "draft" {
		t.Fatal("status mutated")
	}
}

func TestBulkQueueRefusesAnonymousCreator(t *testing.T) {
	x, mb, policy := guardedInvoices(t, entity.AccessControl{Delete: "invoices:delete"}, 150, Extensions{}, nil)
	grant(t, policy, "clerk", "invoices:delete")
	if code, out := postBulk(t, x, bulkCtx("", policy, "clerk"), map[string]any{"action": "delete", "scope": "every", "match": matchDigest(invoiceIDs(t, x))}); code != http.StatusUnprocessableEntity || !strings.Contains(fmt.Sprint(out["error"]), "Sign in") || len(mb.queued) != 0 {
		t.Fatalf("status=%d out=%v queued=%d", code, out, len(mb.queued))
	}
}

func TestCreateScreenNeedsRead(t *testing.T) {
	x, _, policy := guardedInvoices(t, entity.AccessControl{Read: "invoices:read", Create: "invoices:create"}, 0, Extensions{}, nil)
	grant(t, policy, "maker", "invoices:create")
	ctx := bulkCtx("u1", policy, "maker")
	body := string(x.ui.Create("invoices").Base("/rec/invoices").RenderCtx(app.WithRequest(ctx, httptest.NewRequest(http.MethodGet, "/rec/invoices/create", nil))))
	if strings.Contains(body, "<form") || !strings.Contains(body, AccessDeniedTitle.English()) {
		t.Fatalf("create form drawn without read:\n%s", body)
	}
}

func TestBulkEveryMatchKeepsBuilderView(t *testing.T) {
	x := viewInvoices(t, false)
	page := listHTML(t, x.ui.List("invoices").View("open").PageSize(1).Bulk().Delete(), x.userCtx("/invoices", "", "u1"))
	if code, out := postBulk(t, x, bulkCtx("u1", nil), map[string]any{"action": "delete", "scope": "every", "query": hiddenValue(t, page, "query"), "match": hiddenValue(t, page, "match")}); code != http.StatusOK || !slices.Equal(invoiceIDs(t, x), []string{"inv-1", "p1"}) {
		t.Fatalf("status=%d out=%v rows=%v", code, out, invoiceIDs(t, x))
	}
}

func TestKeyedEveryMatchKeepsView(t *testing.T) {
	x := viewInvoices(t, false)
	page := listHTML(t, x.ui.List("invoices").Key("inv").View("open").PageSize(1).Bulk().Delete(), x.userCtx("/invoices", "", "u1"))
	if code, out := postBulk(t, x, bulkCtx("u1", nil), map[string]any{"action": "delete", "scope": "every", "key": hiddenValue(t, page, "key"), "query": hiddenValue(t, page, "query"), "match": hiddenValue(t, page, "match")}); code != http.StatusOK || !slices.Equal(invoiceIDs(t, x), []string{"inv-1", "p1"}) {
		t.Fatalf("status=%d out=%v rows=%v", code, out, invoiceIDs(t, x))
	}
}

func TestKeyedExportKeepsView(t *testing.T) {
	x := viewInvoices(t, false)
	page := listHTML(t, x.ui.List("invoices").Key("inv").View("open").Bulk(), x.userCtx("/invoices", "", "u1"))
	if rec, rows := getExport(t, x, bulkCtx("u1", nil), exportLinkQuery(t, page)); rec.Code != http.StatusOK || len(rows) != 3 {
		t.Fatalf("export = %d rows=%d", rec.Code, len(rows))
	}
}

func TestBulkEveryMatchStaleRefused(t *testing.T) {
	x := viewInvoices(t, false)
	if code, out := postBulk(t, x, bulkCtx("u1", nil), map[string]any{"action": "delete", "scope": "every", "query": "view=open", "match": "stale"}); code != http.StatusConflict {
		t.Fatalf("stale = %d %v, want 409", code, out)
	}
	if code, _ := postBulk(t, x, bulkCtx("u1", nil), map[string]any{"action": "delete", "scope": "every", "query": "view=open"}); code != http.StatusUnprocessableEntity || len(invoiceIDs(t, x)) != 4 {
		t.Fatalf("no match = %d rows=%v", code, invoiceIDs(t, x))
	}
}

func TestExportKeepsBuilderView(t *testing.T) {
	x := viewInvoices(t, false)
	page := listHTML(t, x.ui.List("invoices").View("open").Bulk(), x.userCtx("/invoices", "", "u1"))
	if rec, rows := getExport(t, x, bulkCtx("u1", nil), exportLinkQuery(t, page)); rec.Code != http.StatusOK || len(rows) != 3 {
		t.Fatalf("export = %d rows=%d", rec.Code, len(rows))
	}
}

func TestExportHiddenOnPinnedList(t *testing.T) {
	x := viewInvoices(t, false)
	if page := listHTML(t, x.ui.List("invoices").Where("status", "open").Bulk(), x.userCtx("/invoices", "", "u1")); strings.Contains(page, "_export.csv") {
		t.Fatalf("pinned list drew export:\n%s", page)
	}
}

func TestAllTabReachableWithDefaultView(t *testing.T) {
	x := viewInvoices(t, true)
	if page := listHTML(t, x.ui.List("invoices"), x.userCtx("/invoices", "", "u1")); !strings.Contains(page, `href="/invoices?view=all"`) {
		t.Fatalf("All tab missing view=all:\n%s", page)
	}
	if all := listHTML(t, x.ui.List("invoices"), x.userCtx("/invoices", "?view=all", "u1")); !strings.Contains(all, "P-1") {
		t.Fatalf("?view=all hid P-1:\n%s", all)
	}
}

func TestBulkRefusesNonJSONBody(t *testing.T) {
	x := ownedInvoices(t, Extensions{})
	for _, ct := range []string{"text/plain", "application/x-www-form-urlencoded", ""} {
		if rec := postEntityBulkRaw(x, "invoices", bulkCtx("u1", nil), ct, `{"action":"delete","scope":"selected","ids":"a1"}`); rec.Code != http.StatusUnsupportedMediaType {
			t.Errorf("ct=%q: status %d, want 415", ct, rec.Code)
		}
	}
	if len(invoiceIDs(t, x)) != 4 {
		t.Fatal("non-JSON body deleted rows")
	}
}

func TestCreatePrefillNeedsPrefix(t *testing.T) {
	x := newInvoiceUI(t)
	body := string(x.ui.Create("invoices").Base("/rec/invoices").RenderCtx(x.userCtx("/rec/invoices/create", "?"+url.Values{"customer_id": {"cus-1"}}.Encode(), "u1")))
	if strings.Contains(body, `selected="" value="cus-1"`) {
		t.Fatalf("bare param prefilled form:\n%s", body)
	}
}

// Bulk Undo / Restore tests.

func TestBulkDeleteUndoRestores(t *testing.T) {
	x := liveNotesUI(t, "a", "b", "c")
	ctx := bulkCtx("u1", nil)
	rec := postNotesBulk(t, x, ctx, deleteBody("a", "b"))
	if rec.Code != http.StatusOK || !slices.Equal(liveNoteIDs(t, x), []string{"c"}) || !strings.Contains(rec.Header().Get("X-Gofastr-Toast"), `"title":"2 notes deleted"`) {
		t.Fatalf("delete = %d toast=%s live=%v", rec.Code, rec.Header().Get("X-Gofastr-Toast"), liveNoteIDs(t, x))
	}
	undo := toastUndo(t, rec)
	if undo == nil || undo.Label != "Undo" || undo.Attrs["data-cui-rpc"] != "/api/notes/_bulk" || undo.Attrs["data-cui-rpc-method"] != "POST" || undo.Attrs["data-cui-rpc-navigate"] != "/notes?sort=name" {
		t.Fatalf("Undo = %+v", undo)
	}
	var body struct {
		Action, Scope string
		IDs           []string
	}
	if err := json.Unmarshal([]byte(undo.Attrs["data-cui-rpc-body"]), &body); err != nil || body.Action != "restore" || body.Scope != "deleted" || !slices.Equal(body.IDs, []string{"a", "b"}) {
		t.Fatalf("Undo body = %+v (%v)", body, err)
	}
	rec = postNotesBulkRaw(x, ctx, undo.Attrs["data-cui-rpc-body"])
	if rec.Code != http.StatusOK || !strings.Contains(rec.Header().Get("X-Gofastr-Toast"), `"2 notes restored"`) || strings.Contains(rec.Header().Get("X-Gofastr-Toast"), `"action"`) || !slices.Equal(liveNoteIDs(t, x), []string{"a", "b", "c"}) {
		t.Fatalf("restore = %d toast=%s live=%v", rec.Code, rec.Header().Get("X-Gofastr-Toast"), liveNoteIDs(t, x))
	}
}

func TestBulkUndoOnlyWhenAsked(t *testing.T) {
	ctx := bulkCtx("u1", nil)
	for name, tune := range map[string]func(map[string]any){
		"not asked":    func(b map[string]any) { delete(b, "undo") },
		"no back":      func(b map[string]any) { delete(b, "back") },
		"offsite back": func(b map[string]any) { b["back"] = "//evil.example/notes" },
	} {
		x := liveNotesUI(t, "a")
		body := deleteBody("a")
		tune(body)
		rec := postNotesBulk(t, x, ctx, body)
		if rec.Code != http.StatusOK || toastUndo(t, rec) != nil {
			t.Errorf("%s: code=%d toast=%s", name, rec.Code, rec.Header().Get("X-Gofastr-Toast"))
		}
	}
	x := ownedInvoices(t, Extensions{})
	raw, _ := json.Marshal(map[string]any{"action": "delete", "scope": "selected", "ids": invoiceIDs(t, x)[:1], "undo": "1", "back": "/invoices"})
	if rec := postEntityBulkRaw(x, "invoices", bulkCtx("u1", nil), "application/json", string(raw)); strings.Contains(rec.Header().Get("X-Gofastr-Toast"), `"action"`) {
		t.Errorf("hard delete offered Undo: %s", rec.Header().Get("X-Gofastr-Toast"))
	}
}

func TestBulkUndoOverBudgetDropped(t *testing.T) {
	ids := make([]string, 60)
	for i := range ids {
		ids[i] = fmt.Sprintf("note-%036d", i)
	}
	x := liveNotesUI(t, ids...)
	rec := postNotesBulk(t, x, bulkCtx("u1", nil), deleteBody(ids...))
	if rec.Code != http.StatusOK || toastUndo(t, rec) != nil || len(rec.Header().Get("X-Gofastr-Toast")) > undoActionBudget {
		t.Fatalf("over-budget toast: code=%d len=%d", rec.Code, len(rec.Header().Get("X-Gofastr-Toast")))
	}
}

func TestBulkUndoNeedsUpdate(t *testing.T) {
	x, policy := ownerNotesUI(t)
	if _, err := x.db.Exec(`UPDATE notes SET deleted_at = NULL`); err != nil {
		t.Fatal(err)
	}
	grant(t, policy, "deleter", "notes:delete")
	rec := postNotesBulk(t, x, bulkCtx("u1", policy, "deleter"), deleteBody("u1-dead"))
	if rec.Code != http.StatusOK || toastUndo(t, rec) != nil {
		t.Fatalf("caller without update got Undo: code=%d toast=%s", rec.Code, rec.Header().Get("X-Gofastr-Toast"))
	}
}

func TestBulkUndoNamesDeletedRowsOnly(t *testing.T) {
	x, policy := ownerNotesUI(t)
	if _, err := x.db.Exec(`UPDATE notes SET deleted_at = NULL, user_id = 'u1'`); err != nil {
		t.Fatal(err)
	}
	deny := func(_ context.Context, _ []string, p access.Permission, r access.Ref) access.Decision {
		if r.ID == "u2-dead" && p == "notes:delete" {
			return access.DecisionDeny
		}
		return access.DecisionAbstain
	}
	rec := postNotesBulk(t, x, access.WithDecider(bulkCtx("u1", policy, "editor"), deny), deleteBody("u1-dead", "u2-dead"))
	if rec.Code != http.StatusOK || !slices.Equal(liveNoteIDs(t, x), []string{"u2-dead"}) || !strings.Contains(rec.Header().Get("X-Gofastr-Toast"), "1 done, 1 skipped, 0 failed") {
		t.Fatalf("code=%d live=%v toast=%s", rec.Code, liveNoteIDs(t, x), rec.Header().Get("X-Gofastr-Toast"))
	}
	undo := toastUndo(t, rec)
	var body struct{ IDs []string }
	if undo == nil || json.Unmarshal([]byte(undo.Attrs["data-cui-rpc-body"]), &body) != nil || !slices.Equal(body.IDs, []string{"u1-dead"}) {
		t.Fatalf("Undo = %+v ids=%v", undo, body.IDs)
	}
}

func TestBulkRestoreScopedToCaller(t *testing.T) {
	x, policy := ownerNotesUI(t)
	rec := postNotesBulk(t, x, bulkCtx("u2", policy, "editor"), map[string]any{"action": "restore", "scope": "deleted", "ids": []string{"u1-dead", "u2-dead"}})
	if rec.Code != http.StatusOK || !slices.Equal(liveNoteIDs(t, x), []string{"u2-dead"}) {
		t.Fatalf("SECURITY: u2 restore code=%d live=%v", rec.Code, liveNoteIDs(t, x))
	}
	x, policy = ownerNotesUI(t)
	grant(t, policy, "deleter", "notes:delete")
	rec = postNotesBulk(t, x, bulkCtx("u1", policy, "deleter"), map[string]any{"action": "restore", "scope": "deleted", "ids": []string{"u1-dead"}})
	if len(liveNoteIDs(t, x)) != 0 {
		t.Fatalf("SECURITY: deleter restored %v (%d)", liveNoteIDs(t, x), rec.Code)
	}
}

func TestSweepBulkRefusedRestoreIsSkipped(t *testing.T) {
	x, policy := ownerNotesUI(t)
	grant(t, policy, "deleter", "notes:delete")
	if code, out := postNotesBulkJSON(t, x, bulkCtx("u1", policy, "deleter"), map[string]any{"action": "restore", "scope": "deleted", "ids": []string{"u1-dead"}}); code != http.StatusOK || out["skipped"] != float64(1) || out["failed"] != float64(0) {
		t.Fatalf("restore = %d %v", code, out)
	}
}

func TestBulkRestoreScopeBounds(t *testing.T) {
	x := deletedUI(t)
	installOwnerExtractor(t)
	ctx := bulkCtx("u1", nil)
	for name, body := range map[string]map[string]any{
		"restore on live": {"action": "restore", "scope": "selected", "ids": []string{"n1"}},
		"delete on trash": {"action": "delete", "scope": "deleted", "ids": []string{"n2"}},
	} {
		if rec := postNotesBulk(t, x, ctx, body); rec.Code != http.StatusForbidden {
			t.Errorf("%s = %d, want 403", name, rec.Code)
		}
	}
	over := make([]string, InRequestCap+1)
	for i := range over {
		over[i] = fmt.Sprintf("gone-%d", i)
	}
	over[0] = "n2"
	if rec := postNotesBulk(t, x, ctx, map[string]any{"action": "restore", "scope": "deleted", "ids": over}); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), fmt.Sprintf("at most %d", InRequestCap)) || !slices.Equal(liveNoteIDs(t, x), []string{"n1"}) {
		t.Fatalf("over-cap restore = %d %s live=%v", rec.Code, rec.Body.String(), liveNoteIDs(t, x))
	}
	orders := newTestUI(t, map[string]entity.EntityConfig{"orders": ordersConfig()}, map[string][]map[string]any{"orders": ordersRows()}, withAPI(map[string]string{"orders": "/api/orders"}))
	if rec := postEntityBulkRaw(orders, "orders", ctx, "application/json", `{"action":"restore","scope":"deleted","ids":["o1"]}`); rec.Code != http.StatusForbidden {
		t.Errorf("hard-delete restore = %d, want 403", rec.Code)
	}
}

func TestBulkBarAsksUndo(t *testing.T) {
	x := liveNotesUI(t, "a", "b")
	html := listHTML(t, x.ui.List("notes").Bulk().Undo(), x.userCtx("/notes", "?sort=name", "u1"))
	if !strings.Contains(html, `name="undo" type="hidden" value="1"`) || !strings.Contains(html, `name="back" type="hidden" value="/notes?sort=name"`) {
		t.Errorf("bar missing undo/back:\n%s", html)
	}
	if strings.Contains(listHTML(t, x.ui.List("notes").Bulk(), x.userCtx("/notes", "?sort=name", "u1")), `name="undo"`) {
		t.Error("bar asked for Undo without Undo()")
	}
}

// CSV Export & param validation tests.

func TestCSVSafeTriggerForms(t *testing.T) {
	for _, v := range []string{"=1", "+1", "-1", "@SUM(A1)", "\t=1", "\r=1", "\tx", "\rx", "\nx", "\n=WEBSERVICE(\"x\")", "＝1+1", "＋1", "－1", "＠SUM(A1)", "  =1", "\u00a0=1", "\u3000=1"} {
		if got := csvSafe(v); got != "'"+v {
			t.Errorf("csvSafe(%q) = %q", v, got)
		}
	}
	for _, v := range []string{"", "plain", "1-2", "a=b", "café", " plain"} {
		if got := csvSafe(v); got != v {
			t.Errorf("csvSafe(%q) = %q", v, got)
		}
	}
}

func TestExportDefusesFormulasAndDropsNoQuery(t *testing.T) {
	rows := invoiceRows()
	rows["invoices"] = append(rows["invoices"],
		map[string]any{"id": "inv-2", "number": "=HYPERLINK(\"http://x\")", "memo": "+1", "status": "draft"},
		map[string]any{"id": "inv-3", "number": "@SUM(A1)", "memo": "-2", "status": "draft"})
	ents := invoiceEntities()
	ents["invoices"].Display.Fields["memo"] = entity.FieldDisplay{Label: "=Memo"}
	x := newTestUI(t, ents, rows, withAPI(map[string]string{"invoices": "/api/invoices"}))
	rec, got := getExport(t, x, bulkCtx("u1", nil), "")
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/csv") || rec.Header().Get("Cache-Control") != "no-store" || len(got) != 4 {
		t.Fatalf("export = %d ct=%q cc=%q len=%d", rec.Code, rec.Header().Get("Content-Type"), rec.Header().Get("Cache-Control"), len(got))
	}
	if strings.Contains(body, "tok-secret") || !strings.Contains(body, `'=HYPERLINK`) || !strings.Contains(body, "'@SUM") || !strings.Contains(body, "'+1") {
		t.Fatalf("bad export body:\n%s", body)
	}
	for _, row := range got {
		for _, c := range row {
			if c != "" && strings.ContainsRune("=+-@", rune(c[0])) {
				t.Errorf("formula cell %q", c)
			}
		}
	}
}

func TestExportFollowsQueryAndScope(t *testing.T) {
	x := ownedInvoices(t, Extensions{})
	_, got := getExport(t, x, bulkCtx("u1", nil), "")
	if len(got) != 3 {
		t.Fatalf("u1 export = %v", got)
	}
	for _, row := range got[1:] {
		if strings.HasPrefix(row[0], "b") {
			t.Fatalf("SECURITY: u2 row %v leaked", row)
		}
	}
	if _, got = getExport(t, x, bulkCtx("u1", nil), "filter=number+%3D+%22A-2%22"); len(got) != 2 || got[1][0] != "a2" {
		t.Fatalf("filtered export = %v", got)
	}
}

func TestExportRefusesAnonymous(t *testing.T) {
	x := newTestUI(t, invoiceEntities(), invoiceRows(), withAPI(map[string]string{"invoices": "/api/invoices"}))
	if rec, _ := getExport(t, x, context.Background(), ""); rec.Code != http.StatusUnauthorized || strings.Contains(rec.Body.String(), "INV-1") {
		t.Fatalf("anon export: %d %s", rec.Code, rec.Body.String())
	}
}

func TestExportBadFilterRefused(t *testing.T) {
	x := newTestUI(t, invoiceEntities(), invoiceRows(), withAPI(map[string]string{"invoices": "/api/invoices"}))
	if rec, _ := getExport(t, x, bulkCtx("u1", nil), "filter=token+%3D+%22tok-secret%22"); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status %d, want 422", rec.Code)
	}
}

func TestExportDropsOmittedField(t *testing.T) {
	x, _, _ := guardedInvoices(t, entity.AccessControl{}, 0, Extensions{}, func(ents map[string]entity.EntityConfig, rows map[string][]map[string]any) {
		ents["invoices"].Display.Fields["memo"] = entity.FieldDisplay{Omit: true}
		rows["invoices"][0]["memo"] = "omit-me"
	})
	if rec, got := getExport(t, x, bulkCtx("u1", nil), ""); rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "omit-me") || slices.Contains(got[0], "Memo") {
		t.Fatalf("omitted field leaked: %d %s", rec.Code, rec.Body.String())
	}
}

func TestExportNamedRows(t *testing.T) {
	x := ownedInvoices(t, Extensions{})
	if _, got := getExport(t, x, bulkCtx("u1", nil), "_id=a2&_id=b1&_id=a2"); len(got) != 2 || got[1][0] != "a2" {
		t.Fatalf("named export = %v", got)
	}
	if _, got := getExport(t, x, bulkCtx("u1", nil), "_id=a1&filter=number+%3D+%22A-2%22"); len(got) != 2 || got[1][0] != "a1" {
		t.Fatalf("named export applied query: %v", got)
	}
	names := make([]string, InRequestCap+1)
	for i := range names {
		names[i] = "_id=x" + strconv.Itoa(i)
	}
	for _, q := range []string{strings.Join(names, "&"), strings.Repeat("_id=a1&", InRequestCap+1)} {
		if rec, _ := getExport(t, x, bulkCtx("u1", nil), q); rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("over-cap _id status %d, want 422", rec.Code)
		}
	}
}

func TestExportKeepsNegativeNumbers(t *testing.T) {
	rows := invoiceRows()
	rows["invoices"] = append(rows["invoices"],
		map[string]any{"id": "inv-2", "number": "INV-2", "amount": "-12.50", "memo": "-2", "status": "draft"},
		map[string]any{"id": "inv-3", "number": "INV-3", "amount": "=1+1", "memo": "x", "status": "draft"})
	x := newTestUI(t, invoiceEntities(), rows, withAPI(map[string]string{"invoices": "/api/invoices"}))
	rec, got := getExport(t, x, bulkCtx("u1", nil), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	col, byID := map[string]int{}, map[string][]string{}
	for i, h := range got[0] {
		col[h] = i
	}
	for _, row := range got[1:] {
		byID[row[0]] = row
	}
	if byID["inv-2"][col["Amount"]] != "-12.5" || byID["inv-2"][col["Memo"]] != "'-2" || byID["inv-3"][col["Amount"]] != "'=1+1" {
		t.Errorf("export cells mismatch: %v %v", byID["inv-2"], byID["inv-3"])
	}
}

func TestPlainNumberForms(t *testing.T) {
	for _, v := range []string{"0", "-1", "-12.5", ".5", "5.", "1e9", "-1.5E-3", "2e+4"} {
		if !plainNumber(v) {
			t.Errorf("plainNumber(%q) = false", v)
		}
	}
	for _, v := range []string{"", "-", ".", "+1", "--1", "1.2.3", "1e", "1e+-2", "-1+1", "=1", "-1,5", " 1", "NaN", "-Inf", "0x10"} {
		if plainNumber(v) {
			t.Errorf("plainNumber(%q) = true", v)
		}
	}
}

func TestExportRefusalMatchesList(t *testing.T) {
	x, _, policy := guardedInvoices(t, entity.AccessControl{Read: "invoices:read"}, 0, Extensions{}, nil)
	grant(t, policy, "reader", "invoices:read")
	m, err := x.ui.meta("invoices")
	if err != nil {
		t.Fatal(err)
	}
	for _, ctx := range []context.Context{bulkCtx("u1", policy, "viewer"), context.Background()} {
		list := httptest.NewRecorder()
		m.ch.List().ServeHTTP(list, httptest.NewRequest(http.MethodGet, "/api/invoices", nil).WithContext(ctx))
		rec, _ := getExport(t, x, ctx, "")
		if rec.Code != list.Code || rec.Body.String() != list.Body.String() || strings.Contains(rec.Body.String(), "INV-1") {
			t.Fatalf("export refusal mismatch: %d %s vs %d %s", rec.Code, rec.Body, list.Code, list.Body)
		}
		var doc map[string]any
		if err := json.Unmarshal(list.Body.Bytes(), &doc); err != nil {
			t.Fatal(err)
		}
		if code, out := postBulk(t, x, ctx, map[string]any{"_csrf": "tok", "action": "delete", "scope": "selected", "ids": []string{"inv-1"}}); code != list.Code || out["reason"] != doc["reason"] {
			t.Errorf("bulk refusal = %d %v, want %d %v", code, out, list.Code, doc["reason"])
		}
	}
	if rec, _ := getExport(t, x, bulkCtx("u1", policy, "reader"), ""); rec.Code != http.StatusOK {
		t.Fatalf("reader export = %d", rec.Code)
	}
}

func TestExportFollowsListSort(t *testing.T) {
	x := ownedInvoices(t, Extensions{})
	if html := listHTML(t, x.ui.List("invoices").Bulk(), x.userCtx("/invoices", "?sort=number&dir=desc", "u1")); !strings.Contains(html, `/api/invoices/_export.csv?dir=desc&amp;sort=number"`) {
		t.Errorf("export link lost sort:\n%s", html)
	}
	for query, want := range map[string]string{"sort=number&dir=desc": "a2", "sort=number": "a1", "": "a1"} {
		if _, got := getExport(t, x, bulkCtx("u1", nil), query); len(got) != 3 || got[1][0] != want {
			t.Errorf("export ?%s = %v, want %s", query, got, want)
		}
	}
}

func assertExportRejects(t *testing.T, x *testUI, code int, reason string, queries ...string) {
	t.Helper()
	for _, q := range queries {
		if rec, _ := getExport(t, x, bulkCtx("u1", nil), q); rec.Code != code || !strings.Contains(rec.Body.String(), reason) {
			t.Errorf("?%s = %d %s, want %d %s", q, rec.Code, rec.Body, code, reason)
		}
	}
}

func ownedInvoicesTuned(t *testing.T, tune func(*entity.EntityConfig, *[]map[string]any)) *testUI {
	t.Helper()
	installOwnerExtractor(t)
	ents := invoiceEntities()
	inv := ents["invoices"]
	inv.Fields = append(inv.Fields, schema.Field{Name: "owner_id", Type: schema.String, Hidden: true})
	inv.Scope = &entity.ScopeConfig{OwnerField: "owner_id"}
	rows := invoiceRows()
	list := []map[string]any{
		{"id": "a1", "number": "A-1", "status": "draft", "owner_id": "u1"},
		{"id": "a2", "number": "A-2", "status": "draft", "owner_id": "u1"},
	}
	tune(&inv, &list)
	ents["invoices"] = inv
	rows["invoices"] = list
	return newTestUIExt(t, ents, rows, Extensions{}, withAPI(map[string]string{"invoices": "/api/invoices"}))
}

func TestExportRefusesForeignParams(t *testing.T) {
	x := ownedInvoices(t, Extensions{})
	assertExportRejects(t, x, http.StatusBadRequest, "export_unknown_param",
		"status=paid", "nosuchfield=1", "cursor=ZZ", "status%5Beq%5D=paid",
		"_list=inv&other_q=x", "_list=inv&filter=status+%3D+%22paid%22", "q=A")
	for _, q := range []string{"", "filter=number+%3D+%22A-2%22", "q=", "_list=inv&inv_filter=number+%3D+%22A-2%22", "_id=a1&_id=a2", "sort=number&dir=desc&page=2&cols=number&as=cards&per=50"} {
		if rec, _ := getExport(t, x, bulkCtx("u1", nil), q); rec.Code != http.StatusOK {
			t.Errorf("?%s = %d", q, rec.Code)
		}
	}
	q := exportLinkQuery(t, listHTML(t, x.ui.List("invoices").Bulk().Key("inv"), x.userCtx("/invoices", "?other_q=zzz&inv_filter=number+%3D+%22A-2%22", "u1")))
	if rec, rows := getExport(t, x, bulkCtx("u1", nil), q); strings.Contains(q, "other_q") || rec.Code != http.StatusOK || len(rows) != 2 {
		t.Errorf("export link ?%s = %d len=%d", q, rec.Code, len(rows))
	}
}

func TestExportRefusesNonFacetParam(t *testing.T) {
	assertExportRejects(t, ownedInvoices(t, Extensions{}), http.StatusBadRequest, "export_unknown_param", "f_status=paid", "_list=inv&inv_f_status=paid")
	faceted := ownedInvoicesTuned(t, func(inv *entity.EntityConfig, list *[]map[string]any) {
		d := *inv.Display
		d.Facets = []string{"status"}
		inv.Display = &d
		(*list)[1]["status"] = "paid"
	})
	if rec, rows := getExport(t, faceted, bulkCtx("u1", nil), "f_status=paid"); rec.Code != http.StatusOK || len(rows) != 2 {
		t.Errorf("facet export = %d len=%d", rec.Code, len(rows))
	}
}

func TestExportRefusesUnsearchableQ(t *testing.T) {
	x := ownedInvoices(t, Extensions{})
	assertExportRejects(t, x, http.StatusBadRequest, "export_unknown_param", "q=B-1", "_list=inv&inv_q=B-1")
	html := listHTML(t, x.ui.List("invoices").Bulk(), x.userCtx("/invoices", "?q=zzz", "u1"))
	if m := regexp.MustCompile(`href="/api/invoices/_export\.csv(\?[^"]*)?"`).FindStringSubmatch(html); m == nil || strings.Contains(m[1], "q=") {
		t.Errorf("export link carried unsearchable q: %v", m)
	}
	searchable := ownedInvoicesTuned(t, func(inv *entity.EntityConfig, _ *[]map[string]any) { inv.SearchFields = []string{"number"} })
	if rec, rows := getExport(t, searchable, bulkCtx("u1", nil), "q=A-2"); rec.Code != http.StatusOK || len(rows) != 2 {
		t.Errorf("searchable export = %d len=%d", rec.Code, len(rows))
	}
}

func TestExportRefusesUndecodableParam(t *testing.T) {
	assertExportRejects(t, ownedInvoices(t, Extensions{}), http.StatusBadRequest, "query_undecodable",
		"status=paid%ZZ", "status=paid%", "st%ZZatus=paid", "status=paid;x",
		"filter=number+%3D+%22A-2%ZZ", "_list=inv&inv_filter=%ZZ", "_id=a1&_id=a2%ZZ", "_list=inv%ZZ")
}
