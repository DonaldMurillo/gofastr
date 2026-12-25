package appspec

import (
	"bytes"
	"context"
	"fmt"
	"go/parser"
	"go/token"
	"image"
	"image/png"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/core/settings"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

//gofastr:test-reads /framework/*.go /framework/uihost/*.go /core-ui/widget/*.go

func TestRouteParamNamesReadBothSyntaxes(t *testing.T) {
	for route, want := range map[string][]string{
		"/posts/{slug}": {"slug"}, "/files/{path...}": {"path"}, "/items/{id:int}": {"id"},
		"/posts/:slug": {"slug"}, "/files/:path*": {"path"}, "/items/:id:int": {"id"},
		"/orgs/{org}/users/:user": {"org", "user"}, "/plain/{}/x": nil, "/plain/:": nil,
	} {
		if got := RouteParamNames(route); !slices.Equal(got, want) {
			t.Errorf("RouteParamNames(%q) = %q, want %q", route, got, want)
		}
	}
}

func TestRouteShapeKeepsConstraintsAndCatchAll(t *testing.T) {
	if RouteShape("/posts/{id}") != RouteShape("/posts/:slug") {
		t.Error("two param names in one position must share a shape")
	}
	if RouteShape("/posts/{id:int}") == RouteShape("/posts/{id}") {
		t.Error("typed constraint must change shape")
	}
	if RouteShape("/files/{path...}") == RouteShape("/files/{path}") {
		t.Error("catch-all must change shape")
	}
}

func TestScreenMayTakeACrudlessEntitysRoute(t *testing.T) {
	bp := mustDecode(t, "app:\n  name: a\n  module: example.com/a\nentities:\n  - name: tags\n    crud: false\n    fields:\n      - name: label\n        type: string\nscreens:\n  - name: tags\n    route: /api/tags\n")
	if err := ValidateAppSpec(bp); err != nil {
		t.Fatalf("crud:false entity route should be free: %v", err)
	}
}

func TestScreenParamNamePrefersIDThenTheLastParam(t *testing.T) {
	for route, want := range map[string]string{
		"/posts/{id}/comments/{comment}":                "id",
		"/organizations/{organization_id}/users/{user}": "user",
		"/about": "id",
	} {
		if got := ScreenParamName(AppSpecScreen{Route: route}); got != want {
			t.Errorf("ScreenParamName(%q) = %q, want %q", route, got, want)
		}
	}
}

func listScreen(name, route string, create bool) AppSpecScreen {
	return AppSpecScreen{Name: name, Route: route, Body: []AppSpecBlock{{Kind: "entity_list", Entity: "posts", Create: create}}}
}

func TestSynthesizedCreateScreenHangsOffTheHomeList(t *testing.T) {
	home := listScreen("posts", "/posts", true)
	home.Layout, home.Access = "marketing", AppSpecAccess{Auth: true, Role: "editor"}
	bp := AppSpec{Screens: []AppSpecScreen{listScreen("dashboard", "/", false), home}}
	got := AppSpecSynthesizeCRUDScreens(bp).Screens
	if len(got) != 3 {
		t.Fatalf("got %d screens, want 3", len(got))
	}
	if c := got[2]; c.Route != "/posts/create" || c.Layout != "marketing" || c.Access != home.Access || !IsEntityCreateBlock(c.Body[0]) {
		t.Fatalf("create screen = %+v", c)
	}
	bp.Screens = append(bp.Screens, AppSpecScreen{Name: "custom", Route: "/posts/create"})
	if n := len(AppSpecSynthesizeCRUDScreens(bp).Screens); n != 3 {
		t.Fatalf("got %d screens; create screen must not duplicate", n)
	}
}

func TestSynthesizeLeavesTheCallersArrayAlone(t *testing.T) {
	screens := make([]AppSpecScreen, 1, 4)
	screens[0] = listScreen("posts", "/posts", true)
	AppSpecSynthesizeCRUDScreens(AppSpec{Screens: screens})
	if spare := screens[:2][1]; spare.Route != "" {
		t.Fatalf("synthesis wrote %q into caller spare capacity", spare.Route)
	}
}

func TestHomeListPrefersTheDetailBaseThenCreate(t *testing.T) {
	detail := AppSpecScreen{Name: "post", Route: "/all-posts/{id}", Body: []AppSpecBlock{{Kind: "entity_detail", Entity: "posts"}}}
	bp := AppSpec{Screens: []AppSpecScreen{listScreen("first", "/first", false), listScreen("creating", "/creating", true), listScreen("all", "/all-posts", false), detail}}
	if got := AppSpecEntityListScreen(bp, "posts"); got == nil || got.Route != "/all-posts" {
		t.Fatalf("home list = %+v, want /all-posts", got)
	}
	bp.Screens = bp.Screens[:3]
	if got := AppSpecEntityListScreen(bp, "posts"); got == nil || got.Route != "/creating" {
		t.Fatalf("home list = %+v, want /creating", got)
	}
	bp.Screens = []AppSpecScreen{listScreen("first", "/first", false), listScreen("second", "/second", false)}
	if got := AppSpecEntityListScreen(bp, "posts"); got == nil || got.Route != "/first" {
		t.Fatalf("home list = %+v, want /first", got)
	}
}

func TestLoginScreenIsSynthesizedOnlyWhenNoneExists(t *testing.T) {
	auth := AppSpecApp{Auth: AppSpecAuth{Enabled: true, BasePath: "/account"}}
	signup := AppSpecScreen{Name: "join", Route: "/join", Layout: "marketing", Body: []AppSpecBlock{{Kind: "signup_form"}}}
	bp := AppSpec{App: auth, Screens: []AppSpecScreen{signup}}
	s, ok := AppSpecLoginScreen(bp)
	if !ok || s.Route != "/login" || s.Layout != "marketing" || s.Body[0].Props["action"] != "/account/login" || s.Body[0].Props["register_href"] != "/join" {
		t.Fatalf("login screen = %+v, %v", s, ok)
	}
	if !IsSynthesizedLoginScreen(bp, s) {
		t.Fatal("synthesized screen must read back as synthesized")
	}
	edited := s
	edited.Title = "Welcome back"
	if IsSynthesizedLoginScreen(bp, edited) {
		t.Fatal("edited login screen must not read back as synthesized")
	}
	for name, screens := range map[string][]AppSpecScreen{
		"a screen named login": {{Name: "Login", Route: "/sign-in"}},
		"a screen at /login":   {{Name: "enter", Route: "/login"}},
		"a login_form":         {{Name: "enter", Route: "/enter", Body: []AppSpecBlock{{Kind: "login_form"}}}},
	} {
		if _, ok := AppSpecLoginScreen(AppSpec{App: auth, Screens: screens}); ok {
			t.Errorf("%s: login screen synthesized anyway", name)
		}
	}
	if _, ok := AppSpecLoginScreen(AppSpec{}); ok {
		t.Error("login screen synthesized with auth off")
	}
}

func TestScreenFileNameCollisionGuard(t *testing.T) {
	if got := ScreenFileName("shared"); got != "screen_screen_shared.go" {
		t.Errorf("ScreenFileName(shared) = %q", got)
	}
	if got := ScreenFileName("home"); got != "screen_home.go" {
		t.Errorf("ScreenFileName(home) = %q", got)
	}
}

func TestAuthoredCreateScreenRefused(t *testing.T) {
	const head = "app:\n  name: Shop\n  module: example.com/shop\nentities:\n  - name: orders\n    crud: true\n    fields:\n      - name: label\n        type: string\nscreens:\n  - name: orders\n    route: /orders\n    body:\n      - kind: entity_list\n        entity: orders\n        fields: [label]\n"
	const page = "    body:\n      - type: heading\n        level: 1\n        text: Mine\n"
	for _, tc := range []struct{ name, create, extra, want string }{
		{"route taken", "        create: true\n", "  - name: create_page\n    route: /orders/create\n" + page, "/orders/create"},
		{"trailing slash", "        create: true\n", "  - name: create_page\n    route: /orders/create/\n" + page, "/orders/create"},
		{"name taken", "        create: true\n", "  - name: orders_create\n    route: /new-order\n" + page, "orders_create"},
		{"no create", "", "  - name: create_page\n    route: /orders/create\n" + page, ""},
		{"other route", "        create: true\n", "  - name: create_page\n    route: /orders/new\n" + page, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.want == "" {
				mustLoad(t, head+tc.create+tc.extra)
				return
			}
			wantLoadErr(t, head+tc.create+tc.extra, tc.want, "create")
		})
	}
}

