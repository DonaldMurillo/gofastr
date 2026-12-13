package appgen

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
)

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
		clitest.WriteTestFile(t, spec, tc.base)
		generationRun(t, GenerateOptions{Spec: spec, json: true})
	}
	switch tc.client {
	case "absent":
		if err := os.Remove(filepath.Join(dir, appClientPath)); err != nil {
			t.Fatal(err)
		}
	case "stale":
		path := filepath.Join(dir, "entities/posts.go")
		source := strings.ReplaceAll(clitest.ReadFile(t, dir, "entities/posts.go"), `"title"`, `"headline"`)
		clitest.WriteTestFile(t, path, source)
	}
	fragment := filepath.Join(dir, "fragment.yml")
	clitest.WriteTestFile(t, fragment, tc.fragment)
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
		t.Fatalf("wrong endpoint report: %s", out)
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
		if !strings.Contains(out, "Would update "+filepath.FromSlash(name)) {
			t.Errorf("missing planned update %s: %s", name, out)
		}
	}
}

func TestGenerationAdditionPreservesOwnedClient(t *testing.T) {
	tc := generationAdditionCase{base: addTestAppSpec("example.com/addtest"), fragment: addFragmentAppSpec(), skipped: true}
	dir, fragment := generationAdditionSetup(t, tc)
	owned := "package client\n\n// application-owned client\n"
	clitest.WriteTestFile(t, filepath.Join(dir, appClientPath), owned)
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
				file := "main.go"
				call := "entities.RegisterAll(fwApp)"
				if missing == "mountGenerated" {
					file = "app.go"
					call = "mountGenerated(fwApp, site, db)"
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
