package entityui

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	stdhtml "html"
	"log/slog"
	"maps"
	"math"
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
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/internal/fieldtext"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

// Bulk security tests: job leases, fencing, settle/hangup contexts, read hooks, HTTP/fetch guards, and match digest.

type remindJob struct {
	x     *testUI
	mb    *memBulk
	mu    sync.Mutex
	calls map[string]int
	runs  []string
}

func newRemindJob(t *testing.T) *remindJob {
	t.Helper()
	r := &remindJob{calls: map[string]int{}}
	ext := Extensions{Entities: map[string]Extension{"invoices": {Actions: []Action{{
		Key: "remind", Bulk: true,
		Run: func(_ context.Context, ac ActionContext) error {
			r.mu.Lock()
			defer r.mu.Unlock()
			for _, id := range ac.IDs {
				r.calls[id]++
			}
			r.runs = append(r.runs, ac.Run)
			return nil
		},
	}}}}}
	r.x, r.mb, _ = guardedInvoices(t, entity.AccessControl{}, 150, ext, nil)
	r.mb.principal = func(BulkJob) (context.Context, error) { return bulkCtx("u1", nil), nil }
	return r
}

func (r *remindJob) post(t *testing.T) (int, map[string]any) {
	t.Helper()
	return postBulk(t, r.x, bulkCtx("u1", nil), map[string]any{"action": "run:remind", "scope": "every", "match": matchDigest(invoiceIDs(t, r.x))})
}

func (r *remindJob) queue(t *testing.T) string {
	t.Helper()
	if code, out := r.post(t); code != http.StatusAccepted {
		t.Fatalf("status %d: %v", code, out)
	}
	return r.mb.queued[len(r.mb.queued)-1].ID
}

func (r *remindJob) assertEveryRecordRanOnce(t *testing.T, want int) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	for rid, n := range r.calls {
		if n != 1 {
			t.Fatalf("SECURITY: record %s reached Run %d times", rid, n)
		}
	}
	if want > 0 && len(r.calls) != want {
		t.Fatalf("Run reached %d records, want %d", len(r.calls), want)
	}
}

func TestBulkJobSecondWorkerRunsNothing(t *testing.T) {
	r := newRemindJob(t)
	id := r.queue(t)
	var second error
	r.mb.onSettle = func(string) {
		if second == nil {
			second = r.x.ui.RunBulkJob(context.Background(), id)
		}
	}
	if err := r.x.ui.RunBulkJob(context.Background(), id); err != nil || !errors.Is(second, ErrBulkJobBusy) {
		t.Fatalf("first=%v second=%v", err, second)
	}
	r.assertEveryRecordRanOnce(t, 151)
}

func TestBulkJobLostLeaseCannotSettle(t *testing.T) {
	r := newRemindJob(t)
	id := r.queue(t)
	r.mb.onSettle = func(string) {
		r.mb.onSettle = nil
		later := time.Now().Add(2 * bulkLease)
		if ok, err := r.mb.Claim(context.Background(), id, "other", later, later.Add(bulkLease)); err != nil || !ok {
			t.Errorf("other runner claim failed: %v %v", ok, err)
		}
	}
	if err := r.x.ui.RunBulkJob(context.Background(), id); !errors.Is(err, ErrBulkLeaseLost) {
		t.Fatalf("SECURITY: RunBulkJob = %v, want ErrBulkLeaseLost", err)
	}
	if n, _ := r.mb.Tally(context.Background(), id); len(n) != 0 {
		t.Fatalf("SECURITY: settled %v without lease", n)
	}
	if j, _ := r.mb.Job(context.Background(), id); j.Status != BulkQueued {
		t.Fatalf("status %q, want queued", j.Status)
	}
}

