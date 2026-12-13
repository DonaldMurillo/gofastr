package appgen

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
)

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
	if err != nil {
		t.Fatal(err)
	}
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
			out := generationRun(t, GenerateOptions{Spec: spec, dryRun: true})
			if strings.Contains(out, "app.auth runs in dev mode") {
				t.Fatalf("spurious dev-mode warning: %s", out)
			}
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
	clitest.WriteTestFile(t, filepath.Join(dir, "gofastr.settings.yml"), "endpoints: invalid\n")
	fragment := filepath.Join(dir, "fragment.yml")
	clitest.WriteTestFile(t, fragment, addFragmentAppSpec())
	before := generationTree(t, dir)
	assertGenerateJSONError(t, func() { GenerateFromAppSpec(GenerateOptions{Spec: fragment, add: true, dryRun: true, json: true}) })
	if !reflect.DeepEqual(before, generationTree(t, dir)) {
		t.Fatal("refused dry run changed project files")
	}
}

func TestGenerationAdditionInitLayoutDiagnostic(t *testing.T) {
	dir, spec := clitest.AddSetup(t, addTestAppSpec("example.com/addtest"))
	clitest.WriteTestFile(t, filepath.Join(dir, "screens.go"), "package main\n")
	clitest.WriteTestFile(t, filepath.Join(dir, "screens_register.go"), "package main\n")
	var code int
	out := clitest.CovT_capOutput(t, func() {
		code = clitest.CovT_capExit(t, func() { GenerateFromAppSpec(GenerateOptions{Spec: spec, add: true}) })
	})
	if code != 1 || !strings.Contains(out, "gofastr init") || !strings.Contains(out, "entities/entities.go") || !strings.Contains(out, "site.Register") {
		t.Fatalf("init layout lost its specific repair advice: exit %d: %s", code, out)
	}
}

func TestGenerationAdditionContinuesEditedEntityOrders(t *testing.T) {
	dir, spec := clitest.AddSetup(t, addTestAppSpec("example.com/addtest"))
	generationRun(t, GenerateOptions{Spec: spec, json: true})
	for i, name := range []string{"posts", "tags"} {
		path := filepath.Join(dir, "entities", name+".go")
		source := clitest.ReadFile(t, dir, "entities/"+name+".go")
		source = strings.Replace(source, "registrar{order: "+strconv.Itoa(i), "registrar{order: "+strconv.Itoa(10+i), 1)
		clitest.WriteTestFile(t, path, source)
	}
	fragment := filepath.Join(dir, "fragment.yml")
	clitest.WriteTestFile(t, fragment, addFragmentAppSpec())
	generationRun(t, GenerateOptions{Spec: fragment, add: true, json: true})
	if source := clitest.ReadFile(t, dir, "entities/comments.go"); !strings.Contains(source, "registrar{order: 12") {
		t.Fatalf("new entity order ignores the project's edited ordering: %s", source)
	}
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
	clitest.WriteTestFile(t, filepath.Join(dir, "entities"), "owned regular file")
	assertGenerateJSONError(t, func() { GenerateFromAppSpec(GenerateOptions{Spec: spec, add: true, json: true}) })
	if got := clitest.ReadFile(t, dir, "entities"); got != "owned regular file" {
		t.Fatal("failed write clobbered the blocking file")
	}
}

func TestGenerationForceNamesEditedFiles(t *testing.T) {
	dir, spec := clitest.AddSetup(t, addShellProjectSpec)
	generationRun(t, GenerateOptions{Spec: spec, json: true})
	clitest.WriteTestFile(t, filepath.Join(dir, "main.go"), clitest.ReadFile(t, dir, "main.go")+"\n// owned edit\n")
	out := generationRun(t, GenerateOptions{Spec: spec, force: true})
	if !strings.Contains(out, "edited since they were generated") || !strings.Contains(out, "main.go") {
		t.Fatalf("force failed to name discarded edits: %s", out)
	}
}

func TestGenerationConflictContextMatchesExistingFiles(t *testing.T) {
	for _, existing := range []bool{false, true} {
		t.Run(map[bool]string{false: "directory", true: "owned-file"}[existing], func(t *testing.T) {
			dir, spec := clitest.AddSetup(t, addTestAppSpec("example.com/addtest"))
			if existing {
				clitest.WriteTestFile(t, filepath.Join(dir, "main.go"), "package main\n")
			} else if err := os.Mkdir(filepath.Join(dir, "main.go"), 0700); err != nil {
				t.Fatal(err)
			}
			var code int
			out := clitest.CovT_capOutput(t, func() { code = clitest.CovT_capExit(t, func() { GenerateFromAppSpec(GenerateOptions{Spec: spec}) }) })
			if code != 1 || strings.Contains(out, "Already there:") != existing {
				t.Fatalf("wrong conflict context: exit %d: %s", code, out)
			}
			if strings.Contains(out, "→ \n") {
				t.Fatalf("empty conflict context printed a blank status line: %s", out)
			}
			if strings.Contains(out, "with no gofastr marker") != existing {
				t.Fatalf("missing owned-code context: %s", out)
			}
		})
	}
}

func TestGenerationRetiredFilesRemovedOnlyWithForce(t *testing.T) {
	for _, force := range []bool{false, true} {
		t.Run(map[bool]string{false: "ordinary", true: "force"}[force], func(t *testing.T) {
			dir, spec := clitest.AddSetup(t, addTestAppSpec("example.com/addtest"))
			clitest.WriteTestFile(t, filepath.Join(dir, "resource_test.go"), "// Code generated by gofastr.\npackage main\n")
			generationRun(t, GenerateOptions{Spec: spec, force: force, json: true})
			if clitest.FileExists(dir, "resource_test.go") == force {
				t.Fatalf("retired file cleanup ignored force=%v", force)
			}
		})
	}
}

func TestGenerationDevCommandMatchesOutputDirectory(t *testing.T) {
	for _, output := range []string{"", ".", "generated/app"} {
		t.Run("output="+output, func(t *testing.T) {
			_, spec := clitest.AddSetup(t, addTestAppSpec("example.com/addtest"))
			out := generationRun(t, GenerateOptions{Spec: spec, outputDir: output, outputSet: true})
			want := "gofastr dev"
			if output == "generated/app" {
				want += " --dir generated/app"
			}
			if !strings.Contains(out, want+" ") || strings.Contains(out, "gofastr dev --dir ") != (output == "generated/app") {
				t.Fatalf("wrong dev command for %q: %s", output, out)
			}
		})
	}
}

func TestGenerationModuleCollisionAvoidsInvalidInitAdvice(t *testing.T) {
	source := strings.ReplaceAll(addTestAppSpec("example.com/addtest"), "example.com/addtest", "github.com/DonaldMurillo/gofastr")
	dir := t.TempDir()
	clitest.CovT_chdir(t, dir)
	spec := filepath.Join(dir, "app.yml")
	clitest.WriteTestFile(t, spec, source)
	out := generationRun(t, GenerateOptions{Spec: spec})
	if !strings.Contains(out, "set app.module to a path you own first") || strings.Contains(out, "go mod init github.com/DonaldMurillo/gofastr") {
		t.Fatalf("module collision produced invalid setup advice: %s", out)
	}
}
