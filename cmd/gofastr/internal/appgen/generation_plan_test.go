package appgen

import (
	"encoding/json"
	"errors"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/codegen"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestForcedGenerationUsesOnlyTheNewSpec(t *testing.T) {
	replacement := strings.NewReplacer("api_prefix: v1", "api_prefix: v2", "/account", "/identity", "/signin", "/login", "/home", "/welcome", "posts", "articles").Replace(addShellProjectSpec)
	want := generationPlanSnapshot(t, "", replacement)
	got := generationPlanSnapshot(t, addShellProjectSpec, replacement)
	for name, expected := range want {
		if got[name] != expected {
			t.Errorf("forced generation leaked the previous project's declarations into %s", name)
		}
	}
}

func TestGenerationExplicitDotOutputUsesModuleRoot(t *testing.T) {
	dir, spec := clitest.AddSetup(t, addShellProjectSpec)
	clitest.CovT_capStdout(t, func() {
		GenerateFromAppSpec(GenerateOptions{Spec: spec, outputDir: ".", outputSet: true, json: true})
	})
	assertContains(t, clitest.ReadFile(t, dir, "main.go"), "package main")
}

func TestGenerationReportsModuleSetup(t *testing.T) {
	old := cli.Version
	cli.Version = "dev"
	t.Cleanup(func() { cli.Version = old })
	stubBuildInfo(t, nil)
	for _, module := range []bool{false, true} {
		t.Run(map[bool]string{false: "new-module", true: "existing-module"}[module], func(t *testing.T) {
			dir := t.TempDir()
			clitest.CovT_chdir(t, dir)
			spec := filepath.Join(dir, "gofastr.yml")
			mustWriteFile(t, spec, addShellProjectSpec)
			if module {
				mustWriteFile(t, filepath.Join(dir, "go.mod"), "module example.com/addtest\n\ngo 1.27\n")
			}
			out := clitest.CovT_capStdout(t, func() { GenerateFromAppSpec(GenerateOptions{Spec: spec}) })
			if strings.Contains(out, "go mod init") == module {
				t.Fatalf("wrong module setup advice: %s", out)
			}
			get, tidy := strings.Index(out, "go get "), strings.Index(out, "go mod tidy")
			if get < 0 || tidy <= get {
				t.Fatalf("framework pin must precede tidy: %s", out)
			}
			assertContains(t, out, "the module root")
		})
	}
}

func TestGenerationReportsUnavailableFonts(t *testing.T) {
	stubFontFetcher(t, func(string) ([]byte, error) { return nil, errors.New("offline") })
	source := strings.Replace(addShellProjectSpec, "  name: AddTest", "  name: AddTest\n  theme:\n    font_heading: Proof Offline Heading", 1)
	_, spec := clitest.AddSetup(t, source)
	out := clitest.CovT_capStdout(t, func() { GenerateFromAppSpec(GenerateOptions{Spec: spec, dryRun: true}) })
	assertContains(t, out, "could not fetch 1 webfont", "proof-offline-heading.woff2")
}

func TestGenerationWarningsMatchAppConfiguration(t *testing.T) {
	_, spec := clitest.AddSetup(t, addShellProjectSpec)
	out := clitest.CovT_capStdout(t, func() { GenerateFromAppSpec(GenerateOptions{Spec: spec, dryRun: true}) })
	assertContains(t, out, "app.auth runs in dev mode")
	assertNotContains(t, out, "could not fetch 0 webfont")
}

func TestGenerationReportsPinnedFramework(t *testing.T) {
	old := cli.Version
	cli.Version = "0.39.1"
	t.Cleanup(func() { cli.Version = old })
	dir, spec := clitest.AddSetup(t, addShellProjectSpec)
	mustWriteFile(t, filepath.Join(dir, "go.mod"), "module example.com/addtest\n\ngo 1.27\n")
	out := clitest.CovT_capStdout(t, func() { GenerateFromAppSpec(GenerateOptions{Spec: spec}) })
	assertContains(t, clitest.ReadFile(t, dir, "go.mod"), "github.com/DonaldMurillo/gofastr v0.39.1")
	assertContains(t, out, "Pinned github.com/DonaldMurillo/gofastr v0.39.1")
	assertNotContains(t, out, "go get ")
}

