package headless

import (
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
)

// OverlayPlacement chooses how an Overlay docks inside the viewport.
type OverlayPlacement string

const (
	OverlayCenter OverlayPlacement = "center"
	OverlayEnd    OverlayPlacement = "end"
	OverlayStart  OverlayPlacement = "start"
	OverlayBottom OverlayPlacement = "bottom"
)

const (
	PartOverlayTrigger Part = "overlay-trigger"
	PartOverlayDialog  Part = "overlay-dialog"
	PartOverlayPanel   Part = "overlay-panel"
	PartOverlayHandle  Part = "overlay-handle"
	PartOverlayHeader  Part = "overlay-header"
	PartOverlayTitle   Part = "overlay-title"
	PartOverlayClose   Part = "overlay-close"
	PartOverlayBody    Part = "overlay-body"
)

// OverlayProps configures an inline top-layer <dialog> overlay.
type OverlayProps struct {
	ID              string
	Placement       OverlayPlacement
	Title           string
	Label           string
	TriggerLabel    string
	TriggerContent  render.HTML
	CloseLabel      string
	CloseContent    render.HTML
	HideClose       bool
	NoBackdropClose bool
	DragDismiss     bool
	HandleContent   render.HTML

	ExtraAttrs html.Attrs
	Parts      Parts
	Strings    *Strings
}

func overlayTrigger(b Box, p OverlayProps) render.HTML {
	if p.TriggerLabel == "" && p.TriggerContent == "" {
		return ""
	}
	trigAttrs := internalIf(allOwn(p.TriggerContent), Mark(kv("type", "button", "aria-haspopup", "dialog", "aria-expanded", "false"), "data-hui-overlay-trigger"))
	if p.TriggerLabel != "" && p.TriggerContent != "" {
		trigAttrs["aria-label"] = p.TriggerLabel
	}
	return b.El("button", PartOverlayTrigger, trigAttrs, orDefaultHTML(p.TriggerContent, render.Text(p.TriggerLabel)))
}

func overlayHandle(b Box, p OverlayProps) (render.HTML, bool) {
	if !p.DragDismiss {
		return "", true
	}
	handleOwn := allOwn(p.HandleContent)
	var handleKids []render.HTML
	if p.HandleContent != "" {
		handleKids = append(handleKids, p.HandleContent)
	}
	return b.El("div", PartOverlayHandle, internalIf(handleOwn, kv("data-cui-drag-handle", "true", "aria-hidden", "true")), handleKids...), handleOwn
}

func overlayHeader(b Box, p OverlayProps, w *Strings) (render.HTML, string, bool) {
	var titleID string
	var headerKids []render.HTML
	if p.Title != "" {
		if p.ID != "" {
			titleID = p.ID + "-title"
		}
		headerKids = append(headerKids, b.El("h2", PartOverlayTitle, internalKV("id", titleID), render.Text(p.Title)))
	}
	closeOwn := true
	if !p.HideClose {
		closeLabel := orDefault(p.CloseLabel, w.OverlayClose)
		closeOwn = allOwn(p.CloseContent)
		closeAttrs := internalIf(closeOwn, Mark(kv("type", "button", "aria-label", closeLabel), "data-hui-overlay-close"))
		headerKids = append(headerKids, b.El("button", PartOverlayClose, closeAttrs, orDefaultHTML(p.CloseContent, render.Text(closeLabel))))
	}
	if len(headerKids) == 0 {
		return "", titleID, closeOwn
	}
	return b.El("div", PartOverlayHeader, internalIf(closeOwn, nil), headerKids...), titleID, closeOwn
}

