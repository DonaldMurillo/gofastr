package packcmd

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appgen"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/core/dotenv"
	coreyaml "github.com/DonaldMurillo/gofastr/core/yaml"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/internal/dsnredact"
	"github.com/DonaldMurillo/gofastr/internal/fileperm/filepermtest"
	"github.com/DonaldMurillo/gofastr/kiln/freeze"
	"github.com/DonaldMurillo/gofastr/kiln/world"
)

func secretFixtureBP(name, mod, db string) appspec.AppSpec {
	bp := entityPackApp(name, framework.EntityDeclaration{Name: "notes", Fields: []framework.FieldDeclaration{{Name: "title", Type: "string"}}})
	bp.App.Module, bp.App.DBDriver, bp.App.DBURL = mod, "postgres", db
	bp.App.Auth = appspec.AppSpecAuth{Enabled: true, JWTSecret: "shhh"}
	return bp
}

func TestPackOutOwnerOnlyOnOverwrite(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix permission bits")
	}
	dir := materializeAppSpec(t, secretFixtureBP("Packperm", "example.com/packperm", "postgres://user:pw@db:5432/packperm"))
	_, err := os.Stat(filepath.Join(dir, ".env"))
	mustNoErr(t, err, "generated app has no .env")
	out := filepath.Join(t.TempDir(), "out.yml")
	mustNoErr(t, os.WriteFile(out, []byte("stale\n"), 0o644))
	mustNoErr(t, os.Chmod(out, 0o644))
	if code := expectExit(t, func() { RunPack([]string{dir, "-o", out}) }); code != -1 && code != 0 {
		t.Fatalf("runPack exited %d", code)
	}
	assertContains(t, mustReadFile(t, out), "postgres://user:pw@db:5432/packperm")
	info, err := os.Stat(out)
	mustNoErr(t, err)
	if got := info.Mode().Perm(); got&0o077 != 0 {
		t.Errorf("SECURITY: pack -o output is %04o — secret-bearing yml readable beyond owner", got)
	}
}

func TestPackDetectsKeywordDSNSecret(t *testing.T) {
	for _, tc := range []struct {
		name, dsn, jwt, seed string
		want                 bool
	}{
		{name: "keyword/value DSN with password", dsn: "host=db user=app password=hunter2 dbname=app", want: true},
		{name: "URL DSN with password", dsn: "postgres://user:pw@db:5432/app", want: true},
		{name: "sqlite file DSN", dsn: "file:app.db", want: false},
		{name: "unparseable URL DSN with userinfo", dsn: "postgres://user:pw%zz@db:5432/app", want: true},
		{name: "JWT secret only", jwt: "s3cr3t", want: true},
		{name: "seed password only", seed: "hunter2", want: true},
		{name: "nothing secret", want: false},
	} {
		bp := appspec.AppSpec{App: appspec.AppSpecApp{DBURL: tc.dsn, Auth: appspec.AppSpecAuth{JWTSecret: tc.jwt}, Admin: appspec.AppSpecAdmin{SeedPassword: tc.seed}}}
		got := secretsInAppSpec(bp)
		if got != tc.want {
			t.Errorf("%s: secretsInAppSpec = %v, want %v", tc.name, got, tc.want)
		}
		if dsnredact.HasSecret(tc.dsn) && !got {
			t.Errorf("%s: dsnredact.HasSecret(%q) = true but secretsInAppSpec = false", tc.name, tc.dsn)
		}
	}
}

func TestPackOutputReplacesWhole(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gofastr.yml")
	mustNoErr(t, os.WriteFile(path, []byte("old"), 0o644))
	filepermtest.AssertReplacesWhole(t, path, func() error { return writeSecretFile(path, "new") })
	if got := mustReadFile(t, path); got != "new" {
		t.Fatalf("gofastr.yml = %q, want new", got)
	}
}

