package openapi

import (
	"testing"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
)

func TestSharedRouteGroupTagDeclaredOnce(t *testing.T) {
	posts := entity.Define("posts", entity.EntityConfig{})
	users := entity.Define("users", entity.EntityConfig{})
	for _, ent := range []*entity.Entity{posts, users} {
		ent.Version = "/v1"
		ent.OpenAPITag = "v1"
	}
	doc := EntityOpenAPI(reg(posts, users), "Test", "1", nil).Build()
	tags, _ := doc["tags"].([]map[string]any)
	if len(tags) != 1 || tags[0]["name"] != "v1" {
		t.Fatalf("tags = %v, want one v1 declaration", tags)
	}
	paths := getMap(t, doc, "paths")
	for _, path := range []string{"/v1/posts", "/v1/users"} {
		op := getMap(t, getMap(t, paths, path), "get")
		names, _ := op["tags"].([]string)
		if len(names) != 1 || names[0] != "v1" {
			t.Errorf("GET %s tags = %v, want [v1]", path, names)
		}
	}
}

// TestSchemaNameCollisionPanics pins that EntityOpenAPI surfaces a
// schema-component collision instead of silently overwriting. A
// versioned "posts" entity under /api/v1 computes the component name
// "posts_api_v1"; an unversioned entity literally named "posts_api_v1"
// computes the same name. Before the fix, the second AddSchema call
// silently clobbered the first, so /api/v1/posts referenced an
// unrelated entity's schema.
func TestSchemaNameCollisionPanics(t *testing.T) {
	versioned := entity.Define("posts", entity.EntityConfig{
		Table:  "posts",
		Fields: []schema.Field{{Name: "title", Type: schema.String}},
	}.WithTimestamps(false))
	versioned.Version = "/api/v1"

	shadow := entity.Define("posts_api_v1", entity.EntityConfig{
		Table:  "posts_api_v1",
		Fields: []schema.Field{{Name: "title", Type: schema.String}},
	}.WithTimestamps(false))

	defer func() {
		if r := recover(); r == nil {
			t.Fatal("EntityOpenAPI with colliding schema names did not panic")
		}
	}()
	EntityOpenAPI(reg(versioned, shadow), "Test", "1.0.0", nil)
}
