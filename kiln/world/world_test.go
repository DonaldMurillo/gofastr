package world_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/kiln/world"
)

func TestNewIsCurrentSchema(t *testing.T) {
	w := world.New()
	if w.SchemaVersion != world.SchemaVersion {
		t.Fatalf("SchemaVersion = %d, want %d", w.SchemaVersion, world.SchemaVersion)
	}
	if w.Entities == nil || w.Pages == nil {
		t.Fatalf("New must initialize Entities and Pages maps")
	}
}

func TestRoundTripJSON(t *testing.T) {
	timestamps := true
	crud := false
	maxLen := 200.0
	w := &world.World{
		SchemaVersion: world.SchemaVersion,
		App: world.AppConfig{
			Name:           "blog",
			JSONCase:       "snake",
			DebugEndpoints: true,
		},
		Entities: map[string]*world.Entity{
			"posts": {
				Name:        "posts",
				Table:       "posts",
				SoftDelete:  true,
				MultiTenant: true,
				Timestamps:  &timestamps,
				CRUD:        &crud,
				MCP:         true,
				Fields: []world.Field{
					{Name: "title", Type: "string", Required: true, Max: &maxLen},
					{Name: "status", Type: "enum", Values: []string{"draft", "published"}, Default: "draft"},
					{Name: "author_id", Type: "relation", To: "users"},
				},
				Relations: []world.Relation{
					{Name: "author", To: "users", Type: "belongs_to"},
				},
				Endpoints: []world.EntityEndpoint{
					{
						Method:      "POST",
						Path:        "/posts/{id}/publish",
						Name:        "publish_post",
						Description: "publish a draft",
						MCP:         true,
						Action: world.Action{
							Kind: world.ActionSetField,
							Params: map[string]any{
								"field": "status",
								"value": "published",
							},
						},
					},
				},
			},
		},
		Pages: map[string]*world.Page{
			"/": {
				Path:  "/",
				Title: "Home",
				Type:  "page",
				Tree: world.Node{
					Kind:  "div",
					Props: map[string]any{"class": "container"},
					Children: []world.Node{
						{
							Kind:  "heading",
							Props: map[string]any{"level": float64(1), "text": "Posts"},
						},
						{
							Kind:    "button",
							Props:   map[string]any{"label": "New post"},
							Actions: map[string]world.Action{"click": {Kind: world.ActionRespondJSON, Params: map[string]any{"status": float64(204)}}},
						},
					},
					Bindings: map[string]string{"hidden": "user.role != 'admin'"},
				},
			},
		},
		Hooks: []*world.Hook{
			{
				ID:        "h1",
				Entity:    "posts",
				When:      "before_create",
				Condition: "ctx.user.role == 'author'",
				Action: world.Action{
					Kind: world.ActionValidate,
					Params: map[string]any{
						"expression": "len(entity.title) > 0",
						"message":    "title required",
					},
				},
			},
		},
		Routes: []*world.Route{
			{Method: "GET", Path: "/health", Action: world.Action{Kind: world.ActionRespondJSON, Params: map[string]any{"status": float64(200), "body": map[string]any{"ok": true}}}},
		},
		Seeds: []*world.Seed{
			{Entity: "posts", Rows: []map[string]any{{"title": "hello"}}},
		},
		Middleware: []*world.Middleware{
			{Name: "logger"},
			{Name: "cors", Cfg: map[string]any{"origins": []any{"*"}}},
		},
	}

	encoded, err := json.Marshal(w)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	var decoded world.World
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	if !reflect.DeepEqual(w, &decoded) {
		t.Fatalf("round-trip mismatch.\nwant: %#v\n got: %#v", w, &decoded)
	}
}

func TestEmptyWorldRoundTrip(t *testing.T) {
	w := world.New()
	encoded, err := json.Marshal(w)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var decoded world.World
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if decoded.SchemaVersion != world.SchemaVersion {
		t.Fatalf("SchemaVersion lost in round trip: %d", decoded.SchemaVersion)
	}
}

