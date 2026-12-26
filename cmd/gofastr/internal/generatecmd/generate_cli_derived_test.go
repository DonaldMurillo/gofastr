package generatecmd

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appgen"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/codegen"
)

func writeLegacyCLIFile(t *testing.T, cliDir, name, body string) {
	t.Helper()
	content := must(codegen.Stamp(name, body, codegen.Marker{Generator: "cli", Kind: codegen.KindScaffold, Version: "dev"}))(t)
	noErr(t, os.MkdirAll(cliDir, 0o755))
	writeFile(t, filepath.Join(cliDir, name), content)
}

func TestCLIKeepsCustomGo(t *testing.T) {
	dir := cliTempModule(t)
	clitest.CovT_capOutput(t, func() { appgen.RunGenerateCLI([]string{"--binary=myapp"}) })
	custom := filepath.Join(dir, "cmd", "myapp", "custom.go")
	data := readFileT(t, custom)
	if m, _, ok := codegen.ReadMarker(custom, data); !ok || m.Kind != codegen.KindScaffold {
		t.Fatalf("custom.go marker = %+v (%v)", m, ok)
	}
	edited := data + "\n// mine\n"
	writeFile(t, custom, edited)
	clitest.CovT_capOutput(t, func() { appgen.RunGenerateCLI([]string{"--binary=myapp"}) })
	if readFileT(t, custom) != edited {
		t.Fatal("rebuild touched custom.go")
	}
}

func TestCLIRemovesDroppedEntity(t *testing.T) {
	dir := cliTempModule(t)
	clitest.CovT_capOutput(t, func() { appgen.RunGenerateCLI([]string{"--binary=myapp"}) })
	if !clitest.FileExists(dir, "cmd/myapp/documents.gen.go") {
		t.Fatal("documents.gen.go not written")
	}
	writeFile(t, filepath.Join(dir, "cmd", "myapp", "extra.go"), "package main\n")
	out := clitest.CovT_capOutput(t, func() { appgen.RunGenerateCLI([]string{"--binary=myapp", "--only=posts"}) })
	if clitest.FileExists(dir, "cmd/myapp/documents.gen.go") || !clitest.FileExists(dir, "cmd/myapp/posts.gen.go") || !clitest.FileExists(dir, "cmd/myapp/extra.go") {
		t.Fatalf("unexpected files after --only=posts:\n%s", out)
	}
}

func TestCLIMigratesLegacyLayout(t *testing.T) {
	dir := cliTempModule(t)
	cliDir := filepath.Join(dir, "cmd", "myapp")
	writeLegacyCLIFile(t, cliDir, "main.go", "package main\n")
	writeLegacyCLIFile(t, cliDir, "posts.go", "package main\n")
	clitest.CovT_capOutput(t, func() { appgen.RunGenerateCLI([]string{"--binary=myapp"}) })
	if clitest.FileExists(dir, "cmd/myapp/main.go") || clitest.FileExists(dir, "cmd/myapp/posts.go") || !clitest.FileExists(dir, "cmd/myapp/main.gen.go") {
		t.Fatal("legacy layout migration failed")
	}
}

func TestCLIRefusesEditedLegacyFile(t *testing.T) {
	dir := cliTempModule(t)
	cliDir := filepath.Join(dir, "cmd", "myapp")
	writeLegacyCLIFile(t, cliDir, "auth.go", "package main\n")
	edited := filepath.Join(cliDir, "auth.go")
	writeFile(t, edited, readFileT(t, edited)+"// my login tweak\n")
	out, code := capRun(t, func() { appgen.RunGenerateCLI([]string{"--binary=myapp"}) })
	if code != 1 || !strings.Contains(out, "auth.go") || !strings.Contains(out, "custom.go") || !clitest.FileExists(dir, "cmd/myapp/auth.go") || clitest.FileExists(dir, "cmd/myapp/main.gen.go") {
		t.Fatalf("want refusal naming auth.go/custom.go, exit %d:\n%s", code, out)
	}
	out = clitest.CovT_capOutput(t, func() { appgen.RunGenerateCLI([]string{"--binary=myapp", "--force"}) })
	if clitest.FileExists(dir, "cmd/myapp/auth.go") || !strings.Contains(out, "auth.go") {
		t.Fatalf("--force did not remove/name auth.go:\n%s", out)
	}
}