func TestBulkJobDeadRunnerLeaseExpires(t *testing.T) {
	r := newRemindJob(t)
	id := r.queue(t)
	now := time.Now()
	if ok, _ := r.mb.Claim(context.Background(), id, "dead", now, now.Add(bulkLease)); !ok {
		t.Fatal("failed to plant dead lease")
	}
	if err := r.x.ui.RunBulkJob(context.Background(), id); !errors.Is(err, ErrBulkJobBusy) {
		t.Fatalf("live lease = %v, want ErrBulkJobBusy", err)
	}
	r.x.ui.now = func() time.Time { return now.Add(bulkLease + time.Second) }
	if err := r.x.ui.RunBulkJob(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if j, _ := r.mb.Job(context.Background(), id); j.Status != BulkDone {
		t.Fatalf("status %q, want done", j.Status)
	}
}

func TestBulkJobActionSeesRunID(t *testing.T) {
	r := newRemindJob(t)
	id := r.queue(t)
	r.mb.failPending = func(call int) bool { return call == 2 }
	if err := r.x.ui.RunBulkJob(context.Background(), id); err == nil {
		t.Fatal("planted failure did not stop run")
	}
	r.mb.failPending = nil
	if err := r.x.ui.RunBulkJob(context.Background(), id); err != nil || len(r.runs) < 2 {
		t.Fatalf("err=%v runs=%d", err, len(r.runs))
	}
	for _, run := range r.runs {
		if run != id {
			t.Fatalf("ActionContext.Run = %q, want %q", run, id)
		}
	}
}

func TestBulkResubmitAnswersQueuedJob(t *testing.T) {
	r := newRemindJob(t)
	first := r.queue(t)
	if code, out := r.post(t); code != http.StatusAccepted || out["job"] != first || len(r.mb.queued) != 1 {
		t.Fatalf("resubmit = %d %v queued=%d", code, out, len(r.mb.queued))
	}
	if err := r.x.ui.RunBulkJob(context.Background(), first); err != nil {
		t.Fatal(err)
	}
	if code, out := r.post(t); code != http.StatusAccepted || out["job"] == first {
		t.Fatalf("confirm after finish = %d %v", code, out)
	}
}

func TestBulkQueuedRunAuditsOnce(t *testing.T) {
	r := newRemindJob(t)
	id := r.queue(t)
	if len(r.mb.audits) != 0 {
		t.Fatalf("queuing wrote %d audits", len(r.mb.audits))
	}
	if err := r.x.ui.RunBulkJob(context.Background(), id); err != nil || len(r.mb.audits) != 1 {
		t.Fatalf("err=%v audits=%d", err, len(r.mb.audits))
	}
	if row := r.mb.audits[0]; row["actor"] != "u1" || row["detail"].(map[string]any)["creator"] != "u1" {
		t.Fatalf("audit row = %v", row)
	}
}

func TestBulkAuditFailureKeepsJobQueued(t *testing.T) {
	r := newRemindJob(t)
	id := r.queue(t)
	r.mb.failAudit = errors.New("audit db down")
	if err := r.x.ui.RunBulkJob(context.Background(), id); err == nil {
		t.Fatal("SECURITY: run succeeded with no audit row")
	}
	if j, _ := r.mb.Job(context.Background(), id); j.Status != BulkQueued {
		t.Fatalf("status %q, want queued", j.Status)
	}
	r.mb.failAudit = nil
	if err := r.x.ui.RunBulkJob(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if j, _ := r.mb.Job(context.Background(), id); j.Status != BulkDone || len(r.mb.audits) != 1 {
		t.Fatalf("retry status=%q audits=%d", j.Status, len(r.mb.audits))
	}
	r.assertEveryRecordRanOnce(t, 151)
}

func TestResumeBulkJobsEnqueuesOrphans(t *testing.T) {
	r := newRemindJob(t)
	orphan := BulkJob{ID: "orphan", Entity: "invoices", Action: "run:remind", Count: 2, Creator: "u1", Key: "k", Status: BulkQueued}
	if _, err := r.mb.Create(context.Background(), orphan, []string{"q000", "q001"}); err != nil {
		t.Fatal(err)
	}
	r.mb.created[orphan.ID] = time.Now().Add(-time.Second)
	_ = r.queue(t)
	if n, err := r.x.ui.ResumeBulkJobs(context.Background(), 0); err != nil || n != 1 || r.mb.queued[len(r.mb.queued)-1].ID != "orphan" {
		t.Fatalf("ResumeBulkJobs = %d, %v", n, err)
	}
	if n, _ := r.x.ui.ResumeBulkJobs(context.Background(), 0); n != 0 {
		t.Fatalf("second resume = %d", n)
	}
	if _, err := r.x.ui.ResumeBulkJobs(context.Background(), -time.Second); err == nil {
		t.Fatal("negative grace accepted")
	}
}

func TestBulkRefusedEnqueueIsNotResumed(t *testing.T) {
	r := newRemindJob(t)
	r.mb.failEnqueue = errors.New("queue down")
	if code, _ := r.post(t); code != http.StatusInternalServerError {
		t.Fatalf("status %d, want 500", code)
	}
	r.mb.failEnqueue = nil
	if n, err := r.x.ui.ResumeBulkJobs(context.Background(), 0); err != nil || n != 0 {
		t.Fatalf("ResumeBulkJobs = %d, %v", n, err)
	}
}

func TestBulkPanickingEnqueueIsNotResumed(t *testing.T) {
	r := newRemindJob(t)
	r.mb.panicEnqueue = true
	if code, _ := r.post(t); code != http.StatusInternalServerError {
		t.Fatalf("status %d, want 500", code)
	}
	r.mb.panicEnqueue = false
	if n, err := r.x.ui.ResumeBulkJobs(context.Background(), 0); err != nil || n != 0 {
		t.Fatalf("SECURITY: ResumeBulkJobs = %d, %v", n, err)
	}
}

func TestBulkPanickingPrincipalStopsTheRun(t *testing.T) {
	r := newRemindJob(t)
	id := r.queue(t)
	r.mb.principal = func(BulkJob) (context.Context, error) { panic("principal") }
	if err := r.x.ui.RunBulkJob(context.Background(), id); err != nil || len(r.calls) != 0 {
		t.Fatalf("err=%v calls=%d", err, len(r.calls))
	}
	if j, _ := r.mb.Job(context.Background(), id); j.Status != BulkStopped {
		t.Fatalf("status %q, want stopped", j.Status)
	}
}

func TestBulkFinishedJobsArePruned(t *testing.T) {
	r := newRemindJob(t)
	id := r.queue(t)
	if err := r.x.ui.RunBulkJob(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if _, kept := r.mb.ids[id]; kept {
		t.Fatal("finished job kept its ids")
	}
	if j, _ := r.mb.Job(context.Background(), id); j.Done != 151 {
		t.Fatalf("Done = %d, want 151", j.Done)
	}
	if _, err := r.mb.Create(context.Background(), BulkJob{ID: "waiting", Entity: "invoices", Action: "run:remind", Count: 1, Creator: "u1", Key: "w", Status: BulkQueued}, []string{"q000"}); err != nil {
		t.Fatal(err)
	}
	if n, err := r.x.ui.PruneBulkJobs(context.Background(), BulkRetention); err != nil || n != 0 {
		t.Fatalf("prune inside retention = %d, %v", n, err)
	}
	r.x.ui.now = func() time.Time { return time.Now().Add(BulkRetention + time.Hour) }
	if n, err := r.x.ui.PruneBulkJobs(context.Background(), BulkRetention); err != nil || n != 1 {
		t.Fatalf("prune past retention = %d, %v", n, err)
	}
	if _, err := r.mb.Job(context.Background(), "waiting"); err != nil {
		t.Fatal("PruneBulkJobs dropped queued job")
	}
}

func TestBulkSettleSurvivesCancel(t *testing.T) {
	r := newRemindJob(t)
	id := r.queue(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r.mb.onSettle = func(string) { cancel() }
	_ = r.x.ui.RunBulkJob(ctx, id)
	r.mb.onSettle = nil
	if err := r.x.ui.RunBulkJob(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	r.assertEveryRecordRanOnce(t, 0)
}

func TestBulkAuditSurvivesHangUp(t *testing.T) {
	var hangUp context.CancelFunc
	ext := Extensions{Entities: map[string]Extension{"invoices": {Actions: []Action{{
		Key: "remind", Bulk: true, Run: func(context.Context, ActionContext) error { hangUp(); return nil },
	}}}}}
	x, mb, _ := guardedInvoices(t, entity.AccessControl{}, 0, ext, nil)
	ctx, cancel := context.WithCancel(bulkCtx("u1", nil))
	defer cancel()
	hangUp = cancel
	if code, out := postBulk(t, x, ctx, map[string]any{"action": "run:remind", "scope": "selected", "ids": "inv-1"}); code != http.StatusOK || lastAudit(t, mb)["done"] != 1 {
		t.Fatalf("status=%d out=%v", code, out)
	}
}

func TestBulkLeaseHandBackBounded(t *testing.T) {
	r := newRemindJob(t)
	id := r.queue(t)
	r.mb.failPending = func(call int) bool { return call == 1 }
	if err := r.x.ui.RunBulkJob(context.Background(), id); err == nil {
		t.Fatal("planted failure did not stop run")
	}
	r.mb.mu.Lock()
	defer r.mb.mu.Unlock()
	if n := len(r.mb.claimDeadlines); n < 2 || !r.mb.claimDeadlines[n-1] {
		t.Fatalf("claimDeadlines = %v", r.mb.claimDeadlines)
	}
}

// Match digest & cap security tests.

func TestEveryMatchRefusesSwappedRows(t *testing.T) {
	x := viewInvoices(t, false)
	page := listHTML(t, x.ui.List("invoices").View("open").PageSize(1).Bulk().Delete(), x.userCtx("/invoices", "", "u1"))
	match := hiddenValue(t, page, "match")
	for _, q := range []string{`UPDATE invoices SET status = 'paid' WHERE id = 'o2'`, `UPDATE invoices SET status = 'open' WHERE id = 'p1'`} {
		if _, err := x.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if code, out := postBulk(t, x, bulkCtx("u1", nil), map[string]any{"action": "delete", "scope": "every", "query": hiddenValue(t, page, "query"), "match": match}); code != http.StatusConflict || !slices.Contains(invoiceIDs(t, x), "p1") || !slices.Contains(invoiceIDs(t, x), "o1") {
		t.Fatalf("SECURITY: swapped rows status=%d out=%v rows=%v", code, out, invoiceIDs(t, x))
	}
}

func TestMatchDigestSeparatesIDs(t *testing.T) {
	if matchDigest([]string{"a,b"}) == matchDigest([]string{"a", "b"}) || matchDigest([]string{"b", "a"}) != matchDigest([]string{"a", "b"}) || matchDigest(nil) == matchDigest([]string{""}) {
		t.Fatal("matchDigest invariants broken")
	}
}

func TestEveryMatchOverCapNotOffered(t *testing.T) {
	x, _, _ := guardedInvoices(t, entity.AccessControl{}, EveryMatchCap+1, Extensions{}, nil)
	if strings.Contains(listHTML(t, x.ui.List("invoices").PageSize(10).Bulk().Delete(), x.userCtx("/invoices", "", "u1")), `name="match"`) {
		t.Fatal("every match offered past cap")
	}
}

// Fetch/HTTP/Auth security tests.

type fetchProbeCase struct {
	name, method string
	headers      map[string]string
	want         int
}

func TestFetchEndpointsRefuseCrossSiteAndGet(t *testing.T) {
	cases := []fetchProbeCase{
		{"same-origin", http.MethodPost, map[string]string{"Sec-Fetch-Site": "same-origin"}, http.StatusOK},
		{"get method", http.MethodGet, map[string]string{"Sec-Fetch-Site": "same-origin"}, http.StatusMethodNotAllowed},
		{"cross-site", http.MethodPost, map[string]string{"Sec-Fetch-Site": "cross-site"}, http.StatusForbidden},
		{"sibling origin", http.MethodPost, map[string]string{"Sec-Fetch-Site": "same-site", "Origin": "https://sub.example.com"}, http.StatusForbidden},
		{"bare null origin", http.MethodPost, map[string]string{"Origin": "null"}, http.StatusForbidden},
	}
	for _, tc := range cases {
		t.Run("bulk/"+tc.name, func(t *testing.T) { checkFetchProbe(t, tc, true) })
		t.Run("picker/"+tc.name, func(t *testing.T) { checkFetchProbe(t, tc, false) })
	}
}

func checkFetchProbe(t *testing.T, tc fetchProbeCase, isBulk bool) {
	t.Helper()
	x := newInvoiceUI(t)
	urlPath, body, ctx, h := "/api/invoices/_pick?field=customer_id", `{"q":""}`, x.userCtx("/api/invoices/_pick", "", "u1"), x.ui.PickerHandler("invoices")
	if isBulk {
		urlPath, body, ctx, h = "/api/invoices/_bulk", `{"action":"delete","scope":"selected","ids":["inv-1"]}`, bulkCtx("u1", nil), x.ui.BulkHandler("invoices")
	}
	req := httptest.NewRequest(tc.method, urlPath, strings.NewReader(body)).WithContext(ctx)
	req.Header.Set("Content-Type", "application/json")
	for k, v := range tc.headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != tc.want {
		t.Fatalf("%s = %d (%s), want %d", tc.name, rec.Code, rec.Body, tc.want)
	}
	if isBulk && tc.want == http.StatusMethodNotAllowed && rec.Header().Get("Allow") != http.MethodPost {
		t.Fatalf("Allow = %q, want POST", rec.Header().Get("Allow"))
	}
	if isBulk && len(invoiceIDs(t, x)) != map[bool]int{true: 0, false: 1}[tc.want == http.StatusOK] {
		t.Fatalf("rows mutated on %s", tc.name)
	}
}

func TestBulkAndPickerGateBeforeInspecting(t *testing.T) {
	t.Run("picker anon no field oracle", func(t *testing.T) {
		x := newInvoiceUI(t)
		for _, field := range []string{"customer_id", "nope", "number"} {
			req := httptest.NewRequest(http.MethodPost, "/api/invoices/_pick?field="+field, strings.NewReader(`{"q":""}`)).WithContext(x.ctx("/api/invoices/_pick", ""))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			x.ui.PickerHandler("invoices").ServeHTTP(rec, req)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("anon picker %q = %d, want 401", field, rec.Code)
			}
		}
	})
	t.Run("bulk anon gates before body and NoBulk", func(t *testing.T) {
		ents := invoiceEntities()
		inv := ents["invoices"]
		inv.Display.NoBulk = true
		ents["invoices"] = inv
		x := newTestUI(t, ents, invoiceRows(), withAPI(map[string]string{"invoices": "/api/invoices"}))
		for name, body := range map[string]string{"bad json": `{`, "nobulk": `{"action":"delete","scope":"selected","ids":"inv-1"}`} {
			if rec := postEntityBulkRaw(x, "invoices", context.Background(), "application/json", body); rec.Code != http.StatusUnauthorized {
				t.Fatalf("anon bulk %s = %d, want 401", name, rec.Code)
			}
		}
	})
	t.Run("picker refuses omitted relation", func(t *testing.T) {
		ents := invoiceEntities()
		ents["invoices"].Display.Fields["customer_id"] = entity.FieldDisplay{Omit: true}
		x := newTestUI(t, ents, invoiceRows(), withAPI(map[string]string{"invoices": "/api/invoices", "customers": "/api/customers"}))
		if rec := pickPost(t, x, "customer_id", `{"q":""}`, nil); rec.Code != http.StatusNotFound {
			t.Fatalf("omitted relation picker = %d, want 404", rec.Code)
		}
	})
}

func TestExportRefusesSavedParam(t *testing.T) {
	x := ownedInvoices(t, Extensions{})
	assertExportRejects(t, x, http.StatusBadRequest, "export_unknown_param", "saved=sv-1", "_list=inv&inv_saved=sv-1")
	if rec, rows := getExport(t, x, bulkCtx("u1", nil), "filter=number+%3D+%22A-2%22"); rec.Code != http.StatusOK || len(rows) != 2 {
		t.Fatalf("filtered export = %d len=%d", rec.Code, len(rows))
	}
}

func TestBulkDeletedScopeRequiresSignIn(t *testing.T) {
	t.Run("open public soft-delete", func(t *testing.T) {
		x := deletedUI(t)
		if code, out := postNotesBulkJSON(t, x, context.Background(), map[string]any{"action": "restore", "scope": "deleted", "ids": []string{"n2"}}); code != http.StatusUnauthorized {
			t.Fatalf("anon restore = %d %v, want 401", code, out)
		}
		var trashed int
		if err := x.db.QueryRow(`SELECT COUNT(*) FROM notes WHERE id = 'n2' AND deleted_at IS NOT NULL`).Scan(&trashed); err != nil || trashed != 1 {
			t.Fatalf("anon restore mutated n2: trashed=%d err=%v", trashed, err)
		}
		if code, out := postNotesBulkJSON(t, x, bulkCtx("u1", nil), map[string]any{"action": "restore", "scope": "deleted", "ids": []string{"n2"}}); code != http.StatusOK || out["done"] != float64(1) {
			t.Fatalf("signed-in restore = %d %v", code, out)
		}
	})
	t.Run("write-gated public no existence oracle", func(t *testing.T) {
		cfg := notesConfig()
		cfg.Exposure = &entity.ExposureConfig{Public: true, Access: entity.AccessControl{Read: entity.Anyone, Update: "notes:update"}}
		x := newTestUI(t, map[string]entity.EntityConfig{"notes": cfg}, map[string][]map[string]any{"notes": {{"id": "n1", "name": "live", "status": "open"}}}, withAPI(map[string]string{"notes": "/api/notes"}))
		if _, err := x.db.Exec(`INSERT INTO notes (id, name, status, deleted_at) VALUES ('n2', 'binned', 'draft', CURRENT_TIMESTAMP)`); err != nil {
			t.Fatal(err)
		}
		for _, id := range []string{"n2", "no-such"} {
			if code, out := postNotesBulkJSON(t, x, context.Background(), map[string]any{"action": "restore", "scope": "deleted", "ids": []string{id}}); code != http.StatusUnauthorized {
				t.Fatalf("anon restore %q = %d %v, want 401", id, code, out)
			}
		}
	})
}

// Read-hook (BeforeGet / AfterGet) and per-record Decider security tests.

func attachHideInvoice1Hook(t *testing.T, x *testUI) *crud.CrudHandler {
	t.Helper()
	ch, err := x.host.Crud(mustEntity(t, x, "invoices"))
	if err != nil {
		t.Fatal(err)
	}
	ch.Hooks = hook.NewHookRegistry()
	ch.Hooks.RegisterHook(hook.BeforeGet, func(_ context.Context, data any) error {
		data.(*hook.GetPayload).AddWhere("id <> $1", "inv-1")
		return nil
	})
	return ch
}

func assertBulkBeforeGetAction(t *testing.T, action string) {
	t.Helper()
	ents := invoiceEntities()
	inv := ents["invoices"]
	inv.Scope = &entity.ScopeConfig{SoftDelete: true}
	inv.Fields = append(inv.Fields, schema.Field{Name: "priority", Type: schema.Enum, Values: []string{"low", "high"}})
	ents["invoices"] = inv
	rows := invoiceRows()
	rows["invoices"][0]["priority"] = "low"
	rows["invoices"] = append(rows["invoices"], map[string]any{"id": "inv-2", "number": "INV-2", "status": "draft", "priority": "low"})
	x := newTestUI(t, ents, rows, withAPI(map[string]string{"invoices": "/api/invoices"}))
	ch := attachHideInvoice1Hook(t, x)
	ctx := bulkCtx("u1", nil)
	if _, err := ch.GetOne(crud.WithReadHooks(ctx), "inv-1", nil); !crud.IsNotFound(err) {
		t.Fatalf("hidden row get = %v", err)
	}
	scope := "selected"
	if action == "restore" {
		scope = "deleted"
		if _, err := x.db.Exec(`UPDATE invoices SET deleted_at = CURRENT_TIMESTAMP`); err != nil {
			t.Fatal(err)
		}
	}
	if code, out := postBulk(t, x, ctx, map[string]any{"action": action, "scope": scope, "ids": []string{"inv-1", "inv-2"}}); code != http.StatusOK || out["done"] != float64(1) {
		t.Errorf("bulk = %d %v", code, out)
	}
	var status, priority string
	var deleted bool
	if err := x.db.QueryRow(`SELECT status, priority, deleted_at IS NOT NULL FROM invoices WHERE id = 'inv-1'`).Scan(&status, &priority, &deleted); err != nil || status != "draft" || priority != "low" || deleted != (action == "restore") {
		t.Errorf("hidden row mutated: status=%q priority=%q deleted=%v err=%v", status, priority, deleted, err)
	}
}

func TestBulkHonorsBeforeGet(t *testing.T) {
	for _, action := range []string{"set:priority:high", "move:send", "delete", "restore"} {
		t.Run(action, func(t *testing.T) { assertBulkBeforeGetAction(t, action) })
	}
}

func TestBulkAppActionCrudHonorsBeforeGet(t *testing.T) {
	for _, scope := range []string{"selected", "record"} {
		t.Run(scope, func(t *testing.T) {
			ran := false
			ext := Extensions{Entities: map[string]Extension{"invoices": {Actions: []Action{{
				Key: "check", Bulk: true,
				Run: func(ctx context.Context, action ActionContext) error {
					ran = true
					if _, err := action.Crud.UpdateOne(ctx, "inv-1", map[string]any{"number": "changed"}); !crud.IsNotFound(err) {
						t.Errorf("callback write to hidden row = %v", err)
					}
					return nil
				},
			}}}}}
			rows := invoiceRows()
			rows["invoices"] = append(rows["invoices"], map[string]any{"id": "inv-2", "number": "INV-2", "status": "draft"})
			x := newTestUIExt(t, invoiceEntities(), rows, ext, withAPI(map[string]string{"invoices": "/api/invoices"}))
			attachHideInvoice1Hook(t, x)
			if code, out := postBulk(t, x, bulkCtx("u1", nil), map[string]any{"action": "run:check", "scope": scope, "ids": []string{"inv-2"}}); code != http.StatusOK || !ran {
				t.Fatalf("bulk callback = %d %v ran=%v", code, out, ran)
			}
			var number string
			if err := x.db.QueryRow(`SELECT number FROM invoices WHERE id = 'inv-1'`).Scan(&number); err != nil || number != "INV-1" {
				t.Errorf("hidden row number = %q err=%v", number, err)
			}
		})
	}
}

func TestQueuedWritesHonorBeforeGet(t *testing.T) {
	x, jobs, _ := guardedInvoices(t, entity.AccessControl{}, 150, Extensions{}, nil)
	jobs.principal = func(BulkJob) (context.Context, error) { return bulkCtx("u1", nil), nil }
	if code, out := postBulk(t, x, bulkCtx("u1", nil), map[string]any{"action": "move:send", "scope": "every", "match": matchDigest(invoiceIDs(t, x))}); code != http.StatusAccepted || len(jobs.queued) != 1 {
		t.Fatalf("queue = %d %v jobs=%d", code, out, len(jobs.queued))
	}
	attachHideInvoice1Hook(t, x)
	if err := x.ui.RunBulkJob(context.Background(), jobs.queued[0].ID); err != nil {
		t.Fatal(err)
	}
	if invoiceStatus(t, x, "inv-1") != "draft" || invoiceStatus(t, x, "q000") != "open" {
		t.Fatalf("statuses=(%s,%s)", invoiceStatus(t, x, "inv-1"), invoiceStatus(t, x, "q000"))
	}
}

func TestPerRecordReadGateAndGetHooksHold(t *testing.T) {
	t.Run("decider", func(t *testing.T) {
		var ran []string
		ext := Extensions{Entities: map[string]Extension{"invoices": {Actions: []Action{{
			Key: "remind", Bulk: true, Run: func(_ context.Context, ac ActionContext) error { ran = append(ran, ac.IDs...); return nil },
		}}}}}
		ents := invoiceEntities()
		inv := ents["invoices"]
		inv.Scope = &entity.ScopeConfig{SoftDelete: true}
		inv.Exposure = &entity.ExposureConfig{Access: entity.AccessControl{Read: "invoices:read", Update: entity.Anyone, Delete: entity.Anyone}}
		ents["invoices"] = inv
		rows := invoiceRows()
		rows["invoices"] = append(rows["invoices"], map[string]any{"id": "inv-2", "number": "INV-2", "memo": "second note", "status": "draft", "customer_id": "cus-1"})
		x := newTestUIExt(t, ents, rows, ext, withAPI(map[string]string{"invoices": "/api/invoices"}))
		policy := access.NewRolePolicy()
		grant(t, policy, "reader", "invoices:read")
		ctx := access.WithDecider(bulkCtx("u1", policy, "reader"), denyRow("invoices:read", "inv-1"))
		checkExportOmitsHidden(t, x, ctx, []string{""}, "")
		checkBulkSkipsHidden(t, x, ctx, &ran, true)
		checkStepsSkipHidden(t, x, app.WithRequest(ctx, httptest.NewRequest(http.MethodGet, "/rec/invoices/inv-2", nil)))
	})
	t.Run("get hooks", func(t *testing.T) {
		var ran []string
		ext := Extensions{Entities: map[string]Extension{"invoices": {Actions: []Action{{
			Key: "remind", Bulk: true, Run: func(_ context.Context, ac ActionContext) error { ran = append(ran, ac.IDs...); return nil },
		}}}}}
		rows := invoiceRows()
		rows["invoices"] = append(rows["invoices"], map[string]any{"id": "inv-2", "number": "INV-2", "memo": "secret-memo-2", "status": "draft", "customer_id": "cus-1"})
		x := newTestUIExt(t, invoiceEntities(), rows, ext, withAPI(map[string]string{"invoices": "/api/invoices"}))
		ch := attachHideInvoice1Hook(t, x)
		ch.Hooks.RegisterHook(hook.AfterGet, func(_ context.Context, data any) error {
			if p, ok := data.(*hook.GetPayload); ok && p.Result != nil {
				p.Result["memo"] = "****"
			}
			return nil
		})
		ctx := bulkCtx("u1", nil)
		checkExportOmitsHidden(t, x, ctx, []string{"", "_id=inv-1&_id=inv-2"}, "secret-memo-2")
		checkBulkSkipsHidden(t, x, ctx, &ran, false)
		checkStepsSkipHidden(t, x, x.userCtx("/rec/invoices/inv-2", "", "u1"))
	})
}

func checkExportOmitsHidden(t *testing.T, x *testUI, ctx context.Context, queries []string, masked string) {
	t.Helper()
	for _, q := range queries {
		rec, _ := getExport(t, x, ctx, q)
		body := rec.Body.String()
		if rec.Code != http.StatusOK || strings.Contains(body, "INV-1") || !strings.Contains(body, "INV-2") || (masked != "" && strings.Contains(body, masked)) {
			t.Fatalf("export %q leaked: %d\n%s", q, rec.Code, body)
		}
	}
}

func checkBulkSkipsHidden(t *testing.T, x *testUI, ctx context.Context, ran *[]string, checkRecord bool) {
	t.Helper()
	if code, _ := postBulk(t, x, ctx, map[string]any{"action": "run:remind", "scope": "selected", "ids": []string{"inv-1", "inv-2"}}); code != http.StatusOK || slices.Contains(*ran, "inv-1") || !slices.Contains(*ran, "inv-2") {
		t.Fatalf("bulk run:remind leaked: code=%d ran=%v", code, *ran)
	}
	if checkRecord {
		*ran = nil
		if code, _ := postBulk(t, x, ctx, map[string]any{"action": "run:remind", "scope": "record", "ids": "inv-1"}); code == http.StatusOK || len(*ran) != 0 {
			t.Fatalf("record run:remind leaked: code=%d ran=%v", code, *ran)
		}
	}
}

func checkStepsSkipHidden(t *testing.T, x *testUI, stepCtx context.Context) {
	t.Helper()
	a := app.NewApp("rec")
	a.Register("/rec/invoices", &stepScreen{x: x, list: plainList}, nil)
	a.Register("/rec/invoices/:id", &stepScreen{x: x, list: plainList}, nil, app.InterceptFrom("/rec/invoices", app.ScreenDrawer))
	res, err := a.RenderOverlayResult(stepCtx, "/rec/invoices/inv-2", "/rec/invoices?sort=number", app.ScreenDrawer)
	if err != nil || strings.Contains(string(res.HTML), "/rec/invoices/inv-1") {
		t.Fatalf("drawer steps leaked hidden neighbour: err=%v\n%s", err, res.HTML)
	}
}

func checkBulkTrashedBeforeGet(t *testing.T) {
	x := deletedUI(t)
	if _, err := x.db.Exec(`INSERT INTO notes (id, name, status, deleted_at) VALUES ('n3', 'visible trash', 'open', CURRENT_TIMESTAMP)`); err != nil {
		t.Fatal(err)
	}
	ch, err := x.host.Crud(mustEntity(t, x, "notes"))
	if err != nil {
		t.Fatal(err)
	}
	ch.Hooks = hook.NewHookRegistry()
	ch.Hooks.RegisterHook(hook.BeforeGet, func(_ context.Context, data any) error {
		data.(*hook.GetPayload).AddWhere("status = $1", "open")
		return nil
	})
	ctx := bulkCtx("u1", nil)
	for _, id := range []string{"n2", "no-such"} {
		if code, out := postNotesBulkJSON(t, x, ctx, map[string]any{"action": "restore", "scope": "deleted", "ids": []string{id}}); code != http.StatusUnprocessableEntity {
			t.Fatalf("restore %q = %d %v, want 422", id, code, out)
		}
	}
	if code, out := postNotesBulkJSON(t, x, ctx, map[string]any{"action": "restore", "scope": "deleted", "ids": []string{"n3"}}); code != http.StatusOK || out["done"] != float64(1) {
		t.Fatalf("restore n3 = %d %v", code, out)
	}
}

func checkBulkEveryMatchBeforeGet(t *testing.T) {
	x, jobs, _ := guardedInvoices(t, entity.AccessControl{}, 150, Extensions{}, nil)
	attachHideInvoice1Hook(t, x)
	allIDs := invoiceIDs(t, x)
	visibleIDs := slices.DeleteFunc(slices.Clone(allIDs), func(id string) bool { return id == "inv-1" })
	ctx := bulkCtx("u1", nil)
	if code, out := postBulk(t, x, ctx, map[string]any{"action": "move:send", "scope": "every", "match": matchDigest(allIDs)}); code != http.StatusConflict {
		t.Fatalf("hidden digest = %d %v, want 409", code, out)
	}
	if code, out := postBulk(t, x, ctx, map[string]any{"action": "move:send", "scope": "every", "match": matchDigest(visibleIDs)}); code != http.StatusAccepted || out["count"] != float64(len(visibleIDs)) {
		t.Fatalf("visible digest = %d %v", code, out)
	}
	if jobID := jobs.queued[len(jobs.queued)-1].ID; slices.Contains(jobs.ids[jobID], "inv-1") {
		t.Fatalf("snapshot included hidden inv-1")
	}
}

func TestBulkSelectionHonorsBeforeGet(t *testing.T) {
	t.Run("trashed BeforeGet no oracle", checkBulkTrashedBeforeGet)
	t.Run("every match filters BeforeGet before digest and queue", checkBulkEveryMatchBeforeGet)
}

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

// --- Shared Core Helpers ---

var anyHref = regexp.MustCompile(`href="([^"]*)"`)

func parsedQuery(t *testing.T, href string) url.Values {
	t.Helper()
	_, query, _ := strings.Cut(href, "?")
	q, err := url.ParseQuery(strings.ReplaceAll(query, "&amp;", "&"))
	if err != nil {
		t.Fatalf("parse href %q: %v", href, err)
	}
	return q
}

func hrefWith(t *testing.T, html string, want func(url.Values) bool) url.Values {
	t.Helper()
	for _, m := range anyHref.FindAllStringSubmatch(html, -1) {
		if q := parsedQuery(t, m[1]); want(q) {
			return q
		}
	}
	return nil
}

func testPhrase(s string) i18n.Phrase {
	key := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			return r
		}
		return '_'
	}, s)
	return i18n.Define("entityui_test."+key, s)
}

func inSpanish(ctx context.Context) context.Context {
	return i18n.WithContext(ctx, i18n.Locale{Tag: "es"})
}

func captureLogs(t *testing.T, min slog.Level) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: min})))
	t.Cleanup(func() { slog.SetDefault(old) })
	return &buf
}

