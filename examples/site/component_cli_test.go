package main

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/gallery"
	"github.com/DonaldMurillo/gofastr/internal/componentstarter"
)

func TestComponentCLISection(t *testing.T) {
	t.Parallel()
	if got := len(componentstarter.Slugs()); got != len(gallery.Catalog) {
		t.Fatalf("got %d starters for %d gallery pages", got, len(gallery.Catalog))
	}
	for _, entry := range gallery.Catalog {
		page := string((&ComponentShowcaseScreen{Entry: entry}).Render())
		if strings.Count(page, `id="generate"`) != 1 || !strings.Contains(page, "gofastr new component "+entry.Slug) {
			t.Fatalf("%s: expected one CLI section with the component command", entry.Slug)
		}
	}
}