func TestEntityDetailRequiresIDInRoute(t *testing.T) {
	wantLoadErr(t, "app:\n  name: Demo\n  module: ex.com/demo\nentities:\n  - name: products\n    crud: true\n    fields:\n      - name: title\n        type: string\nscreens:\n  - name: product_detail\n    route: /product-detail\n    body:\n      - type: entity_detail\n        entity: products\n", "{id}")
}

func TestEntityFormEditRequiresIDInRoute(t *testing.T) {
	wantLoadErr(t, "app:\n  name: Demo\n  module: ex.com/demo\nentities:\n  - name: products\n    crud: true\n    fields:\n      - name: title\n        type: string\nscreens:\n  - name: product_edit\n    route: /product-edit\n    body:\n      - type: entity_form\n        entity: products\n        mode: edit\n", "{id}")
}

func TestEntityDetailAndEditAcceptIDInRoute(t *testing.T) {
	mustLoad(t, "app:\n  name: Demo\n  module: ex.com/demo\nentities:\n  - name: products\n    crud: true\n    fields:\n      - name: title\n        type: string\nscreens:\n  - name: product_detail\n    route: /products/{id}\n    body:\n      - type: entity_detail\n        entity: products\n  - name: product_edit\n    route: /products/{id}/edit\n    body:\n      - type: entity_form\n        entity: products\n        mode: edit\n  - name: product_new\n    route: /products/new\n    body:\n      - type: entity_form\n        entity: products\n        mode: create\n")
}