func usersPostsWorld(t *testing.T, userRows []map[string]any) *testUI {
	t.Helper()
	users := entity.EntityConfig{Fields: fields(schema.Field{Name: "name", Type: schema.String})}.WithTimestamps(false)
	posts := entity.EntityConfig{
		Fields: fields(
			schema.Field{Name: "title", Type: schema.String},
			schema.Field{Name: "author_id", Type: schema.Relation, To: "users"},
		),
		Relations: []entity.Relation{entity.BelongsTo("author", "users", "author_id")},
		Exposure:  &entity.ExposureConfig{Public: true},
	}.WithTimestamps(false)
	return newTestUI(t,
		map[string]entity.EntityConfig{"users": users, "posts": posts},
		map[string][]map[string]any{"users": userRows, "posts": {{"id": "pst-1", "title": "Hello", "author_id": "usr-7k2"}}},
	)
}

func eventsWorld(t *testing.T) *testUI {
	t.Helper()
	events := entity.EntityConfig{
		Fields: fields(schema.Field{Name: "kind", Type: schema.Enum, Values: []string{"click", "view"}}),
	}.WithTimestamps(false)
	return newTestUI(t,
		map[string]entity.EntityConfig{"events": events},
		map[string][]map[string]any{"events": {{"id": "e1", "kind": "click"}, {"id": "e2", "kind": "view"}}},
	)
}

