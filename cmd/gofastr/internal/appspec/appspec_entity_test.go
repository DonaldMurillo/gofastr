package appspec

import (
	"fmt"
	"go/ast"
	"go/parser"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/entity"
)

func loadBPWithEntity(t *testing.T, entityYAML string) (AppSpec, error) {
	t.Helper()
	return LoadAppSpec(writeTempSpec(t, "app:\n  name: testapp\nentities:\n"+entityYAML))
}

func TestPrimaryKeyRefusedAtLoad(t *testing.T) {
	for name, tc := range map[string]struct{ key, want string }{
		"empty":      {"[]", "non-empty list"},
		"scalar":     {"student_id", "non-empty list"},
		"undeclared": {"[student_id, term]", `"term" is not a declared field`},
		"repeated":   {"[student_id, student_id]", `"student_id" twice`},
		"unkeyable":  {"[student_id, score]", `"score" has a type`},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := loadBPWithEntity(t, "  - name: enrollments\n    primary_key: "+tc.key+"\n    fields:\n      - name: student_id\n        type: string\n      - name: score\n        type: float\n")
			assertErrContains(t, err, name, tc.want)
		})
	}
}

func TestForeignKeyListOfOne(t *testing.T) {
	bp, err := loadBPWithEntity(t, "  - name: authors\n    fields:\n      - name: name\n        type: string\n  - name: posts\n    fields:\n      - name: author_id\n        type: string\n    relations:\n      - type: belongs_to\n        name: author\n        entity: authors\n        foreign_key: [author_id]\n")
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if rel := bp.Entities[1].Relations[0]; !slices.Equal(rel.ForeignKey, []string{"author_id"}) {
		t.Fatalf("ForeignKey = %v, want [author_id]", rel.ForeignKey)
	}
}

func TestForeignKeyRefusedAtLoad(t *testing.T) {
	for name, tc := range map[string]struct{ from, to, want string }{
		"empty list": {"foreign_key: [order_store, order_no]", "foreign_key: []", "non-empty list"},
		"one column": {"foreign_key: [order_store, order_no]", "foreign_key: order_no", "one foreign-key column per key column"},
		"three":      {"foreign_key: [order_store, order_no]", "foreign_key: [order_store, order_no, sku]", "one foreign-key column per key column"},
		"repeated":   {"foreign_key: [order_store, order_no]", "foreign_key: [order_no, ORDER_NO]", "twice"},
		"undeclared": {"foreign_key: [order_store, order_no]", "foreign_key: [order_store, order_ref]", `"order_ref", which is not a declared field`},
		"mistyped":   {"name: order_no\n        type: int", "name: order_no\n        type: string", "type each column like the key column"},
		"uuid":       {"name: order_no\n        type: int", "name: order_no\n        type: uuid", "type each column like the key column"},
		"float":      {"name: order_no\n        type: int", "name: order_no\n        type: float", "type each column like the key column"},
		"int text":   {"name: order_store\n        type: string", "name: order_store\n        type: int", "type each column like the key column"},
		"many to many": {"type: belongs_to\n        name: order\n        entity: orders\n        foreign_key: [order_store, order_no]",
			"type: many_to_many\n        name: order\n        entity: orders\n        through: line_orders\n        local_key: line_id\n        foreign_key_target: order_id", "join entity"},
	} {
		t.Run(name, func(t *testing.T) {
			spec := strings.Replace(clitest.OrderLinesYAML, tc.from, tc.to, 1)
			if spec == clitest.OrderLinesYAML {
				t.Fatalf("edit %q did not apply", tc.from)
			}
			_, err := loadBPWithEntity(t, spec)
			assertErrContains(t, err, name, tc.want)
		})
	}
}

func TestForeignKeyTextTypesLoad(t *testing.T) {
	for _, typ := range []string{"text", "uuid", "enum\n        values: [a, b]", "string\n        max: 20"} {
		spec := strings.Replace(clitest.OrderLinesYAML, "name: order_store\n        type: string", "name: order_store\n        type: "+typ, 1)
		if _, err := loadBPWithEntity(t, spec); err != nil {
			t.Fatalf("order_store typed %s: %v", typ, err)
		}
	}
}

