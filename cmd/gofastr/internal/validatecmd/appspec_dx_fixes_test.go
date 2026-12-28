package validatecmd

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appgen"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
)

// stubFontFetcher swaps in a fake font fetcher for the duration of a test so
// the suite never touches the network.
func stubFontFetcher(t *testing.T, fn func(family string) ([]byte, error)) {
	t.Helper()
	prev := appgen.FontFetcher
	appgen.FontFetcher = fn
	t.Cleanup(func() { appgen.FontFetcher = prev })
}

func TestValidateWarnsOwnerScopedUnique(t *testing.T) {
	dir := t.TempDir()
	clitest.WriteFileAll(t, filepath.Join(dir, "go.mod"), "module github.com/DonaldMurillo/gofastr/example\n")
	path := filepath.Join(dir, "gofastr.yml")
	clitest.WriteFileAll(t, path, clitest.OwnerUniqueYML)
	var code int
	out := clitest.CovT_capOutput(t, func() {
		code = clitest.CovT_capExit(t, func() { RunValidate([]string{path}) })
	})
	if code != -1 {
		t.Fatalf("a warning must not fail validate, got exit %d\n%s", code, out)
	}
	collision := strings.Index(out, "ambiguous import")
	unique := strings.Index(out, "uniqueness spans every account")
	if collision < 0 || unique < 0 || collision >= unique {
		t.Fatalf("validate should print the module collision before the uniqueness warning:\n%s", out)
	}
}

const piiAuthOnYML = `
app:
  name: Demo
  auth:
    enabled: true
entities:
  - name: users
    fields:
      - name: email
        type: string
`

func TestValidatePIIExits1(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "gofastr.yml")
	clitest.WriteFileAll(t, path, clitest.PiiTripYML)
	var code int
	out := clitest.CovT_capOutput(t, func() {
		code = clitest.CovT_capExit(t, func() { RunValidate([]string{path}) })
	})
	if code != 1 {
		t.Fatalf("want exit 1, got %d\n%s", code, out)
	}
	for _, want := range []string{"patients", "email", "ssn", "owner_field", "access"} {
		if !strings.Contains(out, want) {
			t.Fatalf("output should contain %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "multi_tenant") {
		t.Fatalf("validate refuses multi_tenant for a generated app, so the output must not suggest it:\n%s", out)
	}
}

// The blog repro end to end: auth enabled in the app spec, users entity
// with email, no scoping; validate must still exit 1.
func TestValidateAuthOnPIIExits1(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "gofastr.yml")
	clitest.WriteFileAll(t, path, piiAuthOnYML)
	var code int
	out := clitest.CovT_capOutput(t, func() {
		code = clitest.CovT_capExit(t, func() { RunValidate([]string{path}) })
	})
	if code != 1 {
		t.Fatalf("auth alone must not suppress unscoped PII, want exit 1, got %d\n%s", code, out)
	}
	if !strings.Contains(out, "users") {
		t.Fatalf("output should name the entity:\n%s", out)
	}
}

func TestValidatePIIOwnerFieldOk(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "gofastr.yml")
	clitest.WriteFileAll(t, path, clitest.PiiOwnerYML)
	var code int
	out := clitest.CovT_capOutput(t, func() {
		code = clitest.CovT_capExit(t, func() { RunValidate([]string{path}) })
	})
	if code != -1 {
		t.Fatalf("owner_field set, app spec should validate, got exit %d\n%s", code, out)
	}
}

func TestValidateNavWarns(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "gofastr.yml")
	clitest.WriteFileAll(t, path, "app:\n  name: Demo\n  module: example.com/demo\n  static_dir: public\nnav:\n  - label: Owned\n    href: /owned\n  - label: Terms\n    href: /terms.pdf\n")
	clitest.WriteFileAll(t, filepath.Join(dir, "public", "terms.pdf"), "terms")
	var code int
	out := clitest.CovT_capOutput(t, func() { code = clitest.CovT_capExit(t, func() { RunValidate([]string{path}) }) })
	if code != -1 || !strings.Contains(out, "is valid") || !strings.Contains(out, "nav[0].href") || !strings.Contains(out, "strict boot refuses") || strings.Contains(out, "nav[1].href") {
		t.Fatalf("validate must warn successfully and resolve static paths against project root: exit %d\n%s", code, out)
	}
}

func TestValidateFetchesNoFonts(t *testing.T) {
	stubFontFetcher(t, func(family string) ([]byte, error) {
		t.Errorf("validate fetched %q", family)
		return nil, nil
	})
	path := filepath.Join(t.TempDir(), "gofastr.yml")
	clitest.WriteFileAll(t, path, `app:
  name: Fonts
  module: example.com/fonts
  theme:
    font_heading: Test Sans
`)
	var code int
	out := clitest.CovT_capOutput(t, func() {
		code = clitest.CovT_capExit(t, func() { RunValidate([]string{path}) })
	})
	if code != -1 && code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
}