func paymentsConfig() entity.EntityConfig {
	return entity.EntityConfig{
		Fields: fields(
			schema.Field{Name: "invoice_id", Type: schema.Relation, To: "invoices"},
			schema.Field{Name: "ref", Type: schema.String},
		),
		Relations: []entity.Relation{entity.BelongsTo("invoice", "invoices", "invoice_id")},
	}.WithTimestamps(false)
}

func invoicesConfig() entity.EntityConfig {
	return entity.EntityConfig{
		Fields:   fields(schema.Field{Name: "number", Type: schema.String}),
		Exposure: &entity.ExposureConfig{Public: true},
		Display:  &entity.DisplayConfig{Singular: "Invoice", Plural: "Invoices", TitleFields: []string{"number"}},
	}.WithTimestamps(false)
}

func fiveOrderRows() []map[string]any {
	rows := make([]map[string]any, 0, 5)
	for i, name := range []string{"aa&b1", "aa&b2", "aa&b3", "aa&b4", "aa&b5"} {
		rows = append(rows, map[string]any{"id": fmt.Sprintf("o%d", i+1), "name": name, "status": "open", "amount": "1", "memo": "m"})
	}
	return rows
}

// --- Ported Resource Security Baseline ---

func TestPortedRelationLabelRendersReadable(t *testing.T) {
	x := usersPostsWorld(t, []map[string]any{{"id": "usr-7k2", "name": "Jane Author"}})
	if html := listHTML(t, x.ui.List("posts"), x.userCtx("/posts", "", "u1")); !strings.Contains(html, "Jane Author") {
		t.Fatalf("readable relation did not resolve:\n%s", html)
	}
}

func TestPortedGatedRelationMutedNeverRawID(t *testing.T) {
	x := usersPostsWorld(t, []map[string]any{{"id": "usr-7k2", "name": "Jane Author"}})
	html := listHTML(t, x.ui.List("posts"), x.ctx("/posts", ""))
	if !strings.Contains(html, "Hello") || strings.Contains(html, "Jane Author") || strings.Contains(html, "usr-7k2") {
		t.Fatalf("gated relation leaked or hid row:\n%s", html)
	}
}

func TestPortedStatsRefuseGatedEntity(t *testing.T) {
	x := eventsWorld(t)
	ctx := x.ctx("/dash", "")
	if got := x.ui.StatValue(ctx, "events", "count", "", "", ""); got != "—" {
		t.Errorf("StatValue = %q, want —", got)
	}
	if bars := x.ui.GroupBars(ctx, "events", "kind"); len(bars) != 0 {
		t.Errorf("GroupBars leaked %v", bars)
	}
}

func TestPortedStatsCountReadableEntity(t *testing.T) {
	x := eventsWorld(t)
	ctx := x.userCtx("/dash", "", "u1")
	if got := x.ui.StatValue(ctx, "events", "count", "", "", ""); got != "2" {
		t.Errorf("StatValue = %q, want 2", got)
	}
	if bars := x.ui.GroupBars(ctx, "events", "kind"); len(bars) != 2 {
		t.Fatalf("GroupBars = %d, want 2", len(bars))
	}
}

