package appgen

import (
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/core-ui/ownstyle"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const styleGenFixtureDir = "testdata/stylegen"

const acmeTokensFixture = `/* Space above and below the home hero. */
@property --size-hero-gap { syntax: "<length>"; inherits: true; initial-value: clamp(2rem, 6vw, 5rem); }
@property --color-highlight { syntax: "<color>"; inherits: true; initial-value: #0F766E; }
@property --font-weight-display { syntax: "<number>"; inherits: true; initial-value: 800; }
@property --duration-unroll { syntax: "<time>"; inherits: true; initial-value: 260ms; }

@media (--dark) {
  :root { --color-highlight: #5EEAD4; }
}
`

func styleGenSeed(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		if body == "" {
			body = mustReadFile(t, filepath.Join(styleGenFixtureDir, name))
		}
		mustWriteFile(t, filepath.Join(dir, name), body)
	}
}

func runStylesCase(t *testing.T, files map[string]string, wantNoFile string) (dir string, code int, printed string) {
	t.Helper()
	dir = t.TempDir()
	styleGenSeed(t, dir, files)
	clitest.CovT_chdir(t, dir)
	printed = clitest.CovT_capOutput(t, func() {
		code = clitest.CovT_capExit(t, func() { runGenerateStyles(nil) })
	})
	if wantNoFile != "" {
		if _, statErr := os.Stat(filepath.Join(dir, wantNoFile)); !os.IsNotExist(statErr) {
			t.Errorf("failed run still wrote %s", wantNoFile)
		}
	}
	return dir, code, printed
}

func assertStylesOK(t *testing.T, code int, printed string) {
	t.Helper()
	if code != -1 && code != 0 {
		t.Fatalf("exit %d:\n%s", code, printed)
	}
}

func assertStylesFailed(t *testing.T, code int, printed, wantPrint string) {
	t.Helper()
	if code != 1 {
		t.Errorf("exit %d, want 1:\n%s", code, printed)
	}
	assertContains(t, printed, wantPrint)
}

func TestGenerateStylesGolden(t *testing.T) {
	want := mustReadFile(t, filepath.Join(styleGenFixtureDir, "issuecard_style.gen.go.golden"))
	dir, code, printed := runStylesCase(t, map[string]string{"issuecard.style.css": "", "ui.go": ""}, "")
	assertStylesOK(t, code, printed)
	if got := mustReadFile(t, filepath.Join(dir, "issuecard_style.gen.go")); got != want {
		t.Fatalf("generated file drifted from the golden:\n--- got ---\n%s\n--- want ---\n%s", got, want)
	}
}

func TestGenerateStylesIgnoresMarker(t *testing.T) {
	want := mustReadFile(t, filepath.Join(styleGenFixtureDir, "issuecard_style.gen.go.golden"))
	sheet := mustReadFile(t, filepath.Join(styleGenFixtureDir, "issuecard.style.css"))
	const marker = "/* gofastr:generated generator=app kind=scaffold version=dev sum=0123456789abcdef */\n"
	dir, code, printed := runStylesCase(t, map[string]string{
		"issuecard.style.css": marker + sheet,
		"ui.go":               "",
		"acme.tokens.css":     marker + acmeTokensFixture,
	}, "")
	assertStylesOK(t, code, printed)
	if got := mustReadFile(t, filepath.Join(dir, "issuecard_style.gen.go")); got != want {
		t.Errorf("a marked sheet generated different bytes:\n--- got ---\n%s\n--- want ---\n%s", got, want)
	}
	tokens := mustReadFile(t, filepath.Join(dir, "acme_tokens.gen.go"))
	assertNotContains(t, tokens, "gofastr:generated generator=app")
	assertContains(t, tokens, "Source hash: sha256:"+ownstyle.SourceHash(acmeTokensFixture))
}