func TestCLIUnmarkedLegacyNeedsForce(t *testing.T) {
	dir := cliTempModule(t)
	cliDir := filepath.Join(dir, "cmd", "myapp")
	noErr(t, os.MkdirAll(cliDir, 0o755))
	writeFile(t, filepath.Join(cliDir, "verbs.go"), "package main\n")
	if _, code := capRun(t, func() { appgen.RunGenerateCLI([]string{"--binary=myapp"}) }); code != 1 || !clitest.FileExists(dir, "cmd/myapp/verbs.go") {
		t.Fatalf("unmarked verbs.go must need --force: exit %d", code)
	}
}

func TestSettingsCLIEntryBuildsCLI(t *testing.T) {
	dir := cliTempModule(t)
	clitest.WriteSettings(t, dir, "codegen:\n  generators:\n    - name: cli\n      output: cmd/shop\n      config:\n        binary: shop\n        only: [posts]\n")
	out := clitest.CovT_capOutput(t, func() { appgen.GenerateProject(nil) })
	if !clitest.FileExists(dir, "cmd/shop/posts.gen.go") || clitest.FileExists(dir, "cmd/shop/documents.gen.go") || !strings.Contains(readFileT(t, filepath.Join(dir, "cmd", "shop", "main.gen.go")), `binaryName = "shop"`) {
		t.Fatalf("cli entry failed:\n%s", out)
	}
}

func TestSettingsRefusesBadCLIEntry(t *testing.T) {
	for name, body := range map[string]string{
		"client entry": "    - name: client\n",
		"url source":   "    - name: cli\n      config:\n        from_openapi: https://x.example/openapi.json\n",
		"padded url":   "    - name: cli\n      config:\n        from_openapi: \" https://x.example/openapi.json\"\n",
		"unknown key":  "    - name: cli\n      config:\n        bianry: shop\n",
		"source":       "    - name: cli\n      source:\n        type: json_file\n        path: x.json\n",
		"comma string": "    - name: cli\n      config:\n        only: posts,documents\n",
		"non-string":   "    - name: cli\n      config:\n        binary: [shop]\n",
		"verbs string": "    - name: cli\n      config:\n        verbs: list,get\n",
		"verbs key":    "    - name: cli\n      config:\n        verbs:\n          posts;x: [list]\n",
		"openapi only": "    - name: cli\n      config:\n        from_openapi: openapi.json\n        only: [posts]\n",
		"sdk name":     "    - name: sdk\n      config:\n        name: [x]\n",
		"sdk target":   "    - name: sdk\n      config:\n        targets: [go, 5]\n",
		"sdk key":      "    - name: sdk\n      config:\n        modul: x\n",
		"verb pair":    "    - name: cli\n      config:\n        verbs: [\"posts=list\"]\n",
		"bad verb":     "    - name: cli\n      config:\n        verbs:\n          posts: [list, frob]\n",
		"sdk comma":    "    - name: sdk\n      config:\n        only: posts\n",
	} {
		t.Run(name, func(t *testing.T) {
			dir := cliTempModule(t)
			clitest.WriteSettings(t, dir, "codegen:\n  generators:\n"+body)
			if out, code := capRun(t, func() { appgen.GenerateProject(nil) }); code != 1 || !strings.Contains(out, "codegen.generators[0]") {
				t.Fatalf("want refusal naming entry, exit %d:\n%s", code, out)
			}
		})
	}
}

func TestSettingsCLIRunIsQuietWhenCurrent(t *testing.T) {
	dir := cliTempModule(t)
	clitest.WriteSettings(t, dir, "codegen:\n  generators:\n    - name: cli\n      config:\n        binary: shop\n")
	clitest.CovT_capOutput(t, func() { appgen.GenerateProject(nil) })
	mainGo := filepath.Join(dir, "cmd", "shop", "main.gen.go")
	before := must(os.Stat(mainGo))(t)
	out := clitest.CovT_capOutput(t, func() { appgen.GenerateProject(nil) })
	if strings.Contains(out, "cmd/shop") || strings.Contains(out, "Next steps") || !must(os.Stat(mainGo))(t).ModTime().Equal(before.ModTime()) || !clitest.FileExists(dir, "cmd/shop/posts.gen.go") {
		t.Fatalf("current CLI was noisy or mutated:\n%s", out)
	}
}

