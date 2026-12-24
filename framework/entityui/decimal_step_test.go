package entityui

import (
	"net/http"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
)

func priceUI(t *testing.T, raw, kind, stored string) *testUI {
	t.Helper()
	return newTestUI(t,
		map[string]entity.EntityConfig{"coins": {
			Fields: fields(schema.Field{Name: "price", Type: schema.Decimal, RawType: raw}),
			Display: &entity.DisplayConfig{Fields: map[string]entity.FieldDisplay{
				"price": {Input: kind},
			}},
			Exposure: &entity.ExposureConfig{Public: true},
		}},
		map[string][]map[string]any{"coins": {{"id": "c1", "price": stored}}},
		withAPI(map[string]string{"coins": "/api/coins"}))
}

func priceStep(t *testing.T, body string) string {
	t.Helper()
	_, rest, ok := strings.Cut(inputTag(t, body, "price"), `step="`)
	if !ok {
		t.Fatalf("the price input has no step:\n%s", body)
	}
	step, _, _ := strings.Cut(rest, `"`)
	return step
}

func TestDecimalStepIsTheColumnScale(t *testing.T) {
	for _, tc := range []struct{ raw, kind, step, finer string }{
		{"", "", "0.0001", "0.00001"},
		{"NUMERIC(20,8)", "", "0.00000001", "0.000000001"},
		{"NUMERIC(10,2)", "", "0.01", "0.001"},
		{"decimal( 12 , 0 )", "", "1", "0.1"},
		{"NUMERIC(10)", "", "1", "0.1"},
		{"NUMERIC(30,18)", "", "0.000000000000000001", ""},
		{"NUMERIC", "", "0.000000001", ""},
		{"NUMERIC(12,0)", "money", "1", "0.01"},
		{"NUMERIC(20,8)", "money", "0.01", ""},
	} {
		x := priceUI(t, tc.raw, tc.kind, "7")
		ctx := x.userCtx("/coins/create", "", "u1")
		for where, body := range map[string]string{
			"create": string(x.ui.Create("coins").RenderCtx(ctx)),
			"edit":   string(x.ui.Record("coins", "c1").RenderCtx(ctx)),
		} {
			if got := priceStep(t, body); got != tc.step {
				t.Errorf("%s form, column %q kind %q: step %s, want %s", where, tc.raw, tc.kind, got, tc.step)
			}
		}
		if w := createMultipart(t, x, "coins", map[string]string{"price": tc.step}); w.Code != http.StatusCreated {
			t.Errorf("column %q refused %s, the step wanted: %d %s", tc.raw, tc.step, w.Code, w.Body.String())
		}
		if tc.finer == "" {
			continue
		}
		if w := createMultipart(t, x, "coins", map[string]string{"price": tc.finer}); w.Code != http.StatusBadRequest {
			t.Errorf("column %q took %s, finer than the step wanted: %d", tc.raw, tc.finer, w.Code)
		}
	}
}

// A browser counts steps from min, so a min finer than the column would
// refuse every value the column holds.
func TestDecimalStepReachesTheColumnFromMin(t *testing.T) {
	tiny := 0.005
	f := schema.Field{Name: "price", Type: schema.Decimal, RawType: "NUMERIC(10,2)", Min: &tiny}
	if got := numberStep(f, "7.25"); got != 0.001 {
		t.Errorf("step %g over min 0.005, want 0.001", got)
	}
	if got := numberStep(schema.Field{Type: schema.Decimal, RawType: "NUMERIC(1000,400)"}, ""); got <= 0 {
		t.Errorf("a 400-digit scale steps by %g, which a browser reads as 1", got)
	}
}

func TestDecimalShowsEveryDigitTheColumnHolds(t *testing.T) {
	for column, small := range map[string]string{
		"NUMERIC(30,18)": "0.000000000000000001",
		"NUMERIC(3,5)":   "0.00123",
	} {
		x := priceUI(t, column, "", small)
		if body := listHTML(t, x.ui.List("coins"), x.userCtx("/coins", "", "u1")); !strings.Contains(body, small) {
			t.Errorf("the list of a %s column rounds %s away:\n%s", column, small, body)
		}
	}
}
