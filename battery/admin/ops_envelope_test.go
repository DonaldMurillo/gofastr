package admin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/handler"
)

func TestOpsRefusalIsTheHandlerEnvelope(t *testing.T) {
	for _, tc := range []struct {
		status int
		name   string
		fields []string
		want   string
	}{
		{http.StatusBadRequest, "bad-input", []string{"name"},
			`{"code":400,"error":"Fill in every field the form asks for.","fields":{"name":"Fill in every field the form asks for."},"reason":"bad-input","success":false}`},
		{http.StatusConflict, "replay-duplicate", nil, ""},
		{http.StatusInternalServerError, "replay-unsupported", nil, ""},
	} {
		r := httptest.NewRequest(http.MethodPost, "/admin/jobs/_replay", strings.NewReader("{}"))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		(&Battery{}).refuse(w, r, "/admin/jobs", tc.status, tc.name, tc.fields...)
		got := strings.TrimSpace(w.Body.String())
		if tc.want != "" && got != tc.want {
			t.Errorf("%s: body %s, want %s", tc.name, got, tc.want)
		}
		text := results[tc.name].key.Text(r.Context())
		body := handler.ErrorBody(tc.status, text, tc.name)
		if len(tc.fields) > 0 {
			fields := map[string]string{}
			for _, f := range tc.fields {
				fields[f] = text
			}
			body["fields"] = fields
		}
		want, _ := json.Marshal(body)
		if got != string(want) {
			t.Errorf("%s: body %s, the handler envelope is %s", tc.name, got, want)
		}
		if w.Code != tc.status || w.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s: answered %d with Cache-Control %q", tc.name, w.Code, w.Header().Get("Cache-Control"))
		}
	}
}