func TestSettingsCLIRefusesJSON(t *testing.T) {
	for _, args := range [][]string{{"--json"}, {"--dry-run", "--json"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			dir := cliTempModule(t)
			clitest.WriteSettings(t, dir, "codegen:\n  generators:\n    - name: cli\n      config:\n        binary: shop\n")
			if out, code := capRun(t, func() { appgen.GenerateProject(args) }); code != 1 || !strings.HasPrefix(strings.TrimSpace(out), "{") || clitest.FileExists(dir, "cmd/shop/main.gen.go") {
				t.Fatalf("want JSON refusal without writing, exit %d:\n%s", code, out)
			}
		})
	}
}

func TestSettingsCLIEmptyAPIPrefix(t *testing.T) {
	dir := cliTempModule(t)
	clitest.WriteSettings(t, dir, "codegen:\n  generators:\n    - name: cli\n      config:\n        binary: shop\n        api_prefix: \"\"\n")
	clitest.CovT_capOutput(t, func() { appgen.GenerateProject(nil) })
	if !regexp.MustCompile(`apiPrefix\s+= ""`).MatchString(readFileT(t, filepath.Join(dir, "cmd", "shop", "main.gen.go"))) {
		t.Fatal(`api_prefix "" not baked in`)
	}
}

func TestCLIRefusesSymlinkedClientDir(t *testing.T) {
	dir := cliTempModule(t)
	clitest.CovT_capOutput(t, func() { appgen.RunGenerateCLI([]string{"--binary=shop"}) })
	out := filepath.Join(dir, "cmd", "shop")
	noErr(t, os.MkdirAll(filepath.Join(out, "internal"), 0o700))
	noErr(t, os.Symlink("..", filepath.Join(out, "internal", "client")))
	if msg, code := capRun(t, func() { appgen.RunGenerateCLI([]string{"--binary=shop"}) }); code != 1 || !strings.Contains(msg, "symlink") || !clitest.FileExists(dir, "cmd/shop/custom.go") || !clitest.FileExists(dir, "cmd/shop/main.gen.go") {
		t.Fatalf("want symlink refusal keeping files, exit %d:\n%s", code, msg)
	}
}

func TestSettingsCLIVerbsMap(t *testing.T) {
	dir := cliTempModule(t)
	clitest.WriteSettings(t, dir, "codegen:\n  generators:\n    - name: cli\n      config:\n        binary: shop\n        verbs:\n          posts: [list, get]\n          documents: [\"*\"]\n")
	clitest.CovT_capOutput(t, func() { appgen.GenerateProject(nil) })
	posts, docs := readFileT(t, filepath.Join(dir, "cmd/shop/posts.gen.go")), readFileT(t, filepath.Join(dir, "cmd/shop/documents.gen.go"))
	if strings.Contains(posts, `"posts delete"`) || !strings.Contains(docs, `"documents delete"`) {
		t.Fatal("verbs map not applied per entity")
	}
}

func TestGenerateCLIUsesSettingsEntry(t *testing.T) {
	dir := cliTempModule(t)
	clitest.WriteSettings(t, dir, "codegen:\n  generators:\n    - name: cli\n      output: tools/shop\n      config:\n        binary: shop\n        only: [posts]\n")
	out := clitest.CovT_capOutput(t, func() { appgen.RunGenerateCLI(nil) })
	if !clitest.FileExists(dir, "tools/shop/posts.gen.go") || clitest.FileExists(dir, "tools/shop/documents.gen.go") || strings.Contains(out, "- name: cli") {
		t.Fatalf("explicit run ignored entry:\n%s", out)
	}
	clitest.CovT_capOutput(t, func() { appgen.RunGenerateCLI([]string{"--only=documents"}) })
	if !clitest.FileExists(dir, "tools/shop/documents.gen.go") || clitest.FileExists(dir, "tools/shop/posts.gen.go") {
		t.Fatal("--only did not win over entry")
	}
}

