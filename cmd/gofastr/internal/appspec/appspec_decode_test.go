package appspec

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	coreyaml "github.com/DonaldMurillo/gofastr/core/yaml"
	"github.com/DonaldMurillo/gofastr/framework"
	fwentity "github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

func decodeSpecString(t *testing.T, src string) (AppSpec, error) {
	t.Helper()
	node, err := coreyaml.Parse(src)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	return DecodeAppSpec(node)
}

func covT_decode(t *testing.T, yml string) (AppSpec, error) { return decodeSpecString(t, yml) }

func TestDecodeAppSpecErrorBranches(t *testing.T) {
	for _, yml := range []string{
		"bogus_key: 1\n",
		"app:\n  zzz: 1\n",
		"app:\n  db: not_a_map\n",
		"app:\n  db:\n    bad: 1\n",
		"app:\n  theme:\n    primary:\n      nested: 1\n",
		"entities: not_a_list\n",
		"entities:\n  - name: x\n    bogus: 1\n",
		"entities:\n  - name: x\n    fields: not_a_list\n",
		"entities:\n  - name: x\n    fields:\n      - name: f\n        bad: 1\n",
		"entities:\n  - name: x\n    relations: not_a_list\n",
		"entities:\n  - name: x\n    relations:\n      - type: bogus_rel\n",
		"entities:\n  - name: x\n    relations:\n      - bad: 1\n",
		"entities:\n  - name: x\n    indices: not_a_list\n",
		"entities:\n  - name: x\n    indices:\n      - bad: 1\n",
		"entities:\n  - name: x\n    endpoints: []\n",
		"screens: not_a_list\n",
		"screens:\n  - name: s\n    bogus: 1\n",
		"screens:\n  - name: s\n    body: not_a_list\n",
		"screens:\n  - name: s\n    body:\n      - type: p\n        bad: 1\n",
		"screens:\n  - name: s\n    body:\n      - type: p\n        children: not_a_list\n",
		"screens:\n  - name: s\n    body:\n      - type: p\n        actions: not_a_list\n",
		"screens:\n  - name: s\n    body:\n      - type: p\n        actions:\n          - bad: 1\n",
		"endpoints: not_a_list\n",
		"endpoints:\n  - name: e\n    bad: 1\n",
		"endpoints:\n  - name: e\n    method: GET\n    path: e\n    handler: entities/e.go#E\n",
		"middleware: not_a_list\n",
		"plugins:\n  - bad: 1\n",
		"helpers:\n  - bad: 1\n",
	} {
		wantDecodeErr(t, yml)
	}
}

func TestDecodeAppSpecHappyFullShape(t *testing.T) {
	bp := mustDecode(t, `
app:
  name: Demo
  module: example.com/demo
  static_dir: public
  output_dir: gen
  db:
    driver: sqlite
    url: file:demo.db
  theme:
    primary: "#fff"
entities:
  - name: users
    table: users
    soft_delete: true
    multi_tenant: true
    mcp: true
    timestamps: true
    crud: true
    cursor_field: id
    cursor_fields: [id]
    properties:
      key: value
    fields:
      - name: email
        type: string
        required: true
        unique: true
        max: 100
        min: 1
        pattern: ".+"
        values: [x, y]
        read_only: true
        hidden: true
    relations:
      - type: has_many
        name: posts
        entity: post
        foreign_key: user_id
    indices:
      - name: ix_email
        columns: [email]
        unique: true
screens:
  - name: home
    route: /
    title: Home
    type: page
    body:
      - type: heading
        level: 1
        text: Hi
        actions:
          - name: save
            event: click
            client_js: "console.log(1)"
        children:
          - type: p
            text: child
endpoints:
  - name: ping
    entity: users
    method: GET
    path: ping
    handler: entities/users_endpoints.go#PingHandler
middleware:
  - logging
  - name: auth
    description: requires login
plugins:
  - name: metrics
helpers:
  - name: fmt
`)
	if len(bp.Entities) != 1 || len(bp.Screens) != 1 || len(bp.Endpoints) != 1 || bp.Endpoints[0].Entity != "users" || len(bp.Middleware) != 2 || bp.Middleware[0].Name != "logging" {
		t.Fatalf("unexpected decoded shape: %+v", bp)
	}
}

func TestValidateAppSpecBadThemeToken(t *testing.T) {
	if ValidateAppSpec(AppSpec{App: AppSpecApp{Theme: map[string]string{"not_a_real_token": "#fff"}}}) == nil {
		t.Fatal("expected unsupported theme token error")
	}
}