func TestGenerateStylesDeterministic(t *testing.T) {
	dir := t.TempDir()
	styleGenSeed(t, dir, map[string]string{"issuecard.style.css": "", "ui.go": ""})
	clitest.CovT_chdir(t, dir)
	for i := range 2 {
		if code := clitest.CovT_capExit(t, func() { runGenerateStyles(nil) }); code != -1 && code != 0 {
			t.Fatalf("run %d exit %d", i, code)
		}
	}
	first := mustReadFile(t, filepath.Join(dir, "issuecard_style.gen.go"))
	clitest.CovT_chdir(t, dir)
	if code := clitest.CovT_capExit(t, func() { runGenerateStyles(nil) }); code != -1 && code != 0 {
		t.Fatalf("third run exit %d", code)
	}
	if second := mustReadFile(t, filepath.Join(dir, "issuecard_style.gen.go")); first != second {
		t.Fatal("two runs over identical CSS produced different bytes")
	}
}

func TestGenerateStylesSharedPackageVarNames(t *testing.T) {
	dir, code, printed := runStylesCase(t, map[string]string{
		"issuecard.style.css": "",
		"ui.go":               "",
		"board.style.css": ":scope { display: grid; gap: var(--spacing-lg); }\n" +
			".column { display: grid; gap: var(--spacing-sm); }\n" +
			".column.over-limit .count { color: var(--color-warning); }\n" +
			".count { font-size: var(--text-xs); }\n",
	}, "")
	assertStylesOK(t, code, printed)
	assertPathContains(t, filepath.Join(dir, "issuecard_style.gen.go"), `var IssuecardStyle = issuecardStyle{ownstyle.Must("issuecard", ownstyle.KindScoped, issuecardCSS)}`)
	assertPathContains(t, filepath.Join(dir, "board_style.gen.go"), `var BoardStyle = boardStyle{ownstyle.Must("board", ownstyle.KindScoped, boardCSS)}`)
}

func TestGenerateStylesErrorCases(t *testing.T) {
	goodCSS := ":scope { display: grid; gap: var(--spacing-xs); }\n.key { color: var(--color-text-muted); }\n"
	cases := []struct {
		name      string
		files     map[string]string
		noFile    string
		wantPrint string
		wantFile  string
	}{
		{"error diagnostic", map[string]string{"bad.style.css": ".card { border-radius: var(--radii-zz); }\n", "ui.go": ""}, "bad_style.gen.go", "bad.style.css:1:28: error GOFASTR1806", ""},
		{"identifier collision", map[string]string{"coll.style.css": ".a-b { color: var(--color-text); }\n.a_b { color: var(--color-border); }\n", "ui.go": ""}, "coll_style.gen.go", "both become the method", ""},
		{"class shadows Sheet method", map[string]string{"sh.style.css": ".scope { color: var(--color-text); }\n", "ui.go": ""}, "sh_style.gen.go", "the embedded *ownstyle.Sheet's Scope method", ""},
		{"duplicate owner names", map[string]string{"a/dup.style.css": goodCSS, "a/a.go": "package a\n", "b/dup.style.css": goodCSS, "b/b.go": "package b\n"}, "a/dup_style.gen.go", `an owned style named "dup" already exists`, ""},
		{"invalid file name", map[string]string{"ui-card.style.css": goodCSS, "ui.go": ""}, "", `"ui-card" is not a valid owned style name`, ""},
		{"directory with no Go package", map[string]string{"loose.style.css": goodCSS}, "loose_style.gen.go", "holds a style sheet but no non-test Go files", ""},
		{"one bad file does not stop the others", map[string]string{"bad.style.css": ".card { border-radius: var(--radii-zz); }\n", "good.style.css": goodCSS, "ui.go": ""}, "bad_style.gen.go", "bad.style.css:1:28: error GOFASTR1806", "good_style.gen.go"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir, code, printed := runStylesCase(t, tc.files, tc.noFile)
			assertStylesFailed(t, code, printed, tc.wantPrint)
			if tc.wantFile != "" {
				assertPathExists(t, filepath.Join(dir, tc.wantFile))
			}
		})
	}
}

