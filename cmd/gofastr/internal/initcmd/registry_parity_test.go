package initcmd

import (
	"bytes"
	"testing"
	"text/template"
)

func TestEvalStarterTemplateMatchesTextTemplate(t *testing.T) {
	sources, err := template.ParseFS(starterSources, "scaffold/*.tmpl")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"primitive.yml", "main_test.go"} {
		raw, err := starterSources.ReadFile("scaffold/" + name + ".tmpl")
		if err != nil {
			t.Fatal(err)
		}
		for mask := range 8 {
			assertStarterTemplateParity(t, sources, name, string(raw), mask&1 != 0, mask&2 != 0, mask&4 != 0)
		}
	}
}

func assertStarterTemplateParity(t *testing.T, sources *template.Template, name, raw string, ui, fullstack, tests bool) {
	t.Helper()
	var want bytes.Buffer
	opts := struct{ UI, Fullstack, Tests bool }{ui, fullstack, tests}
	if err := sources.ExecuteTemplate(&want, name+".tmpl", opts); err != nil {
		t.Fatal(err)
	}
	got, err := evalStarterTemplate(raw, starterFlags{ui: ui, fullstack: fullstack, tests: tests})
	if err != nil {
		t.Fatalf("%s (%+v): %v", name, opts, err)
	}
	if got != want.String() {
		t.Fatalf("%s (%+v) drifted from text/template:\ngot:\n%q\nwant:\n%q", name, opts, got, want.String())
	}
}
