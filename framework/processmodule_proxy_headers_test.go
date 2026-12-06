package framework

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/moduleproto"
)

func TestProxyPreservesListHeaderLines(t *testing.T) {
	sup, sl, _, child, cleanup := toolTestSlot(t, nil)
	defer cleanup()
	if err := child.Handle(moduleproto.MethodHTTP, echoModuleRequestHeaders); err != nil {
		t.Fatal(err)
	}

	split := http.Header{
		"Accept":          {"text/plain;q=0.2", "application/json"},
		"Accept-Language": {"en;q=0.2", "fr"},
		"Accept-Encoding": {"gzip;q=0.2", "br"},
	}
	combined := http.Header{
		"Accept":          {"text/plain;q=0.2, application/json"},
		"Accept-Language": {"en;q=0.2, fr"},
		"Accept-Encoding": {"gzip;q=0.2, br"},
	}
	proxy := sup.ProxyHandler(sl.desc.Name, "r1")
	for _, tc := range []struct {
		name    string
		headers http.Header
	}{
		{"combined", combined},
		{"split", split},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/r", nil)
			req.Header = tc.headers
			rec := httptest.NewRecorder()
			proxy.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200 (%q)", rec.Code, rec.Body.String())
			}
			var got map[string]string
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			for name, values := range combined {
				if got[name] != values[0] {
					t.Errorf("child %s = %q, want %q", name, got[name], values[0])
				}
			}
		})
	}
}

func echoModuleRequestHeaders(_ context.Context, raw json.RawMessage) (any, error) {
	var request moduleproto.HTTPRequestParams
	if err := json.Unmarshal(raw, &request); err != nil {
		return nil, err
	}
	headers, err := json.Marshal(request.Headers)
	if err != nil {
		return nil, err
	}
	return moduleproto.HTTPResponseResult{
		Status: http.StatusOK,
		Body:   moduleproto.HTTPResponseBody{Kind: moduleproto.BodyKindJSON, Value: headers},
	}, nil
}