func TestDecodeEntityFlatKeysNormalizeToGroups(t *testing.T) {
	d := mustDecode(t, "entities:\n  - name: tickets\n    soft_delete: true\n    multi_tenant: true\n    tenant_field: account_id\n    owner_field: user_id\n    cross_owner_read: tickets:read:all\n    cursor_fields: [created_at, id]\n    max_list_limit: 25\n    crud: false\n    mcp: true\n    public: false\n    access:\n      read: tickets:read\n    fields:\n      - name: title\n        type: string\n").Entities[0]
	if d.Scope == nil || !d.Scope.SoftDelete || !d.Scope.MultiTenant || d.Scope.TenantField != "account_id" || d.Scope.OwnerField != "user_id" || d.Scope.CrossOwnerRead != "tickets:read:all" {
		t.Fatalf("scope not normalized: %+v", d.Scope)
	}
	if d.Pagination == nil || len(d.Pagination.CursorFields) != 2 || d.Pagination.MaxListLimit != 25 {
		t.Fatalf("pagination not normalized: %+v", d.Pagination)
	}
	if d.Exposure == nil || d.Exposure.CRUD == nil || *d.Exposure.CRUD || !d.Exposure.MCP || d.Exposure.Access == nil || d.Exposure.Access.Read != "tickets:read" {
		t.Fatalf("exposure not normalized: %+v", d.Exposure)
	}
}

func TestDecodeEntityRejectsConflictingFlatAndGroupedKeys(t *testing.T) {
	for name, declaration := range map[string]string{
		"soft delete":      "    soft_delete: true\n    scope:\n      soft_delete: false\n",
		"multi tenant":     "    multi_tenant: true\n    scope:\n      multi_tenant: false\n",
		"tenant field":     "    tenant_field: tenant_id\n    scope:\n      tenant_field: account_id\n",
		"owner field":      "    owner_field: user_id\n    scope:\n      owner_field: account_id\n",
		"cross owner read": "    cross_owner_read: read:a\n    scope:\n      cross_owner_read: read:b\n",
		"cursor field":     "    cursor_field: id\n    pagination:\n      cursor_field: created_at\n",
		"cursor fields":    "    cursor_fields: [id]\n    pagination:\n      cursor_fields: [created_at, id]\n",
		"max list limit":   "    max_list_limit: 10\n    pagination:\n      max_list_limit: 20\n",
		"crud":             "    crud: true\n    exposure:\n      crud: false\n",
		"mcp":              "    mcp: true\n    exposure:\n      mcp: false\n",
		"public":           "    public: true\n    exposure:\n      public: false\n",
		"access":           "    access:\n      read: read:a\n    exposure:\n      access:\n        read: read:b\n",
	} {
		t.Run(name, func(t *testing.T) {
			wantDecodeErr(t, "entities:\n  - name: tickets\n"+declaration+"    fields:\n      - name: title\n        type: string\n", "conflicting")
		})
	}
}

func TestDecodeRefusals(t *testing.T) {
	const ent = "app:\n  name: a\nentities:\n  - name: notes\n    fields:\n      - name: title\n        type: string\n      - name: secret\n        type: string\n        hidden: true\n      - name: size\n        type: int\n"
	for _, tc := range []struct{ name, src, want string }{
		{"entity_create is no block kind", "screens:\n  - name: home\n    route: /\n    body:\n      - kind: entity_create\n        entity: notes\n", "entity_create is no longer a block kind"},
		{"entity_edit is no block kind", "screens:\n  - name: home\n    route: /\n    body:\n      - kind: entity_edit\n        entity: notes\n", "entity_edit is no longer a block kind"},
		{"dark theme value is a scalar", "app:\n  name: a\n  theme:\n    dark:\n      primary: [red]\n", "app.theme.dark.primary must be a scalar"},
		{"cross_owner_read needs owner_field", ent + "    cross_owner_read: notes:read_all\n", "has no owner_field"},
		{"search on a hidden field", ent + "    search_fields: [secret]\n", `search_fields entry "secret" is Hidden`},
		{"search on a non-text field", ent + "    search_fields: [size]\n", "must be string or text"},
		{"cursor on a hidden field", ent + "    cursor_field: secret\n", `cursor field "secret" is Hidden`},
		{"cursor on a no_query field", "app:\n  name: a\nentities:\n  - name: notes\n    cursor_field: code\n    fields:\n      - name: code\n        type: string\n        required: true\n        no_query: true\n", `cursor field "code" is no_query`},
		{"display key the entity package refuses", ent + "    display:\n      bogus: 1\n", "entities[0].display"},
		{"seed count as a string", ent + "seed:\n  - entity: notes\n    count: \"5\"\n", "must be a whole number"},
		{"seed count with a fraction", ent + "seed:\n  - entity: notes\n    count: 2.5\n", "must be a whole number"},
		{"unknown key under a screen's access", "screens:\n  - name: home\n    route: /\n    access:\n      rol: admin\n", `unknown key "rol" in screens[0].access`},
		{"unknown key under app.auth", "app:\n  name: a\n  auth:\n    dev-mode: false\n", `unknown key "dev-mode" in app.auth`},
		{"access.delete as a list", ent + "    access:\n      delete: [notes:admin]\n", `"delete" must be a single value, got a list`},
		{"app.admin.role as a list", "app:\n  name: a\n  admin:\n    role: [admin]\n", `app.admin: "role" must be a single value, got a list`},
		{"seed weight as a string", ent + "seed:\n  - entity: notes\n    count: 2\n    weights:\n      title:\n        a: \"5\"\n", "must be a whole number"},
	} {
		t.Run(tc.name, func(t *testing.T) { wantDecodeErr(t, tc.src, tc.want) })
	}
}

