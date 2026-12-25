package appspec

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/packages"
	"github.com/DonaldMurillo/gofastr/framework"
)

func TestAppSpecOwnerField(t *testing.T) {
	bp := mustLoad(t, "app:\n  name: D\n  module: ex.com/d\nentities:\n  - name: note\n    owner_field: user_id\n    fields:\n      - name: body\n        type: string\n")
	if len(bp.Entities) != 1 || bp.Entities[0].Scope.OwnerField != "user_id" {
		t.Fatalf("owner_field dropped: %#v", bp.Entities)
	}
}

func TestFlatProtectiveBoolErrorsFromLoad(t *testing.T) {
	for _, key := range []string{"multi_tenant", "soft_delete"} {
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
