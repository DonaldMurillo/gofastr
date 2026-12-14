package main

import (
	"maps"

	"github.com/DonaldMurillo/gofastr/core/render"
)

var componentGuides = func() map[string]componentGuide {
	guides := make(map[string]componentGuide)
	for _, group := range []map[string]componentGuide{inputGuides, choiceGuides, formGuides, layoutGuides, navigationGuides, tableGuides, feedbackGuides, mediaGuides, recipeGuides} {
		maps.Copy(guides, group)
	}
	return guides
}()

type componentGuide struct {
	Use      string
	Notes    string
	Related  []string
	Examples []componentExample
}

type componentExample struct {
	Title       string
	Description string
	Demo        func() render.HTML
}