func detailUnderListFixture(detailRoute string, nested bool) string {
	detail := "\n      - kind: entity_detail\n        entity: notes"
	if nested {
		detail = "\n      - kind: section\n        props:\n          heading: Note\n        children:\n          - kind: entity_detail\n            entity: notes"
	}
	return "app:\n  name: Chroma\n  module: github.com/example/chroma\nentities:\n  - name: notes\n    crud: true\n    fields:\n      - name: title\n        type: string\n        required: true\nscreens:\n  - name: notes\n    route: /notes\n    layout: app\n    title: Notes\n    body:\n      - kind: entity_list\n        entity: notes\n        fields: [title]\n  - name: note\n    route: " + detailRoute + "\n    layout: app\n    title: Note\n    body:" + detail + "\n"
}

func TestDetailScreenMustSitUnderList(t *testing.T) {
	for _, nested := range []bool{false, true} {
		wantLoadErr(t, detailUnderListFixture("/note/{id}", nested), `must sit at "/notes"/{id}`)
		bp := mustLoad(t, detailUnderListFixture("/notes/{id}", nested))
		if base, ok := appSpecDetailBase(bp, "notes"); !ok || base != "/notes" {
			t.Errorf("nested=%v: detail base = %q, %v; want /notes", nested, base, ok)
		}
	}
}

func TestAppSpecRejectsDuplicateListPerScreen(t *testing.T) {
	wantLoadErr(t, "app:\n  name: Dup\n  module: example.com/dup\nentities:\n  - name: posts\n    crud: true\n    fields:\n      - name: title\n        type: string\n      - name: status\n        type: enum\n        values: [open, done]\nscreens:\n  - name: dashboard\n    route: /dash\n    body:\n      - kind: entity_list\n        entity: posts\n        fields: [title]\n        limit: 5\n      - kind: entity_list\n        entity: posts\n        fields: [title, status]\n        limit: 20\n", "more than once")
}

func TestAppSpecRejectsCollidingScreenFiles(t *testing.T) {
	const head = "app:\n  name: Collide\n  module: example.com/collide\nentities:\n  - name: posts\n    crud: true\n    fields:\n      - name: title\n        type: string\n  - name: customers\n    crud: true\n    fields:\n      - name: title\n        type: string\nscreens:\n"
	list := func(entity string) string {
		return "    body:\n      - kind: entity_list\n        entity: " + entity + "\n        fields: [title]\n"
	}
	const text = "    body:\n      - kind: heading\n        text: Hi\n"
	for name, c := range map[string]struct{ screens, want string }{
		"two standalone":                 {"  - name: API\n    route: /a\n" + text + "  - name: Api\n    route: /b\n" + text, "screen file"},
		"standalone vs crud file":        {"  - name: Posts Crud\n    route: /a\n" + text + "  - name: Posts\n    route: /b\n" + list("posts"), "screen file"},
		"one name, two entities":         {"  - name: Overview\n    route: /a\n" + list("posts") + "  - name: Overview\n    route: /b\n" + list("customers"), "OverviewScreen"},
		"one name, one entity":           {"  - name: Overview\n    route: /a\n" + list("posts") + "  - name: Overview\n    route: /b\n" + list("posts"), "OverviewScreen"},
		"authored vs synthesized create": {"  - name: posts_create\n    route: /new\n" + text + "  - name: Posts\n    route: /posts\n" + list("posts") + "        create: true\n", "PostsCreateScreen"},
		"authored vs synthesized file":   {"  - name: Dash\n    route: /dash\n" + list("posts") + "      - kind: entity_list\n        entity: customers\n        fields: [title]\n        create: true\n  - name: customers_crud\n    route: /c\n" + text, "screen_customers_crud.go"},
		"authored create route":          {"  - name: posts_create\n    route: /posts/create\n" + text + "  - name: Posts\n    route: /posts\n" + list("posts") + "        create: true\n", "replace the create form"},
		"one entity's screens":           {"  - name: API\n    route: /a\n" + list("posts") + "  - name: Api\n    route: /b\n" + list("posts"), ""},
	} {
		t.Run(name, func(t *testing.T) {
			if c.want == "" {
				mustLoad(t, head+c.screens)
			} else {
				wantLoadErr(t, head+c.screens, c.want)
			}
		})
	}
}

