package main

import (
	_ "embed"
	"encoding/json"
	"strings"
	"sync"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/internal/gzembed"
)

//go:generate go run ./internal/guidesgen/cmd

//go:embed guide_sources.json.gz
var guideSourcesGZ []byte

var (
	guideSourcesOnce sync.Once
	guideSourcesVal  map[string]string
)

func guideSources() map[string]string {
	guideSourcesOnce.Do(func() {
		raw := gzembed.Bytes(guideSourcesGZ)
		var out map[string]string
		if err := json.Unmarshal(raw, &out); err != nil {
			panic("site: decode guide_sources.json.gz: " + err.Error())
		}
		guideSourcesVal = out
	})
	return guideSourcesVal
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