func TestSeedIntegralFloatCountIsAccepted(t *testing.T) {
	bp := mustDecode(t, "app:\n  name: a\nentities:\n  - name: notes\n    fields:\n      - name: title\n        type: string\nseed:\n  - entity: notes\n    count: 3.0\n    weights:\n      title:\n        a: 2.0\n")
	if len(bp.Seed) != 1 || bp.Seed[0].Count != 3 || bp.Seed[0].Weights["title"]["a"] != 2 {
		t.Fatalf("seed = %+v", bp.Seed)
	}
}

func TestAPIPrefixDefaultsToAPI(t *testing.T) {
	for src, want := range map[string]string{
		"app:\n  name: a\n": "api", "app:\n  name: a\n  api_prefix: /v1/\n": "v1",
		"app:\n  name: a\n  api_prefix: \"\"\n": "", "app:\n  name: a\n  api_prefix: v1//api\n": "v1/api",
		"app:\n  name: a\n  api_prefix: ./v1/api/.\n": "v1/api", "app:\n  name: a\n  api_prefix: /./\n": "",
	} {
		if got := mustDecode(t, src).App.APIPrefix; got != want {
			t.Errorf("%q: APIPrefix = %q, want %q", src, got, want)
		}
	}
}

func TestUnknownKeysReportedSorted(t *testing.T) {
	msg := wantDecodeErr(t, "zeta: 1\neta: 1\ndelta: 1\nbeta: 1\nalpha: 1\ngamma: 1\n").Error()
	last := -1
	for _, key := range []string{"alpha", "beta", "delta", "eta", "gamma", "zeta"} {
		if i := strings.Index(msg, `"`+key+`"`); i < last {
			t.Fatalf("unknown keys not sorted: %s", msg)
		} else {
			last = i
		}
	}
}

const (
	numberApp    = "app:\n  name: a\n"
	numberEntity = numberApp + "entities:\n  - name: notes\n    fields:\n      - name: title\n        type: string\n"
	numberScreen = numberApp + "screens:\n  - name: home\n    route: /\n    body:\n"
)

func TestNumberKeysRefuseWhatIsNoNumber(t *testing.T) {
	for _, tc := range []struct{ name, src, want string }{
		{"quoted max", numberEntity + "        max: \"200\"\n", `fields[0].max must be a number, got "200" at line 8`},
		{"min in words", numberEntity + "        min: two\n", `fields[0].min must be a number, got "two" at line 8`},
		{"max with a digit separator", numberEntity + "        max: 1_000\n", `fields[0].max must be a number, got "1_000"`},
		{"max beyond int64", numberEntity + "        max: 99999999999999999999\n", `fields[0].max must be a number`},
		{"max as a list", numberEntity + "        max: [3]\n", `fields[0].max must be a number, got a list`},
		{"max as a bool", numberEntity + "        max: true\n", `fields[0].max must be a number, got "true"`},
		{"empty max", numberEntity + "        max: \"\"\n", `fields[0].max must be a number, got ""`},
		{"quoted max_list_limit", numberEntity + "    max_list_limit: \"50\"\n", `entities[0].max_list_limit must be a whole number, got "50"`},
		{"quoted grouped max_list_limit", numberEntity + "    pagination:\n      max_list_limit: \"50\"\n", `entities[0].pagination.max_list_limit must be a whole number, got "50"`},
		{"max_list_limit with a fraction", numberEntity + "    max_list_limit: 2.5\n", `entities[0].max_list_limit must be a whole number, got 2.5`},
		{"max_list_limit past int64", numberEntity + "    max_list_limit: 1e30\n", `entities[0].max_list_limit must be a whole number, got 1e+30`},
		{"quoted block limit", numberScreen + "      - kind: entity_list\n        entity: notes\n        limit: \"20\"\n", `body[0].limit must be a whole number, got "20"`},
		{"quoted block level", numberScreen + "      - type: heading\n        text: Hi\n        level: \"2\"\n", `body[0].level must be a whole number, got "2"`},
		{"quoted level prop", numberScreen + "      - kind: heading\n        text: Hi\n        props:\n          level: \"2\"\n", `body[0].props.level must be a whole number, got "2"`},
		{"child block level", numberScreen + "      - type: section\n        children:\n          - type: heading\n            level: two\n", `body[0].level must be a whole number, got "two"`},
	} {
		t.Run(tc.name, func(t *testing.T) { wantDecodeErr(t, tc.src, tc.want) })
	}
}