func TestGenerateStylesTokensFiles(t *testing.T) {
	t.Run("generates and shares its tokens", func(t *testing.T) {
		dir, code, printed := runStylesCase(t, map[string]string{
			"ui/acme.tokens.css": acmeTokensFixture,
			"ui/hero.style.css":  ":scope { padding-block: var(--size-hero-gap); }\n",
			"ui/ui.go":           "package ui\n",
		}, "")
		assertStylesOK(t, code, printed)
		assertPathContains(t, filepath.Join(dir, "ui", "acme_tokens.gen.go"), "var Tokens = acmeTokens{")
		assertPathContains(t, filepath.Join(dir, ".gofastr", "tokens.css"), "--color-highlight: #0F766E; /* dark: #5EEAD4 */")
	})
	failCases := []struct {
		name  string
		files map[string]string
		want  string
	}{
		{"a bad tokens file writes no Go", map[string]string{
			"ui/acme.tokens.css": "@property --size-x { syntax: \"<color>\"; inherits: true; initial-value: red; }\n",
			"ui/ui.go":           "package ui\n",
		}, `ui/acme.tokens.css:1:11: error tokens-file --size-x is a Size token`},
		{"a built-in name is refused", map[string]string{
			"ui/acme.tokens.css": "@property --color-primary { syntax: \"<color>\"; inherits: true; initial-value: #000; }\n",
			"ui/ui.go":           "package ui\n",
		}, "--color-primary is a built-in theme token"},
		{"a value another token holds is GOFASTR1821", map[string]string{
			"ui/acme.tokens.css": "@property --color-brand { syntax: \"<color>\"; inherits: true; initial-value: #2563EB; }\n",
			"ui/ui.go":           "package ui\n",
		}, "GOFASTR1821 --color-brand has the value of --color-accent"},
	}
	for _, tc := range failCases {
		t.Run(tc.name, func(t *testing.T) {
			_, code, printed := runStylesCase(t, tc.files, "ui/acme_tokens.gen.go")
			assertStylesFailed(t, code, printed, tc.want)
		})
	}
	t.Run("a failed file's tokens still count", func(t *testing.T) {
		dir, code, printed := runStylesCase(t, map[string]string{
			"ui/acme.tokens.css": "@property --color-highlight { syntax: \"<color>\"; inherits: true; initial-value: #0F766E; }\n" +
				"@property --size-x { syntax: \"<color>\"; inherits: true; initial-value: red; }\n",
			"ui/hero.style.css": ":scope { color: var(--color-highlight); }\n",
			"ui/ui.go":          "package ui\n",
		}, "ui/acme_tokens.gen.go")
		if code != 1 {
			t.Fatalf("exit %d, want 1:\n%s", code, printed)
		}
		assertNotContains(t, printed, "GOFASTR1806")
		assertPathExists(t, filepath.Join(dir, "ui", "hero_style.gen.go"))
		assertPathContains(t, filepath.Join(dir, ".gofastr", "tokens.css"), "--color-highlight: #0F766E;")
	})
	t.Run("an allow marker waives GOFASTR1806", func(t *testing.T) {
		dir, code, printed := runStylesCase(t, map[string]string{
			"ui/embed.style.css": ":scope {\n  /* gofastr:allow(GOFASTR1806) the embedding page sets --host-ink */\n  color: var(--host-ink);\n}\n",
			"ui/ui.go":           "package ui\n",
		}, "")
		assertStylesOK(t, code, printed)
		assertPathExists(t, filepath.Join(dir, "ui", "embed_style.gen.go"))
	})
	t.Run("a literal in two sheets is a GOFASTR1822 warning", func(t *testing.T) {
		_, code, printed := runStylesCase(t, map[string]string{
			"ui/a.style.css": ":scope { max-width: 37rem; }\n",
			"ui/b.style.css": ":scope { width: 37rem; }\n",
			"ui/ui.go":       "package ui\n",
		}, "")
		assertStylesOK(t, code, printed)
		assertContains(t, printed, "ui/a.style.css:1:21: warn GOFASTR1822 37rem is also written in ui/b.style.css")
	})
}

