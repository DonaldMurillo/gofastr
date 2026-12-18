package headless

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
)

// An InteractiveItems list is a plain <ol> of plain <li> rows: no
// listbox, no option, no focusable row. Each row's grip is a named
// <button type="button">, and the row's content keeps its own controls.
func TestSortableListInteractiveItemsRenderAPlainList(t *testing.T) {
	p := SortableListProps{
		Label: "Backlog", RPCPath: "/api/reorder", InteractiveItems: true,
		Version: "v1", ConflictRPC: "/api/conflict",
		Items: []SortableItem{
			{Key: "a", Label: "First", Content: render.HTML(`<a href="/a">First</a><button type="button">Assign</button>`)},
			{Key: "b", Label: "Second"},
		},
	}
	for name, h := range map[string]string{
		"list":     renderSortable(p),
		"fragment": string(SortableItems(p, nil)),
	} {
		for _, unwanted := range []string{`role=`, `tabindex=`, `aria-roledescription=`, `aria-hidden="true" data-hui-sortable-grip`} {
			if strings.Contains(h, unwanted) {
				t.Errorf("%s: an interactive list must not render %q:\n%s", name, unwanted, h)
			}
		}
		if got := strings.Count(h, `<button aria-label="Drag `); got != 2 {
			t.Errorf("%s: want 2 named grip buttons, got %d:\n%s", name, got, h)
		}
		if got := strings.Count(h, `data-hui-sortable-grip="" type="button"`); got != 2 {
			t.Errorf("%s: every grip must be a type=button carrying the grip hook, got %d:\n%s", name, got, h)
		}
		if !strings.Contains(h, `<a href="/a">First</a><button type="button">Assign</button>`) {
			t.Errorf("%s: the row's own controls must render as given:\n%s", name, h)
		}
	}
	h := renderSortable(p)
	for _, want := range []string{`<ol aria-label="Backlog"`, `data-hui-sortable-version="v1"`, `data-hui-sortable-conflict="/api/conflict"`} {
		if !strings.Contains(h, want) {
			t.Errorf("the interactive list lost %q:\n%s", want, h)
		}
	}
}

// The default list is unchanged by the option's existence: a listbox
// of focusable options with aria-hidden span grips.
func TestSortableListDefaultStaysAListbox(t *testing.T) {
	h := renderSortable(SortableListProps{Label: "P", Items: []SortableItem{{Key: "a", Label: "A"}}})
	for _, want := range []string{`role="listbox"`, `role="option"`, `tabindex="0"`, `<span aria-hidden="true" data-hui-sortable-grip=""`} {
		if !strings.Contains(h, want) {
			t.Errorf("the default list lost %q:\n%s", want, h)
		}
	}
	if strings.Contains(h, "<button") {
		t.Errorf("the default list must hold no button:\n%s", h)
	}
}

// A caller's ExtraAttrs cannot hand either list a role: the component owns it.
func TestSortableListExtraAttrsCannotSetTheRole(t *testing.T) {
	for _, interactive := range []bool{false, true} {
		h := renderSortable(SortableListProps{
			Label: "P", InteractiveItems: interactive, ExtraAttrs: html.Attrs{"ROLE": "grid"},
			Items: []SortableItem{{Key: "a", Label: "A"}},
		})
		if strings.Contains(h, `"grid"`) {
			t.Errorf("interactive=%v: ExtraAttrs set the list's role:\n%s", interactive, h)
		}
	}
}

// An interactive row keeps the form and preview behaviour of the default
// row: in a form (Name) the hidden key field closes the row, where the
// module renames it on a crossing, and a Preview rides as the template
// the drag shows.
func TestSortableListInteractiveItemsKeepFieldAndPreview(t *testing.T) {
	h := renderSortable(SortableListProps{
		Label: "Backlog", Name: "rank", InteractiveItems: true,
		Items: []SortableItem{
			{Key: "a,b", Label: "First", Preview: render.HTML(`<strong>One</strong>`)},
			{Key: "c", Label: "Second", Content: render.HTML(`<a href="/c">Second</a>`)},
		},
	})
	if strings.Contains(h, `role=`) {
		t.Errorf("a form list of interactive items must stay a plain list:\n%s", h)
	}
	if got := strings.Count(h, `type="hidden"`); got != 2 {
		t.Errorf("want a hidden field per row, got %d:\n%s", got, h)
	}
	for _, row := range strings.Split(h, "</li>")[:2] {
		if last := row[strings.LastIndex(row, "<"):]; !strings.HasPrefix(last, "<input") || !strings.Contains(last, `name="rank"`) {
			t.Errorf("the hidden field must be the row's last child:\n%s", row)
		}
	}
	for _, want := range []string{`name="rank"`, `value="a,b"`, `<template data-hui-sortable-preview`, `<strong>One</strong>`, `data-hui-sortable-preview="Second"`, `data-hui-sortable-name="rank"`} {
		if !strings.Contains(h, want) {
			t.Errorf("the interactive form list lost %q:\n%s", want, h)
		}
	}
}