func Overlay(p OverlayProps, s Classes, children ...render.HTML) render.HTML {
	ensureOverlayBehavior()
	placement := p.Placement
	if placement == "" {
		placement = OverlayCenter
	}
	switch placement {
	case OverlayCenter, OverlayEnd, OverlayStart, OverlayBottom:
	default:
		panic("headless: Overlay Placement must be center, end, start, or bottom, got " + string(placement))
	}

	w := p.Strings.readOnly()
	b := p.Parts.Box(s)
	root := Flag(Mark(putKV(rootAttrs(p.ExtraAttrs, p.ID, "id"), "data-hui-overlay-placement", string(placement)), "data-hui-overlay"), "data-hui-overlay-no-backdrop-close", p.NoBackdropClose)

	var panelKids []render.HTML
	handle, handleOwn := overlayHandle(b, p)
	if handle != "" {
		panelKids = append(panelKids, handle)
	}
	header, titleID, closeOwn := overlayHeader(b, p, w)
	if header != "" {
		panelKids = append(panelKids, header)
	}
	bodyOwn := allOwn(children...)
	panelKids = append(panelKids, b.El("div", PartOverlayBody, internalIf(bodyOwn, nil), children...))
	panelOwn := handleOwn && closeOwn && bodyOwn
	panel := b.El("div", PartOverlayPanel, internalIf(panelOwn, Mark(nil, "data-hui-overlay-panel")), panelKids...)

	dialogAttrs := internalIf(panelOwn, Mark(kv("data-hui-overlay-placement", string(placement)), "data-hui-overlay-dialog"))
	if titleID != "" {
		dialogAttrs["aria-labelledby"] = titleID
	} else {
		dialogAttrs["aria-label"] = orDefault(p.Title, orDefault(p.Label, w.OverlayDialog))
	}
	if p.DragDismiss {
		dialogAttrs["data-cui-drag-dismiss"] = "true"
	}
	dialog := b.El("dialog", PartOverlayDialog, dialogAttrs, panel)

	var rootKids []render.HTML
	if trigger := overlayTrigger(b, p); trigger != "" {
		rootKids = append(rootKids, trigger)
	}
	return b.El("div", PartRoot, root, append(rootKids, dialog)...)
}

func registerSpec_overlay_1() {
	registerBuiltin(Spec{
		Name: "Overlay",
		Anatomy: []Part{
			PartRoot, PartOverlayTrigger, PartOverlayDialog, PartOverlayPanel,
			PartOverlayHandle, PartOverlayHeader, PartOverlayTitle, PartOverlayClose, PartOverlayBody,
		},
		Hooks: []string{
			"data-hui-overlay", "data-hui-overlay-placement", "data-hui-overlay-no-backdrop-close",
			"data-hui-overlay-trigger", "data-hui-overlay-open", "data-hui-overlay-dialog",
			"data-hui-overlay-panel", "data-hui-overlay-close",
		},
		WithParts: func(s Classes, parts Parts) render.HTML {
			return Overlay(OverlayProps{ID: "overlay-parts", Placement: OverlayBottom, Title: "Quick actions", TriggerLabel: "Open overlay", DragDismiss: true, Parts: parts}, s, render.HTML("<p>Overlay content.</p>"))
		},
		Cases: func(k Kit) []Case {
			s := k.Classes
			return []Case{
				specCase("trailing-edge side drawer",
					"renders a top-layer <dialog> docked to the inline-end edge with an inline trigger, labelled heading, close button, and shared __gofastr._overlay Tab containment",
					Overlay(OverlayProps{ID: "details-drawer", Placement: OverlayEnd, Title: "Release details", TriggerLabel: "Inspect release"}, s, render.HTML("<p>Side drawer body.</p>"))),
				specCase("drag-dismissible bottom sheet",
					"DragDismiss adds data-cui-drag-dismiss and a drag handle so mobile users can swipe the bottom sheet down to close via the shared dragdismiss module",
					Overlay(OverlayProps{ID: "actions-sheet", Placement: OverlayBottom, Title: "Quick actions", TriggerLabel: "Open actions", DragDismiss: true}, s, render.HTML("<p>Swipe down to close.</p>"))),
				specCase("centered modal with external trigger",
					"omitting TriggerLabel and Title renders an untitled top-layer dialog using Strings.OverlayDialog, opened by an external [data-hui-overlay-open] trigger or __gofastr.openOverlay(id)",
					render.Join(
						Button(ButtonProps{Label: "Open modal", Action: html.Attrs{"data-hui-overlay-open": "confirm-modal"}}, k.For("Button")),
						Overlay(OverlayProps{ID: "confirm-modal", Placement: OverlayCenter, NoBackdropClose: true}, s, render.HTML("<p>Modal dialog content.</p>")),
					)),
			}
		},
	})
}
