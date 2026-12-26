package appgen

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	"github.com/DonaldMurillo/gofastr/framework"
)

func TestEntityFormUsesWireNames(t *testing.T) {
	t.Parallel()
	var fields []framework.FieldDeclaration
	for _, field := range []struct{ name, kind string }{
		{"street_line_1", "string"},
		{"delivery_notes", "text"},
		{"address_category", "enum"},
		{"billing_contact", "relation"},
		{"is_primary", "bool"},
		{"floor_number", "int"},
		{"move_in_date", "date"},
		{"last_verified_at", "datetime"},
		{"proof_of_address", "file"},
		{"contact_email", "email"},
	} {
		fields = append(fields, framework.FieldDeclaration{Name: field.name, Type: field.kind, To: "postal_addresses", Values: []string{"home", "work"}})
	}
	expression := appSpecEntityFormExpr(appspec.AppSpec{}, appspec.AppSpecScreen{Name: "home"},
		appspec.AppSpecBlock{Kind: "entity_form", Entity: "addresses"}, []int{0},
		map[string]framework.EntityDeclaration{"addresses": {Name: "addresses", Fields: fields}}, "/api")
	for _, field := range fields {
		wire := appspec.WireKey(field.Name)
		if !strings.Contains(expression, `Name: "`+wire+`"`) || strings.Contains(expression, `Name: "`+field.Name+`"`) {
			t.Errorf("%s control must use wire key %q, not column %q:\n%s", field.Type, wire, field.Name, expression)
		}
		if !strings.Contains(expression, `"field-entity_form_home_0-`+field.Name+`"`) || !strings.Contains(expression, `"addresses", "`+field.Name+`",`) {
			t.Errorf("%s control lost its column-based ID or label lookup", field.Type)
		}
	}
	if !strings.Contains(expression, `"data-rel-entity": "postal_addresses"`) {
		t.Error("relation lookup lost its entity name")
	}
}
