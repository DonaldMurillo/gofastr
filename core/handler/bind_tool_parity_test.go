package handler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"testing"
)

type bindParityInput struct {
	ID    int     `path:"id"`
	Limit int     `query:"limit"`
	Tag   *string `query:"tag,empty"`
	Q     string  `query:"q"`
}

// One table of query and path values through Bind and through ToolAdapter's binding: both set the same fields
// and refuse the same values with the same source and name.
func TestBindAndToolParamsAgree(t *testing.T) {
	for _, tc := range []struct {
		name  string
		path  string
		query map[string]string
	}{
		{"ints", "7", map[string]string{"limit": "5", "q": "go"}},
		{"bad query int", "7", map[string]string{"limit": "five"}},
		{"bad path int", "x", nil},
		{"empty with the empty option", "7", map[string]string{"tag": ""}},
		{"empty without it", "7", map[string]string{"q": "", "limit": ""}},
		{"value given", "7", map[string]string{"tag": "red"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := url.Values{}
			params := map[string]any{"id": tc.path}
			for k, v := range tc.query {
				q.Set(k, v)
				params[k] = v
			}
			req := httptest.NewRequest(http.MethodGet, "/items/"+tc.path+"?"+q.Encode(), nil)
			req.Pattern = "GET /items/{id}"
			req.SetPathValue("id", tc.path)
			var viaHTTP, viaTool bindParityInput
			httpErr := Bind(req, &viaHTTP)
			toolErr := bindToolParams(context.WithValue(context.Background(), routePatternKey{}, "/items/{id}"), params, &viaTool)
			var he, te *Error
			errors.As(httpErr, &he)
			errors.As(toolErr, &te)
			if (he == nil) != (te == nil) {
				t.Fatalf("Bind err %v, tool err %v", httpErr, toolErr)
			}
			if he != nil {
				if he.Code != te.Code || he.Reason.Key() != te.Reason.Key() || he.Params["source"] != te.Params["source"] || he.Params["name"] != te.Params["name"] {
					t.Fatalf("Bind refused %d %s %v, tool %d %s %v", he.Code, he.Reason.Key(), he.Params, te.Code, te.Reason.Key(), te.Params)
				}
				return
			}
			if !reflect.DeepEqual(viaHTTP, viaTool) {
				t.Fatalf("Bind bound %+v, tool %+v", viaHTTP, viaTool)
			}
		})
	}
}