func TestPortedCreateFormHidesGatedOptions(t *testing.T) {
	users := entity.EntityConfig{Fields: fields(schema.Field{Name: "name", Type: schema.String})}.WithTimestamps(false)
	notes := entity.EntityConfig{
		Fields: fields(
			schema.Field{Name: "title", Type: schema.String},
			schema.Field{Name: "owner_id", Type: schema.Relation, To: "users"},
		),
		Relations: []entity.Relation{entity.BelongsTo("owner", "users", "owner_id")},
		Exposure:  &entity.ExposureConfig{Public: true},
	}.WithTimestamps(false)
	x := newTestUI(t,
		map[string]entity.EntityConfig{"users": users, "notes": notes},
		map[string][]map[string]any{"users": {{"id": "usr-9q", "name": "Jane Author"}}},
		withAPI(map[string]string{"notes": "/api/notes"}),
	)
	render := func(ctx context.Context) string { return string(x.ui.Create("notes").Base("/notes").RenderCtx(ctx)) }
	anon := render(x.ctx("/notes/create", ""))
	if !strings.Contains(anon, `name="title"`) || strings.Contains(anon, "Jane Author") || strings.Contains(anon, `value="usr-9q"`) {
		t.Fatalf("create form leaked gated options or failed:\n%s", anon)
	}
	if signed := render(x.userCtx("/notes/create", "", "u1")); !strings.Contains(signed, "Jane Author") {
		t.Fatalf("readable relation options vanished:\n%s", signed)
	}
}

func TestPortedRelatedTabGatedEntityNoRows(t *testing.T) {
	x := newTestUI(t,
		map[string]entity.EntityConfig{"invoices": invoicesConfig(), "payments": paymentsConfig()},
		map[string][]map[string]any{
			"invoices": {{"id": "inv-9", "number": "INV-9"}},
			"payments": {{"id": "pay-1", "invoice_id": "inv-9", "ref": "PAY-77"}},
		},
	)
	render := func(ctx context.Context) string {
		return string(x.ui.Record("invoices", "inv-9").Base("/eui/invoices").Related("payments").RenderCtx(ctx))
	}
	anon := render(x.ctx("/eui/invoices/inv-9", "?tab=related"))
	if !strings.Contains(anon, "INV-9") || strings.Contains(anon, "PAY-77") || strings.Contains(anon, "?tab=related") {
		t.Fatalf("gated related entity leaked:\n%s", anon)
	}
	signed := render(x.userCtx("/eui/invoices/inv-9", "?tab=related", "u1"))
	if !strings.Contains(signed, "PAY-77") || tabBadge(t, signed, "related") != "1" {
		t.Fatalf("readable related entity vanished:\n%s", signed)
	}
}

func TestPortedGatedRelationInRelatedList(t *testing.T) {
	build := func(plans entity.EntityConfig) string {
		t.Helper()
		payments := paymentsConfig()
		payments.Fields = append(payments.Fields, schema.Field{Name: "plan_id", Type: schema.Relation, To: "plans"})
		x := newTestUI(t,
			map[string]entity.EntityConfig{"invoices": invoicesConfig(), "payments": payments, "plans": plans},
			map[string][]map[string]any{
				"invoices": {{"id": "inv-9", "number": "INV-9"}},
				"payments": {{"id": "pay-1", "invoice_id": "inv-9", "ref": "PAY-77", "plan_id": "pln-3x"}},
				"plans":    {{"id": "pln-3x", "name": "Enterprise"}},
			},
		)
		return string(x.ui.Record("invoices", "inv-9").Base("/eui/invoices").Related("payments").
			RenderCtx(x.userCtx("/eui/invoices/inv-9", "?tab=related", "u1")))
	}
	gated := build(entity.EntityConfig{
		Fields:   fields(schema.Field{Name: "name", Type: schema.String}),
		Exposure: &entity.ExposureConfig{Access: entity.AccessControl{Read: "plans:read"}},
	}.WithTimestamps(false))
	if !strings.Contains(gated, "PAY-77") || strings.Contains(gated, "Enterprise") || strings.Contains(gated, "pln-3x") {
		t.Fatalf("gated relation in related list failed:\n%s", gated)
	}
	open := build(entity.EntityConfig{Fields: fields(schema.Field{Name: "name", Type: schema.String})}.WithTimestamps(false))
	if !strings.Contains(open, "Enterprise") {
		t.Fatalf("readable relation in related list lost label:\n%s", open)
	}
}

func checkListHrefCarry(t *testing.T, query, search string, rows []map[string]any, expectPage2 bool) {
	t.Helper()
	x := newTestUI(t, map[string]entity.EntityConfig{"orders": ordersConfig()}, map[string][]map[string]any{"orders": rows})
	html := listHTML(t, x.ui.List("orders").PageSize(4), x.ctx("/orders", query))
	if strings.Contains(html, "%!") {
		t.Errorf("SECURITY: [fmt-carry] href carries fmt directive: %s", html[:min(len(html), 400)])
	}
	sortHref := hrefWith(t, html, func(q url.Values) bool { return q.Get("sort") == "name" && len(q["sort"]) == 1 })
	if sortHref == nil || sortHref.Get("q") != search {
		t.Fatalf("sort href = %v, want q=%q", sortHref, search)
	}
	if !expectPage2 {
		return
	}
	pq := hrefWith(t, html, func(q url.Values) bool { return q.Get("page") == "2" })
	if pq == nil || pq.Get("q") != search {
		t.Fatalf("page-2 href = %v, want q=%q", pq, search)
	}
}

func TestPortedListHrefsKeepRequestValues(t *testing.T) {
	t.Run("search-amp", func(t *testing.T) {
		checkListHrefCarry(t, "?q=a%26b", "a&b", fiveOrderRows(), true)
	})
	t.Run("search-percent", func(t *testing.T) {
		rows := fiveOrderRows()
		for i, r := range rows {
			r["name"] = fmt.Sprintf("50%% off %d", i+1)
		}
		checkListHrefCarry(t, "?q=50%25+off", "50% off", rows, false)
	})
}

func TestPortedPagerKeepsActiveSort(t *testing.T) {
	x := newTestUI(t, map[string]entity.EntityConfig{"orders": ordersConfig()}, map[string][]map[string]any{"orders": fiveOrderRows()})
	html := listHTML(t, x.ui.List("orders").PageSize(4), x.ctx("/orders", "?sort=name&dir=desc"))
	pq := hrefWith(t, html, func(q url.Values) bool { return q.Get("page") == "2" })
	if pq == nil || pq.Get("sort") != "name" || pq.Get("dir") != "desc" || len(pq["sort"]) != 1 || len(pq["dir"]) != 1 {
		t.Fatalf("page-2 href lost active sort: %v", pq)
	}
}

func TestPortedPageBoundsLandInsideRun(t *testing.T) {
	rows := []map[string]any{
		{"id": "o1", "name": "alpha", "status": "open", "amount": "1", "memo": "m"},
		{"id": "o2", "name": "zeta", "status": "paid", "amount": "2", "memo": "m"},
	}
	for _, tc := range []struct{ query, want, gone string }{
		{fmt.Sprintf("?page=%d", math.MaxInt/2+3), "zeta", "alpha"},
		{"?page=0", "alpha", "zeta"},
		{"?page=-3", "alpha", "zeta"},
	} {
		t.Run(tc.query, func(t *testing.T) {
			x := newTestUI(t, map[string]entity.EntityConfig{"orders": ordersConfig()}, map[string][]map[string]any{"orders": rows})
			html := listHTML(t, x.ui.List("orders").PageSize(1), x.ctx("/orders", tc.query))
			if !strings.Contains(html, ">"+tc.want+"<") || strings.Contains(html, ">"+tc.gone+"<") {
				t.Errorf("%q rendered wrong page:\n%s", tc.query, html[:min(len(html), 400)])
			}
		})
	}
}

func TestPortedEnumFacetBindsStringTrue(t *testing.T) {
	cfg := ordersConfig()
	cfg.Fields[1] = schema.Field{Name: "status", Type: schema.Enum, Values: []string{"true", "draft"}, Default: "draft"}
	cfg.Display = &entity.DisplayConfig{Facets: []string{"status"}}
	x := newTestUI(t, map[string]entity.EntityConfig{"orders": cfg}, map[string][]map[string]any{"orders": {
		{"id": "o1", "name": "alpha", "status": "true", "amount": "1", "memo": "m"},
		{"id": "o2", "name": "zeta", "status": "draft", "amount": "2", "memo": "m"},
	}})
	html := listHTML(t, x.ui.List("orders"), x.ctx("/orders", "?f_status=true"))
	if !strings.Contains(html, "alpha") || strings.Contains(html, "zeta") {
		t.Fatalf("enum facet true failed:\n%s", html)
	}
}

func findBoolInputs(body, name string) (hidden, box string) {
	for _, seg := range strings.Split(body, "<input") {
		if !strings.Contains(seg, `name="`+name+`"`) {
			continue
		}
		if strings.Contains(seg, `type="hidden"`) {
			hidden = seg
		}
		if strings.Contains(seg, `type="checkbox"`) {
			box = seg
		}
	}
	return hidden, box
}

func TestPortedFormBoolSubmitsTrueFalse(t *testing.T) {
	cfg := ordersConfig()
	cfg.Fields = append(cfg.Fields, schema.Field{Name: "notify", Type: schema.Bool})
	x := newTestUI(t, map[string]entity.EntityConfig{"orders": cfg}, nil, withAPI(map[string]string{"orders": "/api/orders"}))
	for _, tc := range []struct {
		query   string
		checked bool
	}{{"?prefill_notify=true", true}, {"", false}} {
		body := string(x.ui.Create("orders").Base("/orders").RenderCtx(x.userCtx("/orders/create", tc.query, "u1")))
		hidden, box := findBoolInputs(body, "notify")
		if !strings.Contains(hidden, `value="false"`) || !strings.Contains(box, `value="true"`) || strings.Contains(box, "checked") != tc.checked {
			t.Fatalf("query %q: hidden=%q box=%q checked=%v", tc.query, hidden, box, tc.checked)
		}
	}
}

