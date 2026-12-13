package entityui

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/hook"
)

func TestBulkHonorsBeforeGet(t *testing.T) {
	for _, action := range []string{"set:priority:high", "move:send", "delete", "restore"} {
		t.Run(action, func(t *testing.T) {
			ents := invoiceEntities()
			invoice := ents["invoices"]
			invoice.Scope = &entity.ScopeConfig{SoftDelete: true}
			invoice.Fields = append(invoice.Fields, schema.Field{Name: "priority", Type: schema.Enum, Values: []string{"low", "high"}})
			ents["invoices"] = invoice
			rows := invoiceRows()
			rows["invoices"][0]["priority"] = "low"
			rows["invoices"] = append(rows["invoices"], map[string]any{"id": "inv-2", "number": "INV-2", "status": "draft", "priority": "low"})
			x := newTestUI(t, ents, rows, withAPI(map[string]string{"invoices": "/api/invoices"}))
			ch, err := x.host.Crud(mustEntity(t, x, "invoices"))
			if err != nil {
				t.Fatal(err)
			}
			ch.Hooks = hook.NewHookRegistry()
			ch.Hooks.RegisterHook(hook.BeforeGet, func(_ context.Context, data any) error {
				data.(*hook.GetPayload).AddWhere("id <> $1", "inv-1")
				return nil
			})
			ctx := bulkCtx("u1", nil)
			if _, err := ch.GetOne(crud.WithReadHooks(ctx), "inv-1", nil); !crud.IsNotFound(err) {
				t.Fatalf("hidden row get = %v, want not found", err)
			}
			scope := "selected"
			if action == "restore" {
				scope = "deleted"
				if _, err := x.db.Exec(`UPDATE invoices SET deleted_at = CURRENT_TIMESTAMP`); err != nil {
					t.Fatal(err)
				}
			}
			code, out := postBulk(t, x, ctx, map[string]any{"action": action, "scope": scope, "ids": []string{"inv-1", "inv-2"}})
			if code != http.StatusOK || out["done"] != float64(1) {
				t.Errorf("bulk = %d %v, want only the visible row done", code, out)
			}
			var status, priority string
			var deleted bool
			if err := x.db.QueryRow(`SELECT status, priority, deleted_at IS NOT NULL FROM invoices WHERE id = 'inv-1'`).Scan(&status, &priority, &deleted); err != nil {
				t.Fatal(err)
			}
			if status != "draft" || priority != "low" || deleted != (action == "restore") {
				t.Errorf("hidden row changed: status=%q priority=%q deleted=%v", status, priority, deleted)
			}
		})
	}
}

func TestBulkAppActionCrudHonorsBeforeGet(t *testing.T) {
	for _, scope := range []string{"selected", "record"} {
		t.Run(scope, func(t *testing.T) { checkActionReadHooks(t, scope) })
	}
}

func checkActionReadHooks(t *testing.T, scope string) {
	t.Helper()
	ran := false
	ext := Extensions{Entities: map[string]Extension{"invoices": {Actions: []Action{{
		Key: "check", Bulk: true,
		Run: func(ctx context.Context, action ActionContext) error {
			ran = true
			_, err := action.Crud.UpdateOne(ctx, "inv-1", map[string]any{"number": "changed"})
			if !crud.IsNotFound(err) {
				t.Errorf("callback write to hidden row = %v, want not found", err)
			}
			return nil
		},
	}}}}}
	rows := invoiceRows()
	rows["invoices"] = append(rows["invoices"], map[string]any{"id": "inv-2", "number": "INV-2", "status": "draft"})
	x := newTestUIExt(t, invoiceEntities(), rows, ext, withAPI(map[string]string{"invoices": "/api/invoices"}))
	ch, err := x.host.Crud(mustEntity(t, x, "invoices"))
	if err != nil {
		t.Fatal(err)
	}
	ch.Hooks = hook.NewHookRegistry()
	ch.Hooks.RegisterHook(hook.BeforeGet, func(_ context.Context, data any) error {
		data.(*hook.GetPayload).AddWhere("id <> $1", "inv-1")
		return nil
	})
	code, output := postBulk(t, x, bulkCtx("u1", nil), map[string]any{"action": "run:check", "scope": scope, "ids": []string{"inv-2"}})
	if code != http.StatusOK || !ran {
		t.Fatalf("bulk callback = %d %v, ran=%v", code, output, ran)
	}
	var number string
	if err := x.db.QueryRow(`SELECT number FROM invoices WHERE id = 'inv-1'`).Scan(&number); err != nil {
		t.Fatal(err)
	}
	if number != "INV-1" {
		t.Errorf("hidden row number = %q, want INV-1", number)
	}
}

