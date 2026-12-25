package main

//gofastr:test-reads examples/site/guide_inputs.go examples/site/guide_choices.go examples/site/guide_forms.go examples/site/guide_layout.go examples/site/guide_navigation.go examples/site/guide_feedback.go examples/site/guide_media.go examples/site/guide_recipes.go examples/site/guide_search.go examples/site/guide_filters.go examples/site/guide_lists.go examples/site/guide_sortable.go examples/site/headless_examples.go examples/site/components.go examples/site/component_index.go examples/site/canvas_latency.go examples/site/canvas_pages.go examples/site/screen_canvas.go examples/site/workflow.go examples/site/screen_workflow.go

import (
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"testing"
)

func TestGuideSourcesArchiveMatchesGoFiles(t *testing.T) {
	files := []string{
		"guide_inputs.go", "guide_choices.go", "guide_forms.go", "guide_layout.go",
		"guide_navigation.go", "guide_feedback.go", "guide_media.go", "guide_recipes.go",
		"guide_search.go", "guide_filters.go", "guide_lists.go", "guide_sortable.go",
		"headless_examples.go", "components.go", "component_index.go",
		"canvas_latency.go", "canvas_pages.go", "screen_canvas.go",
		"workflow.go", "screen_workflow.go",
	}
	want := make(map[string]string)
	for _, name := range files {
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, name, data, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, decl := range file.Decls {
			if dname := extractGuideDeclaration(decl); dname != "" {
				want[dname] = string(data[fset.Position(decl.Pos()).Offset:fset.Position(decl.End()).Offset])
			}
		}
	}
	got := guideSources()
	if !maps.Equal(got, want) {
		t.Fatalf("guide_sources.json.gz does not match parsed Go declarations (got %d decls, want %d decls); regenerate guide_sources.json.gz", len(got), len(want))
	}
}

func extractGuideDeclaration(decl ast.Decl) string {
	switch node := decl.(type) {
	case *ast.FuncDecl:
		return node.Name.Name
	case *ast.GenDecl:
		switch spec := node.Specs[0].(type) {
		case *ast.TypeSpec:
			return spec.Name.Name
		case *ast.ValueSpec:
			return spec.Names[0].Name
		}
	}
	return ""
}
