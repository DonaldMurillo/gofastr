package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A field that only a header, query or path tag names belongs to that
// source: a body key spelling its Go name is an unknown key, as it is for
// a json:"-" field, so a body cannot swap the id a route or a gate already
// read, or the token a header carried. A field with a json tag beside its
// source tag stays body-writable (TestBodyPriorityOverQuery).
func TestBodyCannotWriteSourceOwnedField(t *testing.T) {
	var dst struct {
		ID    string `path:"id"`
		Token string `header:"X-Token"`
		Q     string `query:"q"`
		Name  string `json:"name"`
	}
	r := httptest.NewRequest(http.MethodPut, "/things/42?q=listed", strings.NewReader(`{"ID":"7","name":"renamed"}`))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Token", "header-token")
	r.SetPathValue("id", "42")
	err := Bind(r, &dst)
	if dst.ID != "42" || dst.Token != "header-token" || dst.Q != "listed" {
		t.Fatalf("SECURITY: the body rewrote a field another source owns: ID=%q Token=%q Q=%q", dst.ID, dst.Token, dst.Q)
	}
	if err == nil {
		t.Fatal("SECURITY: Bind accepted the body key \"ID\" spelling a path-owned field's Go name; want 400 unknown field")
	}
	if dst.Name != "" {
		t.Fatalf("a refused body was decoded (Name=%q)", dst.Name)
	}
}

type OwnedID struct {
	ID string `path:"id"`
}

// The field a body key writes follows the decoder's rules, not the tag
// walker's: a source-owned field inside an embedded struct tagged
// json:"meta" is reached under "meta", so the body is refused there too.
func TestBodyCannotWriteNestedSourceOwnedField(t *testing.T) {
	var dst struct {
		OwnedID `json:"meta"`
		Name    string `json:"name"`
	}
	r := httptest.NewRequest(http.MethodPut, "/things/42", strings.NewReader(`{"meta":{"ID":"7"},"name":"renamed"}`))
	r.Header.Set("Content-Type", "application/json")
	r.SetPathValue("id", "42")
	err := Bind(r, &dst)
	if dst.ID != "42" {
		t.Fatalf("SECURITY: the body rewrote a path-owned field through its embedded struct: ID=%q", dst.ID)
	}
	if err == nil {
		t.Fatalf(`SECURITY: Bind accepted {"meta":{"ID":"7"}} naming a path-owned field; want 400 unknown field (dst=%+v)`, dst)
	}
}

// A json field at the shallower depth shadows the promoted source-owned
// one, so the body writes that field and the path keeps its own.
func TestBodyWritesJsonFieldOverPromotedSourceField(t *testing.T) {
	var dst struct {
		OwnedID
		ID   string `json:"ID"`
		Name string `json:"name"`
	}
	r := httptest.NewRequest(http.MethodPut, "/things/42", strings.NewReader(`{"ID":"7","name":"renamed"}`))
	r.Header.Set("Content-Type", "application/json")
	r.SetPathValue("id", "42")
	if err := Bind(r, &dst); err != nil || dst.ID != "7" || dst.OwnedID.ID != "42" {
		t.Fatalf("Bind = %v, dst=%+v; want the json field written and the path-owned one kept", err, dst)
	}
}

// MCP params reach the same input struct, so the same rule holds: a param
// naming a header-, path- or query-owned field forges no header and slips
// past the path and query screening.
func TestToolParamsCannotWriteSourceOwnedField(t *testing.T) {
	type input struct {
		Token string `header:"X-Token"`
		ID    string `path:"id"`
		Q     string `query:"q"`
		Name  string `json:"name"`
	}
	echo := Handler[input, input](func(_ context.Context, in input) (input, error) { return in, nil })
	for _, c := range []struct {
		name   string
		params map[string]any
	}{
		{"header", map[string]any{"Token": "forged", "name": "x"}},
		{"path", map[string]any{"id": "42", "ID": "../../etc/passwd\r\n", "name": "x"}},
		{"query", map[string]any{"q": "listed", "Q": "smuggled", "name": "x"}},
	} {
		if out, err := ToolAdapter(echo)(context.Background(), c.params); err == nil {
			t.Errorf("SECURITY: tool params wrote a %s-owned field: %+v", c.name, out)
		}
	}
}