func TestAppSpecRejectsSharedCreateRoute(t *testing.T) {
	const head = "app:\n  name: Roster\n  module: example.com/roster\nentities:\n  - name: teams\n    crud: true\n    fields:\n      - name: name\n        type: string\n  - name: players\n    crud: true\n    fields:\n      - name: fullName\n        type: string\nscreens:\n  - name: roster\n    route: /roster\n    body:\n"
	for _, tc := range []struct {
		name, body string
		refused    bool
	}{
		{"both create", "      - kind: entity_list\n        entity: players\n        fields: [fullName]\n        create: true\n      - kind: card\n        props:\n          heading: Teams\n        children:\n          - kind: entity_list\n            entity: teams\n            fields: [name]\n            create: true\n", true},
		{"one create", "      - kind: entity_list\n        entity: players\n        fields: [fullName]\n        create: true\n      - kind: entity_list\n        entity: teams\n        fields: [name]\n", false},
		{"separate homes", "      - kind: entity_list\n        entity: players\n        fields: [fullName]\n        create: true\n  - name: teams\n    route: /teams\n    body:\n      - kind: entity_list\n        entity: teams\n        fields: [name]\n        create: true\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if !tc.refused {
				mustLoad(t, head+tc.body)
			} else {
				wantLoadErr(t, head+tc.body, `"players"`, `"teams"`, "/roster/create")
			}
		})
	}
}

func TestRoutesDifferingOnlyInParamRefused(t *testing.T) {
	for _, tc := range []struct{ a, b string }{
		{"/posts/{id}", "/posts/{slug}"}, {"/posts/{id}", "/posts/:id"},
		{"/files/{path...}", "/files/:rest*"}, {"/n/{id:int}", "/n/:num:int"},
	} {
		bp := AppSpec{Screens: []AppSpecScreen{{Name: "first", Route: tc.a, Type: "page"}, {Name: "second", Route: tc.b, Type: "page"}}}
		wantValidateErr(t, bp, "differ only in parameter names")
	}
}

func TestRoutesWithDistinctShapesAllowed(t *testing.T) {
	for _, tc := range []struct{ a, b string }{
		{"/posts/{id}", "/posts/new"}, {"/posts/{id:int}", "/posts/{slug}"}, {"/posts/{id}", "/posts/{rest...}"},
	} {
		bp := AppSpec{Screens: []AppSpecScreen{{Name: "first", Route: tc.a, Type: "page"}, {Name: "second", Route: tc.b, Type: "page"}}}
		if err := ValidateAppSpec(bp); err != nil && strings.Contains(err.Error(), "differ only in parameter names") {
			t.Errorf("%s vs %s refused: %v", tc.a, tc.b, err)
		}
	}
}

