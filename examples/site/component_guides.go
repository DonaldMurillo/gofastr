package main

import (
	"context"
	"maps"
	"strings"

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

func cg(use, notes, symbols, related string, examples ...componentExample) componentGuide {
	return componentGuide{Use: use, Notes: notes, Symbols: strings.Fields(symbols), Related: strings.Fields(related), Examples: examples}
}

func (g componentGuide) wide() componentGuide { g.Wide = true; return g }

func ex(id, title, desc string, demo func() render.HTML, src ...string) componentExample {
	return componentExample{ID: id, Title: title, Description: desc, Demo: demo, Source: src}
}

func exCtx(id, title, desc string, fn func(context.Context) render.HTML, src ...string) componentExample {
	return componentExample{ID: id, Title: title, Description: desc, RenderCtx: fn, Source: src}
}

func (e componentExample) fullscreen(padded bool) componentExample {
	e.Fullscreen, e.FullscreenPadded = true, padded
	return e
}

func (e componentExample) withSetup(setup ...string) componentExample { e.Setup = setup; return e }

func (e componentExample) withSetupLink(link ui.LinkConfig) componentExample {
	e.SetupLink = link
	return e
}