func TestPortedRelationFacetOptionsSorted(t *testing.T) {
	names := map[string]string{
		"u1": "Grace Hopper", "u2": "Ada Lovelace", "u3": "Edsger Dijkstra",
		"u4": "Blaise Pascal", "u5": "Alan Turing", "u6": "Cain",
	}
	var users []map[string]any
	for _, id := range []string{"u1", "u2", "u3", "u4", "u5", "u6"} {
		users = append(users, map[string]any{"id": id, "name": names[id]})
	}
	posts := entity.EntityConfig{
		Fields:    fields(schema.Field{Name: "title", Type: schema.String}, schema.Field{Name: "author_id", Type: schema.Relation, To: "users"}),
		Relations: []entity.Relation{entity.BelongsTo("author", "users", "author_id")},
		Exposure:  &entity.ExposureConfig{Public: true},
		Display:   &entity.DisplayConfig{Facets: []string{"author_id"}},
	}.WithTimestamps(false)
	x := newTestUI(t,
		map[string]entity.EntityConfig{"users": entity.EntityConfig{Fields: fields(schema.Field{Name: "name", Type: schema.String})}.WithTimestamps(false), "posts": posts},
		map[string][]map[string]any{"users": users, "posts": {{"id": "p1", "title": "Hello", "author_id": "u2"}}},
	)
	first := listHTML(t, x.ui.List("posts"), x.userCtx("/posts", "", "u1"))
	if second := listHTML(t, x.ui.List("posts"), x.userCtx("/posts", "", "u1")); first != second {
		t.Fatalf("two renders differ")
	}
	opts := regexp.MustCompile(`<option[^>]*value="(u\d)"[^>]*>([^<]*)</option>`).FindAllStringSubmatch(first, -1)
	if len(opts) != len(names) {
		t.Fatalf("facet options = %d, want %d", len(opts), len(names))
	}
	for i := 1; i < len(opts); i++ {
		if opts[i][2] < opts[i-1][2] {
			t.Errorf("facet options unsorted: %q before %q", opts[i-1][2], opts[i][2])
		}
	}
}

func TestPortedUnknownVariantRendersSecondary(t *testing.T) {
	entities := invoiceEntities()
	inv := entities["invoices"]
	inv.States.Transitions = append(inv.States.Transitions, entity.Transition{Key: "bogus", From: []string{"draft"}, To: "paid", Variant: "bogus"})
	entities["invoices"] = inv
	x := newTestUI(t, entities, invoiceRows(), withAPI(map[string]string{"invoices": "/api/invoices", "payments": "/api/payments", "customers": "/api/customers"}))
	body := renderRecord(t, x, "inv-1", nil)
	btn := regexp.MustCompile(`<button[^>]*transitions/bogus[^>]*>`).FindString(body)
	if btn == "" || !strings.Contains(btn, "fui-button--secondary") || strings.Contains(btn, "fui-button--primary") {
		t.Errorf("bogus variant button = %q", btn)
	}
}

func TestPortedActionsCarryErrorToast(t *testing.T) {
	x := newInvoiceUI(t)
	body := renderRecord(t, x, "inv-1", func(b *RecordBuilder) { b.Delete() })
	for _, want := range []string{`data-cui-rpc-error-toast="Could not send."`, `data-cui-rpc-error-toast="Could not delete this Invoice."`} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %s:\n%s", want, body)
		}
	}
}

func TestPortedHeadingShiftsTitleAndEmpty(t *testing.T) {
	x := newTestUI(t, map[string]entity.EntityConfig{"orders": ordersConfig()}, nil)
	html := listHTML(t, x.ui.List("orders").Heading("Overdue", 2), x.ctx("/orders", ""))
	if !strings.Contains(html, "<h2") || !strings.Contains(html, "<h3") || strings.Contains(html, "<h1") {
		t.Errorf("HeadingLevel 2 failed:\n%s", html)
	}
}

// --- Composite Titles ---

func subscriptionUI(t *testing.T, plansExposure *entity.ExposureConfig) *testUI {
	t.Helper()
	public := &entity.ExposureConfig{Public: true}
	return newTestUI(t,
		map[string]entity.EntityConfig{
			"customers": {Fields: fields(schema.Field{Name: "name", Type: schema.String}), Exposure: public},
			"plans":     {Fields: fields(schema.Field{Name: "name", Type: schema.String}), Exposure: plansExposure},
			"subscriptions": {
				Fields: fields(
					schema.Field{Name: "customer_id", Type: schema.Relation, To: "customers"},
					schema.Field{Name: "plan_id", Type: schema.Relation, To: "plans"},
					schema.Field{Name: "seats", Type: schema.Int},
				),
				Exposure: public,
				Display:  &entity.DisplayConfig{TitleFields: []string{"customer_id", "plan_id"}},
			},
			"invoices": {
				Fields:   fields(schema.Field{Name: "number", Type: schema.String}, schema.Field{Name: "subscription_id", Type: schema.Relation, To: "subscriptions"}),
				Exposure: public,
			},
		},
		map[string][]map[string]any{
			"customers":     {{"id": "c1", "name": "Ada Lovelace"}, {"id": "c2", "name": "Grace Hopper"}},
			"plans":         {{"id": "p1", "name": "Pro"}, {"id": "p2", "name": "Team"}},
			"subscriptions": {{"id": "s1", "customer_id": "c1", "plan_id": "p1", "seats": 3}, {"id": "s2", "customer_id": "c2", "plan_id": "p2", "seats": 9}, {"id": "s3", "customer_id": "c1", "plan_id": "p2", "seats": 1}},
			"invoices":      {{"id": "i1", "number": "INV-1", "subscription_id": "s1"}},
		},
		withAPI(map[string]string{"customers": "/api/customers", "plans": "/api/plans", "subscriptions": "/api/subscriptions", "invoices": "/api/invoices"}),
	)
}

func TestTitleJoinsRelationTitles(t *testing.T) {
	x := subscriptionUI(t, &entity.ExposureConfig{Public: true})
	ctx := x.ctx("/subscriptions/s1", "")
	if got, ok := x.ui.RecordTitle(ctx, "subscriptions", "s1"); !ok || got != "Ada Lovelace · Pro" {
		t.Fatalf("RecordTitle = %q, %v", got, ok)
	}
	if got, _ := x.ui.SnapshotTitle(ctx, "subscriptions", map[string]any{"id": "s9", "customer_id": "c2", "plan_id": "p1"}); got != "Grace Hopper · Pro" {
		t.Fatalf("SnapshotTitle = %q", got)
	}
	if h := string(x.ui.Record("subscriptions", "s1").RenderCtx(ctx)); !strings.Contains(h, "Ada Lovelace · Pro</h1>") {
		t.Fatalf("record heading missing composite title:\n%s", h)
	}
}

func TestTitleDropsRefusedPart(t *testing.T) {
	x := subscriptionUI(t, nil)
	if got, ok := x.ui.RecordTitle(x.ctx("/subscriptions/s1", ""), "subscriptions", "s1"); !ok || got != "Ada Lovelace" {
		t.Fatalf("RecordTitle = %q, %v; want Ada Lovelace", got, ok)
	}
}

func TestTitlePageReadsOncePerPart(t *testing.T) {
	x := subscriptionUI(t, &entity.ExposureConfig{Public: true})
	ch, err := x.host.Crud(mustEntity(t, x, "plans"))
	if err != nil {
		t.Fatal(err)
	}
	reads := 0
	ch.Hooks = hook.NewHookRegistry()
	ch.Hooks.RegisterHook(hook.AfterList, func(context.Context, any) error { reads++; return nil })
	h := listHTML(t, x.ui.List("subscriptions").Bulk(), x.ctx("/subscriptions", ""))
	for _, want := range []string{"Actions for Ada Lovelace · Pro", "Actions for Grace Hopper · Team", "Select Ada Lovelace · Team"} {
		if !strings.Contains(h, want) {
			t.Errorf("list missing %q", want)
		}
	}
	if reads != 2 {
		t.Errorf("plans read %d times, want 2", reads)
	}
	if inv := listHTML(t, x.ui.List("invoices"), x.ctx("/invoices", "")); !strings.Contains(inv, "Ada Lovelace · Pro") {
		t.Errorf("subscription cell not composite title:\n%s", inv)
	}
}