func TestStateFieldRefusedInForeignKey(t *testing.T) {
	spec := strings.Replace(clitest.OrderLinesYAML, "      - name: sku\n        type: string\n",
		"      - name: sku\n        type: string\n      - name: phase\n        type: enum\n        values: [a, b]\n        default: a\n", 1) +
		"    states:\n      field: phase\n      transitions:\n        - key: go\n          from: [a]\n          to: b\n          stamp: STAMP\n"
	if _, err := loadBPWithEntity(t, strings.Replace(spec, "STAMP", "sku", 1)); err != nil {
		t.Fatalf("states outside key failed: %v", err)
	}
	for name, s := range map[string]string{
		"state field": strings.Replace(strings.Replace(spec, "field: phase", "field: order_store", 1), "STAMP", "sku", 1),
		"stamp":       strings.Replace(spec, "STAMP", "order_no", 1),
	} {
		_, err := loadBPWithEntity(t, s)
		assertErrContains(t, err, name, "transitions write")
	}
}

func TestHasManyForeignKeyChecked(t *testing.T) {
	spec := func(fk string) string {
		return "  - name: orders\n    primary_key: [store, no]\n    fields:\n      - name: store\n        type: string\n        required: true\n      - name: no\n        type: int\n        required: true\n    relations:\n      - type: has_many\n        name: lines\n        entity: lines\n        foreign_key: " + fk + "\n  - name: lines\n    fields:\n      - name: order_store\n        type: string\n      - name: order_no\n        type: int\n"
	}
	_, err := loadBPWithEntity(t, spec("order_no"))
	assertErrContains(t, err, "single-col has_many", `"orders" is keyed on (store, no)`)
	if _, err := loadBPWithEntity(t, spec("[order_store, order_no]")); err != nil {
		t.Fatalf("two-column has_many failed: %v", err)
	}
}

func TestValidateRefusesDuplicateField(t *testing.T) {
	dir := writeSpecDir(t, map[string]string{"gofastr.yml": "app:\n  name: Shop\n  module: example.com/shop\nentities:\n  - name: products\n    fields:\n      - name: title\n        type: string\n      - name: title\n        type: text\n"})
	_, err := LoadAppSpec(dir)
	assertErrContains(t, err, "duplicate field", `entity "products" declares field "title" twice`)
}

func TestMultiTenantRefusedWithoutResolver(t *testing.T) {
	wantLoadErr(t, "app:\n  name: Tenanted\n  module: example.com/tenanted\nentities:\n  - name: orders\n    multi_tenant: true\n    fields:\n      - name: total\n        type: float\n", "multi_tenant", "resolver")
}

func TestRelationHiddenKeyLoads(t *testing.T) {
	bp, err := loadBPWithEntity(t, "  - name: users\n    fields:\n      - name: email\n        type: string\n    relations:\n      - type: has_many\n        name: owned_notes\n        entity: notes\n        foreign_key: owner_ref\n        hidden: true\n      - type: has_many\n        name: notes\n        entity: notes\n        foreign_key: owner_ref\n  - name: notes\n    fields:\n      - name: owner_ref\n        type: string\n")
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if !bp.Entities[0].Relations[0].Hidden || bp.Entities[0].Relations[1].Hidden {
		t.Fatalf("relations Hidden = %+v", bp.Entities[0].Relations)
	}
}

func TestRelationHiddenRejectsNonBools(t *testing.T) {
	for _, value := range []string{"yes", "on", "1", "null", "[]"} {
		_, err := loadBPWithEntity(t, fmt.Sprintf("  - name: users\n    fields:\n      - name: name\n        type: string\n    relations:\n      - type: has_many\n        name: notes\n        entity: notes\n        foreign_key: user_id\n        hidden: %s\n  - name: notes\n    fields:\n      - name: user_id\n        type: string\n", value))
		assertErrContains(t, err, "hidden:"+value, "hidden")
	}
}

func TestPackKeepsRelationHidden(t *testing.T) {
	call, err := parser.ParseExpr(`app.Entity("users", framework.EntityConfig{Relations: []framework.Relation{{Type: framework.RelHasMany, Name: "notes", Entity: "notes", Hidden: true}}})`)
	if err != nil {
		t.Fatal(err)
	}
	decl, err := PackEntityDeclFromCall(call.(*ast.CallExpr))
	if err != nil || len(decl.Relations) != 1 || !decl.Relations[0].Hidden {
		t.Fatalf("packed relation = %+v, err=%v", decl.Relations, err)
	}
}

