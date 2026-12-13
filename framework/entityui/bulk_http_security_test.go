package entityui

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/entity"
)

type fetchProbeCase struct {
	name    string
	method  string
	headers map[string]string
	want    int
}

// Fetch-only UI POST endpoints (BulkHandler, PickerHandler) refuse non-POST
// methods with 405 + Allow: POST and refuse cross-site requests (including a
// bare Origin: null with no Fetch Metadata) with 403 before mutating state.
func TestFetchEndpointsRefuseCrossSiteAndGet(t *testing.T) {
	cases := []fetchProbeCase{
		{"same-origin", http.MethodPost, map[string]string{"Sec-Fetch-Site": "same-origin"}, http.StatusOK},
		{"get method", http.MethodGet, map[string]string{"Sec-Fetch-Site": "same-origin"}, http.StatusMethodNotAllowed},
		{"cross-site", http.MethodPost, map[string]string{"Sec-Fetch-Site": "cross-site"}, http.StatusForbidden},
		{"sibling origin", http.MethodPost, map[string]string{"Sec-Fetch-Site": "same-site", "Origin": "https://sub.example.com"}, http.StatusForbidden},
		{"bare null origin", http.MethodPost, map[string]string{"Origin": "null"}, http.StatusForbidden},
	}
	for _, tc := range cases {
		t.Run("bulk/"+tc.name, func(t *testing.T) { checkBulkFetchProbe(t, tc) })
		t.Run("picker/"+tc.name, func(t *testing.T) { checkPickerFetchProbe(t, tc) })
	}
}

func checkBulkFetchProbe(t *testing.T, tc fetchProbeCase) {
	t.Helper()
	x := newInvoiceUI(t)
	req := httptest.NewRequest(tc.method, "/api/invoices/_bulk",
		strings.NewReader(`{"action":"delete","scope":"selected","ids":["inv-1"]}`))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range tc.headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	x.ui.BulkHandler("invoices").ServeHTTP(rec, req.WithContext(bulkCtx("u1", nil)))
	if rec.Code != tc.want {
		t.Fatalf("bulk %s = %d (%s), want %d", tc.name, rec.Code, rec.Body.String(), tc.want)
	}
	if tc.want == http.StatusMethodNotAllowed && rec.Header().Get("Allow") != http.MethodPost {
		t.Fatalf("bulk 405 Allow = %q, want POST", rec.Header().Get("Allow"))
	}
	wantRows := 1
	if tc.want == http.StatusOK {
		wantRows = 0
	}
	if got := len(invoiceIDs(t, x)); got != wantRows {
		t.Fatalf("bulk %s left %d rows, want %d", tc.name, got, wantRows)
	}
}

func checkPickerFetchProbe(t *testing.T, tc fetchProbeCase) {
	t.Helper()
	x := newInvoiceUI(t)
	req := httptest.NewRequest(tc.method, "/api/invoices/_pick?field=customer_id", strings.NewReader(`{"q":""}`))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range tc.headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	x.ui.PickerHandler("invoices").ServeHTTP(rec, req.WithContext(x.userCtx("/api/invoices/_pick", "", "u1")))
	if rec.Code != tc.want {
		t.Fatalf("picker %s = %d (%s), want %d", tc.name, rec.Code, rec.Body.String(), tc.want)
	}
}

// BulkHandler and PickerHandler run the entity read gate before inspecting
// field names, decoding the body, or revealing Display.NoBulk; PickerHandler
// also refuses omitted relation fields.
func TestBulkAndPickerGateBeforeInspecting(t *testing.T) {
	t.Run("picker anon no field oracle", func(t *testing.T) {
		x := newInvoiceUI(t)
		for _, field := range []string{"customer_id", "nope", "number"} {
			req := httptest.NewRequest(http.MethodPost, "/api/invoices/_pick?field="+field, strings.NewReader(`{"q":""}`))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			x.ui.PickerHandler("invoices").ServeHTTP(rec, req.WithContext(x.ctx("/api/invoices/_pick", "")))
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("anon picker field=%q answered %d, want 401 (no schema oracle)", field, rec.Code)
			}
		}
	})
	t.Run("bulk anon gates before body and NoBulk", func(t *testing.T) {
		ents := invoiceEntities()
		inv := ents["invoices"]
		inv.Display.NoBulk = true
		ents["invoices"] = inv
		x := newTestUI(t, ents, invoiceRows(), withAPI(map[string]string{"invoices": "/api/invoices"}))
		for name, body := range map[string]string{
			"bad json": `{`,
			"nobulk":   `{"action":"delete","scope":"selected","ids":"inv-1"}`,
		} {
			req := httptest.NewRequest(http.MethodPost, "/api/invoices/_bulk", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			x.ui.BulkHandler("invoices").ServeHTTP(rec, req.WithContext(context.Background()))
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("anon bulk %s answered %d (%s), want 401 before body/NoBulk", name, rec.Code, rec.Body.String())
			}
		}
	})
	t.Run("picker refuses omitted relation", func(t *testing.T) {
		ents := invoiceEntities()
		inv := ents["invoices"]
		inv.Display.Fields["customer_id"] = entity.FieldDisplay{Omit: true}
		ents["invoices"] = inv
		x := newTestUI(t, ents, invoiceRows(), withAPI(map[string]string{"invoices": "/api/invoices", "customers": "/api/customers"}))
		rec := pickPost(t, x, "customer_id", `{"q":""}`, nil)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("picker on omitted relation answered %d (%s), want 404", rec.Code, rec.Body.String())
		}
	})
}