func generationPlanSnapshot(t *testing.T, initial, replacement string) map[string]string {
	t.Helper()
	dir, spec := clitest.AddSetup(t, replacement)
	if initial != "" {
		mustWriteFile(t, spec, initial)
		clitest.CovT_capStdout(t, func() { GenerateFromAppSpec(GenerateOptions{Spec: spec, json: true}) })
		mustWriteFile(t, spec, replacement)
	}
	clitest.CovT_capStdout(t, func() { GenerateFromAppSpec(GenerateOptions{Spec: spec, json: true, force: initial != ""}) })
	files := map[string]string{}
	for _, name := range []string{"main.go", "app.go", "entities/register.go", "screen_signin.go", "screen_home.go", "screen_dash.go"} {
		files[name] = clitest.ReadFile(t, dir, name)
	}
	return files
}

const generationPublishEndpoint = `endpoints:
  - name: publish_post
    entity: posts
    method: POST
    path: "{id}/publish"
    handler: entities/posts_endpoints.go#PublishPost
`

const generationArchiveEndpoint = `endpoints:
  - name: archive_post
    entity: posts
    method: POST
    path: "{id}/archive"
    handler: entities/archive.go#ArchivePost
`

type generationAdditionCase struct {
	name, base, fragment, client string
	updated                      []string
	skipped                      bool
}

func generationAdditionCases() []generationAdditionCase {
	base := addTestAppSpec("example.com/addtest")
	return []generationAdditionCase{
		{"entity", base, addFragmentAppSpec(), "", []string{appClientPath}, true},
		{"screen", base, addScreenFragment(), "stale", nil, true},
		{"first-endpoint", base, generationPublishEndpoint, "", []string{"gofastr.settings.yml", appClientPath}, true},
		{"another-endpoint", base + generationPublishEndpoint, generationArchiveEndpoint, "", []string{"gofastr.settings.yml", AppEndpointsPath, appClientPath}, true},
		{"absent-client", base, addFragmentAppSpec(), "absent", nil, true},
		{"empty-project", "", addShellProjectSpec, "", nil, false},
	}
}

func TestGenerationAdditionDryRunPlan(t *testing.T) {
	for _, tc := range generationAdditionCases() {
		t.Run(tc.name, func(t *testing.T) {
			for _, asJSON := range []bool{false, true} {
				t.Run(map[bool]string{false: "text", true: "json"}[asJSON], func(t *testing.T) {
					dir, fragment := generationAdditionSetup(t, tc)
					before := generationTree(t, dir)
					out := generationRun(t, GenerateOptions{Spec: fragment, add: true, dryRun: true, json: asJSON})
					if !reflect.DeepEqual(before, generationTree(t, dir)) {
						t.Fatal("--add --dry-run changed project files or permissions")
					}
					generationAssertAdditionReport(t, tc, out, true, asJSON)
				})
			}
		})
	}
}

func TestGenerationAdditionPublishedPlan(t *testing.T) {
	for _, tc := range generationAdditionCases() {
		t.Run(tc.name, func(t *testing.T) {
			for _, asJSON := range []bool{false, true} {
				t.Run(map[bool]string{false: "text", true: "json"}[asJSON], func(t *testing.T) {
					dir, fragment := generationAdditionSetup(t, tc)
					before := generationTree(t, dir)
					out := generationRun(t, GenerateOptions{Spec: fragment, add: true, json: asJSON})
					generationAssertAdditionReport(t, tc, out, false, asJSON)
					if tc.client == "stale" && generationTree(t, dir)[appClientPath] != before[appClientPath] {
						t.Fatal("screen-only addition rebuilt an unrelated stale client")
					}
					if !clitest.FileExists(dir, "main.go") {
						t.Fatal("addition failed to publish the project")
					}
				})
			}
		})
	}
}