func TestValidatorsNameTheOffendingInput(t *testing.T) {
	hook := func(mut func(*world.Hook)) error {
		h := &world.Hook{ID: "h1", Entity: "posts", When: "before_create", Action: world.Action{Kind: world.ActionAudit}}
		mut(h)
		return world.ValidateHook(h)
	}
	nested := []world.NavItem{{Label: "Docs", Items: []world.NavItem{{Label: "Guide"}}}}
	button := world.Node{Kind: "button", Actions: map[string]world.Action{"click": {Kind: "teleport"}}}
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"valid hook", hook(func(*world.Hook) {}), ""},
		{"nil hook", world.ValidateHook(nil), "hook: missing id"},
		{"hook without entity", hook(func(h *world.Hook) { h.Entity = "" }), `hook "h1": missing entity`},
		{"hook with unknown event", hook(func(h *world.Hook) { h.When = "on_save" }), `hook "h1": unknown hook event "on_save" (want one of before_create, after_create,`},
		{"hook with route-only action", hook(func(h *world.Hook) { h.Action.Kind = world.ActionRespondJSON }), `hook "h1": action kind "respond_json" does not run on a hook (supported on a hook: noop, validate, set_field, audit, emit_event)`},
		{"hook with unknown action", world.ValidateHookAction(world.Action{Kind: "teleport"}), `action kind "teleport" is not supported by kiln/effect`},
		{"hook with no action", world.ValidateHookAction(world.Action{}), ""},
		{"nil page actions", world.ValidatePageActions(nil), ""},
		{"page with supported action", world.ValidatePageActions(&world.Page{Tree: world.Node{Actions: map[string]world.Action{"click": {Kind: world.ActionNoop}}}}), ""},
		{"page with nested unknown action", world.ValidatePageActions(&world.Page{Tree: world.Node{Kind: "div", Children: []world.Node{button}}}), `action kind "teleport" is not supported`},
		{"page path", world.ValidatePagePath("/about"), ""},
		{"empty page path", world.ValidatePagePath(""), "page: missing path"},
		{"relative page path", world.ValidatePagePath("about"), `page "about": path must start with /`},
		{"parameterised page path", world.ValidatePagePath("/posts/{id}"), `page "/posts/{id}": path parameters are not supported`},
		{"nil app config", world.ValidateAppConfig(nil), "app config: nil"},
		{"blank app name", world.ValidateAppConfig(&world.AppConfig{Name: "  "}), "app config: name is required"},
		{"nil route", world.ValidateRoute(nil), "route: nil"},
		{"relative route", world.ValidateRoute(&world.Route{Method: "GET", Path: "health"}), `route "GET" "health": path must start with /`},
		{"valid scaffold", world.ValidateScaffold([]world.NavItem{{Label: "Docs", Items: []world.NavItem{{Label: "Guide", Href: "/guide"}}}}, []*world.EndpointStub{{Method: "GET", Path: "/x"}}, map[string][]world.NamedStub{"plugins": {{Name: "p"}}}), ""},
		{"nav without label", world.ValidateScaffold([]world.NavItem{{Href: "/"}}, nil, nil), "nav[0]: label is required"},
		{"nested nav without href", world.ValidateScaffold(nested, nil, nil), `nav[0].nav[0] ("Guide"): href is required`},
		{"null endpoint", world.ValidateScaffold(nil, []*world.EndpointStub{nil}, nil), "endpoints[0]: null entry"},
		{"endpoint without method", world.ValidateScaffold(nil, []*world.EndpointStub{{Name: "ping", Path: "/ping"}}, nil), `endpoints[0] ("ping"): method is required`},
		{"endpoint without path", world.ValidateScaffold(nil, []*world.EndpointStub{{Name: "ping", Method: "GET"}}, nil), `endpoints[0] ("ping"): path is required`},
		{"unnamed stub", world.ValidateScaffold(nil, nil, map[string][]world.NamedStub{"plugins": {{Name: "a"}, {}}}), "plugins[1]: name is required"},
	} {
		got := ""
		if tc.err != nil {
			got = tc.err.Error()
		}
		if (tc.want == "") != (got == "") || !strings.Contains(got, tc.want) {
			t.Errorf("%s: error = %q, want it to contain %q", tc.name, got, tc.want)
		}
	}
}

func TestValidateAppConfigDefaultsTheAPIPrefix(t *testing.T) {
	for in, want := range map[string]string{"": "api", "/v1/": "v1", "api": "api"} {
		c := &world.AppConfig{Name: "blog", APIPrefix: in}
		if err := world.ValidateAppConfig(c); err != nil || c.APIPrefix != want {
			t.Errorf("prefix %q: got %q, %v; want %q", in, c.APIPrefix, err, want)
		}
	}
	world.NormalizeAPIPrefix(nil)
}

func TestSafeThemeValue(t *testing.T) {
	for v, want := range map[string]bool{
		"#0f172a":                    true,
		"rgb(15, 23, 42)":            true,
		"'Inter', \"Helvetica\"":     true,
		"1.5rem":                     true,
		"":                           false,
		strings.Repeat("a", 129):     false,
		strings.Repeat("a", 128):     true,
		"red; background: blue":      false,
		"URL(javascript)":            false,
		"image(x)":                   false,
		"expression(1)":              false,
		"1 // comment":               false,
		"calc(1 */ 2)":               false,
		"calc(1 /* 2)":               false,
		"var(--x) {":                 false,
		"\u00e9":                     false,
		"line\nbreak":                false,
		"cross-fade(a, b) 50% -1 +2": true,
	} {
		if got := world.SafeThemeValue(v); got != want {
			t.Errorf("SafeThemeValue(%q) = %v, want %v", v, got, want)
		}
	}
}