func TestGenerateStylesWritesTokensCSS(t *testing.T) {
	dir, code, printed := runStylesCase(t, map[string]string{"issuecard.style.css": "", "ui.go": ""}, "")
	assertStylesOK(t, code, printed)
	assertPathContains(t, filepath.Join(dir, ".gofastr", "tokens.css"),
		":root {",
		"--color-primary: #18181B; /* dark: #FAFAFA */",
		"--spacing-md: 8px;",
		"--breakpoint-md: 768px;",
	)
}

func TestGenerateStylesPerProgram(t *testing.T) {
	const css = ":scope { display: grid; gap: var(--spacing-xs); }\n.brand { color: var(--color-text-muted); }\n"
	siteheaders := map[string]string{
		"go.mod":                                "module test.example/app\n\ngo 1.26\n",
		"alpha/siteheader/ui.go":                "package siteheader\n",
		"alpha/siteheader/siteheader.style.css": css,
		"beta/siteheader/ui.go":                 "package siteheader\n",
		"beta/siteheader/siteheader.style.css":  css,
	}
	mains := func(alpha, beta string) map[string]string {
		return map[string]string{
			"cmd/alpha/main.go": "package main\n\nimport (\n\t_ \"test.example/app/alpha/siteheader\"\n" + alpha + ")\n\nfunc main() {}\n",
			"cmd/beta/main.go":  "package main\n\nimport (\n" + beta + "\t_ \"test.example/app/beta/siteheader\"\n)\n\nfunc main() {}\n",
		}
	}
	t.Run("two binaries each generate", func(t *testing.T) {
		dir, code, printed := runStylesCase(t, merge2(siteheaders, mains("", "")), "")
		assertStylesOK(t, code, printed)
		assertPathExists(t, filepath.Join(dir, "alpha", "siteheader", "siteheader_style.gen.go"))
		assertPathExists(t, filepath.Join(dir, "beta", "siteheader", "siteheader_style.gen.go"))
	})
	t.Run("one binary's duplicate is refused", func(t *testing.T) {
		_, code, printed := runStylesCase(t, merge2(siteheaders, mains(
			"\t_ \"test.example/app/beta/siteheader\"\n", "",
		)), filepath.Join("alpha", "siteheader", "siteheader_style.gen.go"))
		assertStylesFailed(t, code, printed, `an owned style named "siteheader"`)
	})
}

func merge2(a, b map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range a {
		out[k] = v
	}
	for k, v := range b {
		out[k] = v
	}
	return out
}

func TestGenStylesRefusesSymlinkEscape(t *testing.T) {
	base := t.TempDir()
	proj := filepath.Join(base, "proj")
	outside := filepath.Join(base, "outside")
	victim := filepath.Join(outside, "victim.txt")
	secret := filepath.Join(outside, "secret.style.css")
	mustWriteFile(t, victim, "untouched\n")
	mustWriteFile(t, secret, ":scope { display: grid; } /* SECRET */\n")
	styleGenSeed(t, proj, map[string]string{
		"card/card.style.css": ":scope { display: grid; }\n",
		"card/card.go":        "package card\n",
		"leak/leak.go":        "package leak\n",
	})
	for link, target := range map[string]string{
		"card/card_style.gen.go": victim,
		".gofastr":               outside,
		"leak/leak.style.css":    secret,
	} {
		mustNoErr(t, os.Symlink(target, filepath.Join(proj, link)))
	}
	clitest.CovT_chdir(t, proj)
	var code int
	printed := clitest.CovT_capOutput(t, func() {
		code = clitest.CovT_capExit(t, func() { runGenerateStyles(nil) })
	})
	if code != 1 {
		t.Errorf("exit %d, want 1:\n%s", code, printed)
	}
	if b := mustReadFile(t, victim); b != "untouched\n" {
		t.Errorf("the symlinked leaf was followed outside the project:\n%s", b)
	}
	if _, err := os.Stat(filepath.Join(outside, "tokens.css")); err == nil {
		t.Error("the symlinked .gofastr dir was followed outside the project")
	}
	if b, err := os.ReadFile(filepath.Join(proj, "leak", "leak_style.gen.go")); err == nil && strings.Contains(string(b), "SECRET") {
		t.Error("a symlinked source sheet pulled an outside file into generated Go")
	}
}