func TestScreenRoutesRefused(t *testing.T) {
	posts := framework.EntityDeclaration{Name: "posts", Exposure: &framework.ExposureDeclaration{CRUD: new(true)}, Fields: []framework.FieldDeclaration{{Name: "title", Type: "string"}}}
	for _, tc := range []struct{ route, prefix, want string }{
		{"café", "api", "start with /"}, {"/a//b", "api", "empty segment"}, {"//evil.com", "api", "empty segment"},
		{"/x?y=1", "api", "?"}, {"/x#frag", "api", "#"}, {"/a b", "api", "space or control"}, {"/a\tb", "api", "space or control"},
		{"/x\\y", "api", "backslash"}, {"/x/../admin", "api", `"." or ".." segment`}, {"/x/./y", "api", `"." or ".." segment`},
		{"/x/{id}/{id}", "api", "{id} twice"}, {"/api/posts", "api", "/api/posts"}, {"/api/posts/", "api", "/api/posts"},
		{"/api/posts/{id}", "api", "/api/posts"}, {"/api/posts/{slug}", "api", "/api/posts"},
		{"/api/posts/llm.md", "api", "/api/posts"}, {"/api/posts/a/b", "api", "/api/posts"}, {"/posts", "", "/posts"},
	} {
		bp := AppSpec{App: AppSpecApp{Name: "Routes", APIPrefix: tc.prefix}, Entities: []framework.EntityDeclaration{posts}, Screens: []AppSpecScreen{{Name: "page", Route: tc.route, Body: []AppSpecBlock{{Type: "heading", Text: "Page"}}}}}
		wantValidateErr(t, bp, `screen "page"`, tc.want)
	}
	for _, ok := range []string{"/", "/posts", "/café", "/a/{id}", "/a/:id", "/docs/{path...}", "/app/posts/{id}/edit", "/api/reports", "/api/postsx"} {
		bp := AppSpec{App: AppSpecApp{APIPrefix: "api"}, Entities: []framework.EntityDeclaration{posts}, Screens: []AppSpecScreen{{Name: "page", Route: ok, Body: []AppSpecBlock{{Type: "heading", Text: "Page"}}}}}
		if err := ValidateAppSpec(bp); err != nil {
			t.Errorf("route %q refused: %v", ok, err)
		}
	}
}

func TestScreenRouteEntityAPICheckNeedsTheAppSection(t *testing.T) {
	const body = "entities:\n  - name: posts\n    crud: true\n    fields:\n      - name: title\n        type: string\nscreens:\n  - name: page\n    route: /posts\n    body:\n      - type: heading\n        text: Page\n"
	mustLoad(t, body)
	wantLoadErr(t, "app:\n  name: Full\n  api_prefix: \"\"\n"+body, "CRUD API mounts")
}

func checkAuthMeRouteCase(t *testing.T, basePath, suffix string, enabled bool) {
	t.Helper()
	base := basePath
	if base == "" {
		base = "/auth"
	}
	spec := AppSpec{
		App:     AppSpecApp{Auth: AppSpecAuth{Enabled: enabled, DevMode: true, BasePath: basePath}},
		Screens: []AppSpecScreen{{Name: "page", Route: base + suffix, Body: []AppSpecBlock{{Type: "heading", Text: "Page"}}}},
	}
	err := ValidateAppSpec(spec)
	if enabled && strings.TrimRight(suffix, "/") == "/me" {
		assertErrContains(t, err, base+suffix, "auth")
	} else if err != nil {
		t.Errorf("reachable screen %s refused: %v", base+suffix, err)
	}
}

func TestScreenRefusesAuthMeRoute(t *testing.T) {
	for _, basePath := range []string{"", "/account"} {
		for _, suffix := range []string{"/me", "/me/", "/login", "/settings"} {
			checkAuthMeRouteCase(t, basePath, suffix, false)
			checkAuthMeRouteCase(t, basePath, suffix, true)
		}
	}
}

func TestAuthBasePathMustBeClean(t *testing.T) {
	for _, p := range []string{"", "/auth", "/account", "/v1/auth", "/my-auth_2", "/a.b"} {
		if err := ValidateAppSpec(AppSpec{App: AppSpecApp{Auth: AppSpecAuth{BasePath: p}}}); err != nil && strings.Contains(err.Error(), "base_path") {
			t.Errorf("%q refused: %v", p, err)
		}
	}
	for _, p := range []string{"auth", "/auth/", "/", "//evil.example", "/a//b", "/..", "/a/.", "/.hidden", "/a b", "/a?x=1", "/a#b", `/a"b`} {
		wantValidateErr(t, AppSpec{App: AppSpecApp{Auth: AppSpecAuth{BasePath: p}}}, "base_path")
	}
}

