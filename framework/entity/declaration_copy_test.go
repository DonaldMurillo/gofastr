package entity

import (
	"testing"

	"github.com/DonaldMurillo/gofastr/core/schema"
)

func TestDeclarationConfigOwnsMetadataSlices(t *testing.T) {
	d := EntityDeclaration{
		Name: "articles",
		Fields: []FieldDeclaration{
			{Name: "title", Type: "string"},
			{Name: "stage", Type: "enum", Values: []string{"draft", "published"}},
		},
		Relations: []Relation{HasMany("comments", "comments", "article_id")},
		Endpoints: []Endpoint{{
			Method: "POST", Path: "{id}/publish",
			InputSchema:  []schema.Field{{Name: "audience", Type: schema.Enum, Values: []string{"all"}}},
			OutputSchema: []schema.Field{{Name: "result", Type: schema.Enum, Values: []string{"success"}}},
		}},
		SearchFields: []string{"title"},
		Indices:      []Index{{Name: "by_stage", Columns: []string{"stage"}}},
		Display:      &DisplayConfig{Form: &EntityForm{Main: []FormItem{{Row: []string{"title"}}}}},
		States: &StatesConfig{
			Field: "stage", Initial: []string{"draft"},
			Transitions: []Transition{{Key: "publish", From: []string{"draft"}, To: "published"}},
		},
	}
	cfg, err := d.Config()
	if err != nil {
		t.Fatal(err)
	}
	check := func(name string, source, converted *string) {
		t.Helper()
		want := *source
		*source = "changed"
		if *converted != want {
			t.Errorf("%s after editing declaration = %q, want %q", name, *converted, want)
		}
	}
	check("relation", &d.Relations[0].Name, &cfg.Relations[0].Name)
	check("foreign key", &d.Relations[0].ForeignKey[0], &cfg.Relations[0].ForeignKey[0])
	check("endpoint", &d.Endpoints[0].Path, &cfg.Endpoints[0].Path)
	check("input field", &d.Endpoints[0].InputSchema[0].Name, &cfg.Endpoints[0].InputSchema[0].Name)
	check("input enum", &d.Endpoints[0].InputSchema[0].Values[0], &cfg.Endpoints[0].InputSchema[0].Values[0])
	check("output field", &d.Endpoints[0].OutputSchema[0].Name, &cfg.Endpoints[0].OutputSchema[0].Name)
	check("output enum", &d.Endpoints[0].OutputSchema[0].Values[0], &cfg.Endpoints[0].OutputSchema[0].Values[0])
	check("search field", &d.SearchFields[0], &cfg.SearchFields[0])
	check("index", &d.Indices[0].Name, &cfg.Indices[0].Name)
	check("index column", &d.Indices[0].Columns[0], &cfg.Indices[0].Columns[0])
	check("form row", &d.Display.Form.Main[0].Row[0], &cfg.Display.Form.Main[0].Row[0])
	check("initial state", &d.States.Initial[0], &cfg.States.Initial[0])
	check("transition", &d.States.Transitions[0].From[0], &cfg.States.Transitions[0].From[0])
}
