package generatecmd

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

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

func TestHashEntitiesDir_Stable(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "posts.json"), `{"name":"posts","fields":[{"name":"title","type":"string"}]}`)
	if first, second := hashEntitiesDir(dir), hashEntitiesDir(dir); first != second || first == "" {
		t.Fatalf("unstable/empty hash: %q vs %q", first, second)
	}
}

func TestHashEntitiesDir_DetectsContentChange(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "posts.json")
	writeFile(t, path, `{"name":"posts","fields":[]}`)
	h1 := hashEntitiesDir(dir)
	writeFile(t, path, `{"name":"posts","fields":[{"name":"title","type":"string"}]}`)
	if h2 := hashEntitiesDir(dir); h1 == h2 {
		t.Fatalf("hash unchanged after edit: %q", h1)
	}
}

func TestHashEntitiesDir_DetectsFileLifecycle(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "posts.json"), `{"name":"posts","fields":[]}`)
	h1 := hashEntitiesDir(dir)
	users := filepath.Join(dir, "users.json")
	writeFile(t, users, `{"name":"users","fields":[]}`)
	if hashEntitiesDir(dir) == h1 {
		t.Fatal("hash unchanged after adding file")
	}
	noErr(t, os.Remove(users))
	if h3 := hashEntitiesDir(dir); h3 != h1 {
		t.Fatalf("hash did not restore: %q vs %q", h1, h3)
	}
}

func TestHashEntitiesDir_MissingDirIsStable(t *testing.T) {
	if h1, h2 := hashEntitiesDir("/does/not/exist"), hashEntitiesDir("/also/does/not/exist"); h1 != h2 {
		t.Fatalf("empty-state hash mismatch: %q vs %q", h1, h2)
	}
}

func TestHashEntitiesDir_IgnoresNonJSON(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "posts.json"), `{"name":"posts","fields":[]}`)
	h1 := hashEntitiesDir(dir)
	writeFile(t, filepath.Join(dir, "README.md"), "hello")
	if h2 := hashEntitiesDir(dir); h1 != h2 {
		t.Fatalf("non-json file affected hash: %q vs %q", h1, h2)
	}
}

func TestHashGenerateInputsWithConfigDetectsExtensionCommandChange(t *testing.T) {
	dir := t.TempDir()
	tools := filepath.Join(dir, "tools")
	noErr(t, os.Mkdir(tools, 0o755))
	extPath := filepath.Join(tools, "ext.sh")
	noErr(t, os.WriteFile(extPath, []byte("#!/bin/sh\nprintf one\n"), 0o755))
	writeFile(t, filepath.Join(dir, "input.json"), `{"ok":true}`)
	configPath := filepath.Join(dir, "gofastr.settings.yml")
	writeFile(t, configPath, `
version: 1
codegen:
  output: generated
  generators:
    - name: custom/report
      extension: report
      source:
        type: json_file
        path: input.json
  extensions:
    - name: report
      command: ["./tools/ext.sh"]
`)
	h1 := hashGenerateInputs(appgen.GenerateOptions{ConfigPath: configPath})
	noErr(t, os.WriteFile(extPath, []byte("#!/bin/sh\nprintf two\n"), 0o755))
	if h2 := hashGenerateInputs(appgen.GenerateOptions{ConfigPath: configPath}); h1 == h2 {
		t.Fatalf("hash unchanged after extension edit: %q", h1)
	}
}

func TestHashGenerateInputsWithInvalidConfigDetectsConfigFix(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "gofastr.settings.yml")
	writeFile(t, configPath, "version: nope\ncodegen:\n  output: generated\n")
	opts := appgen.GenerateOptions{ConfigPath: configPath}
	h1 := hashGenerateInputs(opts)
	writeFile(t, configPath, "version: still-nope\n")
	if hashGenerateInputs(opts) == h1 {
		t.Fatal("hash unchanged after editing invalid config")
	}
	writeFile(t, configPath, "version: 1\ncodegen:\n  output: generated\n  generators:\n    - name: go/entities\n")
	if hashGenerateInputs(opts) == h1 {
		t.Fatalf("hash unchanged after config fix: %q", h1)
	}
}

func TestWatchJSONFlagErrors(t *testing.T) {
	output, err := exec.Command(clitest.BuildGofastrBinary(t), "generate", "--watch", "--json", "--unknown").Output()
	if err == nil || !json.Valid(output) {
		t.Fatalf("invalid watch flags must produce one JSON error: %v\n%s", err, output)
	}
}

func TestWatchJSONCyclesStayReadable(t *testing.T) {
	binary, root := clitest.BuildGofastrBinary(t), t.TempDir()
	extension := clitest.WriteReportExtension(t, root, "")
	config := "version: 1\ncodegen:\n  output: gen\n  generators:\n    - name: custom/report\n      extension: report\n      source:\n        type: json_file\n        path: input.json\n  extensions:\n    - name: report\n      command: " + extension + "\n"
	clitest.WriteSettings(t, root, config)
	input := filepath.Join(root, "input.json")
	writeFile(t, input, `{"save":1}`)
	w := startJSONWatch(t, binary, root)
	for index, content := range []string{`{"save":1}`, `{"save":2}`, `invalid json`, `{"save":3}`} {
		if index > 0 {
			replaceFile(t, input, content)
		}
		w.expectCycle(t, index, index == 2)
		time.Sleep(350 * time.Millisecond)
	}
}

type watchCycle struct {
	Errors []json.RawMessage `json:"errors"`
	Files  []json.RawMessage `json:"files"`
}

type jsonWatch struct {
	ctx      context.Context
	stderr   *clitest.SyncBuffer
	results  chan watchCycle
	failures chan error
}