func TestPackStdoutIsOnlyYAML(t *testing.T) {
	bp := secretFixtureBP("Packout", "example.com/packout", "postgres://user:pw@db:5432/packout")
	dir := materializeAppSpec(t, bp)
	_, err := os.Stat(filepath.Join(dir, ".env"))
	mustNoErr(t, err, "generated app has no .env")
	if !secretsInAppSpec(bp) {
		t.Fatal("fixture app spec carries no secrets")
	}
	var out string
	if code := expectExit(t, func() { out = clitest.CovT_capStdout(t, func() { RunPack([]string{dir}) }) }); code != -1 && code != 0 {
		t.Fatalf("runPack exited %d", code)
	}
	assertNotContains(t, out, "⚠", "pack: output contains secrets")
	mustLoadSpecYAML(t, out)
}

func TestPackRefusesBadOutFlag(t *testing.T) {
	dir := materializeAppSpec(t, entityPackApp("Packflag", framework.EntityDeclaration{Name: "notes", Fields: []framework.FieldDeclaration{{Name: "title", Type: "string"}}}))
	for _, args := range [][]string{{dir, "-o"}, {dir, "--out"}, {"--output", "x.yml", dir}} {
		var out string
		code := expectExit(t, func() { out = clitest.CovT_capStdout(t, func() { RunPack(args) }) })
		if code != 2 || strings.Contains(out, "entities:") {
			t.Errorf("pack %q exited %d with stdout:\n%s", args, code, out)
		}
	}
}

func TestPackRefusesFlagAsOutput(t *testing.T) {
	dir := materializeAppSpec(t, packCheckFixture())
	mustWriteFile(t, filepath.Join(dir, ".env"), "JWT_SECRET=never-write-this-secret\n")
	t.Chdir(t.TempDir())
	for _, flag := range []string{"-o", "--out"} {
		for _, val := range []struct{ name, arg string }{{"flag", "--help"}, {"empty", ""}} {
			t.Run(flag+"/"+val.name, func(t *testing.T) { checkRefusesFlagOutput(t, dir, flag, val.arg) })
		}
	}
}

func checkRefusesFlagOutput(t *testing.T, dir, flag, arg string) {
	t.Helper()
	var output string
	if code := expectExit(t, func() {
		output = clitest.CovT_capStdout(t, func() { RunPack([]string{dir, flag, arg}) })
	}); code != 2 {
		t.Errorf("%s %q exited %d, want usage error 2", flag, arg, code)
	}
	if data, err := os.ReadFile("--help"); !os.IsNotExist(err) {
		t.Errorf("flag became an output file containing secret=%t: %v", strings.Contains(string(data), "never-write-this-secret"), err)
	}
	assertNotContains(t, output, "never-write-this-secret")
}

func TestPackAcceptsJoinedOutFlag(t *testing.T) {
	for _, flag := range []string{"--out=x.yml", "-o=x.yml"} {
		opts, err := parsePackArgs([]string{".", flag})
		if err != nil || opts.out != "x.yml" {
			t.Errorf("parsePackArgs(%q) = %+v, %v; want out=x.yml", flag, opts, err)
		}
	}
	for _, flag := range []string{"--out=", "-o="} {
		if _, err := parsePackArgs([]string{flag}); err == nil {
			t.Errorf("parsePackArgs(%q) accepted an empty file name", flag)
		}
	}
}

var packHostileStrings = []string{
	"x\x1b]52;c;cHduZWQ=\x07y",
	"x\x1bcy",
	"x\u009d52;c;cHduZWQ=\ay",
	"x\u009b31my",
	"x\u202ey",
	"x\u200by",
	"x\x7fy",
	"x\x00y",
	"x\ry",
}

