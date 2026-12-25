package main

//gofastr:test-reads examples/site/guide_inputs.go examples/site/guide_choices.go examples/site/guide_forms.go examples/site/guide_layout.go examples/site/guide_navigation.go examples/site/guide_feedback.go examples/site/guide_media.go examples/site/guide_recipes.go examples/site/guide_search.go examples/site/guide_filters.go examples/site/guide_lists.go examples/site/guide_sortable.go examples/site/headless_examples.go examples/site/components.go examples/site/component_index.go examples/site/canvas_latency.go examples/site/canvas_pages.go examples/site/screen_canvas.go examples/site/workflow.go examples/site/screen_workflow.go

import (
	"maps"
	"testing"

	"github.com/DonaldMurillo/gofastr/examples/site/internal/guidesgen"
)

func TestGuideSourcesArchiveMatchesGoFiles(t *testing.T) {
	want, err := guidesgen.Extract(".")
	if err != nil {
		t.Fatal(err)
	}
	got := guideSources()
	if !maps.Equal(got, want) {
		t.Fatalf("guide_sources.json.gz does not match parsed Go declarations (got %d decls, want %d decls); run: go generate ./examples/site", len(got), len(want))
	}
}
