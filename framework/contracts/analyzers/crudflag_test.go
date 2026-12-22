package analyzers_test

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/contracts"
	"github.com/DonaldMurillo/gofastr/framework/contracts/analyzers"
)

// usersEntity declares an entity whose email makes it PII, with before ahead
// of the declaration in the same function.
func usersEntity(before, exposure string) string {
	return entityImports + `
func declare(app *framework.App) {
	` + before + `
	app.Entity("users", entity.EntityConfig{
		Fields:   []schema.Field{{Name: "email", Type: schema.String}},
		Exposure: ` + exposure + `,
	})
}
`
}

const crudFlag = "&entity.ExposureConfig{CRUD: &flag}"

func crudOf(t *testing.T, files map[string]string) string {
	t.Helper()
	files["go.mod"] = "module example.com/app\n\ngo 1.26\n"
	dir := t.TempDir()
	seedFixture(t, dir, files)
	pass, err := contracts.NewPass(dir, contracts.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	es := analyzers.Entities(pass)
	if len(es) != 1 {
		t.Fatalf("entities = %+v, want one", es)
	}
	switch e := es[0]; {
	case e.CRUDDisabled && e.CRUDUnread:
		return "off and unread"
	case e.CRUDDisabled:
		return "off"
	case e.CRUDUnread:
		return "unread"
	}
	return "on"
}

func TestCRUDFlagInALocalVariable(t *testing.T) {
	for _, tc := range []struct{ name, before, want string }{
		{"documented off", "flag := false", "off"},
		{"documented on", "flag := true", "on"},
		{"var", "var flag = false", "off"},
		{"var with a type", "var flag bool = false", "off"},
		{"zero value", "var flag bool", "off"},
		{"one of several", "on, flag := true, false\n\t_ = on", "off"},
		{"set twice to the same value", "flag := false\n\tflag = false", "off"},
		{"shared with another option", "flag := false\n\tapp.Entity(name(), entity.EntityConfig{Timestamps: &flag})", "off"},
		{"changed later", "flag := false\n\tif dev() {\n\t\tflag = true\n\t}", "unread"},
		{"changed in a closure", "flag := false\n\tfunc() { flag = true }()", "unread"},
		{"computed", "flag := dev()", "unread"},
		{"computed later", "flag := false\n\tflag = dev()", "unread"},
		{"from two results", "flag, err := load()\n\t_ = err", "unread"},
		{"written through its address", "flag := false\n\tboolVar(&flag, \"crud\")", "unread"},
		{"written through another struct", "flag := false\n\tholder := struct{ Value *bool }{Value: &flag}\n\t*holder.Value = true", "unread"},
		{"written through a map", "flag := false\n\tflags := map[string]*bool{\"crud\": &flag}\n\t*flags[\"crud\"] = true", "unread"},
		{"written through a local config type", "type ExposureConfig struct{ CRUD *bool }\n\tflag := false\n\tholder := ExposureConfig{CRUD: &flag}\n\t*holder.CRUD = true", "unread"},
		{"written through a kept config", "flag := false\n\tshared := entity.ExposureConfig{CRUD: &flag}\n\t*shared.CRUD = true", "unread"},
		{"written through a nested kept config", "flag := false\n\tcfg := entity.EntityConfig{Exposure: &entity.ExposureConfig{CRUD: &flag}}\n\t*cfg.Exposure.CRUD = true", "unread"},
		{"config passed to a function", "flag := false\n\tturnOn(entity.ExposureConfig{CRUD: &flag})", "unread"},
		{"written through a kept Timestamps", "flag := false\n\tcfg := entity.EntityConfig{Timestamps: &flag}\n\t*cfg.Timestamps = true", "unread"},
		{"another package's config type", "flag := false\n\treg.Entity(name(), other.EntityConfig{CRUD: &flag})", "unread"},
		{"written inside a registration", "flag := false\n\tapp.Entity(name(), entity.EntityConfig{Fields: fields(func() { flag = true })})", "unread"},
		{"address passed inside a registration", "flag := false\n\tapp.Entity(name(), entity.EntityConfig{Fields: fields(&flag)})", "unread"},
		{"written in a registration's name", "flag := false\n\tapp.Entity(name(&flag), entity.EntityConfig{})", "unread"},
		{"written in a registration's receiver", "flag := false\n\tappFor(&flag).Entity(name(), entity.EntityConfig{})", "unread"},
		{"set from two results", "flag := false\n\tflag, err = load()", "unread"},
		{"zero value of another type", "var flag toggle", "unread"},
		{"address kept", "flag := false\n\tp := &flag\n\t*p = true", "unread"},
		{"range variable", "flag := false\n\tfor _, flag = range flags() {\n\t}", "unread"},
		{"declared nowhere", "", "unread"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := crudOf(t, map[string]string{"e.go": usersEntity(tc.before, crudFlag)}); got != tc.want {
				t.Errorf("CRUD read as %s, want %s", got, tc.want)
			}
		})
	}
}