func TestGenerateCLIPicksEntryByOut(t *testing.T) {
	dir := cliTempModule(t)
	clitest.WriteSettings(t, dir, "codegen:\n  generators:\n    - name: cli\n      config:\n        binary: shop\n        only: [posts]\n    - name: cli\n      config:\n        binary: docs\n        only: [documents]\n")
	if out, code := capRun(t, func() { appgen.RunGenerateCLI(nil) }); code != 1 || !strings.Contains(out, "pass --out or --binary") {
		t.Fatalf("ambiguous entries not refused: exit %d\n%s", code, out)
	}
	clitest.CovT_capOutput(t, func() { appgen.RunGenerateCLI([]string{"--out=cmd/docs"}) })
	if !clitest.FileExists(dir, "cmd/docs/documents.gen.go") || clitest.FileExists(dir, "cmd/docs/posts.gen.go") {
		t.Fatal("--out=cmd/docs missed docs entry")
	}
	clitest.CovT_capOutput(t, func() { appgen.RunGenerateCLI([]string{"--binary=shop"}) })
	if !clitest.FileExists(dir, "cmd/shop/posts.gen.go") || clitest.FileExists(dir, "cmd/shop/documents.gen.go") {
		t.Fatal("--binary=shop missed shop entry")
	}
}

func TestGenerateCLIPrintsItsEntry(t *testing.T) {
	dir := cliTempModule(t)
	out := clitest.CovT_capOutput(t, func() {
		appgen.RunGenerateCLI([]string{"--binary=shop", "--api-prefix=", "--exclude=documents", "--verbs=posts=list,get"})
	})
	_, after, ok := strings.Cut(out, "keeps the CLI current")
	if !ok || !strings.Contains(out, "codegen.generators") {
		t.Fatalf("no entry to paste:\n%s", out)
	}
	_, entry, _ := strings.Cut(after, "\n\n")
	var lines []string
	for _, line := range strings.Split(entry, "\n") {
		lines = append(lines, strings.TrimPrefix(line, "      "))
	}
	clitest.WriteSettings(t, dir, strings.Join(lines, "\n"))
	before, mainBefore := readFileT(t, filepath.Join(dir, "cmd/shop/posts.gen.go")), readFileT(t, filepath.Join(dir, "cmd/shop/main.gen.go"))
	noErr(t, os.RemoveAll(filepath.Join(dir, "cmd")))
	clitest.CovT_capOutput(t, func() { appgen.GenerateProject(nil) })
	if readFileT(t, filepath.Join(dir, "cmd/shop/posts.gen.go")) != before || readFileT(t, filepath.Join(dir, "cmd/shop/main.gen.go")) != mainBefore || clitest.FileExists(dir, "cmd/shop/documents.gen.go") {
		t.Fatal("printed entry rebuilt a different CLI")
	}
}

func TestGenerateSDKRefusesCommaString(t *testing.T) {
	dir := cliTempModule(t)
	clitest.WriteSettings(t, dir, "codegen:\n  generators:\n    - name: sdk\n      config:\n        exclude: documents\n")
	if out, code := capRun(t, func() { appgen.RunGenerateSDK(nil) }); code != 1 || !strings.Contains(out, "exclude: [documents]") || clitest.FileExists(dir, "gen/sdk") {
		t.Fatalf("want refusal naming list spelling, exit %d:\n%s", code, out)
	}
}

func TestGenerateCLIFlagPrefixWins(t *testing.T) {
	dir := cliTempModule(t)
	clitest.WriteSettings(t, dir, "codegen:\n  generators:\n    - name: cli\n      config:\n        binary: shop\n        api_prefix: v1\n")
	clitest.CovT_capOutput(t, func() { appgen.RunGenerateCLI([]string{"--api-prefix=v2"}) })
	if !regexp.MustCompile(`apiPrefix\s+= "/v2"`).MatchString(readFileT(t, filepath.Join(dir, "cmd/shop/main.gen.go"))) {
		t.Fatal("--api-prefix did not win")
	}
	clitest.CovT_capOutput(t, func() { appgen.RunGenerateCLI(nil) })
	if !regexp.MustCompile(`apiPrefix\s+= "/v1"`).MatchString(readFileT(t, filepath.Join(dir, "cmd/shop/main.gen.go"))) {
		t.Fatal("entry api_prefix not used")
	}
}

func TestGenerateCLIRefusesBadEntry(t *testing.T) {
	dir := cliTempModule(t)
	clitest.WriteSettings(t, dir, "codegen:\n  generators:\n    - name: cli\n      config:\n        only: posts\n")
	if out, code := capRun(t, func() { appgen.RunGenerateCLI(nil) }); code != 1 || !strings.Contains(out, "only: [posts]") || clitest.FileExists(dir, "cmd") {
		t.Fatalf("want refusal before write, exit %d:\n%s", code, out)
	}
}

