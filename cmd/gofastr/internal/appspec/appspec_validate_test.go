package appspec

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/core/settings"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/entityui"
	"github.com/DonaldMurillo/gofastr/framework/filter"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	"github.com/DonaldMurillo/gofastr/kiln/world"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

func covT_entity(name string) framework.EntityDeclaration {
	return framework.EntityDeclaration{Name: name, Fields: []framework.FieldDeclaration{{Name: "title", Type: "string"}}}
}

func covT_endpoint(name string) settings.Endpoint {
	return settings.Endpoint{Name: name, Entity: "posts", Method: "POST", Path: "{id}/" + name, Handler: "entities/posts_endpoints.go#" + ToCamelCase(name)}
}

func TestRelationFieldUnknownEntity(t *testing.T) {
	bp := AppSpec{Entities: []framework.EntityDeclaration{{Name: "posts", Fields: []framework.FieldDeclaration{{Name: "title", Type: "string"}, {Name: "author_id", Type: "relation", To: "users"}}}}}
	wantValidateErr(t, bp, "author_id", `"users"`, "declare")
}

func TestRelationFieldMissingTo(t *testing.T) {
	bp := AppSpec{Entities: []framework.EntityDeclaration{{Name: "posts", Fields: []framework.FieldDeclaration{{Name: "author_id", Type: "relation"}}}}}
	wantValidateErr(t, bp, "author_id", "to:")
}

func TestRelationFieldKnownEntityOK(t *testing.T) {
	bp := AppSpec{Entities: []framework.EntityDeclaration{
		{Name: "users", Fields: []framework.FieldDeclaration{{Name: "email", Type: "string"}}},
		{Name: "posts", Fields: []framework.FieldDeclaration{{Name: "author_id", Type: "relation", To: "users"}}},
	}}
	if err := ValidateAppSpec(bp); err != nil {
		t.Fatalf("relation field to declared entity failed: %v", err)
	}
}

const refusalEntities = "entities:\n  - name: notes\n    fields:\n      - name: title\n        type: string\n        required: true\n      - name: secret\n        type: string\n        hidden: true\n      - name: size\n        type: int\n  - name: tags\n    crud: false\n    fields:\n      - name: label\n        type: string\n"

func refusalSpec(appYAML, entities, rest string) string {
	return "app:\n  name: a\n  module: example.com/a\n" + appYAML + refusalEntities + entities + rest
}

func refusalScreen(block string) string {
	return "screens:\n  - name: page\n    route: /page/{id}\n    body:\n" + block
}

