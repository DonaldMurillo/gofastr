package entityui

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/hook"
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