func TestValidateCmdParseErrorHasLine(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "gofastr.yml")
	clitest.WriteFileAll(t, path, "entities:\n  - name: posts\n    bogus_key: 1\n")
	var code int
	out := clitest.CovT_capOutput(t, func() {
		code = clitest.CovT_capExit(t, func() { RunValidate([]string{path}) })
	})
	if code != 1 {
		t.Fatalf("want exit 1, got %d\n%s", code, out)
	}
	for _, want := range []string{path, "line 3", "bogus_key"} {
		if !strings.Contains(out, want) {
			t.Fatalf("output should contain %q:\n%s", want, out)
		}
	}
}

func TestValidateCmdMissingOrFlagOperandExits2(t *testing.T) {
	for _, args := range [][]string{nil, {"--bogus"}, {"app.yml", "extra.yml"}, {"app.yml", "--bogus"}} {
		var code int
		out := clitest.CovT_capOutput(t, func() {
			code = clitest.CovT_capExit(t, func() { RunValidate(args) })
		})
		if code != 2 || !strings.Contains(out, "Usage") {
			t.Errorf("validate %q: exit %d, want usage error 2:\n%s", args, code, out)
		}
	}
	help := clitest.CovT_capStdout(t, func() { RunValidate([]string{"--help"}) })
	want := "Exit status 2 indicates a missing app spec path, a first argument starting with --, or an extra path or flag."
	if !strings.Contains(strings.Join(strings.Fields(help), " "), want) {
		t.Errorf("help should describe the usage errors observed above:\n%s", help)
	}
}

// `validate gofastr.yml --json` printed text as if --json meant
// something: validate reads no flags. A flag after the path is a usage
// error, exit 2.
func TestValidateCmdRefusesExtraArguments(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "good.yml")
	clitest.WriteFileAll(t, good, "app:\n  name: Demo\n  module: example.com/demo\n")
	for _, args := range [][]string{{good, "--json"}, {good, "--strict"}} {
		var code int
		out := clitest.CovT_capOutput(t, func() {
			code = clitest.CovT_capExit(t, func() { RunValidate(args) })
		})
		if code != 2 {
			t.Errorf("validate %q exited %d, want 2\n%s", args, code, out)
		}
		if strings.Contains(out, "is valid") {
			t.Errorf("validate %q reported valid:\n%s", args, out)
		}
	}
}

func TestValidateCmdModuleMismatchExits1(t *testing.T) {
	dir := t.TempDir()
	clitest.WriteFileAll(t, filepath.Join(dir, "go.mod"), "module example.com/app\n\ngo 1.24\n")
	path := filepath.Join(dir, "gofastr.yml")
	clitest.WriteFileAll(t, path, "app:\n  name: Demo\n  module: example.com/other\n")
	var code int
	out := clitest.CovT_capOutput(t, func() {
		code = clitest.CovT_capExit(t, func() { RunValidate([]string{path}) })
	})
	if code != 1 {
		t.Fatalf("want exit 1, got %d\n%s", code, out)
	}
	if !strings.Contains(out, "example.com/app") {
		t.Fatalf("output should name the enclosing module:\n%s", out)
	}
}

// `gofastr validate a.yml b.yml` checked a.yml and reported success
// while b.yml was never read. One app spec per run; a second path is a
// usage error (exit 2), not a silent skip.
func TestValidateRefusesSecondPath(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "a.yml")
	clitest.WriteFileAll(t, good, "app:\n  name: Demo\n")
	bad := filepath.Join(dir, "b.yml")
	clitest.WriteFileAll(t, bad, "entities:\n  - name: posts\n    bogus_key: 1\n")
	var code int
	out := clitest.CovT_capOutput(t, func() {
		code = clitest.CovT_capExit(t, func() { RunValidate([]string{good, bad}) })
	})
	if code != 2 {
		t.Fatalf("validate a.yml b.yml exited %d, want 2\n%s", code, out)
	}
	if !strings.Contains(out, "Usage") || !strings.Contains(out, "b.yml") {
		t.Fatalf("want a usage error naming the extra path, got:\n%s", out)
	}
}

func TestValidateRunsTheRender(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "gofastr.yml")
	entity := func(name, move string) string {
		return "  - name: " + name + "\n    fields:\n      - name: status\n        type: enum\n        values: [open, done]\n        default: open\n" +
			"    states:\n      field: status\n      initial: [open]\n      transitions:\n        - key: " + move + "\n          from: [open]\n          to: done\n"
	}
	clitest.WriteFileAll(t, path, "app:\n  name: Demo\nentities:\n"+entity("orders", "mark_paid")+entity("paid_orders", "mark"))
	var code int
	out := clitest.CovT_capOutput(t, func() {
		code = clitest.CovT_capExit(t, func() { RunValidate([]string{path}) })
	})
	if code != 1 || !strings.Contains(out, "MarkPaidOrders") {
		t.Fatalf("want exit 1 naming the clash, got %d\n%s", code, out)
	}
}