func TestValidateRefusals(t *testing.T) {
	for _, tc := range []struct{ name, src, want string }{
		{"pwa start_url is root-relative", refusalSpec("  pwa:\n    enabled: true\n    start_url: home\n", "", ""), "app.pwa.start_url"},
		{"pwa scope is root-relative", refusalSpec("  pwa:\n    enabled: true\n    scope: app\n", "", ""), "app.pwa.scope"},
		{"theme value grammar", refusalSpec("  theme:\n    primary: \"red;}\"\n", "", ""), "app.theme primary"},
		{"dark theme token", refusalSpec("  theme:\n    dark:\n      bogus: red\n", "", ""), "unsupported color token"},
		{"dark theme value grammar", refusalSpec("  theme:\n    dark:\n      primary: \"red;}\"\n", "", ""), "app.theme.dark primary"},
		{"table is an identifier", refusalSpec("", "  - name: logs\n    table: bad-name\n    fields:\n      - name: line\n        type: string\n", ""), "(it becomes a SQL identifier"},
		{"enum value has no invisible rune", refusalSpec("", "  - name: logs\n    fields:\n      - name: level\n        type: enum\n        values: [\"ok\", \"a\u200bb\"]\n", ""), "C1 control or invisible"},
		{"rename to itself", refusalSpec("", "  - name: logs\n    renames:\n      line: line\n    fields:\n      - name: line\n        type: string\n", ""), "to itself"},
		{"rename keeps the old field", refusalSpec("", "  - name: logs\n    renames:\n      line: text\n    fields:\n      - name: line\n        type: string\n      - name: text\n        type: string\n", ""), "while still declaring"},
		{"relation has a name", refusalSpec("", "  - name: logs\n    relations:\n      - entity: notes\n    fields:\n      - name: line\n        type: string\n", ""), "relation with no name"},
		{"relation name is an identifier", refusalSpec("", "  - name: logs\n    relations:\n      - name: 2nd\n        entity: notes\n    fields:\n      - name: line\n        type: string\n", ""), "does not produce a valid Go identifier: it is emitted as a struct field"},
		{"relation name is not a field", refusalSpec("", "  - name: logs\n    relations:\n      - name: line\n        entity: notes\n    fields:\n      - name: line\n        type: string\n", ""), "collides with field line"},
		{"fields fold to one Postgres column", refusalSpec("", "  - name: logs\n    fields:\n      - name: aB\n        type: string\n      - name: ab\n        type: string\n", ""), "field \"ab\" collides with field \"aB\""},
		{"layout is known", refusalSpec("", "", "screens:\n  - name: home\n    route: /\n    layout: markting\n"), "is not a layout"},
		{"composite key param", refusalSpec("", "  - name: items\n    primary_key: [org, code]\n    fields:\n      - name: org\n        type: string\n        required: true\n      - name: code\n        type: string\n        required: true\n", "screens:\n  - name: item\n    route: /items/{code}/{id}\n    body:\n      - kind: entity_detail\n        entity: items\n"), "is a key column of the record it shows"},
		{"hook handler is set", refusalSpec("", "", "hooks:\n  - id: h\n    entity: notes\n    when: before_create\n"), "handler is required"},
		{"hook handlers differ", refusalSpec("", "", "hooks:\n  - id: a\n    entity: notes\n    when: before_create\n    handler: Check\n  - id: b\n    entity: notes\n    when: after_create\n    handler: Check\n"), "duplicate hook handler"},
		{"nav icon has no markup", refusalSpec("", "", "nav:\n  - label: Home\n    href: /\n    icon: \"<b>x</b>\"\n"), "contains markup"},
		{"nav icon has no unclosed tag", refusalSpec("", "", "nav:\n  - label: Home\n    href: /\n    icon: \"<img src=x onerror=alert(1)\"\n"), "contains markup"},
		{"nav icon has no closing angle bracket", refusalSpec("", "", "nav:\n  - label: Home\n    href: /\n    icon: \"a>b\"\n"), "contains markup"},
		{"nav icon has no entity", refusalSpec("", "", "nav:\n  - label: Home\n    href: /\n    icon: \"&amp;\"\n"), "contains markup"},
		{"nav icon has no control byte", refusalSpec("", "", "nav:\n  - label: Home\n    href: /\n    icon: \"a\\u0001b\"\n"), "contains markup"},
		{"nav icon has no unit separator", refusalSpec("", "", "nav:\n  - label: Home\n    href: /\n    icon: \"a\\u001fb\"\n"), "contains markup"},
		{"nav icon has no delete byte", refusalSpec("", "", "nav:\n  - label: Home\n    href: /\n    icon: \"a\\u007fb\"\n"), "contains markup"},
		{"nav icon has no double quote", refusalSpec("", "", "nav:\n  - label: Home\n    href: /\n    icon: \"a\\\"b\"\n"), "contains markup"},
		{"nav icon has no single quote", refusalSpec("", "", "nav:\n  - label: Home\n    href: /\n    icon: \"a'b\"\n"), "contains markup"},
		{"nav icon has no backtick", refusalSpec("", "", "nav:\n  - label: Home\n    href: /\n    icon: \"a`b\"\n"), "contains markup"},
		{"nav icon has no backslash", refusalSpec("", "", "nav:\n  - label: Home\n    href: /\n    icon: \"a\\\\b\"\n"), "contains markup"},
		{"nested nav icon has no markup", refusalSpec("", "", "nav:\n  - label: Home\n    href: /\n    items:\n      - label: Child\n        href: /child\n        icon: \"<b>x</b>\"\n"), "nav item \"Child\" icon"},
		{"enum value has no C1 control", refusalSpec("", "  - name: logs\n    fields:\n      - name: level\n        type: enum\n        values: [\"ok\", \"a\\u0085b\"]\n", ""), "C1 control or invisible"},
		{"one list per entity at any depth", refusalSpec("", "", refusalScreen("      - kind: entity_list\n        entity: notes\n      - kind: section\n        props:\n          heading: More\n        children:\n          - kind: entity_list\n            entity: notes\n")), "lists entity \"notes\" more than once"},
		{"filter only on a list", refusalSpec("", "", refusalScreen("      - type: paragraph\n        text: hi\n        filter: a=b\n")), "filter applies only to an entity_list"},
		{"list field not hidden", refusalSpec("", "", refusalScreen("      - kind: entity_list\n        entity: notes\n        fields: [secret]\n")), "is hidden on entity"},
		{"list field not omitted", refusalSpec("", "  - name: logs\n    display:\n      fields:\n        line:\n          omit: true\n    fields:\n      - name: line\n        type: string\n", refusalScreen("      - kind: entity_list\n        entity: logs\n        fields: [line]\n")), "omitted by entity"},
		{"list field once", refusalSpec("", "", refusalScreen("      - kind: entity_list\n        entity: notes\n        fields: [title, title]\n")), "is listed twice"},
		{"form names an entity", refusalSpec("", "", refusalScreen("      - kind: entity_form\n")), "entity_form block entity is required"},
		{"form entity is declared", refusalSpec("", "", refusalScreen("      - kind: entity_form\n        entity: nope\n")), "entity_form targets unknown entity"},
		{"form entity has crud", refusalSpec("", "", refusalScreen("      - kind: entity_form\n        entity: tags\n")), "entity_form target \"tags\" must enable crud"},
		{"form mode is create or edit", refusalSpec("", "", refusalScreen("      - kind: entity_form\n        entity: notes\n        mode: update\n")), "entity_form mode must be"},
		{"detail names an entity", refusalSpec("", "", refusalScreen("      - kind: entity_detail\n")), "entity_detail block entity is required"},
		{"detail entity is declared", refusalSpec("", "", refusalScreen("      - kind: entity_detail\n        entity: nope\n")), "entity_detail targets unknown entity"},
		{"detail entity has crud", refusalSpec("", "", refusalScreen("      - kind: entity_detail\n        entity: tags\n")), "entity_detail target \"tags\" must enable crud"},
		{"detail takes no text", refusalSpec("", "", refusalScreen("      - kind: entity_detail\n        entity: notes\n        text: Note\n")), "takes no text or fields"},
		{"auth action is a string", refusalSpec("", "", refusalScreen("      - kind: login_form\n        props:\n          action: 5\n")), "action must be a string"},
		{"auth action is safe", refusalSpec("", "", refusalScreen("      - kind: login_form\n        props:\n          action: \"javascript:alert(1)\"\n")), "is not a safe form action"},
		{"chart source is complete", refusalSpec("", "", refusalScreen("      - kind: bar_chart\n        props:\n          source:\n            entity: notes\n")), "needs both entity and group_by"},
		{"chart entity is declared", refusalSpec("", "", refusalScreen("      - kind: bar_chart\n        props:\n          source:\n            entity: nope\n            group_by: title\n")), "source targets unknown entity"},
		{"stat card source names an entity", refusalSpec("", "", refusalScreen("      - kind: stat_card\n        props:\n          label: Notes\n          source:\n            agg: count\n")), "stat_card source needs entity"},
		{"stat card entity is declared", refusalSpec("", "", refusalScreen("      - kind: stat_card\n        props:\n          label: Notes\n          source:\n            entity: nope\n")), "stat_card source targets unknown entity"},
		{"stat card entity has crud", refusalSpec("", "", refusalScreen("      - kind: stat_card\n        props:\n          label: Notes\n          source:\n            entity: tags\n")), "stat_card source entity \"tags\" must enable crud"},
		{"options are a list", refusalSpec("", "", refusalScreen("      - kind: select_field\n        props:\n          label: L\n          name: n\n          options: x\n")), "options must be a list"},
		{"option label is text", refusalSpec("", "", refusalScreen("      - kind: select_field\n        props:\n          label: L\n          name: n\n          options:\n            - label: 5\n")), "options[0].label must be a string"},
		{"option is text or a map", refusalSpec("", "", refusalScreen("      - kind: select_field\n        props:\n          label: L\n          name: n\n          options: [5]\n")), "must be a string or a {label, value} map"},
		{"option has a label", refusalSpec("", "", refusalScreen("      - kind: select_field\n        props:\n          label: L\n          name: n\n          options: [\" \"]\n")), "options[0] needs a label"},
		{"table columns are a list", refusalSpec("", "", refusalScreen("      - kind: data_table\n        props:\n          columns: a\n")), "columns must be a list"},
		{"table column is text", refusalSpec("", "", refusalScreen("      - kind: data_table\n        props:\n          columns: [1]\n")), "columns[0] must be a string"},
		{"table rows are lists", refusalSpec("", "", refusalScreen("      - kind: data_table\n        props:\n          columns: [a]\n          rows: x\n")), "rows must be a list of lists"},
		{"layout prop is text", refusalSpec("", "", refusalScreen("      - kind: stack\n        props:\n          gap: 2\n")), "prop \"gap\" must be a string"},
		{"stack align is supported", refusalSpec("", "", refusalScreen("      - kind: stack\n        props:\n          align: middle\n")), "align \"middle\" is unsupported"},
		{"stack justify is supported", refusalSpec("", "", refusalScreen("      - kind: stack\n        props:\n          justify: spread\n")), "justify \"spread\" is unsupported"},
		{"cluster no_wrap is a bool", refusalSpec("", "", refusalScreen("      - kind: cluster\n        props:\n          no_wrap: \"yes\"\n")), "no_wrap\" must be a boolean"},
		{"chart groups a declared column", refusalSpec("", "", refusalScreen("      - kind: bar_chart\n        props:\n          source:\n            entity: notes\n            group_by: colour\n")), "group_by \"colour\" is not defined on entity"},
		{"table row is a list of text", refusalSpec("", "", refusalScreen("      - kind: data_table\n        props:\n          columns: [a]\n          rows: [x]\n")), "rows[0]:"},
	} {
		t.Run(tc.name, func(t *testing.T) { wantValidateErr(t, mustDecode(t, tc.src), tc.want) })
	}
}