func TestTitleFollowsOneHop(t *testing.T) {
	public := &entity.ExposureConfig{Public: true}
	x := newTestUI(t,
		map[string]entity.EntityConfig{
			"teams":  {Fields: fields(schema.Field{Name: "lead_id", Type: schema.Relation, To: "people"}, schema.Field{Name: "code", Type: schema.String}), Exposure: public, Display: &entity.DisplayConfig{TitleFields: []string{"lead_id", "code"}}},
			"people": {Fields: fields(schema.Field{Name: "team_id", Type: schema.Relation, To: "teams"}, schema.Field{Name: "name", Type: schema.String}), Exposure: public, Display: &entity.DisplayConfig{TitleFields: []string{"name", "team_id"}}},
		},
		map[string][]map[string]any{"teams": {{"id": "t1", "code": "CORE"}}, "people": {{"id": "h1", "name": "Hedy"}}},
		withAPI(map[string]string{"teams": "/api/teams", "people": "/api/people"}),
	)
	for _, q := range []string{`UPDATE teams SET lead_id = 'h1' WHERE id = 't1'`, `UPDATE people SET team_id = 't1' WHERE id = 'h1'`} {
		if _, err := x.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	ctx := x.ctx("/teams/t1", "")
	if got, _ := x.ui.RecordTitle(ctx, "teams", "t1"); got != "Hedy · CORE" {
		t.Fatalf("team title = %q", got)
	}
	if got, _ := x.ui.RecordTitle(ctx, "people", "h1"); got != "Hedy · CORE" {
		t.Fatalf("person title = %q", got)
	}
}

// --- Core Extensions, Panic Safety, Locale Formatting, Enum Tone & Bounds ---

func sweepKindUI(t *testing.T, k Kind, mutate func(*Extensions)) *testUI {
	t.Helper()
	cfg := dealsConfig()
	cfg.Display.Fields["name"] = entity.FieldDisplay{Input: "probe"}
	ext := Extensions{Kinds: map[string]Kind{"probe": k}}
	x := newTestUIExt(t, map[string]entity.EntityConfig{"deals": cfg},
		map[string][]map[string]any{"deals": {{"id": "d1", "name": "alpha", "amount": "1", "fee": "0"}}},
		ext, withAPI(map[string]string{"deals": "/api/deals"}))
	if mutate != nil {
		mutate(&ext)
	}
	return x
}

func TestSweepCoreSlotPanicLogsTypeOnly(t *testing.T) {
	buf := captureLogs(t, slog.LevelDebug)
	x := sweepKindUI(t, Kind{Cell: func(CellContext) render.HTML { panic("secret-cell-text") }}, nil)
	body := string(x.ui.List("deals").Base("/deals").Columns("name", "amount").RenderCtx(x.userCtx("/deals", "", "u1")))
	if strings.Contains(body, "secret-cell-text") || strings.Contains(buf.String(), "secret-cell-text") || !strings.Contains(buf.String(), "slot panicked") {
		t.Fatalf("panic handling failed:\nbody: %s\nlog: %s", body, buf.String())
	}
}

func TestSweepCoreKindTextPanicIsEmpty(t *testing.T) {
	buf := captureLogs(t, slog.LevelDebug)
	x := sweepKindUI(t, Kind{
		Cell: func(cc CellContext) render.HTML { return render.HTML(fieldtext.Cell(cc.Value)) },
		Text: func(CellContext) string { panic("secret-text") },
	}, nil)
	body := string(x.ui.List("deals").Base("/deals").Columns("name", "amount").RenderCtx(x.userCtx("/deals", "", "u1")))
	if strings.Contains(body, "secret-text") || strings.Contains(buf.String(), "secret-text") || !strings.Contains(body, ">d1<") {
		t.Fatalf("kind Text panic failed:\nbody: %s\nlog: %s", body, buf.String())
	}
}

func TestSweepCoreNewRefusesBadFilesURL(t *testing.T) {
	for _, bad := range []string{"uploads/", "/uploads", "//evil.example/", "https://evil.example/"} {
		x := newTestHost(t, map[string]entity.EntityConfig{"deals": dealsConfig()}, nil)
		if _, err := New(x.host, Extensions{FilesURL: bad}); err == nil {
			t.Errorf("New accepted FilesURL %q", bad)
		}
	}
	x := newTestHost(t, map[string]entity.EntityConfig{"deals": dealsConfig()}, nil)
	if _, err := New(x.host, Extensions{FilesURL: "/uploads/"}); err != nil {
		t.Fatalf("New refused /uploads/: %v", err)
	}
}

func TestSweepCoreNewClonesExtensions(t *testing.T) {
	x := sweepKindUI(t, Kind{Cell: func(cc CellContext) render.HTML { return render.HTML("<b>" + fieldtext.Cell(cc.Value) + "</b>") }}, func(ext *Extensions) {
		ext.Kinds["probe"] = Kind{Cell: func(CellContext) render.HTML { return "MUTATED" }}
	})
	if body := string(x.ui.List("deals").Base("/deals").Columns("name", "amount").RenderCtx(x.userCtx("/deals", "", "u1"))); strings.Contains(body, "MUTATED") {
		t.Fatalf("caller mutation reached screen:\n%s", body)
	}
}

func TestSweepCoreNewRefusesBuiltinTabKey(t *testing.T) {
	for _, key := range builtinTabs {
		x := newTestHost(t, map[string]entity.EntityConfig{"deals": dealsConfig()}, nil)
		ext := Extensions{Entities: map[string]Extension{"deals": {Tabs: []Tab{{Key: key, Build: func(TabContext) (component.Component, error) { return nil, nil }}}}}}
		if _, err := New(x.host, ext); err == nil {
			t.Errorf("New accepted builtin tab key %q", key)
		}
	}
}

func TestNewNamesTheBrokenExtension(t *testing.T) {
	onInvoices := func(x Extension) Extensions { return Extensions{Entities: map[string]Extension{"invoices": x}} }
	build := func(TabContext) (component.Component, error) { return nil, nil }
	run := func(context.Context, ActionContext) error { return nil }
	cases := map[string]Extensions{
		`kind "Bad Kind" is not a key`:                     {Kinds: map[string]Kind{"Bad Kind": {}}},
		`kind "empty" has neither Input nor Cell`:          {Kinds: map[string]Kind{"empty": {}}},
		`extension for unknown entity "ghosts"`:            {Entities: map[string]Extension{"ghosts": {}}},
		`view func "ghost" names no view in Display.Views`: onInvoices(Extension{Views: map[string]ViewFunc{"ghost": {Show: func(context.Context) bool { return true }}}}),
		`view func "open" sets neither Filter nor Show`:    onInvoices(Extension{Views: map[string]ViewFunc{"open": {}}}),
		`tab key "Bad Key" is not a key`:                   onInvoices(Extension{Tabs: []Tab{{Key: "Bad Key", Build: build}}}),
		`duplicate tab "extra"`:                            onInvoices(Extension{Tabs: []Tab{{Key: "extra", Build: build}, {Key: "extra", Build: build}}}),
		`tab "extra" has no Build`:                         onInvoices(Extension{Tabs: []Tab{{Key: "extra"}}}),
		`action key "Bad Key" is not a key`:                onInvoices(Extension{Actions: []Action{{Key: "Bad Key", Run: run}}}),
		`action "resend" has no Run`:                       onInvoices(Extension{Actions: []Action{{Key: "resend"}}}),
	}
	for _, want := range slices.Sorted(maps.Keys(cases)) {
		ents := invoiceEntities()
		ents["invoices"].Display.Views = []entity.ListView{{Key: "open", Where: `status = "open"`}}
		if _, err := New(newTestHost(t, ents, nil).host, cases[want]); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("New err = %v, want %q", err, want)
		}
	}
}

func TestNewAndCheckEntityRefuseUnknownInputsAndFilterlessViews(t *testing.T) {
	plain := newInvoiceUI(t)
	if err := plain.ui.CheckEntity(mustEntity(t, plain, "invoices")); err != nil {
		t.Fatalf("CheckEntity refused the fixture: %v", err)
	}
	for want, tune := range map[string]func(*entity.DisplayConfig){
		`field "memo": input "sparkle" names no kind`:            func(d *entity.DisplayConfig) { d.Fields["memo"] = entity.FieldDisplay{Input: "sparkle"} },
		`view "mine" has no where and no registered filter func`: func(d *entity.DisplayConfig) { d.Views = []entity.ListView{{Key: "mine"}} },
	} {
		ents := invoiceEntities()
		tune(ents["invoices"].Display)
		x := newTestHost(t, ents, nil)
		if _, err := New(x.host, Extensions{}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("New err = %v, want %q", err, want)
		}
		if err := plain.ui.CheckEntity(mustEntity(t, x, "invoices")); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("CheckEntity err = %v, want %q", err, want)
		}
	}
}

func TestBulkJobAPIsRefuseAMissingStoreAndReportFailures(t *testing.T) {
	ctx, plain := context.Background(), newInvoiceUI(t)
	_, resumeErr := plain.ui.ResumeBulkJobs(ctx, time.Minute)
	_, pruneErr := plain.ui.PruneBulkJobs(ctx, time.Minute)
	for want, err := range map[string]error{
		"RunBulkJob needs Extensions.Jobs":                plain.ui.RunBulkJob(ctx, "j1"),
		"ResumeBulkJobs needs Extensions.Jobs":            resumeErr,
		"PruneBulkJobs needs a host that keeps snapshots": pruneErr,
	} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("err = %v, want %q", err, want)
		}
	}
	r := newRemindJob(t)
	if _, err := r.x.ui.PruneBulkJobs(ctx, -time.Second); err == nil || !strings.Contains(err.Error(), "keep -1s is negative") {
		t.Errorf("negative keep: %v", err)
	}
	if err := r.x.ui.RunBulkJob(ctx, "absent"); err == nil || err.Error() != "no such job" {
		t.Errorf("unknown job: %v", err)
	}
	r.mb.jobs["ghost"] = BulkJob{ID: "ghost", Entity: "ghosts", Status: BulkQueued}
	if err := r.x.ui.RunBulkJob(ctx, "ghost"); err == nil || len(r.runs) != 0 {
		t.Errorf("a job for an unknown entity ran: err=%v runs=%v", err, r.runs)
	}
	r.mb.failEnqueue = errors.New("queue down")
	if n, err := r.x.ui.ResumeBulkJobs(ctx, 0); n != 0 || err == nil || !strings.Contains(err.Error(), "resume bulk job ghost: queue down") || r.mb.enqueued["ghost"] {
		t.Errorf("failed enqueue: n=%d err=%v enqueued=%v", n, err, r.mb.enqueued)
	}
}

func TestBulkBodyAndBooleanSetActions(t *testing.T) {
	var body bulkBody
	if err := json.Unmarshal([]byte(`{"ids":{"a":1}}`), &body); err == nil || !strings.Contains(err.Error(), "want a string or a list of strings") {
		t.Errorf("ids object: %v", err)
	}
	if err := json.Unmarshal([]byte(`{"ids":"a","page":["b","c"]}`), &body); err != nil || !slices.Equal(body.IDs, []string{"a"}) || !slices.Equal(body.Page, []string{"b", "c"}) {
		t.Errorf("ids=%v page=%v err=%v", body.IDs, body.Page, err)
	}
	if got := refuse(http.StatusUnprocessableEntity, reasonBulkOverCap, map[string]any{"cap": 7}).Error(); !strings.Contains(got, "7") {
		t.Errorf("refusal text %q does not carry its cap", got)
	}
	ents := invoiceEntities()
	inv := ents["invoices"]
	inv.Fields = append(inv.Fields, schema.Field{Name: "flagged", Type: schema.Bool})
	ents["invoices"] = inv
	x := newTestUI(t, ents, invoiceRows(), withAPI(map[string]string{"invoices": "/api/invoices"}))
	m, err := x.ui.meta("invoices")
	if err != nil {
		t.Fatal(err)
	}
	on, found := findBulkAction(bulkSetActions(context.Background(), m), "set:flagged:true")
	off, _ := findBulkAction(bulkSetActions(context.Background(), m), "set:flagged:false")
	if !found || on.value != true || off.value != false || !strings.Contains(on.label, i18nui.EntityYes.English()) || !strings.Contains(off.label, i18nui.EntityNo.English()) {
		t.Errorf("boolean set actions: on=%+v off=%+v", on, off)
	}
	for scope, wantCode := range map[string]int{"page": http.StatusOK, "nowhere": http.StatusUnprocessableEntity} {
		code, out := postBulk(t, x, bulkCtx("u1", nil), map[string]any{"action": "set:flagged:true", "scope": scope, "page": []string{"inv-1"}})
		if code != wantCode {
			t.Errorf("scope %q: status %d (%v), want %d", scope, code, out, wantCode)
		}
	}
	var flagged bool
	if err := x.db.QueryRow(`SELECT flagged FROM invoices WHERE id = 'inv-1'`).Scan(&flagged); err != nil || !flagged {
		t.Errorf("flagged = %v, %v", flagged, err)
	}
	if code, out := postBulk(t, x, bulkCtx("u1", nil), map[string]any{"action": "set:flagged:true", "scope": "selected"}); code != http.StatusUnprocessableEntity {
		t.Errorf("empty selection: status %d (%v)", code, out)
	}
}