func TestPackOutputCarriesNoTerminalControls(t *testing.T) {
	for _, v := range packHostileStrings {
		t.Run(fmt.Sprintf("value %q", v), func(t *testing.T) { checkPackValueRoundTrip(t, v) })
	}
	t.Run("block list item", func(t *testing.T) {
		var sb strings.Builder
		if err := writeYAMLListItem(&sb, packHostileStrings[0], 0, nil, "x"); err != nil {
			t.Fatal(err)
		}
		assertNoTerminalControls(t, sb.String())
	})
	t.Run("check notes", checkPackNotesCarryNoTerminalControls)
	t.Run("map key", func(t *testing.T) {
		for _, k := range packHostileStrings {
			if _, err := encodeKeyValue(k, "v"); err == nil {
				t.Errorf("SECURITY: [pack-terminal-controls] key %q was emitted raw", k)
			}
		}
	})
}

func assertNoTerminalControls(t *testing.T, out string) {
	t.Helper()
	for _, r := range out {
		if r != '\n' && !unicode.IsPrint(r) {
			t.Fatalf("SECURITY: [pack-terminal-controls] pack output carries raw rune %U:\n%q", r, out)
		}
	}
}

func checkPackValueRoundTrip(t *testing.T, v string) {
	out := mustEncodeSpec(t, appspec.AppSpec{
		App:  appspec.AppSpecApp{Name: v, Module: "example.com/probe"},
		Seed: []appspec.AppSpecSeedEntity{{Entity: "notes", Rows: []map[string]any{{"cell": v, "tags": []any{"ok", v}}}}},
	})
	assertNoTerminalControls(t, out)
	node, err := coreyaml.Parse(out)
	if err != nil {
		t.Fatalf("emitted file does not parse: %v\n%s", err, out)
	}
	if got, _ := node.Map["app"].Map["name"].Value.(string); got != v {
		t.Errorf("app name = %q, want %q", got, v)
	}
	row := node.Map["seed"].List[0].Map["rows"].List[0]
	if got, _ := row.Map["cell"].Value.(string); got != v {
		t.Errorf("seed cell = %q, want %q", got, v)
	}
	tags := row.Map["tags"]
	if tags == nil || len(tags.List) != 2 {
		t.Errorf("flow list did not round-trip: %+v", tags)
	} else if got, _ := tags.List[1].Value.(string); got != v {
		t.Errorf("flow-list item = %q, want %q", got, v)
	}
}

func checkPackNotesCarryNoTerminalControls(t *testing.T) {
	c := packCheck{
		HandWritten: []string{"entities/" + packHostileStrings[1] + ".go"},
		Unread:      []packFileNote{{Path: packHostileStrings[2] + ".go", Note: "a symlink"}},
		Unrecovered: []packFileNote{{Path: packHostileStrings[4] + ".go", Note: "differs"}},
	}
	assertNoTerminalControls(t, clitest.CovT_capStdout(t, func() { reportPackCheck(c, false) }))
	got := clitest.CovT_capStderr(t, func() { reportPackCheck(c, true) })
	assertContains(t, got, "entities/x")
	assertNoTerminalControls(t, got)
}

