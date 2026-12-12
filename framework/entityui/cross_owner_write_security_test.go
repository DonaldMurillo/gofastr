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
	"github.com/DonaldMurillo/gofastr/framework/entity"
)

// Scope.CrossOwnerRead lifts owner scoping for reads only: a caller holding
// it cannot execute bulk/record app actions on another owner's row and sees
// no write controls on another owner's record screen.
func TestCrossOwnerReadNeverGrantsWrite(t *testing.T) {
	installOwnerExtractor(t)
	var ran []string
	x, ctx := crossOwnerInvoiceWorld(t, &ran)
	t.Run("bulk", func(t *testing.T) { checkCrossOwnerBulk(t, x, ctx, &ran) })
	t.Run("record", func(t *testing.T) { checkCrossOwnerRecord(t, x, ctx) })
}

func crossOwnerInvoiceWorld(t *testing.T, ran *[]string) (*testUI, context.Context) {
	t.Helper()
	ext := Extensions{Entities: map[string]Extension{"invoices": {Actions: []Action{{
		Key: "charge", Bulk: true,
		Run: func(_ context.Context, ac ActionContext) error { *ran = append(*ran, ac.IDs...); return nil },
	}}}}}
	ents := invoiceEntities()
	inv := ents["invoices"]
	inv.Fields = append(inv.Fields, schema.Field{Name: "owner_id", Type: schema.String, Hidden: true})
	inv.Scope = &entity.ScopeConfig{OwnerField: "owner_id", CrossOwnerRead: "invoices:read_all"}
	ents["invoices"] = inv
	rows := invoiceRows()
	rows["invoices"] = []map[string]any{
		{"id": "a1", "number": "A-1", "status": "draft", "owner_id": "u1"},
		{"id": "b1", "number": "B-1", "status": "draft", "owner_id": "u2"},
	}
	x := newTestUIExt(t, ents, rows, ext, withAPI(map[string]string{"invoices": "/api/invoices"}), withAudit(fakeAudit{}))
	policy := access.NewRolePolicy()
	grant(t, policy, "auditor", "invoices:read_all", "invoices:override_state")
	return x, bulkCtx("u1", policy, "auditor")
}

func checkCrossOwnerBulk(t *testing.T, x *testUI, ctx context.Context, ran *[]string) {
	t.Helper()
	code, out := postBulk(t, x, ctx, map[string]any{"action": "run:charge", "scope": "selected", "ids": []string{"a1", "b1"}})
	if code != http.StatusOK || slices.Contains(*ran, "b1") || !slices.Contains(*ran, "a1") {
		t.Fatalf("bulk run:charge under CrossOwnerRead ran on foreign owner b1: code=%d out=%v ran=%v", code, out, *ran)
	}
	*ran = nil
	code, out = postBulk(t, x, ctx, map[string]any{"action": "run:charge", "scope": "record", "ids": "b1"})
	if code != http.StatusForbidden || len(*ran) != 0 {
		t.Fatalf("record run:charge on foreign owner b1 = %d %v ran=%v, want 403", code, out, *ran)
	}
}

func checkCrossOwnerRecord(t *testing.T, x *testUI, ctx context.Context) {
	t.Helper()
	ownPage := string(x.ui.Record("invoices", "a1").Base("/rec/invoices").Delete().Override().
		RenderCtx(app.WithRequest(ctx, httptest.NewRequest(http.MethodGet, "/rec/invoices/a1", nil))))
	if !strings.Contains(ownPage, "<form") || !strings.Contains(ownPage, "run:charge") {
		t.Fatalf("own record a1 lost write controls:\n%s", ownPage)
	}
	foreignPage := string(x.ui.Record("invoices", "b1").Base("/rec/invoices").Delete().Override().
		RenderCtx(app.WithRequest(ctx, httptest.NewRequest(http.MethodGet, "/rec/invoices/b1", nil))))
	if !strings.Contains(foreignPage, "B-1") {
		t.Fatalf("CrossOwnerRead could not read foreign record b1:\n%s", foreignPage)
	}
	for _, forbidden := range []string{"<form", "eui-invoices-save", "run:charge", "/_override", `data-cui-rpc-method="DELETE"`} {
		if strings.Contains(foreignPage, forbidden) {
			t.Fatalf("foreign record b1 under CrossOwnerRead drew write control %q:\n%s", forbidden, foreignPage)
		}
	}
}
