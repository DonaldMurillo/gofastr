package appspec

import (
	"go/parser"
	"go/token"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/settings"
)

// A spec built in code, which never passes through the decoder, still finds the entity APIs where the framework mounts them.
func TestAPIMountChecksNormalizeAnUndecodedPrefix(t *testing.T) {
	bp, err := decodeSpecString(t, "app:\n  name: a\nentities:\n  - name: posts\n    fields:\n      - name: title\n        type: string\n")
	if err != nil {
		t.Fatal(err)
	}
	bp.Endpoints = []settings.Endpoint{{Name: "feature", Entity: "posts", Method: "POST", Path: "{id}/feature", Handler: "entities/posts_endpoints.go#Feature"}}
	for _, prefix := range []string{"v1//api", "./v1/api", "v1/api/.", "/v1/x/../api/"} {
		bp.App.APIPrefix = prefix
		if got := screenRouteOnEntityAPI(bp, "/v1/api/posts"); got != "/v1/api/posts" {
			t.Errorf("api_prefix %q: a screen at /v1/api/posts collides with %q, want the posts API mount /v1/api/posts", prefix, got)
		}
		if err := ValidateAppSpecEndpoints(bp); err != nil {
			t.Errorf("api_prefix %q: one endpoint under the posts API: %v", prefix, err)
		}
	}
}

// A hand-edited apiPrefix in a generated app.go reads back as the decoder stores it.
func TestReadGeneratedAppCleansTheAPIPrefix(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "app.go", "package main\n\nconst apiPrefix = \"./v1//api/\"\n", 0)
	if err != nil {
		t.Fatal(err)
	}
	if got := ReadGeneratedApp(f, nil).APIPrefix; got != "v1/api" {
		t.Errorf("APIPrefix = %q, want v1/api", got)
	}
}
