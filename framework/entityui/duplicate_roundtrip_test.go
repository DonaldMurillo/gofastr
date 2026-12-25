package entityui

import (
	"bytes"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

func duplicateForm(x *testUI, name, id string) string {
	return string(x.ui.Create(name).RenderCtx(x.userCtx("/"+name+"/create", "?duplicate="+id, "u1")))
}

func inputTag(t *testing.T, body, name string) string {
	t.Helper()
	tag := regexp.MustCompile(`<(?:input|textarea)[^>]*name="` + name + `"[^>]*>[^<]*`).FindString(body)
	if tag == "" {
		t.Fatalf("no control named %s:\n%s", name, body)
	}
	return tag
}

func createMultipart(t *testing.T, x *testUI, name string, values map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	ch, err := x.host.Crud(x.host.reg.ents[name])
	if err != nil {
		t.Fatal(err)
	}
	var mp bytes.Buffer
	mw := multipart.NewWriter(&mp)
	for k, v := range values {
		if err := mw.WriteField(k, v); err != nil {
			t.Fatal(err)
		}
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, "/api/"+name, &mp)
	r.Header.Set("Content-Type", mw.FormDataContentType())
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	w := httptest.NewRecorder()
	ch.Create()(w, r.WithContext(handler.SetUser(r.Context(), &testUser{id: "u1"})))
	return w
}

// A text field the original leaves empty is empty on the copy too, not
// filled with the field's Default, and a create stores the blank; a
// unique text field is blank whatever its Default. A number shows its
// Default, since a create stores that for a blank number.
func TestDuplicateKeepsEmptyTextEmpty(t *testing.T) {
	x := newTestUI(t,
		map[string]entity.EntityConfig{"orders": {Fields: fields(
			schema.Field{Name: "ref", Type: schema.String, Required: true},
			schema.Field{Name: "coupon", Type: schema.String, Default: "WELCOME10"},
			schema.Field{Name: "terms", Type: schema.Text, Default: "Net 30"},
			schema.Field{Name: "code", Type: schema.String, Unique: true, Default: "MAIN"},
			schema.Field{Name: "qty", Type: schema.Int, Default: 3},
		), Exposure: &entity.ExposureConfig{Public: true}}},
		map[string][]map[string]any{"orders": {
			{"id": "o1", "ref": "A", "coupon": "", "terms": nil, "code": "MAIN", "qty": nil},
		}},
		withAPI(map[string]string{"orders": "/api/orders"}),
	)
	body := duplicateForm(x, "orders", "o1")
	if tag := inputTag(t, body, "coupon"); strings.Contains(tag, "WELCOME10") {
		t.Errorf("the copy of an order with no coupon starts with one: %s", tag)
	}
	if tag := inputTag(t, body, "terms"); strings.Contains(tag, "Net 30") {
		t.Errorf("the copy of an order with no terms starts with some: %s", tag)
	}
	if tag := inputTag(t, body, "code"); strings.Contains(tag, "MAIN") {
		t.Errorf("the copy starts with a unique code the original holds: %s", tag)
	}
	if tag := inputTag(t, body, "qty"); !strings.Contains(tag, `value="3"`) {
		t.Errorf("the form hides the Default a blank number would store: %s", tag)
	}
	if w := createMultipart(t, x, "orders", map[string]string{"ref": "A", "coupon": "", "terms": "", "code": "B", "qty": ""}); w.Code != http.StatusCreated {
		t.Fatalf("create = %d: %s", w.Code, w.Body.String())
	}
	if got := sqltest.Column(t, x.db, `SELECT coupon || '|' || terms || '|' || qty FROM orders WHERE id <> 'o1'`); len(got) != 1 || got[0] != "||3" {
		t.Errorf("a create with blanks stored %q, want empty text and the number's Default", got)
	}
	plain := string(x.ui.Create("orders").RenderCtx(x.userCtx("/orders/create", "", "u1")))
	if tag := inputTag(t, plain, "coupon"); !strings.Contains(tag, "WELCOME10") {
		t.Errorf("a plain create lost the Default: %s", tag)
	}
	filled := string(x.ui.Create("orders").RenderCtx(x.userCtx("/orders/create", "?duplicate=o1&prefill_coupon=VIP", "u1")))
	if tag := inputTag(t, filled, "coupon"); !strings.Contains(tag, "VIP") {
		t.Errorf("the empty original cleared a prefilled coupon: %s", tag)
	}
}
