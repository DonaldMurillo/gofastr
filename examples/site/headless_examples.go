package main

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
)

func headlessSelectionExample(body, bar render.HTML) render.HTML {
	classes := headless.Classes{
		headless.PartRoot:          "my-selection",
		headless.PartBody:          "my-selection__body",
		headless.PartActions:       "my-selection__bar",
		headless.PartStatus:        "my-selection__count",
		headless.PartControl:       "my-selection__clear",
		headless.PartSelectionCopy: "my-selection__copy",
	}
	return headless.Selection(headless.SelectionProps{
		ID:        "team-selection",
		Form:      "invite-form",
		Floating:  true,
		CustomBar: true,
		Signal:    "selected-reviewers",
		Body:      body,
		Bar:       bar,
	}, classes)
}

func headlessSelectionItemExample(avatar render.HTML) render.HTML {
	classes := headless.Classes{
		headless.PartRoot:    "avatar-pick",
		headless.PartControl: "sr-only",
		headless.PartBody:    "avatar-pick__visual",
	}
	return headless.SelectionItem(headless.SelectionItemProps{
		ID:      "pick-ada",
		Name:    "reviewer",
		Value:   "ada",
		Form:    "invite-form",
		Label:   "Select Ada Lovelace",
		Content: avatar,
	}, classes)
}