func TestNumberKeysReadEveryNumberSpelling(t *testing.T) {
	for spelled, want := range map[string]float64{"200": 200, "5.0": 5, "1e3": 1000, "0x10": 16, "-3": -3} {
		bp := mustDecode(t, numberEntity+"        min: "+spelled+"\n    max_list_limit: "+spelled+"\n"+strings.TrimPrefix(numberScreen, numberApp)+"      - type: heading\n        level: "+spelled+"\n        limit: "+spelled+"\n")
		field, block := bp.Entities[0].Fields[0], bp.Screens[0].Body[0]
		if field.Min == nil || *field.Min != want || field.Max != nil {
			t.Errorf("%s: min=%v max=%v, want %v", spelled, field.Min, field.Max, want)
		}
		if got := bp.Entities[0].Pagination.MaxListLimit; got != int(want) || block.Level != int(want) || block.Limit != int(want) {
			t.Errorf("%s: max_list_limit=%d level=%d limit=%d, want %v", spelled, got, block.Level, block.Limit, want)
		}
	}
	for _, blank := range []string{"", " ~", " null"} {
		if got := mustDecode(t, numberEntity+"        max:"+blank+"\n    max_list_limit:"+blank+"\n").Entities[0].Fields[0].Max; got != nil {
			t.Errorf("max:%s = %v, want nil", blank, *got)
		}
	}
}

func TestFieldBoundsNoValueFitsAreRefused(t *testing.T) {
	field := func(keys ...string) string {
		return numberApp + "entities:\n  - name: plans\n    fields:\n      - name: size\n        " + strings.Join(keys, "\n        ") + "\n"
	}
	for want, keys := range map[string][]string{
		"length of at least 0 and at most -5":    {"type: string", "max: -5"},
		"length of at least 10 and at most 3":    {"type: text", "min: 10", "max: 3"},
		"length of at least 2 and at most 1":     {"type: string", "min: 1.2", "max: 1.8"},
		"length of at least 1 and at most 0":     {"type: string", "required: true", "max: 0"},
		"value of at least 10 and at most 3":     {"type: int", "min: 10", "max: 3"},
		"value of at least 3 and at most 2":      {"type: int", "min: 2.2", "max: 2.8"},
		"value of at least 0.5 and at most 0.25": {"type: float", "min: 0.5", "max: 0.25"},
		"value of at least 2 and at most 1":      {"type: decimal", "min: 2", "max: 1"},
	} {
		wantDecodeErr(t, field(keys...), "size", want)
	}
	for _, keys := range [][]string{
		{"type: string", "min: -1", "max: 5"}, {"type: string", "max: 0"}, {"type: string", "min: 4", "max: 4"},
		{"type: int", "min: -8", "max: -5"}, {"type: int", "min: 3", "max: 3"}, {"type: float", "min: 2.2", "max: 2.8"},
		{"type: date", "min: 5", "max: 1"}, {"type: int", "auto_generate: increment", "min: 10", "max: 3"},
	} {
		mustDecode(t, field(keys...))
	}
}

func TestSystemColumnsExistOnlyWhenTheEntityHasThem(t *testing.T) {
	plain := framework.EntityDeclaration{Name: "notes", Timestamps: new(false)}
	full := framework.EntityDeclaration{Name: "notes", Scope: &fwentity.ScopeDeclaration{SoftDelete: true, MultiTenant: true}}
	for _, col := range []string{"created_at", "updated_at", "deleted_at", "tenant_id"} {
		if _, ok := appSpecColumn(plain, col); ok {
			t.Errorf("%s exists on plain entity", col)
		}
		if found, ok := appSpecColumn(full, col); !ok || found != nil {
			t.Errorf("%s: appSpecColumn = %v, %v", col, found, ok)
		}
	}
	if _, ok := appSpecColumn(plain, "id"); !ok {
		t.Error("id must always exist")
	}
	related := framework.EntityDeclaration{Name: "comments", Relations: []framework.Relation{{Name: "post", Type: fwentity.RelManyToOne, Entity: "posts", ForeignKey: []string{"post_id"}}}}
	if found, ok := appSpecColumn(related, "post_id"); !ok || found != nil {
		t.Errorf("relations FK column = %v, %v", found, ok)
	}
}