func generationAdditionSetup(t *testing.T, tc generationAdditionCase) (string, string) {
	t.Helper()
	dir, spec := clitest.AddSetup(t, addTestAppSpec("example.com/addtest"))
	if tc.base != "" {
		mustWriteFile(t, spec, tc.base)
		generationRun(t, GenerateOptions{Spec: spec, json: true})
	}
	switch tc.client {
	case "absent":
		mustNoErr(t, os.Remove(filepath.Join(dir, appClientPath)))
	case "stale":
		path := filepath.Join(dir, "entities/posts.go")
		source := strings.ReplaceAll(clitest.ReadFile(t, dir, "entities/posts.go"), `"title"`, `"headline"`)
		mustWriteFile(t, path, source)
	}
	fragment := filepath.Join(dir, "fragment.yml")
	mustWriteFile(t, fragment, tc.fragment)
	return dir, fragment
}

func generationAssertAdditionReport(t *testing.T, tc generationAdditionCase, out string, dryRun, asJSON bool) {
	t.Helper()
	if asJSON {
		generationAssertAdditionJSON(t, tc, out)
		return
	}
	if dryRun {
		generationAssertAdditionPreview(t, tc, out)
		return
	}
	if !strings.Contains(out, "Added ") || strings.Contains(out, "Skipped existing files:") != tc.skipped {
		t.Fatalf("wrong written/skipped report: %s", out)
	}
	if strings.Contains(out, "Added the fragment's endpoints") != strings.Contains(tc.fragment, "endpoints:") {
		t.Fatalf("endpoint report mismatch: %s", out)
	}
}