func TestAuthFormActionFollowsBasePath(t *testing.T) {
	spec := func(base, kind, action string) AppSpec {
		return AppSpec{
			App:     AppSpecApp{Name: "app", Module: "m", BaseURL: "https://app.example", Auth: AppSpecAuth{Enabled: true, DevMode: true, BasePath: base}},
			Screens: []AppSpecScreen{{Name: "signin", Route: "/signin", Type: "page", Body: []AppSpecBlock{{Kind: "section", Children: []AppSpecBlock{{Kind: kind, Props: map[string]any{"action": action}}}}}}},
		}
	}
	for _, c := range []struct{ base, kind, action string }{
		{"/account", "login_form", "/account/login"}, {"/account", "signup_form", "/account/register"},
		{"/account", "login_form", "/account/login?next=/app"}, {"", "login_form", "/auth/login"},
		{"/account", "login_form", "https://app.example/account/login"},
	} {
		if err := ValidateAppSpec(spec(c.base, c.kind, c.action)); err != nil {
			t.Errorf("%s action %q under %q refused: %v", c.kind, c.action, c.base, err)
		}
	}
	for _, c := range []struct{ base, kind, action string }{
		{"/account", "login_form", "/auth/login"}, {"/account", "signup_form", "/auth/register"},
		{"/account", "login_form", "/account/register"}, {"/account", "signup_form", "/account/login"},
		{"", "login_form", "/login"}, {"/account", "login_form", "https://app.example/auth/login"},
		{"/account", "login_form", "login"}, {"/account", "login_form", "#"},
		{"/account", "login_form", "https://attacker.example/account/login"}, {"/account", "login_form", "http://app.example/account/login"},
	} {
		err := ValidateAppSpec(spec(c.base, c.kind, c.action))
		if err == nil || (!strings.Contains(err.Error(), "mounted") && !strings.Contains(err.Error(), "base_url")) {
			t.Errorf("%s action %q under %q accepted: %v", c.kind, c.action, c.base, err)
		}
	}
}

func TestAuthFormAbsoluteActionNeedsBaseURL(t *testing.T) {
	bp := AppSpec{
		App:     AppSpecApp{Name: "app", Module: "m", Auth: AppSpecAuth{Enabled: true, DevMode: true}},
		Screens: []AppSpecScreen{{Name: "signin", Route: "/signin", Type: "page", Body: []AppSpecBlock{{Kind: "login_form", Props: map[string]any{"action": "https://app.example/auth/login"}}}}},
	}
	wantValidateErr(t, bp, "base_url")
}

func TestAuthFormAbsoluteActionCarriesNoUserinfo(t *testing.T) {
	for action, refused := range map[string]bool{
		"https://app.example/auth/login": false, "https://u:p@app.example/auth/login": true,
		"https://user@app.example/auth/login": true, "https://evil.example/auth/login": true,
		"http://app.example/auth/login?next=/x": true,
	} {
		bp := AppSpec{
			App:     AppSpecApp{Name: "app", Module: "m", BaseURL: "https://app.example", Auth: AppSpecAuth{Enabled: true, DevMode: true}},
			Screens: []AppSpecScreen{{Name: "signin", Route: "/signin", Type: "page", Body: []AppSpecBlock{{Kind: "login_form", Props: map[string]any{"action": action}}}}},
		}
		err := ValidateAppSpec(bp)
		if got := err != nil && strings.Contains(err.Error(), "is not on app.base_url"); got != refused {
			t.Errorf("action %q: refused=%v, want %v (%v)", action, got, refused, err)
		}
	}
}

func TestFragmentAuthActionNotRefused(t *testing.T) {
	bp := AppSpec{Screens: []AppSpecScreen{{Name: "signin", Route: "/signin", Type: "page", Body: []AppSpecBlock{{Kind: "login_form", Props: map[string]any{"action": "/account/login"}}}}}}
	bp.MarkFragment()
	if err := ValidateAppSpec(bp); err != nil {
		t.Fatalf("fragment login_form action refused: %v", err)
	}
}

func TestBaseURLMustBeHTTPOrigin(t *testing.T) {
	for _, u := range []string{"", "https://demo.example", "http://localhost:8080", "https://demo.example/"} {
		if err := ValidateAppSpec(AppSpec{App: AppSpecApp{BaseURL: strings.TrimRight(u, "/")}}); err != nil && strings.Contains(err.Error(), "base_url") {
			t.Errorf("%q refused: %v", u, err)
		}
	}
	for _, u := range []string{"javascript:alert(1)//", "ftp://demo.example", "demo.example", "//demo.example", "https://", "https://u:p@demo.example", "https://demo.example?x=1", "https://demo.example#f", "https://demo.example/app"} {
		wantValidateErr(t, AppSpec{App: AppSpecApp{BaseURL: strings.TrimRight(u, "/")}}, "base_url")
	}
}