func TestParentSettingsNotApplied(t *testing.T) {
	dir := cliTempModule(t)
	clitest.WriteSettings(t, dir, "codegen:\n  generators:\n    - name: cli\n      config:\n        binary: shop\n    - name: sdk\n      output: client-sdk\n")
	sub := filepath.Join(dir, "tools")
	noErr(t, os.Mkdir(sub, 0o700))
	t.Chdir(sub)
	c := appgen.CliOptions{ApiPrefix: "api"}
	if used, err := appgen.ApplyCLIConfigDefaults(&c); used || err != nil || c.Binary != "" {
		t.Fatalf("cli took parent entry: %v %v %q", used, err, c.Binary)
	}
	var s appgen.SdkOptions
	if err := appgen.ApplySDKConfigDefaults(&s); err != nil || s.OutDir != "" {
		t.Fatalf("sdk took parent entry: %v %q", err, s.OutDir)
	}
}

func TestGenerateCLIMatchesDefaultedEntry(t *testing.T) {
	dir := cliTempModule(t)
	clitest.WriteSettings(t, dir, "codegen:\n  generators:\n    - name: cli\n      config:\n        only: [posts]\n")
	binary := strings.ToLower(filepath.Base(dir))
	for _, args := range [][]string{{"--out=cmd/" + binary}, {"--binary=" + binary}} {
		noErr(t, os.RemoveAll(filepath.Join(dir, "cmd")))
		clitest.CovT_capOutput(t, func() { appgen.RunGenerateCLI(args) })
		if clitest.FileExists(dir, "cmd/"+binary+"/documents.gen.go") {
			t.Fatalf("%v missed defaulted entry", args)
		}
	}
}

func TestGenerateCLIEmptyFlagClearsEntry(t *testing.T) {
	dir := cliTempModule(t)
	clitest.WriteSettings(t, dir, "codegen:\n  generators:\n    - name: cli\n      config:\n        binary: shop\n        only: [posts]\n")
	clitest.CovT_capOutput(t, func() { appgen.RunGenerateCLI([]string{"--only="}) })
	if !clitest.FileExists(dir, "cmd/shop/documents.gen.go") {
		t.Fatal("--only= did not clear entry")
	}
}

func TestSettingsErrorKeepsEntryIndex(t *testing.T) {
	dir := cliTempModule(t)
	clitest.WriteSettings(t, dir, "codegen:\n  generators:\n    - name: styles\n    - name: sdk\n      config:\n        only: posts\n")
	if out, code := capRun(t, func() { appgen.GenerateProject(nil) }); code != 1 || !strings.Contains(out, "codegen.generators[1] (sdk)") {
		t.Fatalf("want index 1, exit %d:\n%s", code, out)
	}
}

func TestListRefusalEscapesValue(t *testing.T) {
	for name, body := range map[string]string{
		"only":  "        only: \"posts\\x1b[2J\"\n",
		"verbs": "        verbs:\n          posts: \"list\\x1b[2J\"\n",
	} {
		t.Run(name, func(t *testing.T) {
			dir := cliTempModule(t)
			clitest.WriteSettings(t, dir, "codegen:\n  generators:\n    - name: cli\n      config:\n"+body)
			if out, code := capRun(t, func() { appgen.GenerateProject(nil) }); code != 1 || strings.Contains(out, "\x1b[2J") || !strings.Contains(out, `\x1b[2J`) {
				t.Fatalf("want value escaped, exit %d:\n%q", code, out)
			}
		})
	}
}

func TestSelectionTypoNamesItsSource(t *testing.T) {
	dir := cliTempModule(t)
	clitest.WriteSettings(t, dir, "codegen:\n  generators:\n    - name: cli\n      config:\n        binary: shop\n        only: [postz]\n")
	for _, tc := range []struct {
		run  func()
		want string
	}{
		{func() { appgen.GenerateProject(nil) }, "codegen.generators[0] (cli): config.only"},
		{func() { appgen.RunGenerateCLI(nil) }, "codegen.generators[0] (cli): config.only"},
		{func() { appgen.RunGenerateCLI([]string{"--only=postz"}) }, "--only: no entity"},
	} {
		if out, code := capRun(t, tc.run); code != 1 || !strings.Contains(out, tc.want) {
			t.Errorf("want %q, exit %d:\n%s", tc.want, code, out)
		}
	}
}