func generationAssertAdditionJSON(t *testing.T, tc generationAdditionCase, out string) {
	t.Helper()
	var doc struct {
		Files   []generatedFileJSON `json:"files"`
		Skipped []string            `json:"skipped_existing"`
		Updated []string            `json:"updated"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("not one JSON document: %v: %s", err, out)
	}
	got, want := slices.Clone(doc.Updated), slices.Clone(tc.updated)
	for i := range want {
		want[i] = filepath.FromSlash(want[i])
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("updated = %v, want %v: %s", got, want, out)
	}
	if (len(doc.Skipped) > 0) != tc.skipped || len(doc.Files) == 0 {
		t.Fatalf("wrong written/skipped files: %s", out)
	}
	for _, name := range doc.Updated {
		if slices.Contains(doc.Skipped, name) {
			t.Errorf("%s reported both updated and skipped", name)
		}
		for _, file := range doc.Files {
			if file.Path == name {
				t.Errorf("%s reported both written and updated", name)
			}
		}
	}
}

func generationAssertAdditionPreview(t *testing.T, tc generationAdditionCase, out string) {
	t.Helper()
	if !strings.Contains(out, "Would add ") || strings.Contains(out, "Would skip ") != tc.skipped {
		t.Fatalf("wrong dry-run add/skip report: %s", out)
	}
	if strings.Count(out, "Would update ") != len(tc.updated) {
		t.Fatalf("wrong number of planned updates: %s", out)
	}
	for _, name := range tc.updated {
		assertContains(t, out, "Would update "+filepath.FromSlash(name))
	}
}

func TestGenerationAdditionPreservesOwnedClient(t *testing.T) {
	tc := generationAdditionCase{base: addTestAppSpec("example.com/addtest"), fragment: addFragmentAppSpec(), skipped: true}
	dir, fragment := generationAdditionSetup(t, tc)
	owned := "package client\n\n// application-owned client\n"
	mustWriteFile(t, filepath.Join(dir, appClientPath), owned)
	preview := generationRun(t, GenerateOptions{Spec: fragment, add: true, dryRun: true, json: true})
	generationAssertAdditionJSON(t, tc, preview)
	out := generationRun(t, GenerateOptions{Spec: fragment, add: true, json: true})
	generationAssertAdditionJSON(t, tc, out)
	if got := clitest.ReadFile(t, dir, appClientPath); got != owned {
		t.Fatal("entity addition replaced the owned client")
	}
}

func TestGenerationAdditionWiringWarningsMatchNewFiles(t *testing.T) {
	for _, tc := range []struct{ name, fragment, missing, want string }{
		{"wired-entity", addFragmentAppSpec(), "", ""},
		{"wired-screen", addScreenFragment(), "", ""},
		{"entity-missing-mount", addFragmentAppSpec(), "mountGenerated", ""},
		{"screen-missing-register", addScreenFragment(), "entities.RegisterAll", ""},
		{"entity-missing-register", addFragmentAppSpec(), "entities.RegisterAll", "entities.RegisterAll"},
		{"screen-missing-mount", addScreenFragment(), "mountGenerated", "mountGenerated"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			generationCheckWiringWarning(t, tc.fragment, tc.missing, tc.want)
		})
	}
}

func generationCheckWiringWarning(t *testing.T, fragment, missing, want string) {
	t.Helper()
	for _, asJSON := range []bool{false, true} {
		t.Run(map[bool]string{false: "text", true: "json"}[asJSON], func(t *testing.T) {
			dir, spec := generationAdditionSetup(t, generationAdditionCase{base: addTestAppSpec("example.com/addtest"), fragment: fragment})
			if missing != "" {
				file, call := "main.go", "entities.RegisterAll(fwApp)"
				if missing == "mountGenerated" {
					file, call = "app.go", "mountGenerated(fwApp, site, db)"
				}
				stripLine(t, dir, file, call)
			}
			out := generationRun(t, GenerateOptions{Spec: spec, add: true, json: asJSON})
			generationAssertWiringWarning(t, out, want, asJSON)
		})
	}
}

func generationAssertWiringWarning(t *testing.T, out, want string, asJSON bool) {
	t.Helper()
	if asJSON && !json.Valid([]byte(out)) {
		t.Fatalf("wiring warning corrupted JSON: %s", out)
	}
	for _, call := range []string{"entities.RegisterAll", "mountGenerated"} {
		expected := !asJSON && want == call
		if strings.Contains(out, "never calls "+call) != expected {
			t.Fatalf("wrong %s warning (want %v): %s", call, expected, out)
		}
	}
}

func generationRun(t *testing.T, options GenerateOptions) string {
	t.Helper()
	var code int
	out := clitest.CovT_capStdout(t, func() {
		code = clitest.CovT_capExit(t, func() { GenerateFromAppSpec(options) })
	})
	if code > 0 {
		t.Fatalf("generation exited %d: %s", code, out)
	}
	return out
}

func generationTree(t *testing.T, root string) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		info, err := entry.Info()
		if err != nil {
			return err
		}
		files[rel] = info.Mode().String()
		if entry.IsDir() {
			return nil
		}
		body, err := os.ReadFile(path)
		files[rel] += string(body)
		return err
	})
	mustNoErr(t, err)
	return files
}

func TestGenerationEmptyAdditionKeepsDeclaredShell(t *testing.T) {
	want := generationPlanSnapshot(t, "", addShellProjectSpec)
	dir, spec := clitest.AddSetup(t, addShellProjectSpec)
	generationRun(t, GenerateOptions{Spec: spec, add: true, json: true})
	for name, expected := range want {
		if got := clitest.ReadFile(t, dir, name); got != expected {
			t.Errorf("empty-project --add lost its declared app or shell in %s", name)
		}
	}
}

func TestGenerationAuthWarningsOnlyInDevMode(t *testing.T) {
	for _, tc := range []struct{ name, source string }{
		{"disabled", strings.Replace(addShellProjectSpec, "enabled: true", "enabled: false", 1)},
		{"production", strings.Replace(addShellProjectSpec, "dev_mode: true", "dev_mode: false\n    jwt_secret: test-production-secret", 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, spec := clitest.AddSetup(t, tc.source)
			assertNotContains(t, generationRun(t, GenerateOptions{Spec: spec, dryRun: true}), "app.auth runs in dev mode")
		})
	}
}

func TestGenerationOfflineFontsKeepJSON(t *testing.T) {
	stubFontFetcher(t, func(string) ([]byte, error) { return nil, errors.New("offline") })
	source := strings.Replace(addShellProjectSpec, "  name: AddTest", "  name: AddTest\n  theme:\n    font_heading: Proof Offline Heading", 1)
	_, spec := clitest.AddSetup(t, source)
	out := generationRun(t, GenerateOptions{Spec: spec, json: true, dryRun: true})
	var doc struct {
		Files []generatedFileJSON `json:"files"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil || len(doc.Files) == 0 {
		t.Fatalf("font warning corrupted the JSON document: %v\n%s", err, out)
	}
}

func TestGenerationAdditionRefusesInvalidSettings(t *testing.T) {
	dir, spec := clitest.AddSetup(t, addTestAppSpec("example.com/addtest"))
	generationRun(t, GenerateOptions{Spec: spec, json: true})
	mustWriteFile(t, filepath.Join(dir, "gofastr.settings.yml"), "endpoints: invalid\n")
	fragment := filepath.Join(dir, "fragment.yml")
	mustWriteFile(t, fragment, addFragmentAppSpec())
	before := generationTree(t, dir)
	assertGenerateJSONError(t, func() { GenerateFromAppSpec(GenerateOptions{Spec: fragment, add: true, dryRun: true, json: true}) })
	if !reflect.DeepEqual(before, generationTree(t, dir)) {
		t.Fatal("refused dry run changed project files")
	}
}

func TestGenerationAdditionInitLayoutDiagnostic(t *testing.T) {
	dir, spec := clitest.AddSetup(t, addTestAppSpec("example.com/addtest"))
	mustWriteFile(t, filepath.Join(dir, "screens.go"), "package main\n")
	mustWriteFile(t, filepath.Join(dir, "screens_register.go"), "package main\n")
	code, out := capExitOut(t, func() { GenerateFromAppSpec(GenerateOptions{Spec: spec, add: true}) })
	if code != 1 {
		t.Fatalf("want exit 1, got %d: %s", code, out)
	}
	assertContains(t, out, "gofastr init", "entities/entities.go", "site.Register")
}

func TestGenerationAdditionContinuesEditedEntityOrders(t *testing.T) {
	dir, spec := clitest.AddSetup(t, addTestAppSpec("example.com/addtest"))
	generationRun(t, GenerateOptions{Spec: spec, json: true})
	for i, name := range []string{"posts", "tags"} {
		path := filepath.Join(dir, "entities", name+".go")
		source := strings.Replace(clitest.ReadFile(t, dir, "entities/"+name+".go"), "registrar{order: "+strconv.Itoa(i), "registrar{order: "+strconv.Itoa(10+i), 1)
		mustWriteFile(t, path, source)
	}
	fragment := filepath.Join(dir, "fragment.yml")
	mustWriteFile(t, fragment, addFragmentAppSpec())
	generationRun(t, GenerateOptions{Spec: fragment, add: true, json: true})
	assertContains(t, clitest.ReadFile(t, dir, "entities/comments.go"), "registrar{order: 12")
}

func TestGenerationAdditionReportsPlannedCollision(t *testing.T) {
	clitest.CovT_chdir(t, t.TempDir())
	g := appSpecGeneration{options: GenerateOptions{json: true}, writeRoot: ".", written: []GeneratedFile{
		{Name: "entities/same.go", Content: "package entities\n"},
		{Name: "entities/same.go", Content: "package entities\nconst conflicting = true\n"},
	}}
	assertGenerateJSONError(t, g.writeAddedFiles)
}

func TestGenerationAdditionReportsBlockedEntityDirectory(t *testing.T) {
	dir, spec := clitest.AddSetup(t, addTestAppSpec("example.com/addtest"))
	mustWriteFile(t, filepath.Join(dir, "entities"), "owned regular file")
	assertGenerateJSONError(t, func() { GenerateFromAppSpec(GenerateOptions{Spec: spec, add: true, json: true}) })
	if got := clitest.ReadFile(t, dir, "entities"); got != "owned regular file" {
		t.Fatal("failed write clobbered the blocking file")
	}
}

func TestGenerationForceNamesEditedFiles(t *testing.T) {
	dir, spec := clitest.AddSetup(t, addShellProjectSpec)
	generationRun(t, GenerateOptions{Spec: spec, json: true})
	mustWriteFile(t, filepath.Join(dir, "main.go"), clitest.ReadFile(t, dir, "main.go")+"\n// owned edit\n")
	assertContains(t, generationRun(t, GenerateOptions{Spec: spec, force: true}), "edited since they were generated", "main.go")
}

func TestGenerationConflictContextMatchesExistingFiles(t *testing.T) {
	for _, existing := range []bool{false, true} {
		t.Run(map[bool]string{false: "directory", true: "owned-file"}[existing], func(t *testing.T) {
			dir, spec := clitest.AddSetup(t, addTestAppSpec("example.com/addtest"))
			if existing {
				mustWriteFile(t, filepath.Join(dir, "main.go"), "package main\n")
			} else if err := os.Mkdir(filepath.Join(dir, "main.go"), 0700); err != nil {
				t.Fatal(err)
			}
			var code int
			out := clitest.CovT_capOutput(t, func() { code = clitest.CovT_capExit(t, func() { GenerateFromAppSpec(GenerateOptions{Spec: spec}) }) })
			if code != 1 || strings.Contains(out, "Already there:") != existing || strings.Contains(out, "with no gofastr marker") != existing {
				t.Fatalf("wrong conflict context: exit %d: %s", code, out)
			}
			assertNotContains(t, out, "→ \n")
		})
	}
}

func TestGenerationRetiredFilesRemovedOnlyWithForce(t *testing.T) {
	for _, force := range []bool{false, true} {
		t.Run(map[bool]string{false: "ordinary", true: "force"}[force], func(t *testing.T) {
			dir, spec := clitest.AddSetup(t, addTestAppSpec("example.com/addtest"))
			mustWriteFile(t, filepath.Join(dir, "resource_test.go"), "// Code generated by gofastr.\npackage main\n")
			generationRun(t, GenerateOptions{Spec: spec, force: force, json: true})
			if clitest.FileExists(dir, "resource_test.go") == force {
				t.Fatalf("retired file cleanup ignored force=%v", force)
			}
		})
	}
}

func TestGenerationDevCommandMatchesOutputDirectory(t *testing.T) {
	for output, word := range map[string]string{"": "", ".": "", "generated/app": "generated/app", "my app;echo surprise": "'my app;echo surprise'"} {
		t.Run("output="+output, func(t *testing.T) {
			_, spec := clitest.AddSetup(t, addTestAppSpec("example.com/addtest"))
			out := generationRun(t, GenerateOptions{Spec: spec, outputDir: output, outputSet: true})
			want := "gofastr dev"
			if word != "" {
				want += " --dir " + word
				assertContains(t, out, "gofastr verify --root "+word+" ")
			}
			assertContains(t, out, want+" ")
			if strings.Contains(out, "gofastr dev --dir ") != (word != "") {
				t.Errorf("unexpected --dir advice in output: %s", out)
			}
		})
	}
}

func TestGenerationModuleCollisionAvoidsInvalidInitAdvice(t *testing.T) {
	source := strings.ReplaceAll(addTestAppSpec("example.com/addtest"), "example.com/addtest", "github.com/DonaldMurillo/gofastr")
	dir := t.TempDir()
	clitest.CovT_chdir(t, dir)
	spec := filepath.Join(dir, "app.yml")
	mustWriteFile(t, spec, source)
	out := generationRun(t, GenerateOptions{Spec: spec})
	assertContains(t, out, "set app.module to a path you own first")
	assertNotContains(t, out, "go mod init github.com/DonaldMurillo/gofastr")
}

func TestConfigRefusesScaffoldGenerators(t *testing.T) {
	t.Parallel()
	for _, g := range Generators {
		cfg := codegen.CodegenConfig{Generators: []codegen.GeneratorConfig{{Name: "sdk"}, {Name: g.Name}}}
		err := checkConfigGenerators(cfg)
		if g.Kind == DerivedKind {
			if err != nil {
				t.Errorf("derived %q refused: %v", g.Name, err)
			}
			continue
		}
		assertErrContains(t, err, g.Name, "codegen.generators[1]", "gofastr generate "+g.Name, "scaffold")
	}
}

func TestScaffoldGeneratorsAreExactlyTheOwnedWriters(t *testing.T) {
	t.Parallel()
	var scaffold []string
	for _, g := range Generators {
		if g.Kind == ScaffoldKind {
			scaffold = append(scaffold, g.Name)
		}
	}
	if want := []string{"app", "entity", "screen", "package"}; !reflect.DeepEqual(scaffold, want) {
		t.Errorf("scaffold generators = %v, want %v", scaffold, want)
	}
	for _, name := range []string{"app", "entity", "screen", "package"} {
		if checkConfigGenerators(codegen.CodegenConfig{Generators: []codegen.GeneratorConfig{{Name: name}}}) == nil {
			t.Errorf("a codegen config listing %q was accepted", name)
		}
	}
}

func TestConfigAllowsExtensionNamedLikeScaffold(t *testing.T) {
	t.Parallel()
	mustNoErr(t, checkConfigGenerators(codegen.CodegenConfig{Generators: []codegen.GeneratorConfig{{Name: "app", Extension: "my-app-gen"}}}))
}

func TestStylesEntriesSplitFromEngine(t *testing.T) {
	t.Parallel()
	gens := []codegen.GeneratorConfig{
		{Name: "sdk"},
		{Name: "styles", Config: map[string]any{"patterns": []any{"./ui/...", "./site"}}},
		{Name: "custom/reports", Extension: "reports", Output: "reports"},
		{Name: "styles"},
		{Name: "styles", Extension: "my-styles"},
	}
	engine, patterns, err := splitStylesEntries(gens)
	mustNoErr(t, err)
	var names []string
	for _, g := range engine {
		names = append(names, g.Name+"/"+g.Extension)
	}
	if want := []string{"sdk/", "custom/reports/reports", "styles/my-styles"}; !reflect.DeepEqual(names, want) {
		t.Fatalf("engine = %v, want %v", names, want)
	}
	if want := [][]string{{"./ui/...", "./site"}, {}}; !reflect.DeepEqual(patterns, want) {
		t.Fatalf("patterns = %#v, want %#v", patterns, want)
	}
	if _, patterns, err = splitStylesEntries([]codegen.GeneratorConfig{{Name: "sdk"}}); err != nil || patterns != nil {
		t.Fatalf("no styles entry: patterns = %#v, err = %v", patterns, err)
	}
}

func TestStylesEntryRejectsBadConfig(t *testing.T) {
	t.Parallel()
	for name, gen := range map[string]codegen.GeneratorConfig{
		"output":      {Name: "styles", Output: "gen"},
		"source":      {Name: "styles", Source: codegen.SourceConfig{Type: "json_file"}},
		"unknown key": {Name: "styles", Config: map[string]any{"pattern": []any{"./..."}}},
		"not a list":  {Name: "styles", Config: map[string]any{"patterns": "./..."}},
		"not strings": {Name: "styles", Config: map[string]any{"patterns": []any{3}}},
		"blank":       {Name: "styles", Config: map[string]any{"patterns": []any{" "}}},
		"flag":        {Name: "styles", Config: map[string]any{"patterns": []any{"--help"}}},
	} {
		if _, _, err := splitStylesEntries([]codegen.GeneratorConfig{gen}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestGenerateConfigScaffoldExits(t *testing.T) {
	dir := t.TempDir()
	clitest.CovT_chdir(t, dir)
	writeCodegenConfig(t, dir, "    - name: app\n")
	var code int
	out := clitest.CovT_capOutput(t, func() { code = clitest.CovT_capExit(t, func() { GenerateProject(nil) }) })
	if code != 1 || !strings.Contains(out, "`gofastr generate app`") {
		t.Fatalf("exit %d, output:\n%s", code, out)
	}
}

func TestGenerateStylesOnlyDryRun(t *testing.T) {
	dir := t.TempDir()
	clitest.CovT_chdir(t, dir)
	writeCodegenConfig(t, dir, "    - name: styles\n")
	var code int
	out := clitest.CovT_capOutput(t, func() { code = clitest.CovT_capExit(t, func() { GenerateProject([]string{"--dry-run"}) }) })
	if code != -1 || !strings.Contains(out, "styles has no dry run") {
		t.Fatalf("exit %d, output:\n%s", code, out)
	}
	out = clitest.CovT_capOutput(t, func() { code = clitest.CovT_capExit(t, func() { GenerateProject([]string{"--dry-run", "--json"}) }) })
	if code != 1 || !strings.Contains(out, "no dry run") {
		t.Fatalf("--json: exit %d, output:\n%s", code, out)
	}
}

func writeCodegenConfig(t *testing.T, dir, generatorsYAML string) {
	t.Helper()
	mustWriteFile(t, filepath.Join(dir, "gofastr.settings.yml"), "version: 1\ncodegen:\n  output: gen\n  generators:\n"+generatorsYAML)
}