func TestAdminPathMustBeClean(t *testing.T) {
	for _, p := range []string{"", "/admin", "/back-office", "/ops/admin"} {
		if err := ValidateAppSpec(AppSpec{App: AppSpecApp{Admin: AppSpecAdmin{Path: p}}}); err != nil && strings.Contains(err.Error(), "admin.path") {
			t.Errorf("%q refused: %v", p, err)
		}
	}
	for _, p := range []string{"/", "admin", "/admin/", "//evil.example", "/a//b", "/..", "/a b", "/a?x=1"} {
		wantValidateErr(t, AppSpec{App: AppSpecApp{Admin: AppSpecAdmin{Path: p}}}, "admin.path")
	}
}

func TestFragmentAuthFormUsesProjectBase(t *testing.T) {
	frag := func(action string) AppSpec {
		bp := AppSpec{Screens: []AppSpecScreen{{Name: "signin", Route: "/signin", Type: "page", Body: []AppSpecBlock{{Kind: "login_form", Props: map[string]any{"action": action}}}}}}
		bp.MarkFragment()
		return bp
	}
	if err := ValidateAppSpec(frag("/auth/login")); err != nil {
		t.Fatalf("fragment without project settings refused: %v", err)
	}
	project := AppSpecApp{APIPrefix: "api", Auth: AppSpecAuth{Enabled: true, BasePath: "/account"}}
	bad := frag("/auth/login")
	bad.SetProjectApp(project)
	wantValidateErr(t, bad, "/account/login")
	good := frag("/account/login")
	good.SetProjectApp(project)
	if err := ValidateAppSpec(good); err != nil {
		t.Errorf("fragment action /account/login refused: %v", err)
	}
}

func TestAPIMountChecksNormalizeAnUndecodedPrefix(t *testing.T) {
	bp := mustDecode(t, "app:\n  name: a\nentities:\n  - name: posts\n    fields:\n      - name: title\n        type: string\n")
	bp.Endpoints = []settings.Endpoint{{Name: "feature", Entity: "posts", Method: "POST", Path: "{id}/feature", Handler: "entities/posts_endpoints.go#Feature"}}
	for _, prefix := range []string{"v1//api", "./v1/api", "v1/api/.", "/v1/x/../api/"} {
		bp.App.APIPrefix = prefix
		if got := screenRouteOnEntityAPI(bp, "/v1/api/posts"); got != "/v1/api/posts" {
			t.Errorf("api_prefix %q: screen collision = %q, want /v1/api/posts", prefix, got)
		}
		if err := ValidateAppSpecEndpoints(bp); err != nil {
			t.Errorf("api_prefix %q: endpoint refused: %v", prefix, err)
		}
	}
}

func TestReadGeneratedAppCleansTheAPIPrefix(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "app.go", "package main\n\nconst apiPrefix = \"./v1//api/\"\n", 0)
	if err != nil {
		t.Fatal(err)
	}
	if got := ReadGeneratedApp(f, nil).APIPrefix; got != "v1/api" {
		t.Errorf("APIPrefix = %q, want v1/api", got)
	}
}

func frameworkRouteSpec(route string) AppSpec {
	posts := framework.EntityDeclaration{Name: "posts", Exposure: &framework.ExposureDeclaration{CRUD: new(true)}, Fields: []framework.FieldDeclaration{{Name: "title", Type: "string"}}}
	return AppSpec{
		App:      AppSpecApp{Name: "Routes", Admin: AppSpecAdmin{Enabled: true, Path: "/manage"}, LLMMD: true, PWA: AppSpecPWA{Enabled: true}},
		Entities: []framework.EntityDeclaration{posts},
		Screens:  []AppSpecScreen{{Name: "page", Route: route, Body: []AppSpecBlock{{Type: "heading", Text: "Page"}}}},
	}
}