func TestBlocksDeepIsDepthFirstDocumentOrder(t *testing.T) {
	blocks := []AppSpecBlock{{Text: "a", Children: []AppSpecBlock{{Text: "b", Children: []AppSpecBlock{{Text: "c"}}}, {Text: "d"}}}, {Text: "e"}}
	var got []string
	for _, b := range AppSpecBlocksDeep(blocks) {
		got = append(got, b.Text)
	}
	if want := []string{"a", "b", "c", "d", "e"}; !slices.Equal(got, want) {
		t.Fatalf("order = %q, want %q", got, want)
	}
}

func TestCreateFormFieldOmission(t *testing.T) {
	for _, tc := range []struct {
		field framework.FieldDeclaration
		want  CreateFormFieldStatus
	}{
		{framework.FieldDeclaration{Name: "title"}, CreateFormFieldDrawn},
		{framework.FieldDeclaration{Name: "secret", Hidden: true}, CreateFormFieldHidden},
		{framework.FieldDeclaration{Name: "total", ReadOnly: true}, CreateFormFieldReadOnly},
		{framework.FieldDeclaration{Name: "code", AutoGenerate: "uuid"}, CreateFormFieldReadOnly},
		{framework.FieldDeclaration{Name: "code", AutoGenerate: "none"}, CreateFormFieldDrawn},
		{framework.FieldDeclaration{Name: "id"}, CreateFormFieldServerFilled},
		{framework.FieldDeclaration{Name: "created_at"}, CreateFormFieldServerFilled},
		{framework.FieldDeclaration{Name: "updated_at"}, CreateFormFieldServerFilled},
		{framework.FieldDeclaration{Name: "deleted_at"}, CreateFormFieldServerFilled},
	} {
		if got := CreateFormFieldOmission(tc.field); got != tc.want {
			t.Errorf("CreateFormFieldOmission(%+v) = %d, want %d", tc.field, got, tc.want)
		}
	}
}

func TestDeclKeyIsID(t *testing.T) {
	for _, tc := range []struct {
		key  []string
		want bool
	}{{nil, true}, {[]string{"id"}, true}, {[]string{"slug"}, false}, {[]string{"id", "slug"}, false}} {
		if got := DeclKeyIsID(framework.EntityDeclaration{PrimaryKey: tc.key}); got != tc.want {
			t.Errorf("DeclKeyIsID(%q) = %v, want %v", tc.key, got, tc.want)
		}
	}
}