// ExportHandler refuses ?saved= (and <key>_saved=) instead of silently
// ignoring it and exporting rows wider than the saved view's filter.
func TestExportRefusesSavedParam(t *testing.T) {
	x := ownedInvoices(t, Extensions{})
	for _, q := range []string{"saved=sv-1", "_list=inv&inv_saved=sv-1"} {
		rec, _ := getExport(t, x, bulkCtx("u1", nil), q)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "export_unknown_param") {
			t.Fatalf("export ?%s = %d %s, want 400 export_unknown_param", q, rec.Code, rec.Body.String())
		}
	}
	if rec, rows := getExport(t, x, bulkCtx("u1", nil), "filter=number+%3D+%22A-2%22"); rec.Code != http.StatusOK || len(rows) != 2 {
		t.Fatalf("filtered export = %d len=%d, want 200 with 2 rows", rec.Code, len(rows))
	}
}

// BulkHandler scope "deleted" requires an authenticated caller even on Public
// soft-delete entities (answering 401 before checking actions or trashed ids).
func TestBulkDeletedScopeRequiresSignIn(t *testing.T) {
	t.Run("open public soft-delete", checkBulkDeletedOpenPublic)
	t.Run("write-gated public no existence oracle", checkBulkDeletedWriteGated)
}

func postNotesBulkJSON(t *testing.T, x *testUI, ctx context.Context, body map[string]any) (int, map[string]any) {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/notes/_bulk", strings.NewReader(string(raw))).WithContext(ctx)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	x.ui.BulkHandler("notes").ServeHTTP(rec, req)
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("bulk answered non-JSON (%d): %s", rec.Code, rec.Body.String())
	}
	return rec.Code, out
}

func checkBulkDeletedOpenPublic(t *testing.T) {
	x := deletedUI(t)
	code, out := postNotesBulkJSON(t, x, context.Background(), map[string]any{
		"action": "restore", "scope": "deleted", "ids": []string{"n2"},
	})
	if code != http.StatusUnauthorized {
		t.Fatalf("anon bulk restore on Public SoftDelete = %d %v, want 401", code, out)
	}
	var trashed int
	if err := x.db.QueryRow(`SELECT COUNT(*) FROM notes WHERE id = 'n2' AND deleted_at IS NOT NULL`).Scan(&trashed); err != nil || trashed != 1 {
		t.Fatalf("anon bulk restore modified n2: trashed=%d err=%v", trashed, err)
	}
	code, out = postNotesBulkJSON(t, x, bulkCtx("u1", nil), map[string]any{
		"action": "restore", "scope": "deleted", "ids": []string{"n2"},
	})
	if code != http.StatusOK || out["done"] != float64(1) {
		t.Fatalf("signed-in bulk restore = %d %v, want 200 done=1", code, out)
	}
}

func checkBulkDeletedWriteGated(t *testing.T) {
	cfg := notesConfig()
	cfg.Exposure = &entity.ExposureConfig{
		Public: true,
		Access: entity.AccessControl{Read: entity.Anyone, Update: "notes:update"},
	}
	x := newTestUI(t, map[string]entity.EntityConfig{"notes": cfg},
		map[string][]map[string]any{"notes": {{"id": "n1", "name": "live", "status": "open"}}},
		withAPI(map[string]string{"notes": "/api/notes"}))
	if _, err := x.db.Exec(`INSERT INTO notes (id, name, status, deleted_at) VALUES ('n2', 'binned', 'draft', CURRENT_TIMESTAMP)`); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"n2", "no-such"} {
		code, out := postNotesBulkJSON(t, x, context.Background(), map[string]any{
			"action": "restore", "scope": "deleted", "ids": []string{id},
		})
		if code != http.StatusUnauthorized {
			t.Fatalf("anon bulk restore id=%q = %d %v, want 401", id, code, out)
		}
	}
}