func TestQueuedWritesHonorBeforeGet(t *testing.T) {
	fixture, jobs, _ := guardedInvoices(t, entity.AccessControl{}, 150, Extensions{}, nil)
	crudHandler, err := fixture.host.Crud(mustEntity(t, fixture, "invoices"))
	if err != nil {
		t.Fatal(err)
	}
	jobs.principal = func(BulkJob) (context.Context, error) { return bulkCtx("u1", nil), nil }
	code, output := postBulk(t, fixture, bulkCtx("u1", nil), map[string]any{
		"action": "move:send", "scope": "every", "match": matchDigest(invoiceIDs(t, fixture)),
	})
	if code != http.StatusAccepted || len(jobs.queued) != 1 {
		t.Fatalf("queue = %d %v, jobs=%d", code, output, len(jobs.queued))
	}
	crudHandler.Hooks = hook.NewHookRegistry()
	crudHandler.Hooks.RegisterHook(hook.BeforeGet, func(_ context.Context, data any) error {
		data.(*hook.GetPayload).AddWhere("id <> $1", "inv-1")
		return nil
	})
	if err := fixture.ui.RunBulkJob(context.Background(), jobs.queued[0].ID); err != nil {
		t.Fatal(err)
	}
	if got := invoiceStatus(t, fixture, "inv-1"); got != "draft" {
		t.Errorf("hidden invoice changed to %q", got)
	}
	if got := invoiceStatus(t, fixture, "q000"); got != "open" {
		t.Errorf("visible invoice stayed %q", got)
	}
}

// ExportHandler (query and named), BulkHandler (selected, record, every), and
// drawer Steps honour both the per-record read Decider and BeforeGet/AfterGet
// read hooks.
func TestPerRecordReadGateAndGetHooksHold(t *testing.T) {
	t.Run("decider", checkDeciderReadGateSurfaces)
	t.Run("get hooks", checkGetHookSurfaces)
}

func checkDeciderReadGateSurfaces(t *testing.T) {
	var ran []string
	ext := Extensions{Entities: map[string]Extension{"invoices": {Actions: []Action{{
		Key: "remind", Bulk: true,
		Run: func(_ context.Context, ac ActionContext) error { ran = append(ran, ac.IDs...); return nil },
	}}}}}
	ents := invoiceEntities()
	inv := ents["invoices"]
	inv.Scope = &entity.ScopeConfig{SoftDelete: true}
	inv.Exposure = &entity.ExposureConfig{Access: entity.AccessControl{
		Read: "invoices:read", Update: entity.Anyone, Delete: entity.Anyone,
	}}
	ents["invoices"] = inv
	rows := invoiceRows()
	rows["invoices"] = append(rows["invoices"], map[string]any{
		"id": "inv-2", "number": "INV-2", "memo": "second note", "status": "draft", "customer_id": "cus-1",
	})
	x := newTestUIExt(t, ents, rows, ext, withAPI(map[string]string{"invoices": "/api/invoices"}))
	policy := access.NewRolePolicy()
	grant(t, policy, "reader", "invoices:read")
	ctx := access.WithDecider(bulkCtx("u1", policy, "reader"), denyRow("invoices:read", "inv-1"))

	checkExportOmitsHidden(t, x, ctx, []string{""}, "")
	checkBulkSkipsHidden(t, x, ctx, &ran, true)
	checkStepsSkipHidden(t, x, app.WithRequest(ctx, httptest.NewRequest(http.MethodGet, "/rec/invoices/inv-2", nil)))
}

func checkGetHookSurfaces(t *testing.T) {
	var ran []string
	ext := Extensions{Entities: map[string]Extension{"invoices": {Actions: []Action{{
		Key: "remind", Bulk: true,
		Run: func(_ context.Context, ac ActionContext) error { ran = append(ran, ac.IDs...); return nil },
	}}}}}
	rows := invoiceRows()
	rows["invoices"] = append(rows["invoices"], map[string]any{
		"id": "inv-2", "number": "INV-2", "memo": "secret-memo-2", "status": "draft", "customer_id": "cus-1",
	})
	x := newTestUIExt(t, invoiceEntities(), rows, ext, withAPI(map[string]string{"invoices": "/api/invoices"}))
	ch, err := x.host.Crud(mustEntity(t, x, "invoices"))
	if err != nil {
		t.Fatal(err)
	}
	ch.Hooks = hook.NewHookRegistry()
	ch.Hooks.RegisterHook(hook.BeforeGet, func(_ context.Context, data any) error {
		data.(*hook.GetPayload).AddWhere("id <> $1", "inv-1")
		return nil
	})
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
}

func checkExportOmitsHidden(t *testing.T, x *testUI, ctx context.Context, queries []string, masked string) {
	t.Helper()
	for _, q := range queries {
		rec, _ := getExport(t, x, ctx, q)
		body := rec.Body.String()
		if rec.Code != http.StatusOK || strings.Contains(body, "INV-1") || !strings.Contains(body, "INV-2") {
			t.Fatalf("export %q leaked hidden row: %d\n%s", q, rec.Code, body)
		}
		if masked != "" && strings.Contains(body, masked) {
			t.Fatalf("export %q leaked masked value %q:\n%s", q, masked, body)
		}
	}
}

