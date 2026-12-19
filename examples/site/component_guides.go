package main

import (
	"context"
	"maps"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

var componentGuides = func() map[string]componentGuide {
	guides := make(map[string]componentGuide)
	for _, group := range []map[string]componentGuide{inputGuides, choiceGuides, formGuides, layoutGuides, navigationGuides, tableGuides, feedbackGuides, mediaGuides, recipeGuides} {
		maps.Copy(guides, group)
	}
	return guides
}()

type componentGuide struct {
	Wide     bool
	Use      string
	Notes    string
	Symbols  []string
	Related  []string
	Examples []componentExample
}

type componentExample struct {
	ID               string
	Title            string
	Description      string
	Demo             func() render.HTML
	RenderCtx        func(context.Context) render.HTML
	Fullscreen       bool
	FullscreenPadded bool
	Source           []string
	Setup            []string
	SetupLink        ui.LinkConfig
}