func TestStaticDirReadsBackslashesAsSlashes(t *testing.T) {
	if staticDirProblem(`..\`, "", "") == "" {
		t.Fatal(`static_dir ..\ must be refused`)
	}
	if why := staticDirProblem("/srv/static", "", ""); why != "" {
		t.Fatalf("absolute static_dir refused: %q", why)
	}
}

func TestEndpointNamesDifferInAGoBuiltSpec(t *testing.T) {
	e := settings.Endpoint{Name: "publish", Entity: "notes", Method: "POST", Path: "{id}/publish", Handler: "entities/notes_endpoints.go#Publish"}
	again := e
	again.Path, again.Handler = "{id}/archive", "entities/notes_endpoints.go#Archive"
	bp := AppSpec{Entities: []framework.EntityDeclaration{covT_entity("notes")}, Endpoints: []settings.Endpoint{e, again}}
	assertErrContains(t, ValidateAppSpecEndpoints(bp), "duplicate endpoint name", "two endpoints are named publish")
}

func TestValidateRefusesRetiredEntityKinds(t *testing.T) {
	for kind, want := range map[string]string{"entity_create": "uses entity_create", "entity_edit": "uses entity_edit"} {
		wantValidateErr(t, AppSpec{Screens: []AppSpecScreen{{Name: "page", Route: "/page", Body: []AppSpecBlock{{Kind: kind, Entity: "notes"}}}}}, want)
	}
}

func TestValidateAppSpecErrors(t *testing.T) {
	withEP := func(mut func(*settings.Endpoint)) AppSpec {
		e := covT_endpoint("e")
		mut(&e)
		return AppSpec{Entities: []framework.EntityDeclaration{covT_entity("posts")}, Endpoints: []settings.Endpoint{e}}
	}
	sharedEP := covT_endpoint("b")
	sharedEP.Handler = covT_endpoint("a").Handler
	for _, c := range []struct {
		name string
		bp   AppSpec
	}{
		{"bad theme token", AppSpec{App: AppSpecApp{Theme: map[string]string{"nope": "#x"}}}},
		{"empty entity name", AppSpec{Entities: []framework.EntityDeclaration{{Fields: []framework.FieldDeclaration{{Name: "f", Type: "string"}}}}}},
		{"duplicate entity", AppSpec{Entities: []framework.EntityDeclaration{covT_entity("a"), covT_entity("a")}}},
		{"relation missing target", AppSpec{Entities: []framework.EntityDeclaration{{Name: "a", Fields: []framework.FieldDeclaration{{Name: "f", Type: "string"}}, Relations: []framework.Relation{{Name: "r"}}}}}},
		{"relation unknown target", AppSpec{Entities: []framework.EntityDeclaration{{Name: "a", Fields: []framework.FieldDeclaration{{Name: "f", Type: "string"}}, Relations: []framework.Relation{{Name: "r", Entity: "ghost"}}}}}},
		{"screen empty name", AppSpec{Screens: []AppSpecScreen{{Route: "/"}}}},
		{"screen bad identifier", AppSpec{Screens: []AppSpecScreen{{Name: "9bad", Route: "/"}}}},
		{"screen missing route", AppSpec{Screens: []AppSpecScreen{{Name: "home"}}}},
		{"duplicate route", AppSpec{Screens: []AppSpecScreen{{Name: "a", Route: "/"}, {Name: "b", Route: "/"}}}},
		{"bad screen type", AppSpec{Screens: []AppSpecScreen{{Name: "a", Route: "/", Type: "bogus"}}}},
		{"endpoint missing name", AppSpec{Entities: []framework.EntityDeclaration{covT_entity("posts")}, Endpoints: []settings.Endpoint{covT_endpoint("")}}},
		{"duplicate endpoint", AppSpec{Entities: []framework.EntityDeclaration{covT_entity("posts")}, Endpoints: []settings.Endpoint{covT_endpoint("e"), covT_endpoint("e")}}},
		{"endpoint shared handler", AppSpec{Entities: []framework.EntityDeclaration{covT_entity("posts")}, Endpoints: []settings.Endpoint{covT_endpoint("a"), sharedEP}}},
		{"endpoint bad handler link", withEP(func(e *settings.Endpoint) { e.Handler = "9bad" })},
		{"endpoint absolute path", withEP(func(e *settings.Endpoint) { e.Path = "/x" })},
		{"endpoint bad method", withEP(func(e *settings.Endpoint) { e.Method = "FLY" })},
		{"endpoint unknown entity", withEP(func(e *settings.Endpoint) { e.Entity = "ghost" })},
		{"middleware empty name", AppSpec{Middleware: []AppSpecNamedStub{{}}}},
		{"middleware bad ident", AppSpec{Middleware: []AppSpecNamedStub{{Name: "9x"}}}},
		{"duplicate middleware", AppSpec{Middleware: []AppSpecNamedStub{{Name: "log"}, {Name: "log"}}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if ValidateAppSpec(c.bp) == nil {
				t.Fatalf("expected error for %q", c.name)
			}
		})
	}
}

func TestValidateProdAuthNeedsJWTSecret(t *testing.T) {
	wantValidateErr(t, AppSpec{App: AppSpecApp{Auth: AppSpecAuth{Enabled: true, DevMode: false}}}, "jwt_secret", "dev_mode")
}

func TestValidateProdAuthWithSecretOK(t *testing.T) {
	if err := ValidateAppSpec(AppSpec{App: AppSpecApp{Auth: AppSpecAuth{Enabled: true, DevMode: false, JWTSecret: "s3cr3t"}}}); err != nil {
		t.Fatalf("jwt_secret set failed: %v", err)
	}
}

func TestValidateDevAuthNoSecretOK(t *testing.T) {
	if err := ValidateAppSpec(AppSpec{App: AppSpecApp{Auth: AppSpecAuth{Enabled: true, DevMode: true}}}); err != nil {
		t.Fatalf("dev_mode auth failed: %v", err)
	}
}

func TestValidateAuthDisabledIgnoresSecret(t *testing.T) {
	if err := ValidateAppSpec(AppSpec{}); err != nil {
		t.Fatalf("auth-less app spec failed: %v", err)
	}
}

func TestValidateAppSpecHappy(t *testing.T) {
	bp := AppSpec{
		Entities:   []framework.EntityDeclaration{covT_entity("posts")},
		Screens:    []AppSpecScreen{{Name: "home", Route: "/", Type: "page"}},
		Endpoints:  []settings.Endpoint{covT_endpoint("archive")},
		Middleware: []AppSpecNamedStub{{Name: "logging"}},
	}
	if err := ValidateAppSpec(bp); err != nil {
		t.Fatalf("happy validate: %v", err)
	}
}

func TestValidateAppSpecBlockErrors(t *testing.T) {
	ents := map[string]framework.EntityDeclaration{"posts": covT_entity("posts")}
	for _, c := range []struct {
		name  string
		block AppSpecBlock
	}{
		{"bad heading level", AppSpecBlock{Type: "heading", Level: 9}},
		{"link missing href", AppSpecBlock{Type: "link"}},
		{"entity_list missing entity", AppSpecBlock{Kind: "entity_list"}},
		{"entity_list unknown entity", AppSpecBlock{Kind: "entity_list", Entity: "ghost", Fields: []string{"title"}}},
		{"entity_list missing fields", AppSpecBlock{Kind: "entity_list", Entity: "posts"}},
		{"entity_list unknown field", AppSpecBlock{Kind: "entity_list", Entity: "posts", Fields: []string{"nope"}}},
		{"entity_list negative limit", AppSpecBlock{Kind: "entity_list", Entity: "posts", Fields: []string{"title"}, Limit: -1}},
		{"unsupported type", AppSpecBlock{Type: "frobnicate"}},
		{"bad child", AppSpecBlock{Type: "div", Children: []AppSpecBlock{{Type: "frobnicate"}}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if validateAppSpecBlock("s", ents, c.block) == nil {
				t.Fatalf("expected error for %q", c.name)
			}
		})
	}
	if err := validateAppSpecBlock("s", ents, AppSpecBlock{Type: "link", Text: "Open", Props: map[string]any{"href": "/x"}}); err != nil {
		t.Fatalf("link via props: %v", err)
	}
	if err := validateAppSpecBlock("s", ents, AppSpecBlock{Type: "heading"}); err != nil {
		t.Fatalf("heading default: %v", err)
	}
}

func TestValidateAppSpecActionsErrors(t *testing.T) {
	for _, c := range []struct {
		name   string
		blocks []AppSpecBlock
	}{
		{"bad event", []AppSpecBlock{{Actions: []AppSpecAction{{Name: "a", Event: "hover", ClientJS: "x"}}}}},
		{"duplicate event", []AppSpecBlock{{Actions: []AppSpecAction{{Name: "a", Event: "click", ClientJS: "x"}, {Name: "b", Event: "click", ClientJS: "y"}}}}},
		{"missing client_js", []AppSpecBlock{{Actions: []AppSpecAction{{Name: "a", Event: "input"}}}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if validateAppSpecActions("s", c.blocks) == nil {
				t.Fatalf("expected error for %q", c.name)
			}
		})
	}
	ok := []AppSpecBlock{{Actions: []AppSpecAction{{Name: "save", Event: "click", ClientJS: "a"}, {Name: "live", Event: "input", ClientJS: "b"}}}}
	if err := validateAppSpecActions("s", ok); err != nil {
		t.Fatalf("happy actions: %v", err)
	}
}

func TestValidateReportsAllSchemaErrors(t *testing.T) {
	wantLoadErr(t, "app:\n  name: Multi\n  module: example.com/multi\nentities:\n  - name: posts\n    fields:\n      - name: title\n        type: string\n  - name: posts\n    fields:\n      - name: body\n        type: text\nscreens:\n  - name: home\n    route: /\n  - name: about\nendpoints:\n  - name: broken\n    entity: ghosts\n    method: POST\n    path: \"{id}/broken\"\n    handler: entities/ghosts.go#Broken\n",
		`duplicate entity "posts"`, `screen "about" route is required`, `endpoint broken hangs under entity "ghosts"`, "3 validation errors")
}

func TestUnknownKeySuggestsCorrectLocation(t *testing.T) {
	for _, tc := range []struct{ name, yml, want string }{
		{"auth at root", "app:\n  name: A\nauth:\n  enabled: true\n", "app.auth"},
		{"theme at root", "app:\n  name: A\ntheme:\n  primary: \"#111111\"\n", "app.theme"},
		{"db at root", "app:\n  name: A\ndb:\n  driver: sqlite\n", "app.db"},
		{"screens under app", "app:\n  name: A\n  screens: []\n", "top level"},
		{"entities under app", "app:\n  name: A\n  entities: []\n", "top level"},
		{"isolation at root", "app:\n  name: A\nisolation:\n  enabled: true\n", `under "isolation:" in gofastr.settings.yml`},
		{"codegen at root", "app:\n  name: A\ncodegen:\n  output: gen\n", `under "codegen:" in gofastr.settings.yml`},
	} {
		t.Run(tc.name, func(t *testing.T) { wantLoadErr(t, tc.yml, tc.want) })
	}
}

func TestUnknownKeysAllReportedAtOnce(t *testing.T) {
	wantLoadErr(t, "app:\n  name: A\n  bogus_one: 1\n  bogus_two: 2\n", "bogus_one", "bogus_two")
}

func TestChartSourceCrudDisabledRejected(t *testing.T) {
	wantLoadErr(t, "app:\n  name: Dash\n  module: example.com/dash\nentities:\n  - name: tickets\n    crud: false\n    fields:\n      - name: status\n        type: enum\n        values: [open, closed]\nscreens:\n  - name: dashboard\n    route: /\n    body:\n      - kind: bar_chart\n        props:\n          title: By status\n          source:\n            entity: tickets\n            group_by: status\n", "crud")
}

func TestSeedDefaultDistributionNotUniform(t *testing.T) {
	values := []string{"open", "in_progress", "resolved", "closed"}
	seq := appSpecEnumDistribution("ticket", "status", values, nil, 30)
	if len(seq) != 30 {
		t.Fatalf("expected 30 values, got %d", len(seq))
	}
	counts := map[string]int{}
	for _, v := range seq {
		counts[v]++
	}
	minC, maxC := 30, 0
	for _, v := range values {
		minC, maxC = min(minC, counts[v]), max(maxC, counts[v])
	}
	if maxC-minC < 3 {
		t.Fatalf("default distribution too uniform: %v", counts)
	}
	if seq2 := appSpecEnumDistribution("ticket", "status", values, nil, 30); !slices.Equal(seq, seq2) {
		t.Fatal("distribution is not deterministic")
	}
}

func TestSeedWeightsRespected(t *testing.T) {
	values := []string{"open", "in_progress", "resolved", "urgent"}
	weights := map[string]int{"open": 5, "in_progress": 3, "resolved": 8, "urgent": 1}
	counts := map[string]int{}
	for _, v := range appSpecEnumDistribution("ticket", "status", values, weights, 34) {
		counts[v]++
	}
	if counts["resolved"] <= counts["open"] || counts["open"] <= counts["in_progress"] || counts["in_progress"] <= counts["urgent"] || counts["urgent"] < 1 || counts["urgent"] > 4 {
		t.Fatalf("weights not respected: %v", counts)
	}
}

func TestSeedCountGeneratesVariedRows(t *testing.T) {
	decl := framework.EntityDeclaration{
		Scope: &framework.ScopeDeclaration{}, Pagination: &framework.PaginationDeclaration{},
		Name: "tickets", Exposure: &framework.ExposureDeclaration{CRUD: new(true)},
		Fields: []framework.FieldDeclaration{{Name: "title", Type: "string", Required: true}, {Name: "status", Type: "enum", Values: []string{"open", "in_progress", "resolved", "closed"}}},
	}
	rows := AppSpecGenerateSeedRows(decl, 20, nil)
	if len(rows) != 20 {
		t.Fatalf("expected 20 rows, got %d", len(rows))
	}
	distinct := map[string]bool{}
	for _, r := range rows {
		if r["title"] == nil || r["title"] == "" {
			t.Fatalf("required title missing: %v", r)
		}
		distinct[r["status"].(string)] = true
	}
	if len(distinct) < 3 {
		t.Fatalf("expected varied statuses, got %v", distinct)
	}
}

func TestSeedCountWeightsDecode(t *testing.T) {
	bp := mustLoad(t, "app:\n  name: Dash\n  module: example.com/dash\nentities:\n  - name: tickets\n    fields:\n      - name: title\n        type: string\n      - name: status\n        type: enum\n        values: [open, closed]\nseed:\n  - entity: tickets\n    count: 12\n    weights:\n      status:\n        open: 5\n        closed: 1\n")
	if len(bp.Seed) != 1 || bp.Seed[0].Count != 12 || bp.Seed[0].Weights["status"]["open"] != 5 {
		t.Fatalf("seed count/weights not decoded: %+v", bp.Seed)
	}
}

func TestDetailRouteMustSitUnderList(t *testing.T) {
	base := "app:\n  name: DR\n  module: example.com/dr\nentities:\n  - name: posts\n    crud: true\n    fields:\n      - name: title\n        type: string\nscreens:\n  - name: posts\n    route: /posts\n    body:\n      - kind: entity_list\n        entity: posts\n        fields: [title]\n        create: true\n%s"
	for _, route := range []string{"/records/posts/{id}", "/posts/{id}/view"} {
		wantLoadErr(t, strings.Replace(base, "%s", "  - name: post_detail\n    route: "+route+"\n    body:\n      - kind: entity_detail\n        entity: posts\n", 1), "/posts/{id}")
	}
	mustLoad(t, strings.Replace(base, "%s", "  - name: post_detail\n    route: /posts/{id}\n    body:\n      - kind: entity_detail\n        entity: posts\n", 1))
}

func TestEntityListModeRefused(t *testing.T) {
	wantLoadErr(t, "app:\n  name: MD\n  module: example.com/md\nentities:\n  - name: posts\n    crud: true\n    fields:\n      - name: title\n        type: string\nscreens:\n  - name: posts\n    route: /posts\n    body:\n      - kind: entity_list\n        entity: posts\n        fields: [title]\n        mode: board\n", "table or cards")
}

func TestEntityCreateEditKindsRefused(t *testing.T) {
	for kind, want := range map[string]string{"entity_create": "create:", "entity_edit": "entity_detail"} {
		wantLoadErr(t, "app:\n  name: CE\n  module: example.com/ce\nentities:\n  - name: posts\n    crud: true\n    fields:\n      - name: title\n        type: string\nscreens:\n  - name: post_form\n    route: /posts/form\n    body:\n      - kind: "+kind+"\n        entity: posts\n", want)
	}
}

func bootParityBase() AppSpec {
	return AppSpec{App: AppSpecApp{Name: "Demo", APIPrefix: "api"}, Entities: []framework.EntityDeclaration{covT_entity("tickets")}}
}

func bootParityEntities(t *testing.T, bp AppSpec) {
	a := framework.NewApp(framework.WithDB(sqltest.OpenMemory(t)), framework.WithAPIPrefix(bp.App.APIPrefix), framework.WithoutDefaultMiddleware())
	for _, d := range bp.Entities {
		cfg, err := d.Config()
		if err != nil {
			t.Fatal(err)
		}
		for _, ep := range bp.Endpoints {
			if ep.Entity == d.Name {
				cfg.Endpoints = append(cfg.Endpoints, framework.Endpoint{Method: ep.Method, Path: ep.Path, Handler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})})
			}
		}
		a.Entity(d.Name, cfg)
	}
	a.EntityUI(entityui.Extensions{})
}

func TestBootRefusalParity(t *testing.T) {
	hostMount := func(t *testing.T, bp AppSpec) {
		uihost.New(app.NewApp("demo"), uihost.WithStrict(), uihost.WithDescription("Demo app"), uihost.WithFavicon("/favicon.ico"), uihost.WithSitemap(uihost.SitemapConfig{BaseURL: bp.App.BaseURL}), uihost.WithRobots(uihost.RobotsConfig{})).Mount(router.New())
	}
	for _, tc := range []struct {
		name          string
		bad           func(*AppSpec)
		boot          func(*testing.T, AppSpec)
		path, refusal string
	}{
		{"field_default", func(bp *AppSpec) {
			bp.Entities[0].Fields[0] = framework.FieldDeclaration{Name: "quantity", Type: "int", Default: "oops"}
		}, bootParityEntities, `entity "tickets"`, "invalid Default"},
		{"display", func(bp *AppSpec) { bp.Entities[0].Display = &entity.DisplayConfig{TitleFields: []string{"missing"}} }, bootParityEntities, `entity "tickets"`, `title_fields[0] names field "missing", which the entity does not declare`},
		{"mcp_without_crud", func(bp *AppSpec) {
			bp.Entities[0].Exposure = &framework.ExposureDeclaration{MCP: true, CRUD: new(false)}
		}, bootParityEntities, "exposure", "MCP=true with CRUD=false"},
		{"endpoint_events", func(bp *AppSpec) {
			bp.Endpoints = []settings.Endpoint{{Name: "ticket_events", Entity: "tickets", Method: "GET", Path: "_events", Handler: "entities/tickets_endpoints.go#TicketEvents"}}
		}, bootParityEntities, "endpoints[0]", "generated CRUD route"},
		{"endpoint_siblings", func(bp *AppSpec) {
			bp.Endpoints = []settings.Endpoint{
				{Name: "events", Entity: "tickets", Method: "GET", Path: "events/{id}", Handler: "entities/tickets_endpoints.go#Events"},
				{Name: "history", Entity: "tickets", Method: "GET", Path: "{id}/history", Handler: "entities/tickets_endpoints.go#History"},
			}
		}, bootParityEntities, "endpoints[1].path", "overlaps"},
		{"base_url", func(bp *AppSpec) { bp.App.BaseURL = "https://example.com?" }, hostMount, "app.base_url", "BaseURL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bp := bootParityBase()
			tc.bad(&bp)
			wantValidateErr(t, bp, tc.path)
			if got := parityPanic(func() { tc.boot(t, bp) }); !strings.Contains(got, tc.refusal) {
				t.Errorf("runtime refusal = %q; want %q", got, tc.refusal)
			}
		})
	}
}

func TestBaseURLRefusalUsesAppSpecWording(t *testing.T) {
	err := wantValidateErr(t, AppSpec{App: AppSpecApp{Name: "Demo", Module: "example.com/demo", BaseURL: "https://example.com/path"}}, "bare origin, with no path")
	if strings.Contains(err.Error(), "BasePath") {
		t.Fatalf("unexpected BasePath wording: %v", err)
	}
}

func TestMCPRequiresCRUD(t *testing.T) {
	for _, exposure := range []string{"    exposure:\n      mcp: true\n      crud: false\n", "    mcp: true\n    crud: false\n"} {
		wantValidateErr(t, mustDecode(t, "app:\n  name: Demo\nentities:\n  - name: tickets\n"+exposure+"    fields:\n      - name: title\n        type: string\n"), "exposure", "MCP=true with CRUD=false")
	}
}

func TestEndpointOwnRoutes(t *testing.T) {
	for _, tc := range []struct{ method, path string }{{"GET", "_events"}, {"POST", "_bulk"}, {"POST", "_pick"}, {"POST", "_batch"}} {
		bp := AppSpec{
			App:       AppSpecApp{Name: "Demo", APIPrefix: "v2"},
			Entities:  []framework.EntityDeclaration{covT_entity("tickets")},
			Endpoints: []settings.Endpoint{{Name: "ticket_action", Entity: "tickets", Method: tc.method, Path: tc.path, Handler: "entities/tickets_endpoints.go#TicketAction"}},
		}
		wantValidateErr(t, bp, "endpoints[0]", `segment "`+tc.path+`"`)
	}
}

func TestNavWarningsOnly(t *testing.T) {
	if err := ValidateAppSpec(AppSpec{App: AppSpecApp{Name: "Demo"}, Nav: []AppSpecNavItem{{Label: "Owned route", Href: "/owned"}}}); err != nil {
		t.Fatalf("nav href must only warn: %v", err)
	}
}

func TestEndpointGroupRoutes(t *testing.T) {
	bp := AppSpec{App: AppSpecApp{Name: "Demo", APIPrefix: "api"}, Entities: []framework.EntityDeclaration{covT_entity("tickets")}, Endpoints: []settings.Endpoint{
		{Name: "events", Entity: "tickets", Method: "GET", Path: "events/{id}", Handler: "entities/tickets_endpoints.go#Events"},
		{Name: "history", Entity: "tickets", Method: "GET", Path: "{id}/history", Handler: "entities/tickets_endpoints.go#History"},
	}}
	assertErrContains(t, ValidateAppSpecEndpoints(bp), "overlap", "endpoints[1].path", "overlaps")
	malformed := bp.Endpoints[0]
	malformed.Name, malformed.Path = "malformed", "_bulk"
	bp.Endpoints = append([]settings.Endpoint{malformed}, bp.Endpoints...)
	assertErrContains(t, ValidateAppSpecEndpoints(bp), "indices", "endpoints[2].path", `segment "_bulk"`)
	bp.Endpoints = bp.Endpoints[1:2]
	bp.Endpoints[0].Path = "_events"
	err := ValidateAppSpecEndpoints(bp)
	assertErrContains(t, err, "shape first", `segment "_events"`)
	if strings.Contains(err.Error(), "would register") {
		t.Fatalf("shape must be refused before route collision: %v", err)
	}
}

func parityPanic(fn func()) (message string) {
	defer func() {
		if p := recover(); p != nil {
			message = fmt.Sprint(p)
		}
	}()
	fn()
	return ""
}

func TestRenderPanicParity(t *testing.T) {
	ctx := context.Background()
	cases := append(renderPanicCatalogCases(ctx), renderPanicFieldCases(ctx)...)
	covered := map[string]bool{}
	for _, tc := range cases {
		kind := tc.block.Kind
		if kind == "" {
			kind = tc.block.Type
		}
		covered[kind] = true
		t.Run(tc.name, func(t *testing.T) { checkRenderPanicCase(t, tc) })
	}
	checkRenderPanicCoverage(t, covered)
}

type renderPanicCase struct {
	name      string
	block     AppSpecBlock
	construct func(AppSpecBlock)
	panicWant string
}

func parityBlock(kind string, props map[string]any) AppSpecBlock {
	return AppSpecBlock{Kind: kind, Props: props}
}

func renderPanicCatalogCases(ctx context.Context) []renderPanicCase {
	b := parityBlock
	stat := func(b AppSpecBlock) {
		ui.StatCard(ui.StatCardConfig{Label: AppSpecProp(b, "label"), Value: AppSpecProp(b, "value")})
	}
	linkButton := func(b AppSpecBlock) {
		ui.LinkButton(ui.LinkButtonConfig{Label: AppSpecProp(b, "label"), Href: AppSpecProp(b, "href"), Variant: ui.ButtonPrimary})
	}
	hero := func(b AppSpecBlock) {
		var actions []render.HTML
		for _, pair := range [][2]string{{"cta_text", "cta_href"}, {"secondary_text", "secondary_href"}} {
			if label := AppSpecProp(b, pair[0]); label != "" {
				actions = append(actions, ui.LinkButton(ui.LinkButtonConfig{Label: label, Href: AppSpecProp(b, pair[1]), Variant: ui.ButtonPrimary}))
			}
		}
		ui.Hero(ui.HeroConfig{Title: AppSpecProp(b, "title"), Actions: actions})
	}
	pricing := func(b AppSpecBlock) {
		plans, _ := b.Props["plans"].([]any)
		for _, plan := range plans {
			p := AppSpecBlock{Props: plan.(map[string]any)}
			ui.PricingCard(ui.PricingCardConfig{Ctx: ctx, Name: AppSpecProp(p, "name"), Price: AppSpecProp(p, "price"), Period: AppSpecProp(p, "period"), Description: AppSpecProp(p, "description"), CTALabel: AppSpecProp(p, "cta_text"), CTAHref: AppSpecProp(p, "cta_href")})
		}
	}
	form := func(b AppSpecBlock) {
		ui.Form(ui.FormConfig{Ctx: ctx, Action: AppSpecProp(b, "action"), Method: strings.ToUpper(AppSpecProp(b, "method"))})
	}
	table := func(b AppSpecBlock) {
		columns, _ := AppSpecStringList(b, "columns")
		var cols []ui.Column
		for i, c := range columns {
			cols = append(cols, ui.Column{Key: fmt.Sprintf("c%d", i), Header: c})
		}
		ui.DataTableRows(ui.DataTableConfig{Ctx: ctx, Caption: AppSpecProp(b, "caption"), CaptionHidden: AppSpecBoolProp(b, "caption_hidden")}, cols, nil)
	}
	return []renderPanicCase{
		{"stat_label", b("stat_card", map[string]any{"value": "1"}), stat, "requires Label"},
		{"stat_value", b("stat_card", map[string]any{"label": "Count"}), stat, "requires Value"},
		{"link_label", b("link_button", map[string]any{"href": "/"}), linkButton, "requires Label"},
		{"link_href", b("link_button", map[string]any{"label": "Go"}), linkButton, "requires Href"},
		{"link_unsafe", b("link_button", map[string]any{"label": "Go", "href": "javascript:alert(1)"}), linkButton, "unsafe Href"},
		{"link_relative_host", b("link_button", map[string]any{"label": "Go", "href": "//evil.example"}), linkButton, "protocol-relative"},
		{"link_spaced_host", b("link_button", map[string]any{"label": "Go", "href": "/ /evil.example"}), linkButton, "protocol-relative"},
		{"hero_cta", b("hero", map[string]any{"cta_text": "Go"}), hero, "requires Href"},
		{"hero_secondary", b("hero", map[string]any{"secondary_text": "Go", "secondary_href": "javascript:bad"}), hero, "unsafe Href"},
		{"hero_spaced_host", b("hero", map[string]any{"cta_text": "Go", "cta_href": " / /evil.example"}), hero, "protocol-relative"},
		{"pricing_cta", b("pricing", map[string]any{"plans": []any{map[string]any{"name": "Pro", "cta_text": "Buy"}}}), pricing, "requires Href"},
		{"pricing_unsafe", b("pricing", map[string]any{"plans": []any{map[string]any{"name": "Pro", "cta_href": "javascript:bad"}}}), pricing, "unsafe Href"},
		{"pricing_spaced_host", b("pricing", map[string]any{"plans": []any{map[string]any{"name": "Pro", "cta_href": "/ /evil.example"}}}), pricing, "protocol-relative"},
		{"page_title", b("page_header", nil), func(b AppSpecBlock) {
			ui.PageHeader(ui.PageHeaderConfig{Title: AppSpecProp(b, "title"), Subtitle: AppSpecProp(b, "subtitle"), Eyebrow: AppSpecProp(b, "eyebrow")})
		}, "PageHeader requires Title"},
		{"callout_empty", b("callout", nil), func(b AppSpecBlock) {
			ui.Callout(ui.CalloutConfig{Title: AppSpecProp(b, "title")}, render.Text(b.Text))
		}, "Alert requires"},
		{"markdown_empty", b("markdown", nil), func(b AppSpecBlock) { ui.Markdown(ui.MarkdownConfig{Ctx: ctx, Source: b.Text, Measure: true}) }, "requires Source"},
		{"action_label", b("action_button", nil), func(b AppSpecBlock) {
			ui.Button(ui.ButtonConfig{Ctx: ctx, Label: AppSpecProp(b, "label"), Variant: ui.ButtonPrimary, Type: "button"})
		}, "requires Label"},
		{"form_action", b("custom_form", nil), form, "requires Action"},
		{"form_method", b("custom_form", map[string]any{"action": "/save", "method": "DELETE"}), form, "Method must be GET or POST"},
		{"form_unsafe", b("custom_form", map[string]any{"action": "javascript:bad"}), form, "not a URL"},
		{"table_columns", b("data_table", nil), table, "requires at least one Column"},
		{"table_caption", b("data_table", map[string]any{"columns": []any{"Name"}, "caption_hidden": true}), table, "CaptionHidden"},
		{"nav_label", b("nav_links", nil), func(b AppSpecBlock) {
			html.Nav(html.NavConfig{Label: AppSpecProp(b, "label")}, ui.Cluster(ui.ClusterConfig{}))
		}, "Nav requires Label"},
		{"heading_level", AppSpecBlock{Type: "heading", Text: "Title", Level: 7}, func(b AppSpecBlock) { html.Heading(html.HeadingConfig{Level: b.Level}, render.Text(b.Text)) }, "Level"},
		{"image_src", AppSpecBlock{Kind: "image"}, func(b AppSpecBlock) {
			html.Image(html.ImageConfig{Src: AppSpecProp(b, "src"), Alt: AppSpecProp(b, "alt")})
		}, "Image requires Src"},
		{"anchor_href", AppSpecBlock{Type: "link", Text: "Go"}, func(b AppSpecBlock) { ui.Link(ui.LinkConfig{Href: b.Href, Text: b.Text}) }, "requires Href"},
	}
}

func renderPanicFieldCases(ctx context.Context) []renderPanicCase {
	b := parityBlock
	fields := map[string]func(AppSpecBlock){
		"text_field": func(b AppSpecBlock) {
			ui.TextField(ui.TextFieldConfig{Ctx: ctx, Name: AppSpecProp(b, "name"), Label: AppSpecProp(b, "label")})
		},
		"number_field": func(b AppSpecBlock) {
			ui.NumberField(ui.NumberFieldConfig{Ctx: ctx, Name: AppSpecProp(b, "name"), Label: AppSpecProp(b, "label")})
		},
		"checkbox": func(b AppSpecBlock) {
			ui.Checkbox(ui.ToggleConfig{Ctx: ctx, Name: AppSpecProp(b, "name"), Label: AppSpecProp(b, "label")})
		},
		"switch": func(b AppSpecBlock) {
			ui.Switch(ui.ToggleConfig{Ctx: ctx, Name: AppSpecProp(b, "name"), Label: AppSpecProp(b, "label")})
		},
		"select_field": func(b AppSpecBlock) {
			choices, _ := AppSpecChoices(b)
			var options []ui.SelectOption
			for _, c := range choices {
				options = append(options, ui.SelectOption{Value: c.Value, Text: c.Label, Selected: c.On})
			}
			ui.Select(ui.SelectConfig{Ctx: ctx, Name: AppSpecProp(b, "name"), Label: AppSpecProp(b, "label"), Options: options})
		},
		"radio_group": func(b AppSpecBlock) {
			choices, _ := AppSpecChoices(b)
			var options []ui.RadioGroupOption
			for _, c := range choices {
				options = append(options, ui.RadioGroupOption{Value: c.Value, Label: c.Label, Checked: c.On})
			}
			ui.RadioGroup(ui.RadioGroupConfig{Ctx: ctx, Name: AppSpecProp(b, "name"), Legend: AppSpecProp(b, "legend"), Options: options})
		},
	}
	var cases []renderPanicCase
	for _, kind := range slices.Sorted(maps.Keys(fields)) {
		label, panicLabel := "label", "Label"
		if kind == "radio_group" {
			label, panicLabel = "legend", "Legend"
		}
		cases = append(cases,
			renderPanicCase{kind + "_name", b(kind, map[string]any{label: "Choice", "options": []any{"One"}}), fields[kind], "requires Name"},
			renderPanicCase{kind + "_label", b(kind, map[string]any{"name": "choice", "options": []any{"One"}}), fields[kind], "requires " + panicLabel},
		)
	}
	return cases
}

func checkRenderPanicCase(t *testing.T, tc renderPanicCase) {
	t.Helper()
	bp := AppSpec{App: AppSpecApp{Name: "Demo"}, Screens: []AppSpecScreen{{Name: "parity", Route: "/", Body: []AppSpecBlock{tc.block}}}}
	wantValidateErr(t, bp, `screen "parity"`)
	if got := parityPanic(func() { tc.construct(tc.block) }); !strings.Contains(got, tc.panicWant) {
		t.Errorf("constructor panic = %q; want %q", got, tc.panicWant)
	}
}

func checkRenderPanicCoverage(t *testing.T, covered map[string]bool) {
	t.Helper()
	noRenderPanic := map[string]string{
		"stack": "const", "cluster": "const", "grid": "no required", "stat_grid": "grid", "stat_row": "grid",
		"section": "empty ok", "card": "empty ok", "divider": "zero ok",
		"bar_chart": "boot check", "pie_chart": "boot check", "line_chart": "boot check", "item_list": "empty ok",
	}
	for _, kinds := range []map[string]bool{appSpecCatalogKinds, appSpecControlKinds} {
		for _, kind := range slices.Sorted(maps.Keys(kinds)) {
			if !covered[kind] && noRenderPanic[kind] == "" {
				t.Errorf("catalog kind %q needs render-panic case or noRenderPanic reason", kind)
			}
		}
	}
}

func TestAppSpecSQLNamesRefused(t *testing.T) {
	long := strings.Repeat("a", 64)
	field := func(names ...string) []framework.FieldDeclaration {
		out := make([]framework.FieldDeclaration, len(names))
		for i, n := range names {
			out[i] = framework.FieldDeclaration{Name: n, Type: "string"}
		}
		return out
	}
	for _, tc := range []struct {
		name     string
		entities []framework.EntityDeclaration
		want     []string
	}{
		{"schema part with a hyphen", []framework.EntityDeclaration{{Name: "orders", Table: "my-app.orders", Fields: field("title")}}, []string{`table "my-app"`}},
		{"field with a hyphen or a space", []framework.EntityDeclaration{{Name: "people", Fields: field("first-name", "last name")}}, []string{`field "first-name"`, `field "last name"`, "letters, digits and underscores"}},
		{"field longer than Postgres keeps", []framework.EntityDeclaration{{Name: "posts", Fields: field(long)}}, []string{"64 bytes", "first 63 bytes"}},
		{"table longer than Postgres keeps", []framework.EntityDeclaration{{Name: long + "one", Fields: field("title")}, {Name: long + "two", Fields: field("title")}}, []string{long + "one", long + "two", "first 63 bytes"}},
		{"index name with a hyphen", []framework.EntityDeclaration{{Name: "posts", Fields: field("title"), Indices: []framework.Index{{Name: "by-title", Columns: []string{"title"}}}}}, []string{`index "by-title"`}},
		{"two entities on one table", []framework.EntityDeclaration{{Name: "posts", Table: "items", Fields: field("title")}, {Name: "items", Fields: field("title")}}, []string{`entities "posts" and "items" both use the table "items"`}},
		{"two entities on one folded table", []framework.EntityDeclaration{{Name: "posts", Table: "Items", Fields: field("title")}, {Name: "items", Fields: field("title")}}, []string{`both use the table "items"`}},
		{"the auth battery's accounts", []framework.EntityDeclaration{{Name: "auth_users", Fields: field("nickname")}}, []string{`"auth_users"`, "auth battery's accounts"}},
		{"the auth battery's sessions", []framework.EntityDeclaration{{Name: "sessions", Table: "auth_sessions", Fields: field("note")}}, []string{`"auth_sessions"`, "auth battery's sessions"}},
		{"the auth accounts in the public schema", []framework.EntityDeclaration{{Name: "mine", Table: "public.auth_users", Fields: field("note")}}, []string{`"public.auth_users"`, "auth battery's accounts"}},
		{"the auth sessions in SQLite's main schema", []framework.EntityDeclaration{{Name: "mine", Table: "MAIN.auth_sessions", Fields: field("note")}}, []string{`"MAIN.auth_sessions"`, "auth battery's sessions"}},
		{"two entities on one table, one schema-qualified", []framework.EntityDeclaration{{Name: "items", Fields: field("title")}, {Name: "other", Table: "public.items", Fields: field("title")}}, []string{`entities "items" and "other" both use the table "public.items"`}},
		{"the admin audit log", []framework.EntityDeclaration{{Name: "audit_log", Fields: field("note")}}, []string{`"audit_log"`, "audit log"}},
	} {
		t.Run(tc.name, func(t *testing.T) { wantValidateErr(t, AppSpec{Entities: tc.entities}, tc.want...) })
	}
}

func TestAppSpecSQLNamesAllowed(t *testing.T) {
	bp := AppSpec{Entities: []framework.EntityDeclaration{
		{Name: "users", Fields: []framework.FieldDeclaration{
			{Name: "type", Type: "string"}, {Name: "func", Type: "string"}, {Name: "range", Type: "string"},
			{Name: "key", Type: "string"}, {Name: "map", Type: "json"}, {Name: "len", Type: "int"},
			{Name: strings.Repeat("b", 63), Type: "string"},
		}},
		{Name: "sessions", Fields: []framework.FieldDeclaration{{Name: "title", Type: "string"}}},
		{Name: "blog-posts", Fields: []framework.FieldDeclaration{{Name: "title", Type: "string"}}},
		{Name: "select", Fields: []framework.FieldDeclaration{
			{Name: "order", Type: "int"}, {Name: "group", Type: "string"}, {Name: "user", Type: "string"},
			{Name: "desc", Type: "string"}, {Name: "default", Type: "string"}, {Name: "on", Type: "string"},
		}, Indices: []framework.Index{{Name: "check", Columns: []string{"group"}}}},
		{Name: "orders", Table: "group", Fields: []framework.FieldDeclaration{{Name: "title", Type: "string"}}},
	}}
	if err := ValidateAppSpec(bp); err != nil {
		t.Fatalf("ValidateAppSpec refused legal names: %v", err)
	}
}

var sqlKeywordNames = strings.Fields(`
	add all alter analyse analyze and any array as asc asymmetric
	authorization autoincrement between binary both case cast check collate
	collation column commit concurrently constraint create cross
	current_catalog current_date current_role current_schema current_time
	current_timestamp current_user default deferrable delete desc distinct
	do drop else end escape except exists false fetch for foreign freeze
	from full grant group having ilike in index initially inner insert
	intersect into is isnull join lateral leading left like limit localtime
	localtimestamp natural not nothing notnull null offset on only or order
	outer overlaps placing primary raise references returning right select
	session_user set similar some symmetric system_user table tablesample
	then to trailing transaction true union unique update user using values
	variadic verbose when where window with if`)

func TestSQLKeywordsWorkAsNames(t *testing.T) {
	for _, w := range sqlKeywordNames {
		bp := AppSpec{Entities: []framework.EntityDeclaration{{
			Name: w, Fields: []framework.FieldDeclaration{{Name: w, Type: "string"}},
			Indices: []framework.Index{{Name: w, Columns: []string{w}}},
		}}}
		if err := validateAppSpecSQLNames(bp); err != nil {
			t.Errorf("app spec refuses keyword %q: %v", w, err)
		}
	}
	t.Run("sqlite", func(t *testing.T) { probeSQLKeywordNames(t, sqltest.OpenMemory(t)) })
	t.Run("postgres", func(t *testing.T) { probeSQLKeywordNames(t, pgtest.DB(t)) })
}

func probeSQLKeywordNames(t *testing.T, db *sql.DB) {
	t.Helper()
	if err := sqlNameWorks(t, db, "widgets", "label"); err != nil {
		t.Fatalf("probe broken on plain table: %v", err)
	}
	for _, w := range sqlKeywordNames {
		if err := sqlNameWorks(t, db, w, "label"); err != nil {
			t.Errorf("table %q: %v", w, err)
		}
		if err := sqlNameWorks(t, db, "t_"+w, w); err != nil {
			t.Errorf("column %q: %v", w, err)
		}
	}
}

func sqlNameWorks(t *testing.T, db *sql.DB, table, column string) error {
	t.Helper()
	a := framework.NewApp(framework.WithDB(db), framework.WithoutDefaultMiddleware())
	cfg, err := framework.EntityDeclaration{Name: table, Fields: []framework.FieldDeclaration{{Name: column, Type: "string"}}}.Config()
	if err != nil {
		t.Fatalf("config %s.%s: %v", table, column, err)
	}
	a.Entity(table, cfg)
	if err := framework.AutoMigrate(db, a.Registry); err != nil {
		return err
	}
	ent, err := a.Registry.Get(table)
	if err != nil {
		t.Fatal(err)
	}
	h := framework.NewCrudHandler(ent, db)
	ctx := context.Background()
	if _, err := h.CreateOne(ctx, map[string]any{column: "x"}); err != nil {
		return err
	}
	rows, err := h.ListAll(ctx, framework.ListOptions{
		Filters: []filter.ParsedFilter{{Field: column, Op: filter.OpEq, Value: "x"}},
		Sorts:   []filter.ParsedSort{{Field: column, Desc: true}},
	})
	if err != nil {
		return err
	}
	if len(rows) != 1 || !slices.Contains(slices.Collect(maps.Values(rows[0])), any("x")) {
		return fmt.Errorf("list = %v, want the one row", rows)
	}
	return nil
}

func TestHookTypesMatchKiln(t *testing.T) {
	if got, want := slices.Sorted(maps.Keys(AppSpecHookTypes)), slices.Sorted(slices.Values(world.HookEvents)); !slices.Equal(got, want) {
		t.Fatalf("AppSpecHookTypes %v != kiln %v", got, want)
	}
}

func TestHookTypesNameTheirConstant(t *testing.T) {
	constants := map[string]framework.HookType{
		"framework.BeforeCreate": framework.BeforeCreate, "framework.AfterCreate": framework.AfterCreate,
		"framework.BeforeUpdate": framework.BeforeUpdate, "framework.AfterUpdate": framework.AfterUpdate,
		"framework.BeforeDelete": framework.BeforeDelete, "framework.AfterDelete": framework.AfterDelete,
		"framework.BeforeList": framework.BeforeList, "framework.AfterList": framework.AfterList,
	}
	for when, name := range AppSpecHookTypes {
		if c, ok := constants[name]; !ok || c != world.HookTypes[when] {
			t.Errorf("AppSpecHookTypes[%q] = %q (ok=%v, got=%v, want=%v)", when, name, ok, c, world.HookTypes[when])
		}
	}
}
