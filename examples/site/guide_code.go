package main

import (
	"embed"
	"go/ast"
	"go/parser"
	"go/token"
	"strings"
	"sync"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

//go:embed guide_inputs.go guide_choices.go guide_forms.go guide_layout.go guide_navigation.go guide_feedback.go guide_media.go guide_recipes.go guide_search.go guide_filters.go guide_lists.go guide_sortable.go headless_examples.go components.go component_index.go canvas_latency.go canvas_pages.go screen_canvas.go workflow.go screen_workflow.go
var guideFiles embed.FS

var guideSources = sync.OnceValue(func() map[string]string {
	entries, err := guideFiles.ReadDir(".")
	if err != nil {
		panic(err)
	}
	sources := make(map[string]string)
	for _, entry := range entries {
		data, err := guideFiles.ReadFile(entry.Name())
		if err != nil {
			panic(err)
		}
		files := token.NewFileSet()
		file, err := parser.ParseFile(files, entry.Name(), data, parser.SkipObjectResolution)
		if err != nil {
			panic(err)
		}
		for _, decl := range file.Decls {
			if name := guideDeclaration(decl); name != "" {
				sources[name] = string(data[files.Position(decl.Pos()).Offset:files.Position(decl.End()).Offset])
			}
		}
	}
	return sources
})

func guideDeclaration(decl ast.Decl) string {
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

func guideCode(names ...string) render.HTML {
	var parts []string
	for _, name := range names {
		source, ok := guideSources()[name]
		if !ok {
			panic("missing component example: " + name)
		}
		parts = append(parts, source)
	}
	return ui.CodeBlock(ui.CodeBlockConfig{
		Filename: "example.go", Language: "go", ShowCopy: true, Scroll: true, Wrap: true,
		Lines: ui.HighlightLines(strings.Join(parts, "\n\n"), "go"),
	})
}