func checkBulkSkipsHidden(t *testing.T, x *testUI, ctx context.Context, ran *[]string, checkRecord bool) {
	t.Helper()
	code, _ := postBulk(t, x, ctx, map[string]any{"action": "run:remind", "scope": "selected", "ids": []string{"inv-1", "inv-2"}})
	if code != http.StatusOK || slices.Contains(*ran, "inv-1") || !slices.Contains(*ran, "inv-2") {
		t.Fatalf("bulk run:remind on hidden row: code=%d ran=%v", code, *ran)
	}
	if !checkRecord {
		return
	}
	*ran = nil
	code, _ = postBulk(t, x, ctx, map[string]any{"action": "run:remind", "scope": "record", "ids": "inv-1"})
	if code == http.StatusOK || len(*ran) != 0 {
		t.Fatalf("record run:remind on hidden row: code=%d ran=%v", code, *ran)
	}
}

func checkStepsSkipHidden(t *testing.T, x *testUI, stepCtx context.Context) {
	t.Helper()
	a := app.NewApp("rec")
	a.Register("/rec/invoices", &stepScreen{x: x, list: plainList}, nil)
	a.Register("/rec/invoices/:id", &stepScreen{x: x, list: plainList}, nil, app.InterceptFrom("/rec/invoices", app.ScreenDrawer))
	res, err := a.RenderOverlayResult(stepCtx, "/rec/invoices/inv-2", "/rec/invoices?sort=number", app.ScreenDrawer)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(res.HTML), "/rec/invoices/inv-1") {
		t.Fatalf("drawer steps leaked hidden neighbour inv-1:\n%s", res.HTML)
	}
}

// Bulk selection honors BeforeGet on both soft-deleted rows (no existence
// oracle against missing ids) and every-match queued runs (filtered before
// digest, count, and snapshot).
func TestBulkSelectionHonorsBeforeGet(t *testing.T) {
	t.Run("trashed BeforeGet no oracle", checkBulkTrashedBeforeGet)
	t.Run("every match filters BeforeGet before digest and queue", checkBulkEveryMatchBeforeGet)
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
		code, out := postNotesBulkJSON(t, x, ctx, map[string]any{
			"action": "restore", "scope": "deleted", "ids": []string{id},
		})
		if code != http.StatusUnprocessableEntity {
			t.Fatalf("bulk restore hidden/missing id=%q = %d %v, want 422", id, code, out)
		}
	}
	code, out := postNotesBulkJSON(t, x, ctx, map[string]any{
		"action": "restore", "scope": "deleted", "ids": []string{"n3"},
	})
	if code != http.StatusOK || out["done"] != float64(1) {
		t.Fatalf("bulk restore visible trashed n3 = %d %v, want 200 done=1", code, out)
	}
}

func checkBulkEveryMatchBeforeGet(t *testing.T) {
	x, jobs, _ := guardedInvoices(t, entity.AccessControl{}, 150, Extensions{}, nil)
	ch, err := x.host.Crud(mustEntity(t, x, "invoices"))
	if err != nil {
		t.Fatal(err)
	}
	ch.Hooks = hook.NewHookRegistry()
	ch.Hooks.RegisterHook(hook.BeforeGet, func(_ context.Context, data any) error {
		data.(*hook.GetPayload).AddWhere("id <> $1", "inv-1")
		return nil
	})
	allIDs := invoiceIDs(t, x)
	visibleIDs := slices.DeleteFunc(slices.Clone(allIDs), func(id string) bool { return id == "inv-1" })
	ctx := bulkCtx("u1", nil)

	code, out := postBulk(t, x, ctx, map[string]any{
		"action": "move:send", "scope": "every", "match": matchDigest(allIDs),
	})
	if code != http.StatusConflict {
		t.Fatalf("every match with hidden inv-1 in digest = %d %v, want 409", code, out)
	}
	code, out = postBulk(t, x, ctx, map[string]any{
		"action": "move:send", "scope": "every", "match": matchDigest(visibleIDs),
	})
	if code != http.StatusAccepted || out["count"] != float64(len(visibleIDs)) {
		t.Fatalf("every match with visible digest = %d %v, want 202 count=%d", code, out, len(visibleIDs))
	}
	jobID := jobs.queued[len(jobs.queued)-1].ID
	if slices.Contains(jobs.ids[jobID], "inv-1") {
		t.Fatalf("queued snapshot included BeforeGet-hidden id inv-1 (len=%d)", len(jobs.ids[jobID]))
	}
}
