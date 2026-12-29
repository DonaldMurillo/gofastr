//gofastr:test-reads /framework/*.go /framework/uihost/*.go /core-ui/widget/*.go

package appspec

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"image"
	"image/png"
	"io/fs"
	"maps"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/battery/admin"
	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/packages"
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/core/schema"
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
	checkRefused := func(route, prefix, want string) {
		bp := AppSpec{App: AppSpecApp{Name: "Routes", APIPrefix: prefix}, Entities: []framework.EntityDeclaration{posts}, Screens: []AppSpecScreen{{Name: "page", Route: route, Body: []AppSpecBlock{{Type: "heading", Text: "Page"}}}}}
		wantValidateErr(t, bp, `screen "page"`, want)
	}
	for _, tc := range []struct{ route, want string }{
		{"café", "start with /"}, {"/a//b", "empty segment"}, {"//evil.com", "empty segment"},
		{"/x?y=1", "?"}, {"/x#frag", "#"}, {"/a b", "space or control"}, {"/a\tb", "space or control"},
		{"/x\\y", "backslash"}, {"/x/../admin", `"." or ".." segment`}, {"/x/./y", `"." or ".." segment`},
		{"/x/{id}/{id}", "{id} twice"}, {"/api/posts", "/api/posts"}, {"/api/posts/", "/api/posts"},
		{"/api/posts/{id}", "/api/posts"}, {"/api/posts/{slug}", "/api/posts"},
		{"/api/posts/llm.md", "/api/posts"}, {"/api/posts/a/b", "/api/posts"},
	} {
		checkRefused(tc.route, "api", tc.want)
	}
	checkRefused("/posts", "", "/posts")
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

func TestReadGeneratedAppTakesOneAdminConfigWhole(t *testing.T) {
	src := "package main\n\nvar a = admin.Config{PathPrefix: \"/ops\", AdminRole: \"boss\", LoginPath: \"/in\"}\nvar b = admin.Config{PathPrefix: \"/admin\", AdminRole: \"admin\", LoginPath: \"/login\"}\n"
	f, err := parser.ParseFile(token.NewFileSet(), "main.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got := ReadGeneratedApp(f, f).Admin; got != (AppSpecAdmin{Enabled: true, LoginPath: "/login"}) {
		t.Errorf("Admin = %+v, want the last literal and nothing from the first", got)
	}
}

func refusedAppSetting(t *testing.T, body string) (subject, key string) {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), "main.go", "package main\n\nfunc run() {\n"+body+"\n}\n", 0)
	if err != nil {
		t.Fatal(err)
	}
	if ue, ok := errors.AsType[*UnreadableError](UnreadableAppSetting(f)); ok {
		return ue.Subject, ue.Key
	}
	return "", ""
}

func TestUnreadableAppSettingNamesEveryAccessSetting(t *testing.T) {
	types := map[string]reflect.Type{
		"AuthConfig": reflect.TypeFor[auth.AuthConfig](), "AppConfig": reflect.TypeFor[framework.AppConfig](), "admin.Config": reflect.TypeFor[admin.Config](),
	}
	check := func(name, key string) {
		if _, ok := types[name].FieldByName(key); !ok {
			t.Errorf("%s has no field %s", types[name], key)
		}
		for _, body := range []string{
			name + "{PathPrefix: \"/ops\", " + key + ": limit}",
			"cfg := &" + name + "{PathPrefix: \"/ops\"}\ncfg." + key + " = limit",
		} {
			if subject, got := refusedAppSetting(t, body); subject != name || got != key {
				t.Errorf("%s: refused %q of %q, want %s of %s", body, got, subject, key, name)
			}
		}
	}
	for name, keys := range accessSettings {
		for key := range keys {
			check(name, key)
		}
	}
}

func TestUnreadableAppSettingRefusesAConditionalDisclosure(t *testing.T) {
	for _, option := range []string{"WithPublicOpenAPI", "WithPublicLLMMD"} {
		for _, body := range []string{"if dev {\nuse(%s())\n}", "if dev {\n} else {\nuse(%s())\n}", "switch {\ncase dev:\nuse(%s())\n}"} {
			if _, key := refusedAppSetting(t, fmt.Sprintf(body, option)); key != option {
				t.Errorf("%s under %q: refused %q", option, body, key)
			}
		}
	}
}