func TestAppSpecDecodesAccess(t *testing.T) {
	bp := mustLoad(t, clitest.AccessAppSpecYAML())
	want := &entity.AccessDeclaration{Read: "posts:read", Create: "posts:write", Update: "posts:write", Delete: "posts:admin"}
	if len(bp.Entities) != 1 || bp.Entities[0].Exposure.Access == nil || *bp.Entities[0].Exposure.Access != *want {
		t.Fatalf("Access = %#v, want %#v", bp.Entities, want)
	}
}

func TestAppSpecRejectsBadAccessKey(t *testing.T) {
	wantLoadErr(t, "app:\n  name: AccessDemo\nentities:\n  - name: posts\n    access:\n      raed: posts:read\n    fields:\n      - name: title\n        type: string\n", `unknown key "raed"`)
}

func checkDecodeEntityLLMMD(t *testing.T, value string) {
	t.Helper()
	src := "app:\n  name: Demo\n"
	if value != "" {
		src += "  entity_llm_md: " + value + "\n"
	}
	field := mustDecode(t, src).App.EntityLLMMD
	if value == "" {
		if field != nil {
			t.Fatal("omitted setting must stay nil")
		}
		return
	}
	if field == nil || *field != (value == "true") {
		t.Fatalf("entity_llm_md did not decode %s", value)
	}
}

func TestDecodeEntityLLMMD(t *testing.T) {
	for _, value := range []string{"", "false", "true"} {
		t.Run("value="+value, func(t *testing.T) { checkDecodeEntityLLMMD(t, value) })
	}
}

func TestEntityLLMMDFreesIndexScreenRoute(t *testing.T) {
	for _, tc := range []struct {
		name    string
		setting *bool
		refused bool
	}{{"omitted", nil, true}, {"true", new(true), true}, {"false", new(false), false}} {
		bp := AppSpec{
			App:      AppSpecApp{Name: "Demo", EntityLLMMD: tc.setting},
			Entities: []framework.EntityDeclaration{{Name: "tickets", Exposure: &framework.ExposureDeclaration{CRUD: new(true)}, Fields: []framework.FieldDeclaration{{Name: "title", Type: "string"}}}},
			Screens:  []AppSpecScreen{{Name: "index", Route: "/api/llm.md", Body: []AppSpecBlock{{Type: "heading", Text: "Index"}}}},
		}
		err := ValidateAppSpec(bp)
		if refused := err != nil && strings.Contains(err.Error(), "framework serves"); refused != tc.refused {
			t.Errorf("entity_llm_md %s: validate=%v want refused=%v", tc.name, err, tc.refused)
		}
	}
}

func TestOwnerScopedKeyNeedsOwner(t *testing.T) {
	spec := func(scope, key, extra string) string {
		return "app:\n  name: Roster\n  module: example.com/roster\nentities:\n  - name: enrollments\n    crud: true\n" + scope + key + "    fields:\n      - name: student_id\n        type: string\n        required: true\n      - name: course_id\n        type: string\n        required: true\n" + extra
	}
	const owner = "    owner_field: user_id\n"
	const userCol = "      - name: user_id\n        type: string\n"
	const uuidCol = "      - name: ref\n        type: uuid\n        auto_generate: uuid\n        read_only: true\n"
	assertErrContains(t, r5YAMLAppSpec(t, spec(owner, "    primary_key: [student_id, course_id]\n", userCol)), "key without owner", `"enrollments"`, "user_id", "primary_key")
	assertErrContains(t, r5YAMLAppSpec(t, spec(owner, "", userCol+"      - name: id\n        type: string\n        required: true\n")), "client id", "auto_generate")
	const genID = "      - name: id\n        type: uuid\n        auto_generate: uuid\n        read_only: true\n"
	for name, ok := range map[string]string{
		"declared generated id": spec(owner, "", userCol+genID),
		"key holds owner":       spec(owner, "    primary_key: [user_id, student_id, course_id]\n", userCol),
		"generated id":          spec(owner, "", userCol),
		"server-made key":       spec(owner, "    primary_key: [ref, course_id]\n", uuidCol),
		"no owner_field":        spec("", "    primary_key: [student_id, course_id]\n", ""),
		"unique index":          spec(owner, "    indices:\n      - name: one_per_user\n        columns: [user_id, student_id, course_id]\n        unique: true\n", ""),
	} {
		if err := r5YAMLAppSpec(t, ok); err != nil {
			t.Errorf("%s refused: %v", name, err)
		}
	}
}