func TestSweepCoreKindCellIsNotElevated(t *testing.T) {
	ran, leaked := false, false
	var x *testUI
	ext := Extensions{Kinds: map[string]Kind{"probe": {Cell: func(cc CellContext) render.HTML {
		ran = true
		if _, ok := x.ui.Count(cc.Ctx, "invoices", ""); ok {
			leaked = true
		}
		return render.HTML(fieldtext.Cell(cc.Value))
	}}}}
	ents := invoiceEntities()
	inv := ents["invoices"]
	inv.Exposure = &entity.ExposureConfig{Access: entity.AccessControl{Read: "invoices:read"}}
	inv.Display.Fields["memo"] = entity.FieldDisplay{Input: "probe"}
	ents["invoices"] = inv
	x = newTestUIExt(t, ents, invoiceRows(), ext, withAPI(map[string]string{"invoices": "/api/invoices"}))
	policy := access.NewRolePolicy()
	policy.Register("invoices:read")
	x.ui.List("invoices").Base("/invoices").Columns("number", "memo").RenderCtx(elevatedClerk(x, policy, "/invoices", ""))
	if !ran || leaked {
		t.Fatalf("ran=%v leaked=%v", ran, leaked)
	}
}

func TestFloatCellIsPlainDecimal(t *testing.T) {
	if got := fieldtext.Cell(1e6); got != "1000000" {
		t.Errorf("fieldtext.Cell(1e6) = %q", got)
	}
	if got := fieldtext.Cell(float32(0.5)); got != "0.5" {
		t.Errorf("fieldtext.Cell(0.5) = %q", got)
	}
	en := i18n.WithContext(context.Background(), i18n.Locale{Tag: "en"})
	if got := decimal(en, schema.Field{Type: schema.Float}, fieldtext.Cell(1e6)); got != "1,000,000.00" {
		t.Errorf("decimal(1e6) = %q", got)
	}
}

func TestIntCellUsesLocaleDigits(t *testing.T) {
	ar := i18n.WithContext(context.Background(), i18n.Locale{Tag: "ar-EG"})
	if got := integer(ar, "2026"); got != "٢٠٢٦" {
		t.Errorf("ar-EG = %q", got)
	}
	if got := integer(nil, "2026"); got != "2026" {
		t.Errorf("en = %q", got)
	}
	if got := integer(ar, "not a number"); got != "not a number" {
		t.Errorf("non-int = %q", got)
	}
}

func TestDecimalShowsColumnScale(t *testing.T) {
	en := context.Background()
	plain := schema.Field{Name: "amount", Type: schema.Decimal}
	cents := schema.Field{Name: "amount", Type: schema.Decimal, RawType: "numeric(10, 2)"}
	whole := schema.Field{Name: "amount", Type: schema.Decimal, RawType: "DECIMAL(12,0)"}
	small := schema.Field{Name: "amount", Type: schema.Decimal, RawType: "NUMERIC(3,5)"}
	ratio := schema.Field{Name: "ratio", Type: schema.Float}
	for _, tc := range []struct {
		f        schema.Field
		in, want string
	}{
		{plain, "0.0049", "0.0049"}, {plain, "10.5", "10.50"}, {plain, "1.23456", "1.2346"},
		{cents, "0.0049", "0.00"}, {cents, "19.5", "19.50"},
		{whole, "7.6", "8"}, {small, "0.00123", "0.00123"}, {ratio, "0.125", "0.125"},
	} {
		if got := decimal(en, tc.f, tc.in); got != tc.want {
			t.Errorf("decimal(%s %q) = %q, want %q", tc.f.RawType, tc.in, got, tc.want)
		}
	}
}

func TestListShowsFourPlaceDecimal(t *testing.T) {
	rows := ordersRows()
	rows[0]["amount"] = "0.0049"
	x := newTestUI(t, map[string]entity.EntityConfig{"orders": ordersConfig()}, map[string][]map[string]any{"orders": rows})
	if html := listHTML(t, x.ui.List("orders"), x.ctx("/orders", "")); !strings.Contains(html, "0.0049") {
		t.Errorf("list rounded 0.0049:\n%s", html)
	}
	inv := invoiceRows()
	inv["invoices"][0]["amount"] = "0.0049"
	y := newTestUI(t, invoiceEntities(), inv, withAPI(map[string]string{"invoices": "/api/invoices"}))
	if body := renderRecord(t, y, "inv-1", nil); !strings.Contains(body, "0.0049") {
		t.Errorf("record rounded 0.0049:\n%s", body)
	}
}

func TestExtensionLabelsTranslate(t *testing.T) {
	tab, panel, action := testPhrase("Shipping notes"), testPhrase("Billing card"), testPhrase("Send again")
	cat := i18n.NewMapCatalog()
	cat.Set("es", tab.Key(), i18n.Message{Text: "Notas de envío"})
	cat.Set("es", panel.Key(), i18n.Message{Text: "Tarjeta de cobro"})
	cat.Set("es", action.Key(), i18n.Message{Text: "Reenviar"})
	x := newTestUIExt(t, invoiceEntities(), invoiceRows(), Extensions{Entities: map[string]Extension{
		"invoices": {
			Tabs:    []Tab{{Key: "notes", Label: tab, Build: func(TabContext) (component.Component, error) { return staticComp("<p>x</p>"), nil }}},
			Side:    []SidePanel{{Key: "billing", Title: panel, Build: func(RecordContext) (component.Component, error) { return staticComp("<p>y</p>"), nil }}},
			Actions: []Action{{Key: "resend", Label: action, Run: func(context.Context, ActionContext) error { return nil }}},
		},
	}}, withAPI(map[string]string{"invoices": "/api/invoices"}), withTranslator(i18n.NewTranslator(cat, "en")))
	body := string(x.ui.Record("invoices", "inv-1").Base("/rec/invoices").RenderCtx(inSpanish(x.userCtx("/rec/invoices/inv-1", "", "u1"))))
	for _, want := range []string{"Notas de envío", "Tarjeta de cobro", "Reenviar"} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
	for _, english := range []string{"Shipping notes", "Billing card", "Send again"} {
		if strings.Contains(body, english) {
			t.Errorf("still contains %q", english)
		}
	}
}

func TestExtensionLabelZeroShowsKey(t *testing.T) {
	x := newTestUIExt(t, invoiceEntities(), invoiceRows(), Extensions{Entities: map[string]Extension{
		"invoices": {Tabs: []Tab{{Key: "notes", Build: func(TabContext) (component.Component, error) { return staticComp("<p>x</p>"), nil }}}},
	}}, withAPI(map[string]string{"invoices": "/api/invoices"}))
	if body := string(x.ui.Record("invoices", "inv-1").Base("/rec/invoices").RenderCtx(x.userCtx("/rec/invoices/inv-1", "", "u1"))); !strings.Contains(body, ">notes<") {
		t.Errorf("labelless tab missing key:\n%s", body)
	}
}

func TestBulkMoveLabelTranslates(t *testing.T) {
	x, _, _ := guardedInvoices(t, entity.AccessControl{}, 0, Extensions{}, nil)
	cat := i18n.NewMapCatalog()
	cat.Set("es", "entity.invoices.transitions.send", i18n.Message{Text: "Enviar"})
	ctx := i18n.WithTranslator(inSpanish(pageCtx("/invoices", nil, "u1")), i18n.NewTranslator(cat, "en"))
	if page := listHTML(t, x.ui.List("invoices").Bulk(), ctx); !strings.Contains(page, "Move: Enviar") {
		t.Errorf("bulk move not translated:\n%s", page)
	}
}

func TestEnumToneByMeaning(t *testing.T) {
	for v, want := range map[string]ui.StatusVariant{
		"paid": ui.StatusSuccess, "Active": ui.StatusSuccess,
		"open": ui.StatusInfo, "trialing": ui.StatusInfo, "shipped": ui.StatusInfo,
		"past_due": ui.StatusWarning, "pending": ui.StatusWarning,
		"failed": ui.StatusDanger, "draft": ui.StatusNeutral, "void": ui.StatusNeutral,
	} {
		if got := enumVariant(v); got != want {
			t.Errorf("enumVariant(%q) = %q, want %q", v, got, want)
		}
	}
}

func TestIntBoundClampsHugeBounds(t *testing.T) {
	huge, low, nan := 1e30, -1e30, math.NaN()
	most := int64(1 << 53)
	most = min(most, math.MaxInt)
	if got := intBound(&huge); int64(got) != most {
		t.Errorf("intBound(1e30) = %d", got)
	}
	if got := intBound(&low); int64(got) != max(int64(-1<<53), math.MinInt) {
		t.Errorf("intBound(-1e30) = %d", got)
	}
	if got := intBound(&nan); got != 0 {
		t.Errorf("intBound(NaN) = %d", got)
	}
}

func TestBulkShutdownRefusalIsRetried(t *testing.T) {
	ran := map[string]int{}
	ext := Extensions{Entities: map[string]Extension{"invoices": {Actions: []Action{{Key: "remind", Bulk: true, Permission: "invoices.update", Run: func(_ context.Context, ac ActionContext) error {
		for _, id := range ac.IDs {
			ran[id]++
		}
		return nil
	}}}}}}
	x, mb, _ := guardedInvoices(t, entity.AccessControl{Read: "invoices.read", Create: "invoices.create", Update: "invoices.update", Delete: "invoices.delete"}, 150, ext, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	settled := false
	creator := access.WithDecider(bulkCtx("u1", nil), func(context.Context, []string, access.Permission, access.Ref) access.Decision {
		if settled {
			cancel()
			return access.DecisionDeny
		}
		return access.DecisionAllow
	})
	mb.principal = func(BulkJob) (context.Context, error) { return creator, nil }
	ids := invoiceIDs(t, x)
	if code, out := postBulk(t, x, creator, map[string]any{"action": "run:remind", "scope": "every", "match": matchDigest(ids)}); code != http.StatusAccepted {
		t.Fatalf("status %d: %v", code, out)
	}
	id := mb.queued[0].ID
	mb.onSettle = func(string) { settled = true }
	if err := x.ui.RunBulkJob(ctx, id); !errors.Is(err, context.Canceled) || len(ran) != InRequestCap {
		t.Fatalf("a run cut off by shutdown = %v after %d records, want context.Canceled after %d so the queue retries it", err, len(ran), InRequestCap)
	}
	mb.onSettle, settled = nil, false
	if err := x.ui.RunBulkJob(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if len(ran) != len(ids) {
		t.Fatalf("the retry left the job at %d of %d records", len(ran), len(ids))
	}
}