func TestUnreadableAppSettingPassesWhatReadsBack(t *testing.T) {
	for _, body := range []string{
		`admin.Config{PathPrefix: "/ops", AdminRole: "boss", AllEntities: true, Authorize: nil}`,
		"print.Config{AdminRole: boss, Authorize: only}",
		"AppConfig{NoLLMMD: false}",
		"use(WithPublicOpenAPI())",
		"cfg := print.Config{}\ncfg.AdminRole = boss",
	} {
		if subject, key := refusedAppSetting(t, body); key != "" {
			t.Errorf("%s: refused %s of %s, want it read", body, key, subject)
		}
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

func TestAppSpecOwnerField(t *testing.T) {
	bp := mustLoad(t, "app:\n  name: D\n  module: ex.com/d\nentities:\n  - name: note\n    owner_field: user_id\n    fields:\n      - name: body\n        type: string\n")
	if len(bp.Entities) != 1 || bp.Entities[0].Scope.OwnerField != "user_id" {
		t.Fatalf("owner_field dropped: %#v", bp.Entities)
	}
}

func TestFlatProtectiveBoolErrorsFromLoad(t *testing.T) {
	for _, key := range []string{"multi_tenant", "soft_delete", "strict_input"} {
		wantLoadErr(t, "app:\n  name: app\n  module: local/app\nentities:\n  - name: tickets\n    fields:\n      - name: title\n        type: string\n    "+key+": yes\n", key)
	}
}

func checkConstraintFlagRejected(t *testing.T, target, value string) {
	t.Helper()
	entity := "  - name: users\n    fields:\n      - name: email\n        type: string\n"
	key := target
	if target == "index" {
		key = "unique"
		entity += fmt.Sprintf("    indices:\n      - columns: [email]\n        unique: %s\n", value)
	} else {
		entity += fmt.Sprintf("        %s: %s\n", target, value)
	}
	_, err := loadBPWithEntity(t, entity)
	assertErrContains(t, err, target+":"+value, key)
	if strings.Contains(err.Error(), "gates access or exposure") {
		t.Fatalf("constraint flag diagnosed as access flag: %v", err)
	}
}

func TestConstraintFlagsRejectNonBools(t *testing.T) {
	for _, target := range []string{"required", "unique", "index"} {
		for _, value := range []string{"yes", "on", "y", "1", "null", "[]"} {
			t.Run(target+"/"+value, func(t *testing.T) { checkConstraintFlagRejected(t, target, value) })
		}
	}
}

func TestConstraintFlagsKeepBooleans(t *testing.T) {
	for _, value := range []string{"true", "false", `"true"`, `"false"`} {
		bp, err := loadBPWithEntity(t, fmt.Sprintf("  - name: users\n    fields:\n      - name: email\n        type: string\n        required: %s\n        unique: %s\n    indices:\n      - columns: [email]\n        unique: %s\n", value, value, value))
		if err != nil {
			t.Fatal(err)
		}
		want := strings.Contains(value, "true")
		if field := bp.Entities[0].Fields[0]; field.Required != want || field.Unique != want || bp.Entities[0].Indices[0].Unique != want {
			t.Fatalf("%s: constraint flags changed", value)
		}
	}
}

func TestScaffoldNameGuardedByValidate(t *testing.T) {
	for _, name := range []string{`x"); PWN() //`, `../evil`, `a/b`, `2fa_tokens`, "x`y"} {
		bp := AppSpec{Entities: []framework.EntityDeclaration{{Name: name, Fields: []framework.FieldDeclaration{{Name: "name", Type: "string", Required: true}}}}}
		err := ValidateAppSpec(bp)
		if err == nil || (!strings.Contains(err.Error(), "identifier") && !strings.Contains(err.Error(), name)) {
			t.Errorf("scaffold entity name %q: err=%v", name, err)
		}
	}
	bp := AppSpec{Entities: []framework.EntityDeclaration{{Name: "two_fa_tokens", Fields: []framework.FieldDeclaration{{Name: "name", Type: "string", Required: true}}}}}
	if err := ValidateAppSpec(bp); err != nil {
		t.Fatalf("plain scaffold name must validate: %v", err)
	}
}

func TestAppSpecSpecCannotEscapeGoLiteral(t *testing.T) {
	bpWithEnum := func(v string) AppSpec {
		return AppSpec{Entities: []framework.EntityDeclaration{{
			Name:   "tickets",
			Fields: []framework.FieldDeclaration{{Name: "title", Type: "string"}, {Name: "status", Type: "string", Values: []string{v}}},
		}}}
	}
	for _, bad := range []string{"open`+PWN()+`", `open"+PWN()+"`, "open\nfunc PWN()"} {
		if ValidateAppSpec(bpWithEnum(bad)) == nil {
			t.Errorf("hostile enum %q accepted", bad)
		}
	}
	if ValidateAppSpec(AppSpec{Entities: []framework.EntityDeclaration{{Name: "tickets", Fields: []framework.FieldDeclaration{{Name: "title`+PWN()+`", Type: "string"}}}}}) == nil {
		t.Error("backtick in field name accepted")
	}
	if err := ValidateAppSpec(bpWithEnum("open")); err != nil {
		t.Errorf("legitimate enum value rejected: %v", err)
	}
}

func TestAuthFormActionRedValidated(t *testing.T) {
	authFormBp := func(action string) AppSpec {
		return AppSpec{
			App:     AppSpecApp{Name: "app", Module: "m", BaseURL: "https://host"},
			Screens: []AppSpecScreen{{Name: "signin", Route: "/signin", Type: "page", Body: []AppSpecBlock{{Kind: "login_form", Props: map[string]any{"action": action}}}}},
		}
	}
	for _, action := range []string{"javascript:alert(1)", "JavaScript:x", "data:text/html;x", "vbscript:x"} {
		wantValidateErr(t, authFormBp(action), "action")
	}
	for _, action := range []string{"/auth/login", "https://host/auth/login"} {
		if err := ValidateAppSpec(authFormBp(action)); err != nil {
			t.Fatalf("login_form action %q must stay valid: %v", action, err)
		}
	}
	sib := authFormBp("/auth/login")
	sib.Screens[0].Body[0].Props["register_href"] = "javascript:alert(1)"
	wantValidateErr(t, sib, "register_href")
}

func hookBp(h AppSpecHook) AppSpec {
	return AppSpec{
		App:      AppSpecApp{Name: "HookApp", Module: "example.com/hooks", DBDriver: "sqlite", DBURL: "file:hooks.db"},
		Entities: []framework.EntityDeclaration{{Name: "tasks", Fields: []framework.FieldDeclaration{{Name: "title", Type: "string", Required: true}}}},
		Hooks:    []AppSpecHook{h},
	}
}

var validHook = AppSpecHook{
	ID: "tasks_before_create_validate", Entity: "tasks", When: "before_create",
	Handler: "validateTaskTitle", Description: "reject empty titles",
}

func TestHookHandlerMustDeriveIdentifier(t *testing.T) {
	for _, handler := range []string{`x"); PWN() //`, "2fast2validate", "x`y"} {
		bp := hookBp(validHook)
		bp.Hooks[0].Handler = handler
		wantValidateErr(t, bp, "handler")
	}
	if err := ValidateAppSpec(hookBp(validHook)); err != nil {
		t.Fatalf("valid hook must validate: %v", err)
	}
}

func TestHookTargetEntityAndWhenMustBeKnown(t *testing.T) {
	for _, tc := range []struct {
		name string
		mut  func(*AppSpecHook)
	}{
		{"unknown entity", func(h *AppSpecHook) { h.Entity = "nonexistent" }},
		{"empty entity", func(h *AppSpecHook) { h.Entity = "" }},
		{"unknown when", func(h *AppSpecHook) { h.When = "on_save" }},
		{"empty when", func(h *AppSpecHook) { h.When = "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bp := hookBp(validHook)
			tc.mut(&bp.Hooks[0])
			if ValidateAppSpec(bp) == nil {
				t.Fatalf("hook with %s accepted", tc.name)
			}
		})
	}
	for _, when := range []string{"before_create", "after_create", "before_update", "after_update", "before_delete", "after_delete", "before_list", "after_list"} {
		bp := hookBp(validHook)
		bp.Hooks[0].When = when
		if err := ValidateAppSpec(bp); err != nil {
			t.Errorf("when=%s must validate: %v", when, err)
		}
	}
}

func TestStaticDirRefusesProjectFiles(t *testing.T) {
	for _, c := range []struct{ dir, db string }{
		{".", ""}, {"./", ""}, {"", ""}, {"..", ""}, {"../..", ""}, {"/", ""},
		{"entities", ""}, {"./entities/client", ""}, {"cmd", ""}, {"gen/js", ""},
		{"siteheader", ""}, {"docpage", ""}, {"sitefooter/css", ""}, {"helpdocs", ""},
		{"data", "file:data/app.db"}, {"data", "data/app.db?_pragma=busy_timeout(5000)"}, {"./data/", "file:./data/app.db"},
	} {
		bp := AppSpec{App: AppSpecApp{StaticDir: c.dir, DBURL: c.db}}
		err := ValidateAppSpec(bp)
		refused := err != nil && strings.Contains(err.Error(), "static_dir")
		if (c.dir != "") != refused {
			t.Errorf("static_dir %q (db %q): refused=%v err=%v", c.dir, c.db, refused, err)
		}
	}
	for _, c := range []struct{ dir, db string }{
		{"static", ""}, {"static", "file:app.db"}, {"public/assets", "file:data/app.db"},
		{"../shared/static", ""}, {"/srv/www", "file:app.db"}, {"static", "postgres://u@h/db"}, {"datastatic", "file:data/app.db"},
	} {
		bp := AppSpec{App: AppSpecApp{StaticDir: c.dir, DBURL: c.db}}
		if err := ValidateAppSpec(bp); err != nil && strings.Contains(err.Error(), "static_dir") {
			t.Errorf("static_dir %q (db %q) refused: %v", c.dir, c.db, err)
		}
	}
}

func TestStaticDirRefusesOutputDir(t *testing.T) {
	for _, c := range []struct {
		dir, out string
		refused  bool
	}{
		{"app", "app", true}, {"./app/", "app", true}, {"app/public", "app", true}, {"src", "src/app", true},
		{"static", "app", false}, {"apps", "app", false}, {"app", "", false}, {"app", ".", false},
	} {
		bp := AppSpec{App: AppSpecApp{StaticDir: c.dir, OutputDir: c.out}}
		err := ValidateAppSpec(bp)
		if got := err != nil && strings.Contains(err.Error(), "static_dir"); got != c.refused {
			t.Errorf("static_dir %q with output_dir %q: refused=%v, want %v (%v)", c.dir, c.out, got, c.refused, err)
		}
	}
}

func TestStaticDirRefusesEveryCanonicalPackage(t *testing.T) {
	entries, err := fs.ReadDir(packages.FS, ".")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		wantValidateErr(t, AppSpec{App: AppSpecApp{StaticDir: e.Name()}}, "static_dir")
	}
}

func TestStaticDirRefusesDotDirectories(t *testing.T) {
	for _, dir := range []string{".git", "./.git/", ".env.d", "public/.git", `assets\.ssh`, "web/.config/static", "../app/.git", "/srv/app/.git", "//.git", `\\server\share\.git`} {
		wantValidateErr(t, AppSpec{App: AppSpecApp{StaticDir: dir}}, "static_dir", "starts with a dot")
	}
	for _, dir := range []string{"static", "web/my.assets", "public/v1.2", "../static", "/srv/static"} {
		if err := ValidateAppSpec(AppSpec{App: AppSpecApp{StaticDir: dir}}); err != nil && strings.Contains(err.Error(), "static_dir") {
			t.Errorf("static_dir %q refused: %v", dir, err)
		}
	}
}

func decodeJSONAppSpec(t *testing.T, body string) (AppSpec, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "gofastr.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return DecodeAppSpecFile(path)
}

func TestJSONAppSpecRejectsDuplicateKeys(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"duplicate root section", `{"app": {"name": "a"}, "app": {"name": "b"}}`},
		{"duplicate app key", `{"app": {"name": "a", "name": "b"}}`},
		{"duplicate entity key", `{"entities": [{"name": "x", "name": "y", "fields": []}]}`},
		{"duplicate field key", `{"entities": [{"name": "x", "fields": [{"name": "f", "name": "g"}]}]}`},
		{"duplicate seed row key", `{"entities": [{"name": "x", "fields": [{"name": "title"}]}], "seed": [{"entity": "x", "rows": [{"title": "a", "title": "b"}]}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := decodeJSONAppSpec(t, tc.body); err == nil {
				t.Fatalf(".json app spec accepted duplicate keys: %s", tc.body)
			}
		})
	}
}

func TestJSONAppSpecStillParses(t *testing.T) {
	bp, err := decodeJSONAppSpec(t, `{"app": {"name": "JsonApp", "module": "example.com/jsonapp", "db": {"driver": "sqlite", "url": "file:j.db"}}, "entities": [{"name": "posts", "fields": [{"name": "title", "type": "string"}]}], "seed": [{"entity": "posts", "rows": [{"title": "hello"}]}]}`)
	if err != nil {
		t.Fatalf("well-formed JSON app spec failed: %v", err)
	}
	if bp.App.Name != "JsonApp" || len(bp.Entities) != 1 || len(bp.Seed) != 1 || len(bp.Seed[0].Rows) != 1 || bp.Seed[0].Rows[0]["title"] != "hello" {
		t.Fatalf("JSON app spec decoded wrong: %+v", bp)
	}
	if _, err := decodeJSONAppSpec(t, `{"bogus_key": 1}`); err == nil {
		t.Fatal("unknown-key strictness must hold on JSON")
	}
}

func TestJSONAppSpecRejectsTrailingData(t *testing.T) {
	if _, err := decodeJSONAppSpec(t, `{"app": {"name": "a"}} {"app": {"name": "b"}}`); err == nil {
		t.Fatal(".json app spec with trailing value decoded")
	}
}

func TestJSONAppSpecRefusesEmptyObjectForASingleValue(t *testing.T) {
	spec := func(app, access, readScope, screenAccess string) string {
		return `{"app": {"name": "a"` + app + `}, "entities": [{"name": "post", "crud": true, "fields": [{"name": "status", "type": "string"}]` + access + readScope + `}], "screens": [{"name": "home", "route": "/", "body": []` + screenAccess + `}]}`
	}
	if _, err := decodeJSONAppSpec(t, spec(`, "db": {"driver": "sqlite"}, "admin": {"role": "admin"}`, `, "access": {"read": "member", "delete": "admin"}`, `, "read_scope": {"unrestricted": "posts:review", "filter": [{"field": "status", "value": "published"}]}`, `, "access": {"role": "member"}`)); err != nil {
		t.Fatalf("valid JSON spec failed: %v", err)
	}
	for _, tc := range []struct{ key, body string }{
		{"read", spec("", `, "access": {"read": {}}`, "", "")},
		{"delete", spec("", `, "access": {"delete": {}}`, "", "")},
		{"unrestricted", spec("", "", `, "read_scope": {"unrestricted": {}, "filter": [{"field": "status", "value": "published"}]}`, "")},
		{"role", spec("", "", "", `, "access": {"role": {}}`)},
		{"driver", spec(`, "db": {"driver": {}}`, "", "", "")},
		{"role", spec(`, "admin": {"role": {}}`, "", "", "")},
	} {
		_, err := decodeJSONAppSpec(t, tc.body)
		assertErrContains(t, err, tc.key, `"`+tc.key+`" must be a single value`)
	}
}

func seedBootSpec(entity, fields, seed string) string {
	lines := strings.Split("app:\n  name: Demo\n  module: example.com/demo\nentities:\n  - name: tasks\n    crud: true\n"+entity+
		"    fields:\n      - name: title; type: string; required: true\n"+fields+
		"seed:\n  - entity: tasks\n"+seed, "\n")
	for i, line := range lines {
		if at := strings.Index(line, "- "); at >= 0 {
			lines[i] = strings.ReplaceAll(line, "; ", "\n"+strings.Repeat(" ", at+2))
		}
	}
	return strings.Join(lines, "\n")
}

func validateSeedSpec(t *testing.T, spec string) (AppSpec, error) {
	t.Helper()
	bp := mustDecode(t, spec)
	return bp, ValidateAppSpec(bp)
}

func TestSeedEmailIsCanonical(t *testing.T) {
	spec := mustDecode(t, "app:\n  admin:\n    seed_email: \" Ops@Example.com \"\n")
	if got, want := spec.App.Admin.SeedEmail, "ops@example.com"; got != want {
		t.Fatalf("SeedEmail = %q, want %q", got, want)
	}
}

func TestSeedRowsSkipServerColumnsAndMixEnums(t *testing.T) {
	decl := framework.EntityDeclaration{Name: "orders", Fields: []framework.FieldDeclaration{
		{Name: "title", Type: "string"}, {Name: "secret", Type: "string", Hidden: true},
		{Name: "total", Type: "int", ReadOnly: true}, {Name: "code", Type: "string", AutoGenerate: "uuid"},
		{Name: "created_at", Type: "timestamp"}, {Name: "tenant_id", Type: "string"},
		{Name: "status", Type: "enum", Values: []string{"open", "closed"}},
	}}
	rows := AppSpecGenerateSeedRows(decl, 6, map[string]map[string]int{"status": {"open": 1, "closed": 1}})
	for _, row := range rows {
		for _, col := range []string{"secret", "total", "code", "created_at", "tenant_id"} {
			if _, ok := row[col]; ok {
				t.Fatalf("generated row sets server column %s: %v", col, row)
			}
		}
	}
	if rows[0]["status"] == rows[1]["status"] {
		t.Fatalf("enum values not interleaved: %v then %v", rows[0]["status"], rows[1]["status"])
	}
}

func TestSeedDefaultSkewSurvivesEqualWeights(t *testing.T) {
	other := ""
	for i := 0; i < 1000 && other == ""; i++ {
		if v := fmt.Sprintf("b%d", i); appSpecSeedHash("orders|status|a")%7 == appSpecSeedHash("orders|status|"+v)%7 {
			other = v
		}
	}
	counts := map[string]int{}
	for _, v := range appSpecEnumDistribution("orders", "status", []string{"a", other}, nil, 10) {
		counts[v]++
	}
	if counts["a"] == counts[other] {
		t.Fatalf("equal default weights split 10 rows evenly: %v", counts)
	}
}

func TestSeedUUIDKeyTakesOneValuePerRow(t *testing.T) {
	decl := framework.EntityDeclaration{Name: "refs", PrimaryKey: []string{"ref"}, Fields: []framework.FieldDeclaration{{Name: "ref", Type: "uuid", Required: true}}}
	seen := map[any]bool{}
	for _, row := range AppSpecGenerateSeedRows(decl, 3, nil) {
		if seen[row["ref"]] {
			t.Fatalf("uuid key %v repeats", row["ref"])
		}
		seen[row["ref"]] = true
	}
}

func TestSeedRefusals(t *testing.T) {
	const notes = "  - name: notes\n    fields:\n      - name: title\n        type: string\n"
	for _, tc := range []struct{ name, entities, seed, want string }{
		{"a seed names its entity", notes, "  - rows:\n      - title: a\n", "entity is required"},
		{"a count is not negative", notes, "  - entity: notes\n    count: -1\n", "count must be >= 0"},
		{"a weight is not negative", notes, "  - entity: notes\n    count: 2\n    weights:\n      title:\n        a: -1\n", "must be >= 0"},
		{"a seed names a declared entity", notes, "  - entity: nope\n    rows:\n      - title: a\n", "seed targets unknown entity"},
		{"a count cannot fill a date key", "  - name: days\n    primary_key: [day]\n    fields:\n      - name: day\n        type: date\n        required: true\n", "  - entity: days\n    count: 2\n", "cannot fill the key column"},
		{"a count repeats no seeded key", "  - name: slots\n    primary_key: [n]\n    fields:\n      - name: n\n        type: int\n        required: true\n", "  - entity: slots\n    rows:\n      - n: 1001\n    count: 1\n", "already holds"},
		{"a count stays inside the key's bounds", "  - name: slots\n    primary_key: [n]\n    fields:\n      - name: n\n        type: int\n        required: true\n        max: 2\n", "  - entity: slots\n    count: 3\n", "which startup refuses"},
		{"a count does not fabricate a required relation", notes + "  - name: comments\n    fields:\n      - name: body\n        type: string\n      - name: note\n        type: relation\n        to: notes\n        required: true\n", "  - entity: comments\n    count: 2\n", "cannot fabricate the required relation"},
		{"a count fits an enum key", "  - name: levels\n    primary_key: [level]\n    fields:\n      - name: level\n        type: enum\n        values: [low, high]\n        required: true\n", "  - entity: levels\n    count: 2\n", "exceeds its key"},
		{"a reference points backwards", notes + "  - name: comments\n    fields:\n      - name: body\n        type: string\n      - name: note\n        type: relation\n        to: notes\n", "  - entity: comments\n    rows:\n      - body: hi\n        note: \"@notes.title=a\"\n  - entity: notes\n    rows:\n      - title: a\n", "is seeded later"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := decodeAndValidateYAML(t, "app:\n  name: a\n  module: example.com/a\nentities:\n"+tc.entities+"seed:\n"+tc.seed)
			assertErrContains(t, err, tc.name, tc.want)
		})
	}
}

func seedRefSpec(people, tasks, rest string) string {
	rows := func(s string) string {
		if s == "" || strings.HasPrefix(s, "count:") {
			return "    " + s + "\n"
		}
		return "    rows:\n      - " + strings.ReplaceAll(strings.ReplaceAll(s, "; ", "\n        "), " | ", "\n      - ") + "\n"
	}
	return "app:\n  name: Demo\n  module: example.com/demo\nentities:\n  - name: people\n    fields:\n      - name: email\n        type: string\n        required: true\n      - name: badge\n        type: int\n      - name: level\n        type: enum\n        values: [low, high]\n      - name: joined\n        type: date\n      - name: boss_id\n        type: relation\n        to: people\n  - name: tasks\n    fields:\n      - name: title\n        type: string\n        required: true\n      - name: person_id\n        type: relation\n        to: people\nseed:\n  - entity: people\n" + rows(people) + "  - entity: tasks\n" + rows(tasks) + rest
}

const seedRefID = "00000000-0000-4000-8000-00000000000"

func TestSeedRefusesAReferenceNoRowAnswers(t *testing.T) {
	const ada = "email: ada@example.com; badge: 7; id: " + seedRefID + "1"
	for name, tc := range map[string]struct{ people, tasks, want string }{
		"no such value":        {ada, `title: a; person_id: "@people.email=eva@example.com"`, `seed row 1 for entity "tasks" sets "person_id" to "@people.email=eva@example.com", but no row seeded before it is a people row with email "eva@example.com"`},
		"no such number":       {ada, `title: a; person_id: "@people.badge=8"`, `badge "8"`},
		"no such column":       {ada, `title: a; person_id: "@people.mail=ada@example.com"`, `a people row with mail`},
		"no such id":           {ada, "title: a; person_id: " + seedRefID + "2", `a people row with id "` + seedRefID + `2"`},
		"ids the app makes":    {"email: ada@example.com", "title: a; person_id: " + seedRefID + "1", `a people row with id`},
		"an id the row sets":   {ada, "title: a; person_id: " + seedRefID + "1", `since the app fills that field itself: the generated app would refuse the row and abort startup. Name the row by another value, such as "@people.email=<value>"`},
		"its own id":           {"email: a@example.com; id: " + seedRefID + "1; boss_id: " + seedRefID + "1", "title: a", "since the app fills that field itself"},
		"generated rows":       {"count: 3", `title: a; person_id: "@people.email=ada@example.com"`, `a people row with email "ada@example.com"`},
		"a later row":          {`email: a@example.com; boss_id: "@people.email=b@example.com" | email: b@example.com`, "title: a", `seed row 1 for entity "people" sets "boss_id"`},
		"the row itself":       {`email: a@example.com; boss_id: "@people.email=a@example.com"`, "title: a", `seed row 1 for entity "people" sets "boss_id"`},
		"an id of a later row": {"email: a@example.com; id: " + seedRefID + "1; boss_id: " + seedRefID + "2 | email: b@example.com; id: " + seedRefID + "2", "title: a", `seed row 1 for entity "people" sets "boss_id"`},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := validateSeedSpec(t, seedRefSpec(tc.people, tc.tasks, ""))
			assertErrContains(t, err, name, tc.want)
		})
	}
}

func TestSeedAcceptsAReferenceARowMayAnswer(t *testing.T) {
	const ada = "email: ada@example.com; badge: 7; id: " + seedRefID + "1; joined: 2026-01-15"
	hook := func(entity, when string) string {
		return "hooks:\n  - id: h\n    entity: " + entity + "\n    when: " + when + "\n    handler: fillHook\n"
	}
	missing := `title: a; person_id: "@people.email=eva@example.com"`
	for name, tc := range map[string]struct{ people, tasks, rest string }{
		"a value":            {ada, `title: a; person_id: "@people.email=ada@example.com"`, ""},
		"a number":           {ada, `title: a; person_id: "@people.badge=7"`, ""},
		"an earlier row":     {`email: a@example.com | email: b@example.com; boss_id: "@people.email=a@example.com"`, "title: a", ""},
		"a generated row":    {"count: 3", `title: a; person_id: "@people.level=low"`, ""},
		"a date":             {ada, `title: a; person_id: "@people.joined=2026-01-15T00:00:00Z"`, ""},
		"a hook on people":   {ada, missing, hook("people", "before_create")},
		"a hook adding rows": {ada, missing, hook("tasks", "after_create")},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := validateSeedSpec(t, seedRefSpec(tc.people, tc.tasks, tc.rest)); err != nil {
				t.Errorf("validate refused valid seed: %v", err)
			}
		})
	}
}

func TestSeedReferenceReadsTheStoredValue(t *testing.T) {
	const states = "    states:\n      field: v\n      initial: [std]\n      transitions:\n        - key: go\n          from: [std]\n          to: given\n"
	for name, tc := range map[string]struct{ entity, field string }{
		"plain":                   {"", "default: std"},
		"read-only":               {"", "default: std; read_only: true"},
		"hidden":                  {"", "default: std; hidden: true"},
		"read-only state":         {states, "default: std; read_only: true"},
		"read-only state guide":   {states + "      advisory: true\n", "default: std; read_only: true"},
		"state guide, no default": {states + "      advisory: true\n", "read_only: true"},
	} {
		for _, value := range []string{"std", "given"} {
			t.Run(name+" "+value, func(t *testing.T) {
				bp, refused := validateSeedSpec(t, seedBootSpec(tc.entity,
					"      - name: v; type: enum; values: [std, given]; "+tc.field+"\n      - name: before_id; type: relation; to: tasks\n",
					"    rows:\n      - title: One; v: given\n      - title: Two; before_id: \"@tasks.v="+value+"\"\n"))
				if found := seedReferenceFinds(t, bp, "v", value); (refused == nil) != found {
					t.Errorf("validate says %v; app finds row: %v", refused, found)
				}
			})
		}
	}
}

func seedReferenceFinds(t *testing.T, bp AppSpec, field, value string) bool {
	t.Helper()
	cfg, err := bp.Entities[0].Config()
	if err != nil {
		t.Fatal(err)
	}
	db := sqltest.OpenMemory(t)
	a := framework.NewApp(framework.WithDB(db), framework.WithoutDefaultMiddleware())
	a.Entity("tasks", cfg)
	a.WithAuditLog(framework.AuditConfig{})
	if err := framework.AutoMigrate(db, a.Registry); err != nil {
		t.Fatal(err)
	}
	ch, err := a.CrudHandler("tasks")
	if err != nil {
		t.Fatal(err)
	}
	ctx := framework.WithStateOverride(context.Background(), "seed")
	row := bp.Seed[0].Rows[0]
	if bp.Entities[0].Fields[1].Type == "decimal" {
		row["v"] = AppSpecDecimalLiteral(row["v"])
	}
	if _, err := ch.CreateOne(ctx, row); err != nil {
		t.Fatal(err)
	}
	rows, err := ch.ListAll(ctx, framework.ListOptions{Filters: []filter.ParsedFilter{{Field: field, Op: filter.OpEq, Value: value}}, Limit: 1})
	return err == nil && len(rows) == 1
}

func seedScopeSpec(app, unrestricted, notes, ref string) string {
	return "app:\n  name: Demo\n  module: example.com/demo\n" + app +
		"entities:\n  - name: notes\n    primary_key: [code]\n    read_scope:\n      filter:\n        - field: status\n          value: live\n" + unrestricted +
		"    fields:\n      - name: code\n        type: string\n        required: true\n      - name: title\n        type: string\n      - name: status\n        type: enum\n        values: [live, draft]\n        default: draft\n" +
		"  - name: links\n    fields:\n      - name: note_id\n        type: relation\n        to: notes\n  - name: tasks\n    owner_field: user_id\n    fields:\n      - name: user_id\n        type: string\n" +
		"seed:\n  - entity: notes\n    rows:\n" + notes + "  - entity: links\n    rows:\n      - note_id: \"" + ref + "\"\n"
}

func TestSeedRefusesAReferenceToAHiddenRow(t *testing.T) {
	const admin = "  auth:\n    enabled: true\n  admin:\n    enabled: true\n    seed_email: a@example.com\n    seed_password: roster-pw-123\n"
	const byPermission = "      unrestricted: notes:all\n"
	draft := "      - code: n1\n        title: T1\n"
	const hidden = `read_scope hides that notes row (seed row 1) from the seed, because its status is "draft" and the filter is status = "live"`
	for name, tc := range map[string]struct{ app, unrestricted, notes, ref, want string }{
		"by value":                    {"", "", draft, "@notes.title=T1", hidden},
		"by key":                      {"", "", draft, "n1", hidden},
		"no status at all":            {"", "", "      - code: n1\n        title: T1\n        status: null\n", "n1", "because it has no status and"},
		"the admin lacks the grant":   {admin, byPermission, draft, "n1", hidden},
		"no admin holds the grant":    {"", byPermission, draft, "@notes.title=T1", hidden},
		"a row the scope shows":       {"", "", "      - code: n1\n        title: T1\n        status: live\n", "n1", ""},
		"another row holds the value": {"", "", draft + "      - code: n2\n        title: T1\n        status: live\n", "@notes.title=T1", ""},
		"the admin reads every row":   {admin, "", draft, "@notes.title=T1", ""},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := validateSeedSpec(t, seedScopeSpec(tc.app, tc.unrestricted, tc.notes, tc.ref))
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Errorf("validate error = %v, want one containing %q", err, tc.want)
			}
		})
	}
}

func TestSeedScopeVerdictMatchesTheApp(t *testing.T) {
	for name, tc := range map[string]struct{ field, row, filter string }{
		"equal":                {"type: string", "; v: a", "value: a"},
		"another case":         {"type: string", "; v: A", "value: a"},
		"not equal":            {"type: string", "; v: b", "op: neq; value: a"},
		"not equal, no value":  {"type: string", "", "op: neq; value: a"},
		"no value":             {"type: bool", "", "value: \"false\""},
		"null over a default":  {"type: string; default: a", "; v: null", "value: a"},
		"default":              {"type: string; default: a", "", "value: a"},
		"read-only":            {"type: string; default: a; read_only: true", "; v: b", "value: b"},
		"blank":                {"type: string", "; v: \"\"", "op: neq; value: a"},
		"in":                   {"type: enum; values: [a, b, c]", "; v: b", "op: in; values: [a, b]"},
		"not in the list":      {"type: enum; values: [a, b, c]", "; v: c", "op: in; values: [a, b]"},
		"not_in":               {"type: enum; values: [a, b, c]", "; v: c", "op: not_in; values: [a, b]"},
		"not_in, but listed":   {"type: enum; values: [a, b, c]", "; v: b", "op: not_in; values: [a, b]"},
		"whole number":         {"type: int", "; v: 7", "value: \"7\""},
		"another whole number": {"type: int", "; v: 8", "value: \"7\""},
		"decimal":              {"type: decimal", "; v: \"1.50\"", "value: \"1.5\""},
		"float":                {"type: float", "; v: 2", "value: \"2.0\""},
		"bool":                 {"type: bool", "; v: true", "value: \"true\""},
		"another bool":         {"type: bool", "; v: false", "value: \"true\""},
		"date":                 {"type: date", "; v: \"2026-01-15\"", "value: \"2026-01-15\""},
		"another date":         {"type: date", "; v: \"2026-01-16\"", "value: \"2026-01-15\""},
		"one moment":           {"type: timestamp", "; v: \"2026-01-15T12:00:00+02:00\"", "value: \"2026-01-15T10:00:00Z\""},
		"another moment":       {"type: timestamp", "; v: \"2026-01-15T12:00:00Z\"", "value: \"2026-01-15T10:00:00Z\""},
	} {
		t.Run(name, func(t *testing.T) {
			bp, refused := validateSeedSpec(t, seedBootSpec("    read_scope:\n      filter:\n        - field: v; "+tc.filter+"\n",
				"      - name: v; "+tc.field+"\n      - name: before_id; type: relation; to: tasks\n",
				"    rows:\n      - title: One"+tc.row+"\n      - title: Two; before_id: \"@tasks.title=One\"\n"))
			if found := seedReferenceFinds(t, bp, "title", "One"); (refused == nil) != found {
				t.Errorf("validate says %v; the app finds the row: %v", refused, found)
			}
		})
	}
}

func seedTypesYAML(seedRows string) string {
	return "app:\n  name: SeedTypes\n  module: example.com/seedtypes\nentities:\n  - name: posts\n    fields:\n      - name: title\n        type: string\n        required: true\n  - name: comments\n    fields:\n      - name: body\n        type: text\n        required: true\n      - name: post_id\n        type: relation\n        to: posts\n        required: true\n      - name: author\n        type: string\n      - name: views\n        type: int\n      - name: rating\n        type: float\n      - name: price\n        type: decimal\n      - name: published\n        type: bool\nseed:\n  - entity: posts\n    rows:\n      - title: First post\n      - title: Second post\n  - entity: comments\n    rows:\n" + seedRows
}

func TestSeedRejectsNumericRelationValue(t *testing.T) {
	wantLoadErr(t, seedTypesYAML("      - body: hi\n        post_id: 1\n"), "comments", "post_id", "1", "@posts.title=", "relation")
}

func TestSeedRejectsUnsatisfiableValueTypes(t *testing.T) {
	for _, tc := range []struct{ name, rows, want string }{
		{"int into string field", "      - body: hi\n        author: 42\n", "author"},
		{"bool into string field", "      - body: hi\n        author: true\n", "author"},
		{"string into float field", "      - body: hi\n        rating: \"4.5\"\n", "rating"},
		{"bool into float field", "      - body: hi\n        rating: true\n", "rating"},
		{"int into relation field", "      - body: hi\n        post_id: 2\n", "post_id"},
		{"bool into int field", "      - body: hi\n        views: true\n", "views"},
		{"non-numeric string into int field", "      - body: hi\n        views: many\n", "views"},
		{"fractional float into int field", "      - body: hi\n        views: 1.5\n", "views"},
		{"bool into decimal field", "      - body: hi\n        price: true\n", "price"},
		{"non-boolean string into bool field", "      - body: hi\n        published: yes\n", "published"},
	} {
		t.Run(tc.name, func(t *testing.T) { wantLoadErr(t, seedTypesYAML(tc.rows), tc.want) })
	}
}

func TestSeedAcceptsSatisfiableValueTypes(t *testing.T) {
	mustLoad(t, seedTypesYAML(`      - body: ref row
        post_id: "@posts.title=First post"
        views: 10
        rating: 4.5
        price: 19.99
        published: true
      - body: coercions row
        post_id: "@posts.title=Second post"
        author: "42"
        views: 7.0
        price: "3.50"
        published: 1
`))
}

func TestSeedErrorsReportEveryField(t *testing.T) {
	err := wantLoadErr(t, seedTypesYAML("      - body: hi\n        author: 42\n        rating: true\n      - body: also hi\n        published: maybe\n"), "author", "rating", "published")
	got := err.Error()
	if i, j := strings.Index(got, "author"), strings.Index(got, "rating"); i > j || j < 0 || i < 0 {
		t.Errorf("findings not in sorted field order:\n%s", got)
	}
}

func seedBp(fields []framework.FieldDeclaration, seeds ...AppSpecSeedEntity) AppSpec {
	return AppSpec{
		App:      AppSpecApp{Name: "SeedApp", Module: "example.com/seedapp", DBDriver: "sqlite", DBURL: "file:seed.db"},
		Entities: []framework.EntityDeclaration{{Name: "posts", Fields: fields}},
		Seed:     seeds,
	}
}

func TestSeedRefusesDuplicateEntityBlocks(t *testing.T) {
	bp := seedBp([]framework.FieldDeclaration{{Name: "title", Type: "string", Required: true}},
		AppSpecSeedEntity{Entity: "posts", Rows: []map[string]any{{"title": "first"}}},
		AppSpecSeedEntity{Entity: "posts", Rows: []map[string]any{{"title": "silently dropped"}}},
	)
	wantValidateErr(t, bp, "posts")
	bp.Entities = append(bp.Entities, framework.EntityDeclaration{Name: "other", Fields: []framework.FieldDeclaration{{Name: "label", Type: "string", Required: true}}})
	bp.Seed[1] = AppSpecSeedEntity{Entity: "other", Rows: []map[string]any{{"label": "x"}}}
	if err := ValidateAppSpec(bp); err != nil {
		t.Fatalf("distinct-entity seed blocks must validate: %v", err)
	}
	dir := writeSpecDir(t, map[string]string{
		"a.yml": "app:\n  name: M\n  module: example.com/m\n  db:\n    driver: sqlite\n    url: file:m.db\nentities:\n  - name: posts\n    fields:\n      - name: title\n        type: string\n        required: true\nseed:\n  - entity: posts\n    rows:\n      - title: from file a\n",
		"b.yml": "seed:\n  - entity: posts\n    rows:\n      - title: from file b\n",
	})
	if merged, err := LoadAppSpec(dir); err == nil {
		t.Fatalf("directory merge accepted duplicate seed blocks: %+v", merged.Seed)
	}
}

func TestSeedRowUnknownColumnRefused(t *testing.T) {
	bp := seedBp([]framework.FieldDeclaration{{Name: "title", Type: "string"}}, AppSpecSeedEntity{Entity: "posts", Rows: []map[string]any{{"titel": "Typo"}}})
	wantValidateErr(t, bp, "titel")
	bp.Seed[0].Rows = []map[string]any{{"title": "ok"}}
	if err := ValidateAppSpec(bp); err != nil {
		t.Fatalf("declared-column row must validate: %v", err)
	}
}

func TestSeedCountFitsBoundsAndUniqueColumns(t *testing.T) {
	bp, err := validateSeedSpec(t, seedBootSpec("", `      - name: points; type: int; min: 100; max: 500
      - name: below; type: int; max: -3
      - name: rank; type: int; unique: true
      - name: slot; type: int; required: true; unique: true; min: 1; max: 60
      - name: code; type: string; required: true; unique: true; max: 3
      - name: about; type: text; min: 40
      - name: ratio; type: float; max: 1
      - name: price; type: decimal; min: 2000; max: 2000.05
      - name: sku; type: string; pattern: "^[A-Z]{3}$"
      - name: flag; type: bool; unique: true
      - name: ref; type: uuid; required: true; unique: true
`, "    count: 60\n"))
	if err != nil {
		t.Fatalf("validate refused valid seed count: %v", err)
	}
	fields, err := AppSpecEntityFields(bp.Entities[0])
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]map[any]int{"rank": {}, "slot": {}, "code": {}, "ref": {}, "flag": {}}
	for i, row := range AppSpecGenerateSeedRows(bp.Entities[0], 60, nil) {
		row["price"] = AppSpecDecimalLiteral(row["price"])
		if res := schema.ValidateAll(schema.Schema{Fields: fields}, row); !res.Valid {
			t.Fatalf("row %d %v invalid: %v", i+1, row, res.Errors)
		}
		for col, rows := range seen {
			if v, ok := row[col]; ok {
				rows[v]++
			}
		}
	}
	for col, want := range map[string]int{"rank": 60, "slot": 60, "code": 60, "ref": 60, "flag": 2} {
		if len(seen[col]) != want {
			t.Errorf("unique column %s holds %d values, want %d", col, len(seen[col]), want)
		}
	}
	if seen["flag"][true] != 1 || seen["flag"][false] != 1 {
		t.Errorf("optional unique flag repeats: %v", seen["flag"])
	}
}

func TestSeedCountKeepsValuesThatFit(t *testing.T) {
	bp, err := validateSeedSpec(t, seedBootSpec("", "      - name: points; type: int; min: 0; max: 500\n      - name: price; type: decimal; min: 1\n", "    count: 5\n"))
	if err != nil {
		t.Fatal(err)
	}
	for r, row := range AppSpecGenerateSeedRows(bp.Entities[0], 5, nil) {
		num := string(rune('0' + r))
		if want := 10 + int(appSpecSeedHash("taskspoints"+num)%90); row["points"] != want {
			t.Errorf("row %d points = %v, want %d", r+1, row["points"], want)
		}
		if want := math.Round((5+float64(appSpecSeedHash("tasksprice"+num)%9950)/10)*100) / 100; row["price"] != want {
			t.Errorf("row %d price = %v, want %v", r+1, row["price"], want)
		}
	}
}

func TestSeedRefusesWhatTheFirstStartRefuses(t *testing.T) {
	const one = "    rows:\n      - title: One\n"
	for _, tc := range []struct{ name, entity, fields, seed, want string }{
		{"count, required date", "", "      - name: due; type: date; required: true\n", "    count: 4\n", `no value for the required field "due"`},
		{"count, required timestamp", "", "      - name: at; type: timestamp; required: true\n", "    count: 4\n", `no value for the required field "at"`},
		{"count, required json", "", "      - name: specs; type: json; required: true\n", "    count: 4\n", `no value for the required field "specs"`},
		{"count, required pattern", "", "      - name: sku; type: string; required: true; pattern: \"^[A-Z]{3}$\"\n", "    count: 4\n", `the required field "sku"`},
		{"count, no room for a unique int", "", "      - name: slot; type: int; required: true; unique: true; min: 1; max: 3\n", "    count: 4\n", `no unused value left for "slot" on row 4`},
		{"count, unique index", "    indices:\n      - columns: [kind]; unique: true\n", "      - name: kind; type: enum; values: [a, b]; required: true\n", "    count: 3\n", `no unused value left for "kind"`},
		{"count, unique value a written row holds", "", "      - name: slot; type: int; required: true; unique: true; min: 1; max: 1\n", "    count: 1\n    rows:\n      - title: One; slot: 1\n", `it repeats row 1`},
		{"required field left out", "", "", "    rows:\n      - title: One\n      - id: 00000000-0000-4000-8000-000000000001\n", `seed row 2 for entity "tasks" stores no value in the required field "title"`},
		{"null over a default", "", "      - name: level; type: string; required: true; default: low\n", "    rows:\n      - title: One; level: null\n", `required field "level"`},
		{"required read-only field", "", "      - name: code; type: string; required: true; read_only: true\n", "    rows:\n      - title: One; code: a\n", "give it a default"},
		{"key left out", "    primary_key: [code]\n", "      - name: code; type: string\n", one, `required field "code"`},
		{"unique value twice", "", "      - name: code; type: string; unique: true\n", "    rows:\n      - title: One; code: a\n      - title: Two; code: a\n", `rows 1 and 2 for entity "tasks" hold the same "code"`},
		{"unique default of a read-only field", "", "      - name: code; type: string; unique: true; read_only: true; default: x\n", "    rows:\n      - title: One; code: a\n      - title: Two; code: b\n", `hold the same "code"`},
		{"unique state left out twice", "    states:\n      field: step\n      initial: [open]\n", "      - name: step; type: enum; values: [open, done]; unique: true\n", "    rows:\n      - title: One\n      - title: Two\n", `hold the same "step"`},
		{"key twice", "    primary_key: [code]\n", "      - name: code; type: int\n", "    rows:\n      - title: One; code: 1\n      - title: Two; code: 1\n", `hold the same "code"`},
		{"date in words", "", "      - name: due; type: date\n", "    rows:\n      - title: One; due: tomorrow\n", "valid date"},
		{"date and time in a date", "", "      - name: due; type: date\n", "    rows:\n      - title: One; due: \"2026-01-15T12:00:00Z\"\n", "valid date"},
		{"day in a timestamp", "", "      - name: at; type: timestamp\n", "    rows:\n      - title: One; at: \"2026-01-15\"\n", "RFC 3339"},
		{"json that is not JSON", "", "      - name: specs; type: json\n", "    rows:\n      - title: One; specs: hello\n", "valid JSON"},
		{"decimal digits", "", "      - name: price; type: decimal\n", "    rows:\n      - title: One; price: \"1.23456\"\n", "4 digits"},
		{"decimal over max", "", "      - name: price; type: decimal; max: 10\n", "    rows:\n      - title: One; price: 11\n", "at most 10"},
		{"image by storage key", "", "      - name: pic; type: image\n", "    rows:\n      - title: One; pic: a.png\n", "Use an http or https URL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := validateSeedSpec(t, seedBootSpec(tc.entity, tc.fields, tc.seed))
			assertErrContains(t, err, tc.name, tc.want)
		})
	}
}

func TestSeedAcceptsWhatTheFirstStartAccepts(t *testing.T) {
	const one = "    rows:\n      - title: One\n"
	hook := "hooks:\n  - id: fill-task; entity: tasks; when: before_create; handler: fillTaskHook\n"
	const states, status = "    states:\n      field: status\n      initial: [open]\n", "      - name: status; type: enum; values: [open, done]; required: true"
	for _, tc := range []struct{ name, entity, fields, seed string }{
		{"state that starts at initial", states, status + "\n", one},
		{"read-only state with count", states, status + "; read_only: true\n", "    count: 3\n"},
		{"hidden state with count", states, status + "; hidden: true\n", "    count: 3\n"},
		{"default", "", "      - name: level; type: string; required: true; default: low\n", one},
		{"read-only default", "", "      - name: level; type: string; required: true; read_only: true; default: low\n", one},
		{"auto_generate", "", "      - name: code; type: uuid; required: true; auto_generate: uuid\n", one},
		{"lone integer key", "    primary_key: [code]\n", "      - name: code; type: int\n", one},
		{"hook fills the field", "", "      - name: due; type: date; required: true\n", "    count: 3\n    rows:\n      - title: One\n" + hook},
		{"optional date with count", "", "      - name: due; type: date\n", "    count: 3\n"},
		{"blank unique values", "", "      - name: due; type: date; unique: true\n      - name: code; type: string; unique: true\n", "    rows:\n      - title: One; due: \"\"\n      - title: Two; due: \"\"\n"},
		{"unique value the app skips", "", "      - name: code; type: string; unique: true; hidden: true\n      - name: slug; type: string; unique: true; read_only: true\n", "    rows:\n      - title: One; code: a; slug: a\n      - title: Two; code: a; slug: a\n"},
		{"midnight as a date", "", "      - name: due; type: date\n", "    rows:\n      - title: One; due: \"2026-01-15T00:00:00Z\"\n"},
		{"timestamp without a zone", "", "      - name: at; type: timestamp\n", "    rows:\n      - title: One; at: \"2026-01-15T10:00\"\n      - title: Two; at: \"2026-01-15T10:00:05\"\n"},
		{"json and image", "", "      - name: specs; type: json\n      - name: pic; type: image; required: true\n", "    rows:\n      - title: One; specs: '{\"a\": 1}'; pic: \"https://example.com/a.png\"\n      - title: Two; specs: [1, 2]; pic: \"http://example.com/a.png\"\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := validateSeedSpec(t, seedBootSpec(tc.entity, tc.fields, tc.seed)); err != nil {
				t.Fatalf("validate refused valid seed: %v", err)
			}
		})
	}
}

func TestSeedOfOwnedRowsNeedsAnAdmin(t *testing.T) {
	const auth, email, password = "  auth:\n    enabled: true\n", "    seed_email: a@example.com\n", "    seed_password: seed-pw-123\n" // not-a-secret: test fixture
	for _, tc := range []struct {
		name, app string
		missing   []string
	}{
		{"auth off", "", []string{"app.auth.enabled", "app.admin.seed_email", "app.admin.seed_password"}},
		{"auth off, admin set", "  admin:\n" + email + password, []string{"app.auth.enabled"}},
		{"no admin", auth, []string{"app.admin.seed_email", "app.admin.seed_password"}},
		{"admin without a password", auth + "  admin:\n    enabled: true\n" + email, []string{"app.admin.seed_password"}},
		{"admin", auth + "  admin:\n" + email + password, nil},
	} {
		checkOwnedSeedAdminCase(t, tc.name, tc.app, tc.missing)
	}
	fragment := strings.TrimPrefix(seedBootSpec("    owner_field: owner_id\n", "", "    count: 2\n"), "app:\n  name: Demo\n  module: example.com/demo\n")
	if _, err := validateSeedSpec(t, fragment); err != nil {
		t.Errorf("validate judged fragment by absent app settings: %v", err)
	}
}

func checkOwnedSeedAdminCase(t *testing.T, name, appYAML string, missing []string) {
	t.Helper()
	for _, seed := range []string{"    rows:\n      - title: One\n", "    count: 2\n", ""} {
		spec := strings.Replace(seedBootSpec("    owner_field: owner_id\n", "", seed), "entities:\n", appYAML+"entities:\n", 1)
		_, err := validateSeedSpec(t, spec)
		if len(missing) == 0 {
			if err != nil {
				t.Errorf("%s: validate refused valid owned seed: %v", name, err)
			}
			continue
		}
		assertErrContains(t, err, name, `seed for entity "tasks"`, "Set "+strings.Join(missing, ", ")+",")
	}
}

func TestSeedVerdictMatchesTheFirstStart(t *testing.T) {
	for _, engine := range []struct {
		driver string
		open   func(*testing.T) *sql.DB
	}{
		{"sqlite", func(t *testing.T) *sql.DB { return sqltest.OpenMemory(t) }},
		{"postgres", pgtest.DB},
	} {
		t.Run(engine.driver, func(t *testing.T) { checkSeedFirstStartMatrix(t, engine.driver, engine.open) })
	}
}

func checkSeedFirstStartMatrix(t *testing.T, driver string, open func(*testing.T) *sql.DB) {
	t.Helper()
	for _, tc := range []struct{ name, field, first, second string }{
		{"text under min", "type: int; min: 10", `"5"`, "12"},
		{"text over max", "type: int; max: 10", `"7"`, `"11"`},
		{"text inside the bounds", "type: int; min: 10; max: 20", `"10"`, `"20"`},
		{"dots in an image address", "type: image", "https://example.com/a.png", "https://example.com/../b.png"},
		{"dots in a file name", "type: file", "https://example.com/a.png", "https://example.com/a..b.png"},
		{"backslash in an image address", "type: image", "https://example.com/a.png", `'https://example.com/a\b.png'`},
		{"plain image addresses", "type: image; unique: true", "https://example.com/a.png", "HTTPS://example.com/b.png"},
		{"decimal with a zero", "type: decimal; unique: true", "1", `"1.0"`},
		{"decimal with an exponent", "type: decimal; unique: true", `"1e1"`, `"+10.00"`},
		{"decimals apart", "type: decimal; unique: true", `"1.0"`, `"1.01"`},
		{"decimal of many digits", "type: decimal", "1", `"1234567890123.4567"`},
		{"float and whole number", "type: float; unique: true", "1000000", "1000000.0"},
		{"floats apart", "type: float; unique: true", "1", "1.5"},
		{"whole numbers a float would merge", "type: int; unique: true", "9007199254740993", `"9007199254740992"`},
		{"bool as a number", "type: bool; unique: true", "true", "1"},
		{"bool as text", "type: bool; unique: true", "false", `"False"`},
		{"bools apart", "type: bool; unique: true", "true", "false"},
		{"midnight and a date", "type: date; unique: true", `"2026-01-15"`, `"2026-01-15T00:00:00Z"`},
		{"dates apart", "type: date; unique: true", `"2026-01-15"`, `"2026-01-16"`},
		{"one moment in two zones", "type: timestamp; unique: true", `"2026-01-15T10:00"`, `"2026-01-15T12:00:00+02:00"`},
		{"moments apart", "type: timestamp; unique: true", `"2026-01-15T10:00"`, `"2026-01-15T10:00:01Z"`},
		{"text in two cases", "type: string; unique: true", "a", "A"},
		{"text that reads as numbers", "type: string; unique: true", `"1"`, `"1.0"`},
		{"empty value of a required enum", `type: enum; values: ["", loud]; required: true`, `""`, "loud"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := strings.Replace(seedBootSpec("", "      - name: v; "+tc.field+"\n",
				"    rows:\n      - title: One; v: "+tc.first+"\n      - title: Two; v: "+tc.second+"\n"),
				"entities:\n", "  db:\n    driver: "+driver+"\n    url: demo.db\nentities:\n", 1)
			bp, refused := validateSeedSpec(t, spec)
			if started := seedFirstStart(t, open(t), bp); (refused == nil) != (started == nil) {
				t.Errorf("validate says %v, first start says %v", refused, started)
			}
		})
	}
}

func seedFirstStart(t *testing.T, db *sql.DB, bp AppSpec) error {
	t.Helper()
	cfg, err := bp.Entities[0].Config()
	if err != nil {
		t.Fatal(err)
	}
	a := framework.NewApp(framework.WithDB(db), framework.WithoutDefaultMiddleware())
	a.Entity(bp.Entities[0].Name, cfg)
	if err := framework.AutoMigrate(db, a.Registry); err != nil {
		t.Fatal(err)
	}
	ch, err := a.CrudHandler(bp.Entities[0].Name)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range bp.Seed[0].Rows {
		if bp.Entities[0].Fields[1].Type == "decimal" {
			row["v"] = AppSpecDecimalLiteral(row["v"])
		}
		if _, err := ch.CreateOne(context.Background(), row); err != nil {
			return err
		}
	}
	return nil
}

func writeTempSpec(t *testing.T, yml string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "gofastr.yml")
	if err := os.WriteFile(path, []byte(yml), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func writeSpecDir(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func mustDecode(t *testing.T, yml string) AppSpec {
	t.Helper()
	bp, err := DecodeAppSpecFile(writeTempSpec(t, yml))
	if err != nil {
		t.Fatalf("DecodeAppSpecFile failed: %v\n%s", err, yml)
	}
	return bp
}

func mustLoad(t *testing.T, yml string) AppSpec {
	t.Helper()
	bp, err := LoadAppSpec(writeTempSpec(t, yml))
	if err != nil {
		t.Fatalf("LoadAppSpec failed: %v\n%s", err, yml)
	}
	return bp
}

func assertErrContains(t *testing.T, err error, context string, substrs ...string) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s: expected error containing %v, got nil", context, substrs)
	}
	msg := err.Error()
	for _, sub := range substrs {
		if !strings.Contains(msg, sub) {
			t.Fatalf("%s: error %q missing %q", context, msg, sub)
		}
	}
}

func wantDecodeErr(t *testing.T, yml string, substrs ...string) error {
	t.Helper()
	_, err := DecodeAppSpecFile(writeTempSpec(t, yml))
	assertErrContains(t, err, "DecodeAppSpecFile", substrs...)
	return err
}

func wantLoadErr(t *testing.T, yml string, substrs ...string) error {
	t.Helper()
	_, err := LoadAppSpec(writeTempSpec(t, yml))
	assertErrContains(t, err, "LoadAppSpec", substrs...)
	return err
}

func wantValidateErr(t *testing.T, bp AppSpec, substrs ...string) error {
	t.Helper()
	err := ValidateAppSpec(bp)
	assertErrContains(t, err, "ValidateAppSpec", substrs...)
	return err
}

func assertContains(t *testing.T, haystack, needle string) {
	t.Helper()
	if !strings.Contains(haystack, needle) {
		t.Fatalf("missing %q in:\n%s", needle, haystack)
	}
}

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
	if got := interleaveEnumValues([]string{"a", "b"}, []int{math.MinInt, 1}, 3); !slices.Equal(got, []string{"b"}) {
		t.Fatalf("a share that overflowed still seeded rows: %v", got)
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