func TestStylePatternLinkedDirRefused(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	outside := t.TempDir()
	mustNoErr(t, os.MkdirAll(filepath.Join(outside, "pkg"), 0o755))
	if err := os.Symlink(outside, filepath.Join(base, "out")); err != nil {
		t.Skipf("symlink creation refused: %v", err)
	}
	for _, pat := range []string{"out", "out/pkg", "out/...", "out/pkg/..."} {
		if dirs, err := stylePatternDirsAt(base, []string{pat}); err == nil {
			t.Errorf("pattern %q followed the link outside: %v", pat, dirs)
		}
	}
	mustNoErr(t, os.MkdirAll(filepath.Join(base, "in", "sub"), 0o755))
	dirs, err := stylePatternDirsAt(base, []string{"in/..."})
	mustNoErr(t, err)
	want := []string{filepath.Join(base, "in"), filepath.Join(base, "in", "sub")}
	if strings.Join(dirs, "|") != strings.Join(want, "|") {
		t.Errorf("dirs = %v, want %v", dirs, want)
	}
}

func TestStylePatternsSkipTheTreesGoSkips(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	for _, d := range []string{"web", "vendor/x", "testdata/x", "node_modules/x", ".hidden", "_draft", "web/sub"} {
		mustNoErr(t, os.MkdirAll(filepath.Join(base, d), 0o755))
	}
	dirs, err := stylePatternDirsAt(base, []string{"./..."})
	mustNoErr(t, err)
	var rel []string
	for _, d := range dirs {
		r, _ := filepath.Rel(base, d)
		rel = append(rel, filepath.ToSlash(r))
	}
	if want := []string{".", "web", "web/sub"}; !slices.Equal(rel, want) {
		t.Fatalf("dirs = %v, want %v", rel, want)
	}
	for _, pat := range []string{"../...", "../x", "/abs"} {
		_, err := stylePatternDirsAt(base, []string{pat})
		assertErrContains(t, err, "pattern "+pat, "working directory")
	}
}

