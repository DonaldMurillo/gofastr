package crud

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/mcp"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
)

// The list tool refuses any param its schema does not advertise (an
// operator the field's type refuses, a JSON field, ?q= on an entity with
// no SearchFields, or an unknown key) instead of silently widening the page.
func TestMCPListToolRefusesUnadvertisedParams(t *testing.T) {
	ent := entity.Define("flags", entity.EntityConfig{Name: "flags", Table: "flags",
		Fields: []schema.Field{
			{Name: "on", Type: schema.Bool},
			{Name: "meta", Type: schema.JSON},
		}}.WithTimestamps(false))
	ls := listToolSchema(ent, nil)
	if ap, ok := ls["additionalProperties"].(bool); !ok || ap {
		t.Fatalf("listToolSchema additionalProperties = %v, want false", ls["additionalProperties"])
	}
	props, _ := ls["properties"].(map[string]any)
	if _, hasMeta := props["meta"]; hasMeta {
		t.Fatalf("listToolSchema advertised JSON field meta: %v", props["meta"])
	}
	onProp, _ := props["on"].(map[string]any)
	if desc, _ := onProp["description"].(string); strings.Contains(desc, "bracket form") {
		t.Fatalf("ordinary field 'on' received control-named bracket description: %q", desc)
	}
	ch := &CrudHandler{Entity: ent}
	var called bool
	var query string
	router := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		query = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[]}`))
	})
	for _, bad := range []map[string]any{
		{"on_gt": true, "on": true},
		{"meta": "x", "on": true},
		{"q": "x", "on": true},
		{"bogus": "y"},
	} {
		called = false
		if _, err := ch.listTool(router)(context.Background(), bad); err == nil {
			t.Fatalf("unadvertised params %v succeeded, want refusal", bad)
		}
		if called {
			t.Fatalf("unadvertised params %v reached the router", bad)
		}
	}
	if _, err := ch.listTool(router)(context.Background(), map[string]any{"on": true}); err != nil {
		t.Fatal(err)
	}
	if query != "on=true" {
		t.Fatalf("forwarded %q, want on=true alone", query)
	}
}

// The write tools of an entity whose MCP exposure only the dev loop
// implied are marked dev-implied, so the bind guard withdraws them; its
// reads stay, and an entity that opted in itself is never marked.
func TestMCPDevImpliedMarksWriteToolsOnly(t *testing.T) {
	register := func(exposure *entity.ExposureConfig) []string {
		ent := entity.Define("notes", entity.EntityConfig{Name: "notes", Table: "notes",
			Fields: []schema.Field{{Name: "body", Type: schema.String}}, Exposure: exposure}.WithTimestamps(false))
		srv := mcp.NewServer()
		if err := RegisterEntityMCPTools(srv, &CrudHandler{Entity: ent}, http.NewServeMux()); err != nil {
			t.Fatal(err)
		}
		return srv.UnregisterDevImpliedTools()
	}
	if got := strings.Join(register(nil), ","); got != "notes_create,notes_delete,notes_update" {
		t.Fatalf("dev-implied withdrew %q, want the three write tools", got)
	}
	if got := register(&entity.ExposureConfig{MCP: true}); len(got) != 0 {
		t.Fatalf("an explicit Exposure.MCP entity had %v withdrawn", got)
	}
}