func TestFreezeEnvRefNeverBootsAsLiteral(t *testing.T) {
	w := world.New()
	w.App = world.AppConfig{
		Name: "forge", Module: "example.com/forge", DBDriver: "sqlite", DBURL: "forge.db",
		Auth:  world.AuthConfig{Enabled: true, DevMode: false, JWTSecret: "live-freeze-time-secret"},
		Admin: world.AdminConfig{Enabled: true, SeedEmail: "admin@example.com", SeedPassword: "fixture-not-a-real-secret"}, // not-a-secret: obviously-fake fixture value, never a credential
	}
	buf, err := freeze.AppSpecYAML(w)
	if err != nil {
		t.Fatalf("AppSpecYAML: %v", err)
	}
	bp := mustDecodeSpec(t, string(buf))
	if bp.App.Auth.JWTSecret != "${JWT_SECRET}" || bp.App.Admin.SeedPassword != "${ADMIN_SEED_PASSWORD}" {
		t.Fatalf("precondition: unexpected freeze refs: jwt=%q seed=%q", bp.App.Auth.JWTSecret, bp.App.Admin.SeedPassword)
	}
	if err := appspec.ValidateAppSpec(bp); err != nil {
		t.Fatalf("validateAppSpec: %v", err)
	}
	files := mustRenderAppSpecFiles(t, bp)
	envContent, ok := filesByName(files)[".env"]
	if !ok {
		t.Fatalf("no .env emitted; files: %v", sortedNames(files))
	}
	envPath := filepath.Join(t.TempDir(), ".env")
	mustWriteFile(t, envPath, envContent)
	envrefScrubEnv(t, "JWT_SECRET", "ADMIN_SEED_PASSWORD")
	if err := dotenv.LoadAndApply(envPath); err != nil {
		t.Fatalf("dotenv.LoadAndApply: %v\n.env:\n%s", err, envContent)
	}
	jwt := os.Getenv("JWT_SECRET")
	if jwt == "${JWT_SECRET}" {
		t.Errorf("JWT_SECRET booted as literal ref\n.env:\n%s", envContent)
	}
	if os.Getenv("ADMIN_SEED_PASSWORD") == "${ADMIN_SEED_PASSWORD}" {
		t.Errorf("ADMIN_SEED_PASSWORD booted as literal ref\n.env:\n%s", envContent)
	}
	assertForgedLiteralTokenRejected(t, jwt)
}

func assertForgedLiteralTokenRejected(t *testing.T, jwt string) {
	t.Helper()
	if jwt == "" || jwt == "${JWT_SECRET}" {
		return
	}
	forger := auth.NewJWTAuth("${JWT_SECRET}", time.Hour)
	tok, err := forger.GenerateToken(&auth.BasicUser{ID: "attacker", Email: "attacker@example.com", Roles: []string{"admin"}})
	if err != nil {
		t.Fatalf("forge token: %v", err)
	}
	if claims, err := auth.NewJWTAuth(jwt, time.Hour).ValidateToken(tok); err == nil {
		t.Errorf("forged token verified against app signing key (claims: id=%s roles=%v)", claims.UserID, claims.Roles)
	}
}

func envrefScrubEnv(t *testing.T, keys ...string) {
	t.Helper()
	for _, k := range keys {
		old, had := os.LookupEnv(k)
		os.Unsetenv(k)
		t.Cleanup(func() {
			if had {
				os.Setenv(k, old)
			} else {
				os.Unsetenv(k)
			}
		})
	}
}

func TestEnvValuesRoundTrip(t *testing.T) {
	jwt := `"leading quote" and $dollar`
	seed := `'quoted' #hash \backslash`
	dsn := "postgres://app:plainpw@db:5432/app"
	var bp appspec.AppSpec
	bp.App.Name, bp.App.Module, bp.App.DBURL = "RT", "example.com/rt", dsn
	bp.App.Auth.Enabled, bp.App.Auth.JWTSecret = true, jwt
	bp.App.Admin.SeedEmail, bp.App.Admin.SeedPassword = "admin@example.com", seed

	env := appgen.RenderAppSpecEnv(bp)
	want := map[string]string{"JWT_SECRET": jwt, "DATABASE_URL": dsn, "ADMIN_SEED_PASSWORD": seed}
	parsed, err := dotenv.Parse(strings.NewReader(env))
	if err != nil {
		t.Fatalf("core/dotenv parse: %v\n%s", err, env)
	}
	assertEnvMapMatches(t, "dotenv", parsed, want)
	path := filepath.Join(t.TempDir(), ".env")
	clitest.WriteTestFile(t, path, env)
	packed, err := packReadDotEnv(path)
	if err != nil {
		t.Fatalf("packReadDotEnv: %v", err)
	}
	assertEnvMapMatches(t, "pack", packed, want)
}

func assertEnvMapMatches(t *testing.T, label string, got, want map[string]string) {
	t.Helper()
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s round-trip %s = %q, want %q", label, k, got[k], v)
		}
	}
}
