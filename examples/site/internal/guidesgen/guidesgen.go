// Package guidesgen extracts top-level Go declarations from the site's
// example guide files and packs them into guide_sources.json.gz.
package guidesgen

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
)

// Files lists the site source files whose declarations populate guide_sources.json.gz.
var Files = []string{
	"guide_inputs.go", "guide_choices.go", "guide_forms.go", "guide_layout.go",
	"guide_navigation.go", "guide_feedback.go", "guide_media.go", "guide_recipes.go",
	"guide_search.go", "guide_filters.go", "guide_lists.go", "guide_sortable.go",
	"headless_examples.go", "components.go", "component_index.go",
	"canvas_latency.go", "canvas_pages.go", "screen_canvas.go",
	"workflow.go", "screen_workflow.go",
}

// Extract parses every file in Files under dir and returns a map of top-level
// declaration name to its Go source text.
func Extract(dir string) (map[string]string, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", dir, err)
	}
	defer root.Close()

	sources := make(map[string]string)
	for _, name := range Files {
		data, err := root.ReadFile(name)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", name, err)
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, name, data, parser.SkipObjectResolution)
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", name, err)
		}
		for _, decl := range file.Decls {
			if dname := declarationName(decl); dname != "" {
				sources[dname] = string(data[fset.Position(decl.Pos()).Offset:fset.Position(decl.End()).Offset])
			}
		}
	}
	return sources, nil
}

// EncodeGzip encodes sources as deterministic gzip-compressed JSON.
func EncodeGzip(sources map[string]string) ([]byte, error) {
	raw, err := json.Marshal(sources)
	if err != nil {
		return nil, fmt.Errorf("marshal guide sources: %w", err)
	}
	var buf bytes.Buffer
	zw, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	if err != nil {
		return nil, fmt.Errorf("init gzip writer: %w", err)
	}
	if _, err := zw.Write(raw); err != nil {
		_ = zw.Close()
		return nil, fmt.Errorf("write gzip body: %w", err)
	}
	if err := zw.Close(); err != nil {
		return nil, fmt.Errorf("close gzip writer: %w", err)
	}
	return buf.Bytes(), nil
}

func declarationName(decl ast.Decl) string {
	switch node := decl.(type) {
	case *ast.FuncDecl:
		return node.Name.Name
	case *ast.GenDecl:
		if len(node.Specs) == 0 {
			return ""
		}
		switch spec := node.Specs[0].(type) {
		case *ast.TypeSpec:
			return spec.Name.Name
		case *ast.ValueSpec:
			if len(spec.Names) > 0 {
				return spec.Names[0].Name
			}
		}
	}
	return ""
}