func TestIndexRefusesUndeclaredColumn(t *testing.T) {
	for name, tc := range map[string]struct{ index, want string }{
		"undeclared": {"      - name: idx_posts_nope\n        columns: [title, nope]\n", `names column "nope"`},
		"no columns": {"      - name: idx_posts_empty\n", "names no columns"},
		"repeated":   {"      - name: idx_posts_twice\n        columns: [title, title]\n", `lists column "title" twice`},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := loadBPWithEntity(t, "  - name: posts\n    indices:\n"+tc.index+"    fields:\n      - name: title\n        type: string\n")
			assertErrContains(t, err, name, tc.want)
		})
	}
}

func TestIndexAcceptsEntityColumns(t *testing.T) {
	if _, err := loadBPWithEntity(t, "  - name: authors\n    fields:\n      - name: name\n        type: string\n  - name: posts\n    soft_delete: true\n    indices:\n      - name: idx_posts_feed\n        columns: [author_id, created_at]\n      - name: idx_posts_live\n        columns: [deleted_at, updated_at, id]\n        unique: true\n      - columns: [title]\n    fields:\n      - name: title\n        type: string\n      - name: author_id\n        type: relation\n        to: authors\n"); err != nil {
		t.Fatalf("load refused valid indices: %v", err)
	}
}

func TestIndexRefusesIDUnderNaturalKey(t *testing.T) {
	_, err := loadBPWithEntity(t, "  - name: currencies\n    primary_key: [code]\n    indices:\n      - name: idx_currencies_id\n        columns: [id]\n    fields:\n      - name: code\n        type: string\n        required: true\n")
	assertErrContains(t, err, "id under natural key", `names column "id"`)
}

func TestIndexTenantColumnFollowsTenantField(t *testing.T) {
	decl := func(tenantField string) framework.EntityDeclaration {
		return framework.EntityDeclaration{Name: "posts", Fields: []framework.FieldDeclaration{{Name: "title", Type: "string"}}, Scope: &entity.ScopeDeclaration{MultiTenant: true, TenantField: tenantField}}
	}
	for _, tc := range []struct {
		tenantField, col string
		want             bool
	}{{"", "tenant_id", true}, {"tenant_id", "tenant_id", true}, {"account_id", "account_id", true}, {"account_id", "tenant_id", false}, {"account_id", "title", true}} {
		if got := appSpecIndexableColumn(decl(tc.tenantField), tc.col); got != tc.want {
			t.Errorf("tenant_field %q col %q = %v, want %v", tc.tenantField, tc.col, got, tc.want)
		}
	}
	d := decl("account_id")
	d.Fields = append(d.Fields, framework.FieldDeclaration{Name: "tenant_id", Type: "string"})
	if !appSpecIndexableColumn(d, "tenant_id") {
		t.Error("declared field tenant_id is not indexable")
	}
}

func TestRenamesDecodeFromYAML(t *testing.T) {
	bp, err := loadBPWithEntity(t, "  - name: posts\n    table: posts\n    renames:\n      headline: title\n    fields:\n      - name: title\n        type: string\n")
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	cfg, err := bp.Entities[0].Config()
	if err != nil || cfg.Renames["headline"] != "title" {
		t.Fatalf("Config err=%v renames=%v", err, cfg.Renames)
	}
}

func TestRenamesRejectUnsafeIdentifier(t *testing.T) {
	for _, bad := range []string{`      "old\"; DROP TABLE posts; --": title`, `      headline: "title\"; DROP TABLE posts; --"`} {
		_, err := loadBPWithEntity(t, "  - name: posts\n    table: posts\n    renames:\n"+bad+"\n    fields:\n      - name: title\n        type: string\n")
		assertErrContains(t, err, bad, "not a safe column name")
	}
}

func TestRenamesTargetMustBeDeclared(t *testing.T) {
	_, err := loadBPWithEntity(t, "  - name: posts\n    table: posts\n    renames:\n      headline: nope\n    fields:\n      - name: title\n        type: string\n")
	assertErrContains(t, err, "undeclared rename", "nope")
}

func TestRenameHintAdvisesItsOwnRemoval(t *testing.T) {
	_, err := loadBPWithEntity(t, "  - name: posts\n    table: posts\n    renames:\n      headline: title\n    fields:\n      - name: title\n        type: string\n      - name: headline\n        type: string\n")
	assertErrContains(t, err, "rename hint", "remove the old field", "or remove the hint if the rename has already run")
}

