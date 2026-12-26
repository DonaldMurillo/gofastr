package main

import (
	"bytes"
	"compress/gzip"
	_ "embed"
	"encoding/json"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/internal/memtrim"
)

//go:generate go run ./internal/guidesgen/cmd

//go:embed guide_sources.json.gz
var guideSourcesGZ []byte

var guideSourcesCache memtrim.IdleCache[map[string]string]

func guideSources() map[string]string {
	return *guideSourcesCache.Get(func() *map[string]string {
		zr, err := gzip.NewReader(bytes.NewReader(guideSourcesGZ))
		if err != nil {
			panic("site: open guide_sources.json.gz: " + err.Error())
		}
		defer zr.Close()
		var out map[string]string
		if err := json.NewDecoder(zr).Decode(&out); err != nil {
			panic("site: decode guide_sources.json.gz: " + err.Error())
		}
		return &out
	})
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