func TestScreenAtFrameworkRouteRefused(t *testing.T) {
	for _, route := range []string{
		"/robots.txt", "/sitemap.xml", "/sitemap/2", "/mcp", "/mcp/", "/mcp/server-card",
		"/.well-known/mcp.json", "/.well-known/anything", "/openapi.json", "/api/docs",
		"/api/docs/x", "/llm-pages.md", "/llm.md", "/posts-page/llm.md", "/{x}/llm.md",
		"/favicon.ico", "/manifest.webmanifest", "/service-worker.js", "/__gofastr/x",
		"/manage", "/manage/", "/manage/e/posts", "/manage/e/{table}",
	} {
		wantValidateErr(t, frameworkRouteSpec(route), `screen "page"`, "framework serves")
	}
	for _, route := range []string{"/", "/about", "/mcpx", "/sitemap", "/robots", "/docs/llm", "/management", "/api/docsx", "/well-known", "/metrics", "/auth.md", "/llms.txt"} {
		if err := ValidateAppSpec(frameworkRouteSpec(route)); err != nil && strings.Contains(err.Error(), "framework serves") {
			t.Errorf("route %q refused: %v", route, err)
		}
	}
	for _, route := range []string{"/manifest.webmanifest", "/service-worker.js", "/llm-pages.md", "/docs/llm.md", "/openapi.json"} {
		bp := frameworkRouteSpec(route)
		bp.App.LLMMD, bp.App.PWA.Enabled, bp.Entities = false, false, nil
		if err := ValidateAppSpec(bp); err != nil && strings.Contains(err.Error(), "framework serves") {
			t.Errorf("route %q refused without option: %v", route, err)
		}
	}
	bp := frameworkRouteSpec("/admin/e/posts")
	bp.App.Admin.Path = ""
	wantValidateErr(t, bp, "framework serves")
	bp.App.Admin = AppSpecAdmin{}
	if err := ValidateAppSpec(bp); err != nil && strings.Contains(err.Error(), "framework serves") {
		t.Errorf("admin off: /admin/e/posts refused: %v", err)
	}
}

func TestFrameworkRoutePatternsMatchRegistrations(t *testing.T) {
	for _, entities := range []bool{false, true} {
		for _, optional := range []bool{false, true} {
			t.Run(fmt.Sprintf("entities=%t/optional=%t", entities, optional), func(t *testing.T) {
				assertFrameworkRoutePatternsMatch(t, entities, optional)
			})
		}
	}
}

func assertFrameworkRoutePatternsMatch(t *testing.T, entities, optional bool) {
	t.Helper()
	bp := AppSpec{App: AppSpecApp{Name: "Routes", PWA: AppSpecPWA{Enabled: optional}, LLMMD: optional}}
	fw := framework.NewApp(framework.WithMCP(), framework.WithoutDefaultMiddleware())
	if entities {
		decl := framework.EntityDeclaration{Name: "posts", Fields: []framework.FieldDeclaration{{Name: "title", Type: "string"}}}
		bp.Entities = []framework.EntityDeclaration{decl}
		cfg, err := decl.Config()
		if err != nil {
			t.Fatal(err)
		}
		fw.Entity(decl.Name, cfg)
	}
	opts := []uihost.Option{
		uihost.WithSitemap(uihost.SitemapConfig{BaseURL: "https://example.com"}),
		uihost.WithRobots(uihost.RobotsConfig{}),
		uihost.WithAppIcons(testAppIconsMap(t)),
	}
	if optional {
		opts = append(opts, uihost.WithPWA(uihost.PWAConfig{Name: "Routes"}), uihost.WithPublicLLMMD())
	}
	fw.Mount(uihost.New(app.NewApp("Routes"), opts...))
	got := registeredGETRoutePatterns(t, fw)
	for _, pattern := range AppSpecFrameworkRoutePatterns(bp) {
		if !got[pattern] {
			t.Errorf("framework table claims GET %s, but framework did not register it", pattern)
		}
	}
}

func testAppIconsMap(t *testing.T) map[int][]byte {
	t.Helper()
	var icon bytes.Buffer
	if err := png.Encode(&icon, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	icons := make(map[int][]byte, len(uihost.AppIconSizes()))
	for _, size := range uihost.AppIconSizes() {
		icons[size] = icon.Bytes()
	}
	return icons
}

func registeredGETRoutePatterns(t *testing.T, fw *framework.App) map[string]bool {
	t.Helper()
	var registered []router.RegisteredRoute
	if err := fw.Run(context.Background(), routeTableHost{inspect: func() { registered = fw.Router().Routes() }}); err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, route := range registered {
		if route.Method == "GET" || route.Method == "" {
			got[route.Pattern] = true
		}
	}
	return got
}

type routeTableHost struct{ inspect func() }

func (h routeTableHost) Run(context.Context, *framework.Session) error { h.inspect(); return nil }
func (routeTableHost) Stop(context.Context) error                      { return nil }