func TestRenameErrorsInSortedOrder(t *testing.T) {
	for range 10 {
		_, err := loadBPWithEntity(t, "  - name: posts\n    table: posts\n    renames:\n      dd: nope_d\n      bb: nope_b\n      aa: nope_a\n      cc: nope_c\n    fields:\n      - name: title\n        type: string\n")
		if err == nil {
			t.Fatal("expected undeclared rename targets to be rejected")
		}
		msg := err.Error()
		a, b, c, d := strings.Index(msg, "nope_a"), strings.Index(msg, "nope_b"), strings.Index(msg, "nope_c"), strings.Index(msg, "nope_d")
		if a < 0 || !(a < b && b < c && c < d) {
			t.Fatalf("rename errors out of order: %v", err)
		}
	}
}

func TestAuthFooterHrefRejectedAtValidate(t *testing.T) {
	for _, c := range []struct {
		name, kind, key, href string
		wantErr               bool
	}{
		{"login javascript", "login_form", "register_href", "javascript:fetch('//x')", true},
		{"signup javascript", "signup_form", "login_href", "javascript:alert(1)", true},
		{"login data uri", "login_form", "register_href", "data:text/html,<script>", true},
		{"login forgot javascript", "login_form", "forgot_href", "javascript:alert(1)", true},
		{"signup register javascript", "signup_form", "register_href", "javascript:alert(1)", true},
		{"login login_href javascript", "login_form", "login_href", "javascript:alert(1)", true},
		{"relative ok", "login_form", "register_href", "/signup", false},
		{"mailto ok", "login_form", "register_href", "mailto:help@example.com", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			yml := "app:\n  name: testapp\nscreens:\n  - name: login\n    route: /login\n    body:\n      - kind: " + c.kind + "\n        props:\n          " + c.key + ": \"" + c.href + "\"\n"
			if c.wantErr {
				wantLoadErr(t, yml, c.key)
			} else {
				mustLoad(t, yml)
			}
		})
	}
}

func readScopeYAML(entityBody string) string {
	return "app:\n  name: RS\n  module: example.com/rs\nentities:\n  - name: posts\n" + entityBody
}

const readScopeFieldsYAML = "    fields:\n      - name: title\n        type: string\n      - name: status\n        type: enum\n        values: [draft, published]\n        default: draft\n      - name: approved\n        type: bool\n        default: false\n"

func refuseReadScope(t *testing.T, body string, substrings ...string) {
	t.Helper()
	wantLoadErr(t, readScopeYAML(body), substrings...)
}

func TestAppSpecDecodesReadScope(t *testing.T) {
	bp := mustLoad(t, readScopeYAML("    crud: true\n    read_scope:\n      filter:\n        - field: status\n          op: eq\n          value: published\n"+readScopeFieldsYAML))
	want := &entity.ReadScopeDeclaration{Filter: []entity.RowPredicateDeclaration{{Field: "status", Op: "eq", Value: "published"}}}
	if got := bp.Entities[0].Exposure.ReadScope; got == nil || !reflect.DeepEqual(*got, *want) {
		t.Fatalf("ReadScope = %#v, want %#v", got, want)
	}
	cfg, err := bp.Entities[0].Config()
	if err != nil || cfg.Exposure.ReadScope == nil || len(cfg.Exposure.ReadScope.Filter) != 1 || cfg.Exposure.ReadScope.Filter[0].Field != "status" || cfg.Exposure.ReadScope.Filter[0].Op != "eq" || cfg.Exposure.ReadScope.Filter[0].Value != "published" {
		t.Fatalf("Config err=%v ReadScope=%#v", err, cfg.Exposure.ReadScope)
	}
}

func TestAppSpecDecodesGroupedReadScope(t *testing.T) {
	bp := mustLoad(t, readScopeYAML("    exposure:\n      crud: true\n      read_scope:\n        unrestricted: posts:review\n        filter:\n          - field: status\n            value: published\n          - field: approved\n            op: eq\n            value: \"true\"\n"+readScopeFieldsYAML))
	want := &entity.ReadScopeDeclaration{Unrestricted: "posts:review", Filter: []entity.RowPredicateDeclaration{{Field: "status", Value: "published"}, {Field: "approved", Op: "eq", Value: "true"}}}
	if got := bp.Entities[0].Exposure.ReadScope; got == nil || !reflect.DeepEqual(*got, *want) {
		t.Fatalf("ReadScope = %#v, want %#v", got, want)
	}
}