func TestCRUDFlagInAPackageVariable(t *testing.T) {
	for _, tc := range []struct{ name, other, want string }{
		{"off", "var flag = false", "off"},
		{"on", "var flag = true", "on"},
		{"in a group", "var (\n\tname = \"x\"\n\tflag = false\n)", "off"},
		{"written by another function", "var flag = false\n\nfunc init() { flag = dev() }", "unread"},
		{"bound to a command-line flag", "var flag = false\n\nfunc init() { boolVar(&flag, \"crud\") }", "unread"},
		{"another function's local", "func other() { flag := false; _ = flag }", "unread"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := crudOf(t, map[string]string{"e.go": usersEntity("", crudFlag), "flags.go": "package main\n\n" + tc.other + "\n"})
			if got != tc.want {
				t.Errorf("CRUD read as %s, want %s", got, tc.want)
			}
		})
	}
	exported := strings.ReplaceAll(usersEntity("", crudFlag), "&flag", "&Flag")
	if got := crudOf(t, map[string]string{"e.go": exported, "flags.go": "package main\n\nvar Flag = false\n"}); got != "unread" {
		t.Errorf("exported variable read as %s: another package can set it", got)
	}
	param := strings.Replace(usersEntity("", crudFlag), "(app *framework.App)", "(app *framework.App, flag bool)", 1)
	if got := crudOf(t, map[string]string{"e.go": param, "flags.go": "package main\n\nvar flag = false\n"}); got != "unread" {
		t.Errorf("parameter read as %s: it hides the package variable", got)
	}
	local := crudOf(t, map[string]string{"e.go": usersEntity("flag := true", crudFlag), "flags.go": "package main\n\nvar flag = false\n"})
	if local == "off" {
		t.Error("a local true was read as the package's false")
	}
	inTest := crudOf(t, map[string]string{
		"e.go": usersEntity("", crudFlag), "flags.go": "package main\n\nvar flag = false\n",
		"flags_test.go": "package main\n\nfunc init() { flag = true }\n",
	})
	if inTest != "off" {
		t.Errorf("a write in a test file read as %s: it does not run in the app", inTest)
	}
	inPackage := crudOf(t, map[string]string{"sub/flags.go": "package sub\n\nvar flag = false\n", "e.go": usersEntity("", crudFlag)})
	if inPackage != "unread" {
		t.Errorf("another package's variable read as %s", inPackage)
	}
}

func TestCRUDFlagReachesTheRules(t *testing.T) {
	off := fixture(t, map[string]string{"e.go": usersEntity("flag := false", crudFlag)})
	assertNot(t, off, contracts.RuleUnscopedPII, "CRUD is off, so nothing serves the email")
	assertNot(t, off, contracts.RuleCrudWithoutAuth, "CRUD is off, so there is no route to sign in for")
	mcp := fixture(t, map[string]string{"e.go": usersEntity("flag := false", "&entity.ExposureConfig{CRUD: &flag, MCP: true}")})
	assertHas(t, mcp, contracts.RuleMCPWithoutCRUD)

	on := fixture(t, map[string]string{"e.go": usersEntity("flag := true", crudFlag)})
	assertHas(t, on, contracts.RuleCrudWithoutAuth)
	if d := assertHas(t, on, contracts.RuleUnscopedPII); strings.Contains(d.Message, "may expose") {
		t.Errorf("a settled value is reported as a doubt: %s", d.Message)
	}
}

func TestUnreadCRUDKeepsThePrivacyFinding(t *testing.T) {
	for _, exposure := range []string{crudFlag, "headless()"} {
		ds := fixture(t, map[string]string{"e.go": usersEntity("flag := dev()\n\t_ = flag", exposure)})
		if d := assertHas(t, ds, contracts.RuleUnscopedPII); !strings.Contains(d.Message, "may expose email") || !strings.Contains(d.Message, "cannot read") {
			t.Errorf("message does not say what verify could not read: %s", d.Message)
		}
		assertNot(t, ds, contracts.RuleCrudWithoutAuth, "it says the routes are mounted, which source does not settle")
		assertNot(t, ds, contracts.RuleMCPWithoutCRUD, "CRUD is not known to be off")
	}
}