const styleBehaviorTestSrc = `package ui

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/ownstyle"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
)

func TestGeneratedStyleBehavior(t *testing.T) {
	if got := Style.ColumnWith(ColumnVariants{OverLimit: true}); got != "column over-limit" {
		t.Errorf("ColumnWith(over-limit) = %q, want %q", got, "column over-limit")
	}
	if got := Style.Column(); got != "column" {
		t.Errorf("Column() = %q", got)
	}
	if p, ok := ParsePriority("urgent"); !ok || p != PriorityUrgent || string(p) != "priority--urgent" {
		t.Errorf("ParsePriority(urgent) = %q, %v", p, ok)
	}
	if p, ok := ParsePriority("unknown"); ok || p != "" {
		t.Errorf("ParsePriority(unknown) = %q, %v, want empty false", p, ok)
	}
	if got := Style.RootWith(RootVariants{Fresh: true, Priority: PriorityLow}); got != "fresh priority--low" {
		t.Errorf("RootWith = %q", got)
	}
	if got := Style.Root(); got != "" {
		t.Errorf("Root() = %q, want empty base", got)
	}
	if got := Style.Key(); got != "key" {
		t.Errorf("Key() = %q", got)
	}
	if Style.Name() != "issuecard" || Style.Kind() != ownstyle.KindScoped {
		t.Errorf("handle surface: %s %v", Style.Name(), Style.Kind())
	}
	entry, ok := registry.Lookup("issuecard")
	if !ok || entry.CSSFor(style.DefaultTheme()) == "" {
		t.Error("the sheet is not registered with compiled CSS")
	}
	th := style.DefaultTheme()
	th.DarkColors = map[string]string{"primary": "#818CF8", "primary-fg": "#1E1B4B"}
	th = th.Extend(Tokens)
	if err := th.Validate(); err != nil {
		t.Fatalf("theme with the app tokens: %v", err)
	}
	root := th.CSSCustomProperties()
	for _, want := range []string{"--size-hero-gap: clamp(2rem, 6vw, 5rem);", "--color-highlight: #0F766E;", "--font-weight-display: 800;", "--duration-unroll: 260ms;"} {
		if !strings.Contains(root, want) {
			t.Errorf("theme CSS is missing %q", want)
		}
	}
	if th.DarkColors["highlight"] != "#5EEAD4" {
		t.Errorf("dark value not merged: %v", th.DarkColors)
	}
	if got := Tokens.Sizes.HeroGap.CSS(); got != "var(--size-hero-gap)" {
		t.Errorf("Tokens.Sizes.HeroGap.CSS() = %q", got)
	}
	scoped := Style.Scope(render.HTML("<div class=\"wrap\">"))
	if !strings.Contains(string(scoped), "data-cui-scope=") || !strings.Contains(string(scoped), "issuecard") {
		t.Errorf("Scope did not stamp the marker: %s", scoped)
	}
}
`

//gofastr:test-reads internal/analyzers/ cmd/vettool/
func TestGeneratedStylesPassRepoVettool(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skipf("no go toolchain to vet the generated module: %v", err)
	}
	dir := t.TempDir()
	repoRoot := initLocalGoMod(t, dir, "example.com/app")
	mustNoErr(t, clitest.CopyGoSum(repoRoot, dir), "copy go.sum")
	css := mustReadFile(t, filepath.Join(styleGenFixtureDir, "issuecard.style.css"))
	styleGenSeed(t, dir, map[string]string{
		"ui/issuecard.style.css": css,
		"ui/ui.go":               "package ui\n\n// Hello is here so the directory is a Go package the generated file joins.\nfunc Hello() string { return \"hi\" }\n",
		"ui/acme.tokens.css":     acmeTokensFixture,
		"hero/hero.go":           "package hero\n",
		"hero/hero.style.css":    ":scope { padding-block: var(--size-hero-gap); color: var(--color-highlight); font-weight: var(--font-weight-display); }\n",
	})
	clitest.CovT_chdir(t, dir)
	clitest.CovT_capStdout(t, func() {
		if code := clitest.CovT_capExit(t, func() { runGenerateStyles(nil) }); code != -1 && code != 0 {
			t.Fatalf("generator exited %d", code)
		}
	})
	for _, name := range []string{"ui/issuecard_style.gen.go", "ui/acme_tokens.gen.go", "hero/hero_style.gen.go", ".gofastr/tokens.css"} {
		assertPathExists(t, filepath.Join(dir, filepath.FromSlash(name)))
	}
	mustWriteFile(t, filepath.Join(dir, "ui", "generated_behavior_test.go"), styleBehaviorTestSrc)
	test := exec.Command("go", "test", "./...")
	test.Env = append(os.Environ(), "GOFLAGS=-mod=mod")
	if out, err := test.CombinedOutput(); err != nil {
		t.Fatalf("generated style package does not build or behave:\n%s", out)
	}
	runRepoVettool(t, dir, "generated styles")
}
