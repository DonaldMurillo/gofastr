package openapi

import (
	"net/http"
	"reflect"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
)

func TestCatchAllInputStaysInPath(t *testing.T) {
	const pattern = `^[a-z/]+$`
	definition := entity.Define("posts", entity.EntityConfig{
		Fields: []schema.Field{{Name: "title", Type: schema.String}},
		Endpoints: []entity.Endpoint{{
			Method: http.MethodGet, Path: "files/{path...}", Public: true, SDK: true,
			InputSchema: []schema.Field{{Name: "path", Type: schema.String, Pattern: pattern, Required: true}},
		}},
	})
	paths := getMap(t, EntityOpenAPI(reg(definition), "test", "1", nil).Build(), "paths")
	operation := getMap(t, getMap(t, paths, "/posts/files/{path}"), "get")
	params, _ := operation["parameters"].([]map[string]any)
	if len(params) != 1 || params[0]["name"] != "path" || params[0]["in"] != "path" || params[0]["required"] != true {
		t.Fatalf("parameters = %v, want exactly one required path parameter named path", params)
	}
	if got := getMap(t, params[0], "schema")["pattern"]; got != pattern {
		t.Errorf("parameter schema pattern = %v, want %q", got, pattern)
	}
}

func TestColonInputStaysInPath(t *testing.T) {
	definition := entity.Define("posts", entity.EntityConfig{
		Fields: []schema.Field{{Name: "title", Type: schema.String}},
		Endpoints: []entity.Endpoint{{Method: "POST", Path: ":id/publish", InputSchema: []schema.Field{
			{Name: "id", Type: schema.Int, Required: true}, {Name: "rank", Type: schema.Int, Required: true},
		}}},
	})
	paths := getMap(t, EntityOpenAPI(reg(definition), "test", "1", nil).Build(), "paths")
	operation := getMap(t, getMap(t, paths, "/posts/{id}/publish"), "post")
	body := getMap(t, getMap(t, getMap(t, getMap(t, operation, "requestBody"), "content"), "application/json"), "schema")
	if getMap(t, body, "properties")["id"] != nil {
		t.Error("colon path id is incorrectly required in the JSON body")
	}
	parameters, _ := operation["parameters"].([]map[string]any)
	found := false
	for _, parameter := range parameters {
		if parameter["name"] == "id" && parameter["in"] == "path" {
			found = reflect.DeepEqual(parameter["schema"], map[string]any{"type": "integer"})
		}
	}
	if !found {
		t.Errorf("typed colon path parameter missing: %v", parameters)
	}
}