func TestBlockPropsReadsTheFirstSetAlias(t *testing.T) {
	got := world.BlockProps(world.Node{Kind: "  Page_Header ", Props: map[string]any{
		"title": "", "text": "Orders", "description": "All of them", "level": float64(2), "eyebrow": nil, "colour": "red",
	}})
	want := map[string]any{"title": "Orders", "subtitle": "All of them", "heading_level": float64(2)}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("BlockProps = %v, want %v", got, want)
	}
	if got := world.BlockProps(world.Node{Kind: "marquee", Props: map[string]any{"title": "x"}}); len(got) != 0 {
		t.Fatalf("unknown kind: BlockProps = %v, want empty", got)
	}
	for in, want := range map[any]string{float64(1000000): "1000000", float64(2.5): "2.5", "plain": "plain", true: "true"} {
		if got := world.PropText(in); got != want {
			t.Errorf("PropText(%v) = %q, want %q", in, got, want)
		}
	}
}

func TestRedactedMasksCredentialsOnACopy(t *testing.T) {
	if world.Redacted(nil) != nil {
		t.Fatal("Redacted(nil) must stay nil")
	}
	w := world.New()
	w.App.Name = "blog"
	w.App.Auth.JWTSecret = "s3cret"
	w.App.Admin.SeedPassword = "hunter2" // not-a-secret: made-up password the test expects Redacted to hide.
	w.App.DBURL = "postgres://app:pw@db.internal/blog"
	got := world.Redacted(w)
	if got.App.Auth.JWTSecret != world.RedactedSecret || got.App.Admin.SeedPassword != world.RedactedSecret || got.App.DBURL != world.RedactedSecret {
		t.Fatalf("credentials not masked: %+v", got.App)
	}
	if got.App.Name != "blog" || w.App.Auth.JWTSecret != "s3cret" || w.App.DBURL != "postgres://app:pw@db.internal/blog" {
		t.Fatalf("Redacted changed more than the copy's credentials: copy %+v, original %+v", got.App, w.App)
	}
	plain := world.New()
	plain.App.DBURL = "file:app.db"
	if got := world.Redacted(plain).App; got.DBURL != "file:app.db" || got.Auth.JWTSecret != "" || got.Admin.SeedPassword != "" {
		t.Fatalf("nothing secret to mask, got %+v", got)
	}
}

func TestEntityMountsAndPageCollisions(t *testing.T) {
	w := world.New()
	w.App.APIPrefix = "v1"
	posts := &world.Entity{Name: "post"}
	w.Entities["post"] = posts
	w.Entities["legacy"] = &world.Entity{Table: "old_rows"}
	mount := world.EntityMountPath("v1", posts)
	if mount != "/v1/"+posts.TableName() || posts.TableName() == "" {
		t.Fatalf("mount = %q for table %q", mount, posts.TableName())
	}
	var none *world.Entity
	for name, tc := range map[string][2]string{
		"nil entity table":      {none.TableName(), ""},
		"nameless entity table": {w.Entities["legacy"].TableName(), "old_rows"},
		"nil entity mount":      {world.EntityMountPath("v1", nil), ""},
		"tableless mount":       {world.EntityMountPath("v1", &world.Entity{}), ""},
		"unprefixed mount":      {world.EntityMountPath("/", w.Entities["legacy"]), "/old_rows"},
		"page on a mount":       {world.PageCollidesWithEntity(w, "/v1/old_rows"), "legacy"},
		"page elsewhere":        {world.PageCollidesWithEntity(w, "/about"), ""},
		"page in a nil world":   {world.PageCollidesWithEntity(nil, mount), ""},
		"entity on a free path": {world.EntityCollidesWithPage(w, posts), ""},
		"entity, nil world":     {world.EntityCollidesWithPage(nil, posts), ""},
		"nil entity":            {world.EntityCollidesWithPage(w, nil), ""},
	} {
		if tc[0] != tc[1] {
			t.Errorf("%s: got %q, want %q", name, tc[0], tc[1])
		}
	}
	w.Pages[mount] = &world.Page{Path: mount}
	if got := world.EntityCollidesWithPage(w, posts); got != mount {
		t.Fatalf("EntityCollidesWithPage = %q, want %q", got, mount)
	}
	if world.ClonePage(nil) != nil {
		t.Fatal("ClonePage(nil) must stay nil")
	}
}