func startJSONWatch(t *testing.T, binary, root string) *jsonWatch {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	command := exec.CommandContext(ctx, binary, "generate", "--watch", "--json", "--config=gofastr.settings.yml")
	command.Dir = root
	w := &jsonWatch{ctx: ctx, stderr: &clitest.SyncBuffer{}, results: make(chan watchCycle), failures: make(chan error, 1)}
	command.Stderr = w.stderr
	stdout, err := command.StdoutPipe()
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	if err := command.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); _ = command.Wait() })
	go w.read(stdout)
	return w
}

func (w *jsonWatch) read(stdout io.Reader) {
	decoder := json.NewDecoder(stdout)
	for {
		var result watchCycle
		if err := decoder.Decode(&result); err != nil {
			w.failures <- err
			return
		}
		select {
		case w.results <- result:
		case <-w.ctx.Done():
			return
		}
	}
}

func (w *jsonWatch) expectCycle(t *testing.T, index int, wantErrors bool) {
	t.Helper()
	select {
	case result := <-w.results:
		if (len(result.Errors) > 0) != wantErrors {
			t.Fatalf("cycle %d unexpected errors: %s", index, fmt.Sprint(result.Errors))
		}
		if !wantErrors && len(result.Files) == 0 {
			t.Fatalf("cycle %d produced no files", index)
		}
	case err := <-w.failures:
		t.Fatalf("cycle %d corrupted stdout: %v; stderr: %s", index, err, w.stderr.String())
	case <-w.ctx.Done():
		t.Fatalf("cycle %d did not finish: %s", index, w.stderr.String())
	}
}

func replaceFile(t *testing.T, path, content string) {
	t.Helper()
	tmp := path + ".tmp"
	writeFile(t, tmp, content)
	noErr(t, os.Rename(tmp, path))
}

func assertHashShifts(t *testing.T, opts appgen.GenerateOptions, prev string, label string) string {
	t.Helper()
	cur := hashGenerateInputs(opts)
	if cur == prev {
		t.Fatalf("%s did not change watch hash", label)
	}
	return cur
}

func TestWatchTracksEnclosingModule(t *testing.T) {
	for _, nested := range []bool{false, true} {
		t.Run(map[bool]string{false: "root", true: "nested"}[nested], func(t *testing.T) {
			root := t.TempDir()
			dir := root
			if nested {
				dir = filepath.Join(root, "tools", "project")
				noErr(t, os.MkdirAll(dir, 0o755))
			}
			config := filepath.Join(dir, "gofastr.settings.yml")
			writeFile(t, config, "version: 1\ncodegen:\n  generators:\n    - name: cli\n")
			opts := appgen.GenerateOptions{ConfigPath: config}
			prev := hashGenerateInputs(opts)
			for _, mod := range []string{"example.com/first", "example.org/renamed"} {
				writeFile(t, filepath.Join(root, "go.mod"), "module "+mod+"\n\ngo 1.27\n")
				prev = assertHashShifts(t, opts, prev, "module "+mod)
			}
			noErr(t, os.Remove(filepath.Join(root, "go.mod")))
			assertHashShifts(t, opts, prev, "module removal")
		})
	}
}

func TestWatchTracksOwnedStyleInputs(t *testing.T) {
	dir := t.TempDir()
	noErr(t, os.Mkdir(filepath.Join(dir, "site"), 0o755))
	config := filepath.Join(dir, "gofastr.settings.yml")
	writeFile(t, config, "version: 1\ncodegen:\n  generators:\n    - name: styles\n      config:\n        patterns: [./site/...]\n")
	opts := appgen.GenerateOptions{ConfigPath: config}
	prev := hashGenerateInputs(opts)
	for _, name := range []string{"card.style.css", "brand.tokens.css"} {
		path := filepath.Join(dir, "site", name)
		for _, content := range []string{".a{color:inherit}", ".a{color:currentColor}"} {
			writeFile(t, path, content)
			prev = assertHashShifts(t, opts, prev, name)
		}
		noErr(t, os.Remove(path))
		prev = assertHashShifts(t, opts, prev, name+" removal")
	}
	writeFile(t, filepath.Join(dir, "outside.style.css"), "ignored")
	if hashGenerateInputs(opts) != prev {
		t.Fatal("style outside configured patterns changed watch hash")
	}
}

func TestWatchHashesCLIOpenAPIDoc(t *testing.T) {
	for _, entry := range []string{"cli", "sdk"} {
		t.Run(entry, func(t *testing.T) {
			dir := cliTempModule(t)
			clitest.WriteSettings(t, dir, "codegen:\n  generators:\n    - name: "+entry+"\n      config:\n        from_openapi: openapi.json\n")
			doc := filepath.Join(dir, "openapi.json")
			writeFile(t, doc, `{"a":1}`)
			before := hashGenerateInputs(appgen.GenerateOptions{})
			writeFile(t, doc, `{"a":2}`)
			assertHashShifts(t, appgen.GenerateOptions{}, before, entry+" OpenAPI doc")
		})
	}
}

func TestWatchHashFollowsEntitiesOnly(t *testing.T) {
	dir := cliTempModule(t)
	opts := appgen.GenerateOptions{}
	before := hashGenerateInputs(opts)
	client := filepath.Join(dir, "entities", "client", "client.go")
	writeFile(t, client, readFileT(t, client)+"\n// rebuilt\n")
	if hashGenerateInputs(opts) != before {
		t.Fatal("rewriting entities/client moved watch hash")
	}
	writeFile(t, filepath.Join(dir, "entities", "NOTES.md"), "notes\n")
	if hashGenerateInputs(opts) != before {
		t.Fatal("non-Go file in entities/ moved watch hash")
	}
	addPostsField(t, dir)
	assertHashShifts(t, opts, before, "entity edit")
}