func TestToSnakeCase(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"", ""}, {"blog_posts", "blog_posts"}, {"blog-posts", "blog_posts"}, {"blog posts", "blog_posts"},
		{"_leading", "leading"}, {"trailing_", "trailing"}, {"a__b", "a_b"}, {"-a-b-", "a_b"},
		{"BlogPost", "blog_post"}, {"OrderItem", "order_item"}, {"A", "a"}, {"AbC", "ab_c"},
		{"BlogPOST", "blog_post"}, {"ParseURL", "parse_url"}, {"HTTPServer", "http_server"},
		{"APIKey", "api_key"}, {"OAuth2Token", "o_auth2_token"}, {"UploadS3Bucket", "upload_s3_bucket"},
		{"V2Ray", "v2_ray"}, {"HTTP2", "http2"}, {"SHA256Sum", "sha256_sum"},
		{"ParseHTTPURL", "parse_httpurl"}, {"HTTP_Server", "http_server"}, {"api-key-Value", "api_key_value"},
	} {
		if got := ToSnakeCase(c.in); got != c.want {
			t.Errorf("ToSnakeCase(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestToCamelCase(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"", ""}, {"already", "Already"}, {"blog_posts", "BlogPosts"}, {"user-name", "UserName"},
		{"a b c", "ABC"}, {"__", ""}, {"two_fa_tokens", "TwoFaTokens"},
	} {
		if got := ToCamelCase(c.in); got != c.want {
			t.Errorf("ToCamelCase(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestToCamelJSONCases(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"", ""}, {"user_name", "userName"}, {"X", "x"}, {"two_fa_tokens", "twoFaTokens"}, {"APIKey", "aPIKey"},
	} {
		if got := ToCamelJSON(c.in); got != c.want {
			t.Errorf("ToCamelJSON(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestSnakeCamelRoundTrip(t *testing.T) {
	for _, n := range []string{"blog_posts", "order_items", "two_fa_tokens", "user", "http_server", "api_key", "audit_log"} {
		if got := ToSnakeCase(ToCamelCase(n)); got != n {
			t.Errorf("round trip %q = %q", n, got)
		}
	}
}

func TestToCamelJSON(t *testing.T) {
	if ToCamelJSON("") != "" || ToCamelJSON("user_name") != "userName" {
		t.Fatalf("ToCamelJSON failed")
	}
}

func TestAppSpecTitleOrName(t *testing.T) {
	if (AppSpecScreen{Title: "T", Name: "N"}).TitleOrName() != "T" || (AppSpecScreen{Name: "N"}).TitleOrName() != "N" {
		t.Fatal("TitleOrName failed")
	}
}

func TestDisplayNameAcronyms(t *testing.T) {
	for in, want := range map[string]string{"mrr": "MRR", "customer_id": "Customer ID", "api_key": "API Key", "generic_name": "Generic Name", "url": "URL"} {
		if got := ToDisplayName(in); got != want {
			t.Errorf("ToDisplayName(%q) = %q, want %q", in, got, want)
		}
	}
	if humanizeFieldLabel("mrr") != "MRR" || humanizeFieldLabel("customer_id") != "Customer" {
		t.Fatal("humanizeFieldLabel failed")
	}
}

func TestPhraseCollectorDedupesAndNumbers(t *testing.T) {
	p := &AppSpecPhrases{Ns: "shop.screens.home", Prefix: "homeScreenText", ByText: map[string]string{}, Keys: map[string]bool{}, Vars: map[string]bool{}}
	if p.Used() || p.Block() != "" {
		t.Fatal("empty collector must declare nothing")
	}
	first := p.Use("Sign in")
	if p.Use("Sign in") != first {
		t.Fatal("duplicate English produced different phrase")
	}
	if second := p.Use("Sign in!"); first != "homeScreenTextSignIn" || second != "homeScreenTextSignIn2" {
		t.Fatalf("names = %q, %q", first, second)
	}
	block := p.Block()
	if i, j := strings.Index(block, `"shop.screens.home.sign_in", "Sign in"`), strings.Index(block, `"shop.screens.home.sign_in_2", "Sign in!"`); i < 0 || j < 0 || j < i {
		t.Fatalf("block order wrong:\n%s", block)
	}
}

func TestPhraseSlugRules(t *testing.T) {
	for in, want := range map[string]string{
		"Sign in": "sign_in", "Don't miss it": "dont_miss_it",
		"One two three four five six": "one_two_three_four", "30-day trial": "n30_day_trial",
		"日本語": "text", "  — Already a member? Sign in —": "already_a_member_sign",
	} {
		if got := appSpecPhraseSlug(in); got != want {
			t.Errorf("appSpecPhraseSlug(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestAppSpecRejectsUnknownPWAKey(t *testing.T) {
	wantLoadErr(t, "app:\n  name: Demo\n  pwa:\n    enabled: true\n    bogus: 1\n", `unknown key "bogus"`)
}

func TestAppSpecRejectsBadPWADisplay(t *testing.T) {
	wantLoadErr(t, "app:\n  name: Demo\n  pwa:\n    enabled: true\n    display: popup\n", "app.pwa.display")
}

func TestControlEnumsFoldASCIIOnly(t *testing.T) {
	for _, b := range []AppSpecBlock{
		{Kind: "action_button", Props: map[string]any{"label": "x", "variant": "ſecondary"}},
		{Kind: "action_button", Props: map[string]any{"label": "x", "type": "ſubmit"}},
	} {
		if validateAppSpecBlock("s", nil, b) == nil {
			t.Errorf("%v validated", b.Props)
		}
	}
	accepted := AppSpecBlock{Kind: "action_button", Props: normalizeControlProps("action_button", map[string]any{"label": "x", "variant": "GHOST", "type": "Submit"})}
	if err := validateAppSpecBlock("s", nil, accepted); err != nil || accepted.Props["variant"] != "ghost" || accepted.Props["type"] != "submit" {
		t.Fatalf("ASCII-cased enums failed: err=%v props=%v", err, accepted.Props)
	}
}

func TestDecodeAppSpecFileJSONAndBadExt(t *testing.T) {
	dir := t.TempDir()
	jsonBP := filepath.Join(dir, "bp.json")
	if err := os.WriteFile(jsonBP, []byte(`{"app":{"name":"D","module":"ex.com/d"},"entities":[{"name":"users","fields":[{"name":"email","type":"string"}]}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := DecodeAppSpecFile(jsonBP); err != nil {
		t.Fatalf("json app spec: %v", err)
	}
	bad := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(bad, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := DecodeAppSpecFile(bad); err == nil {
		t.Fatal("malformed json should error")
	}
	if _, err := DecodeAppSpecFile(filepath.Join(dir, "x.txt")); err == nil {
		t.Fatal("non-app-spec extension should error")
	}
}

func TestLoadAppSpecPathDirectoryMerge(t *testing.T) {
	dir := writeSpecDir(t, map[string]string{
		"a.gofastr.yml": "app:\n  name: A\n  module: ex.com/a\n",
		"b.gofastr.yml": "entities:\n  - name: users\n    fields:\n      - name: email\n        type: string\n",
	})
	bp, err := LoadAppSpecPath(dir, false)
	if err != nil || bp.App.Name != "A" || len(bp.Entities) != 1 {
		t.Fatalf("dir merge: bp=%+v err=%v", bp, err)
	}
}

func sc(v any) *coreyaml.Node                { return &coreyaml.Node{Kind: coreyaml.Scalar, Value: v} }
func lst(n ...*coreyaml.Node) *coreyaml.Node { return &coreyaml.Node{Kind: coreyaml.List, List: n} }
func mp(m map[string]*coreyaml.Node) *coreyaml.Node {
	return &coreyaml.Node{Kind: coreyaml.Map, Map: m}
}

func TestAppSpecScalarHelpers(t *testing.T) {
	if !boolValue(sc(true)) || boolValue(sc("false")) || !boolValue(sc("TRUE")) || boolValue(nil) || boolValue(lst()) {
		t.Fatal("boolValue failed")
	}
	if scalarValue(sc("hi")) != "hi" || scalarValue(lst()) != nil {
		t.Fatal("scalarValue failed")
	}
}

func TestAppSpecNumberHelpers(t *testing.T) {
	numbers := map[string]*coreyaml.Node{"int": sc(int64(5)), "float": sc(1.5), "word": sc("x")}
	if n, err := intValue(numbers, "int", "c"); n != 5 || err != nil {
		t.Fatalf("intValue int = %d, %v", n, err)
	}
	if n, err := intValue(numbers, "absent", "c"); n != 0 || err != nil {
		t.Fatalf("intValue absent = %d, %v", n, err)
	}
	for _, key := range []string{"float", "word"} {
		if _, err := intValue(numbers, key, "c"); err == nil {
			t.Fatalf("intValue %s should error", key)
		}
	}
	if n, err := floatValue(numbers, "float", "c"); err != nil || n == nil || *n != 1.5 {
		t.Fatalf("floatValue float = %v, %v", n, err)
	}
	if n, err := floatValue(numbers, "absent", "c"); n != nil || err != nil {
		t.Fatalf("floatValue absent = %v, %v", n, err)
	}
	if _, err := floatValue(numbers, "word", "c"); err == nil {
		t.Fatal("floatValue word should error")
	}
}

func TestExpectMapAndList(t *testing.T) {
	if _, err := expectMap(nil, "x"); err == nil {
		t.Fatal("nil map should error")
	}
	if _, err := expectMap(lst(), "x"); err == nil {
		t.Fatal("list-as-map should error")
	}
	if _, err := expectMap(mp(nil), "x"); err != nil {
		t.Fatalf("valid map: %v", err)
	}
	if l, err := expectList(nil, "x"); err != nil || l != nil {
		t.Fatal("nil list should return nil,nil")
	}
	if _, err := expectList(sc("x"), "y"); err == nil {
		t.Fatal("scalar-as-list should error")
	}
	if _, err := expectList(lst(sc("a")), "y"); err != nil {
		t.Fatalf("valid list: %v", err)
	}
}

func TestRelationTypeFromStringAndScreenType(t *testing.T) {
	for in, want := range map[string]framework.RelationType{
		"": framework.RelManyToOne, "belongs_to": framework.RelManyToOne,
		"has_one": framework.RelHasOne, "has_many": framework.RelHasMany, "many_to_many": framework.RelManyToMany,
	} {
		if got, err := relationTypeFromString(in); err != nil || got != want {
			t.Errorf("relationTypeFromString(%q)=%v,%v want %v", in, got, err, want)
		}
	}
	if _, err := relationTypeFromString("bogus"); err == nil {
		t.Fatal("bad relation type")
	}
	for in, want := range map[string]string{
		"": "app.ScreenPage", "page": "app.ScreenPage", "drawer": "app.ScreenDrawer",
		"sheet": "app.ScreenSheet", "dialog": "app.ScreenDialog", "modal": "app.ScreenDialog",
	} {
		if got, err := ScreenTypeConst(in); err != nil || got != want {
			t.Errorf("ScreenTypeConst(%q)=%q,%v want %q", in, got, err, want)
		}
	}
	if _, err := ScreenTypeConst("bogus"); err == nil {
		t.Fatal("bad screen type")
	}
}

func TestAppSpecThemeColorPathAll(t *testing.T) {
	for _, k := range []string{"primary", "primary-fg", "secondary", "background", "surface", "surface-soft", "text", "text-muted", "text-subtle", "border", "border-strong", "accent", "success", "warning", "danger", "danger-fg", "info"} {
		if _, ok := AppSpecThemeColorPath(k); !ok {
			t.Errorf("AppSpecThemeColorPath(%q) not ok", k)
		}
	}
	if _, ok := AppSpecThemeColorPath("nonsense"); ok {
		t.Fatal("unknown key should be !ok")
	}
}

func TestFieldDefaultCheckedAtValidate(t *testing.T) {
	spec := func(field string) string {
		return "entities:\n  - name: things\n    crud: true\n    fields:\n      - name: title\n        type: string\n" + field
	}
	for _, field := range []string{
		"      - name: status\n        type: enum\n        values: [draft, published]\n        default: shipped\n",
		"      - name: num\n        type: int\n        default: notanumber\n",
		"      - name: flag\n        type: bool\n        default: maybe\n",
		"      - name: label\n        type: string\n        required: true\n        default: \"\"\n",
	} {
		wantLoadErr(t, spec(field), "invalid Default", `entity "things"`)
	}
	for _, field := range []string{
		"      - name: status\n        type: enum\n        values: [draft, published]\n        default: draft\n",
		"      - name: num\n        type: int\n        default: 5\n",
		"      - name: price\n        type: decimal\n        default: 0\n",
		"      - name: flag\n        type: bool\n        default: true\n",
		"      - name: label\n        type: string\n        default: \"\"\n",
	} {
		mustLoad(t, spec(field))
	}
}

func TestFieldPatternCheckedAtValidate(t *testing.T) {
	spec := func(kind, pattern string) string {
		return "entities:\n  - name: things\n    fields:\n      - name: code\n        type: " + kind + "\n        pattern: " + strconv.Quote(pattern) + "\n"
	}
	for kind, pattern := range map[string]string{"string": "[A-Z", "text": "^(?=.*[0-9]).+$", "": `(a)\1`} {
		_, err := validateSeedSpec(t, spec(kind, pattern))
		assertErrContains(t, err, kind+" "+pattern, `entity "things" field "code" has the pattern`)
	}
	for kind, pattern := range map[string]string{"string": `^[A-Z]{2}\d+$`, "int": "[A-Z"} {
		if _, err := validateSeedSpec(t, spec(kind, pattern)); err != nil {
			t.Errorf("%s pattern %q refused: %v", kind, pattern, err)
		}
	}
}

func TestAppSpecAcceptsNamesTheRepoCanWrite(t *testing.T) {
	for _, name := range []string{"Title", "HTTPCode", "_note"} {
		bp := AppSpec{Entities: []framework.EntityDeclaration{
			{Name: "authors", Fields: []framework.FieldDeclaration{{Name: "email", Type: "string"}}},
			{Name: "posts", Fields: []framework.FieldDeclaration{{Name: name, Type: "string"}}},
		}}
		if err := ValidateAppSpec(bp); err != nil && strings.Contains(err.Error(), `"`+name+`"`) {
			t.Errorf("field %q refused: %v", name, err)
		}
		bp.Entities[1].Fields = []framework.FieldDeclaration{{Name: "headline", Type: "string"}, {Name: "author_id", Type: "string"}}
		bp.Entities[1].Relations = []framework.Relation{{Type: framework.RelManyToOne, Name: name, Entity: "authors", ForeignKey: []string{"author_id"}}}
		if err := ValidateAppSpec(bp); err != nil && strings.Contains(err.Error(), `"`+name+`"`) {
			t.Errorf("relation %q refused: %v", name, err)
		}
	}
	for _, pair := range [][2]string{{"Title", "title"}, {"_note", "note"}} {
		bp := AppSpec{Entities: []framework.EntityDeclaration{{Name: "posts", Fields: []framework.FieldDeclaration{{Name: pair[0], Type: "string"}, {Name: pair[1], Type: "string"}}}}}
		wantValidateErr(t, bp, "collides with field")
	}
	checkCreateOneKeepsUpperCaseField(t)
}

func checkCreateOneKeepsUpperCaseField(t *testing.T) {
	t.Helper()
	db := sqltest.OpenMemory(t)
	a := framework.NewApp(framework.WithDB(db), framework.WithoutDefaultMiddleware())
	cfg, err := framework.EntityDeclaration{Name: "posts", Fields: []framework.FieldDeclaration{{Name: "Title", Type: "string"}}}.Config()
	if err != nil {
		t.Fatal(err)
	}
	a.Entity("posts", cfg)
	if err := framework.AutoMigrate(db, a.Registry); err != nil {
		t.Fatal(err)
	}
	ent, err := a.Registry.Get("posts")
	if err != nil {
		t.Fatal(err)
	}
	body, err := framework.MarshalEntity(struct {
		Title *string `json:"Title,omitempty"`
	}{Title: new("kept")})
	if err != nil {
		t.Fatal(err)
	}
	if row, err := framework.NewCrudHandler(ent, db).CreateOne(context.Background(), body); err != nil || row["Title"] != "kept" {
		t.Fatalf("CreateOne Title: row=%v err=%v", row, err)
	}
}