func TestAppSpecReadScopeDefaultNil(t *testing.T) {
	bp := mustLoad(t, readScopeYAML("    crud: true\n"+readScopeFieldsYAML))
	cfg, err := bp.Entities[0].Config()
	if err != nil || bp.Entities[0].Exposure.ReadScope != nil || cfg.Exposure.ReadScope != nil {
		t.Fatalf("ReadScope should default nil: err=%v decl=%#v cfg=%#v", err, bp.Entities[0].Exposure.ReadScope, cfg.Exposure.ReadScope)
	}
}

func TestAppSpecRejectsBadReadScopeKey(t *testing.T) {
	refuseReadScope(t, "    read_scope:\n      filters:\n        - field: status\n"+readScopeFieldsYAML, `unknown key "filters"`, "entities[0].read_scope")
}

func TestAppSpecRejectsBadReadScopePredicateKey(t *testing.T) {
	refuseReadScope(t, "    read_scope:\n      filter:\n        - field: status\n          valeu: published\n"+readScopeFieldsYAML, `unknown key "valeu"`, "entities[0].read_scope.filter[0]")
}

func TestAppSpecRejectsUnknownReadScopeOp(t *testing.T) {
	refuseReadScope(t, "    read_scope:\n      filter:\n        - field: status\n          op: equals\n          value: published\n"+readScopeFieldsYAML, `op is "equals"`)
}

func TestAppSpecRejectsReadScopeValueWithValues(t *testing.T) {
	refuseReadScope(t, "    read_scope:\n      filter:\n        - field: status\n          op: in\n          value: published\n          values: [draft, published]\n"+readScopeFieldsYAML, "mutually exclusive")
}

func TestAppSpecRejectsReadScopePredicateWithoutField(t *testing.T) {
	refuseReadScope(t, "    read_scope:\n      filter:\n        - op: eq\n          value: published\n"+readScopeFieldsYAML, "field is required")
}

func TestAppSpecRejectsReadScopeInWithoutValues(t *testing.T) {
	refuseReadScope(t, "    read_scope:\n      filter:\n        - field: status\n          op: in\n"+readScopeFieldsYAML, "non-empty values")
}

func TestAppSpecRejectsReadScopeEqWithValueList(t *testing.T) {
	refuseReadScope(t, "    read_scope:\n      filter:\n        - field: status\n          op: eq\n          values: [draft, published]\n"+readScopeFieldsYAML, "must not set values")
}

func TestAppSpecRejectsEmptyReadScope(t *testing.T) {
	refuseReadScope(t, "    read_scope:\n      unrestricted: \"\"\n"+readScopeFieldsYAML, "filters nothing")
}

func TestAppSpecRejectsUndeclaredReadScopeField(t *testing.T) {
	refuseReadScope(t, "    read_scope:\n      filter:\n        - field: statuz\n          value: published\n"+readScopeFieldsYAML, `entity "posts" read_scope field "statuz" is not a declared field`)
}

func TestAppSpecRejectsHiddenReadScopeField(t *testing.T) {
	refuseReadScope(t, "    read_scope:\n      filter:\n        - field: status\n          value: published\n    fields:\n      - name: title\n        type: string\n      - name: status\n        type: enum\n        values: [draft, published]\n        hidden: true\n", `read_scope field "status" is Hidden`)
}

func TestAppSpecRejectsConflictingReadScope(t *testing.T) {
	refuseReadScope(t, "    read_scope:\n      filter:\n        - field: approved\n          value: \"true\"\n    exposure:\n      read_scope:\n        filter:\n          - field: status\n            value: published\n"+readScopeFieldsYAML, "conflicting values for read_scope and exposure.read_scope")
}

func TestAppSpecConflictingCRUDNamesBothValues(t *testing.T) {
	refuseReadScope(t, "    crud: true\n    exposure:\n      crud: false\n"+readScopeFieldsYAML, "conflicting values for crud and exposure.crud (true != false)")
}

