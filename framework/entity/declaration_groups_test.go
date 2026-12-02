package entity

import (
	"encoding/json"
	"strings"
	"testing"
)

// Every flat shorthand key creates its group when the group is absent,
// lands in its field, and a conflict names that group; a declaration with
// neither keeps the group nil.
func TestDeclarationFlatKeysFillTheirGroup(t *testing.T) {
	for _, tc := range []struct {
		key, flat, other, group string
		set                     func(d EntityDeclaration) bool
	}{
		{"soft_delete", `true`, `false`, "scope", func(d EntityDeclaration) bool { return d.Scope.SoftDelete }},
		{"multi_tenant", `true`, `false`, "scope", func(d EntityDeclaration) bool { return d.Scope.MultiTenant }},
		{"tenant_field", `"t"`, `"u"`, "scope", func(d EntityDeclaration) bool { return d.Scope.TenantField == "t" }},
		{"owner_field", `"o"`, `"u"`, "scope", func(d EntityDeclaration) bool { return d.Scope.OwnerField == "o" }},
		{"cross_owner_read", `"r"`, `"u"`, "scope", func(d EntityDeclaration) bool { return d.Scope.CrossOwnerRead == "r" }},
		{"cursor_field", `"c"`, `"u"`, "pagination", func(d EntityDeclaration) bool { return d.Pagination.CursorField == "c" }},
		{"cursor_fields", `["c"]`, `["u"]`, "pagination", func(d EntityDeclaration) bool { return len(d.Pagination.CursorFields) == 1 }},
		{"max_list_limit", `7`, `8`, "pagination", func(d EntityDeclaration) bool { return d.Pagination.MaxListLimit == 7 }},
		{"crud", `true`, `false`, "exposure", func(d EntityDeclaration) bool { return d.Exposure.CRUD != nil && *d.Exposure.CRUD }},
		{"mcp", `true`, `false`, "exposure", func(d EntityDeclaration) bool { return d.Exposure.MCP }},
		{"public", `true`, `false`, "exposure", func(d EntityDeclaration) bool { return d.Exposure.Public }},
		{"access", `{"read":"r"}`, `{"read":"u"}`, "exposure", func(d EntityDeclaration) bool { return d.Exposure.Access != nil }},
		{"read_scope", `{"unrestricted":"a"}`, `{"unrestricted":"b"}`, "exposure", func(d EntityDeclaration) bool { return d.Exposure.ReadScope != nil }},
	} {
		t.Run(tc.key, func(t *testing.T) {
			var d EntityDeclaration
			if err := json.Unmarshal([]byte(`{"name":"n","`+tc.key+`":`+tc.flat+`}`), &d); err != nil {
				t.Fatal(err)
			}
			if !tc.set(d) {
				t.Fatalf("flat %s did not reach %s: %+v", tc.key, tc.group, d)
			}
			err := json.Unmarshal([]byte(`{"name":"n","`+tc.key+`":`+tc.flat+`,"`+tc.group+`":{"`+tc.key+`":`+tc.other+`}}`), &d)
			if err == nil || !strings.Contains(err.Error(), tc.key+" and "+tc.group+"."+tc.key) {
				t.Fatalf("conflict: %v", err)
			}
		})
	}
	var d EntityDeclaration
	if err := json.Unmarshal([]byte(`{"name":"n"}`), &d); err != nil || d.Scope != nil || d.Pagination != nil || d.Exposure != nil {
		t.Fatalf("no group keys: %+v, %v", d, err)
	}
}