func TestAppSpecAcceptsMatchingReadScope(t *testing.T) {
	bp := mustLoad(t, readScopeYAML("    read_scope:\n      filter:\n        - field: status\n          value: published\n    exposure:\n      read_scope:\n        filter:\n          - field: status\n            value: published\n"+readScopeFieldsYAML))
	want := &entity.ReadScopeDeclaration{Filter: []entity.RowPredicateDeclaration{{Field: "status", Value: "published"}}}
	if got := bp.Entities[0].Exposure.ReadScope; got == nil || !reflect.DeepEqual(*got, *want) {
		t.Fatalf("ReadScope = %#v, want %#v", got, want)
	}
}

func TestAppSpecReadScopeWithAnEmptyFilterMatchesOneWithout(t *testing.T) {
	const with, without = "      unrestricted: posts:review\n      filter: []\n", "      unrestricted: posts:review\n"
	for _, pair := range [][2]string{{with, without}, {without, with}} {
		bp := mustLoad(t, readScopeYAML("    read_scope:\n"+pair[0]+"    exposure:\n      read_scope:\n  "+strings.ReplaceAll(pair[1], "\n      ", "\n        ")+readScopeFieldsYAML))
		if got := bp.Entities[0].Exposure.ReadScope; got == nil || got.Filter != nil || got.Unrestricted != "posts:review" {
			t.Fatalf("ReadScope = %#v, want no filter and posts:review", got)
		}
	}
}

func TestReadScopeRefusesNonScalarNodes(t *testing.T) {
	for name, block := range map[string]string{
		"unrestricted as a list": "\n    read_scope:\n      unrestricted:\n        - content:review\n      filter:\n        - field: status\n          value: published",
		"unrestricted as a map":  "\n    read_scope:\n      unrestricted:\n        perm: content:review\n      filter:\n        - field: status\n          value: published",
		"op as a list":           "\n    read_scope:\n      filter:\n        - field: status\n          op:\n            - neq\n          value: draft",
		"value as a list":        "\n    read_scope:\n      filter:\n        - field: status\n          value:\n            - published",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := DecodeAppSpecFile(writeTempSpec(t, "app:\n  name: t\n  module: example.com/t\nentities:\n  - name: posts\n    crud: true\n    fields:\n      - name: status\n        type: string"+block+"\n"))
			assertErrContains(t, err, name, "single value")
		})
	}
}

func TestDisplayCheckedAtValidate(t *testing.T) {
	spec := func(display string) string {
		return "entities:\n  - name: memos\n    crud: true\n    fields:\n      - name: title\n        type: string\n        required: true\n      - name: status\n        type: enum\n        values: [a, b]\n      - name: secret\n        type: string\n        hidden: true\n    display:\n" + display
	}
	for _, c := range []struct{ display, want string }{
		{"      title_fields: [missing_field]\n", `"missing_field"`},
		{"      facets: [title]\n", "must be an Enum, Bool or Relation"},
		{"      columns: [secret]\n", "Hidden"},
		{"      form:\n        main:\n          - row: [title, secret]\n", "Hidden"},
		{"      views:\n        - key: open\n          where: 'nope = 1'\n", `view "open" where`},
	} {
		wantLoadErr(t, spec(c.display), `"memos"`, c.want)
	}
	for _, display := range []string{
		"      title_fields: [title]\n      facets: [status]\n      columns: [title, created_at]\n",
		"      views:\n        - key: open\n          where: 'status = \"a\"'\n",
	} {
		mustLoad(t, spec(display))
	}
}

func TestListRefusesMissingIDColumn(t *testing.T) {
	for _, keys := range [][]string{{"school", "pupil"}, {"school"}, nil} {
		bp := AppSpec{
			App:      AppSpecApp{Name: "School", APIPrefix: "api"},
			Entities: []framework.EntityDeclaration{{Name: "enrollments", PrimaryKey: keys, Exposure: &framework.ExposureDeclaration{CRUD: new(true)}, Fields: []framework.FieldDeclaration{{Name: "school", Type: "string"}, {Name: "pupil", Type: "string"}}}},
			Screens:  []AppSpecScreen{{Name: "enrollments", Route: "/enrollments", Body: []AppSpecBlock{{Type: "entity_list", Entity: "enrollments", Fields: []string{"id", "school"}}}}},
		}
		if len(keys) == 0 {
			if err := ValidateAppSpec(bp); err != nil {
				t.Fatalf("generated id refused: %v", err)
			}
		} else {
			wantValidateErr(t, bp, `field "id"`)
		}
	}
}
