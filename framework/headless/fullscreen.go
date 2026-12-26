package headless

import (
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
)

// Fullscreen parts.
const (
	PartFullscreenBar       Part = "fullscreen-bar"
	PartFullscreenTrigger   Part = "fullscreen-trigger"
	PartFullscreenSlot      Part = "fullscreen-slot"
	PartFullscreenContent   Part = "fullscreen-content"
	PartFullscreenDialog    Part = "fullscreen-dialog"
	PartFullscreenDialogBar Part = "fullscreen-dialog-bar"
	PartFullscreenTitle     Part = "fullscreen-title"
	PartFullscreenClose     Part = "fullscreen-close"
	PartFullscreenBody      Part = "fullscreen-body"
)

// FullscreenProps configures an inline container that promotes its live DOM
// content into a full-viewport top-layer <dialog> and returns it inline on close.
type FullscreenProps struct {
	ID string
	// Title names the fullscreen dialog (accessible aria-label and top bar title).
	Title string
	// TriggerLabel overrides Strings.FullscreenOpen ("Open fullscreen").
	TriggerLabel string
	// TriggerContent renders custom markup (e.g. icon + label) inside the trigger button.
	TriggerContent render.HTML
	// CloseLabel overrides Strings.FullscreenClose ("Exit fullscreen").
	CloseLabel string
	// CloseContent renders custom markup (e.g. icon + label) inside the close button.
	CloseContent render.HTML
	// TriggerOnly hides the inline preview slot so the content renders only inside
	// the fullscreen overlay when opened (useful for launch-button launchers).
	TriggerOnly bool

	ExtraAttrs html.Attrs
	Parts      Parts
	Strings    *Strings
}

// Fullscreen renders an inline host with an open-fullscreen trigger and a
// native top-layer <dialog>. When opened, headless-fullscreen moves the live
// content node into the dialog (preserving state and avoiding duplicate IDs)
// and moves it back on close or Escape.
func Fullscreen(p FullscreenProps, s Classes, children ...render.HTML) render.HTML {
	ensureFullscreenBehavior()
	w := p.Strings.readOnly()
	b := p.Parts.Box(s)

	openLabel := orDefault(p.TriggerLabel, w.FullscreenOpen)
	closeLabel := orDefault(p.CloseLabel, w.FullscreenClose)
	dialogLabel := orDefault(p.Title, openLabel)

	rootAttrs := Merge(Safe(p.ExtraAttrs, "id"), Attrs(map[string]string{"id": p.ID}))
	Mark(rootAttrs, "data-hui-fullscreen")

	trigBody := p.TriggerContent
	if trigBody == "" {
		trigBody = render.Text(openLabel)
	}
	trigOwn := allOwn(p.TriggerContent)
	triggerAttrs := internalIf(trigOwn, Mark(Attrs(map[string]string{
		"type":          "button",
		"aria-haspopup": "dialog",
		"aria-expanded": "false",
		"aria-label":    openLabel,
	}), "data-hui-fullscreen-trigger"))
	trigger := b.El("button", PartFullscreenTrigger, triggerAttrs, trigBody)
	bar := b.El("div", PartFullscreenBar, internalIf(trigOwn, nil), trigger)

	contentOwn := allOwn(children...)
	content := b.El("div", PartFullscreenContent, internalIf(contentOwn, Mark(nil, "data-hui-fullscreen-content")), children...)

	var slot render.HTML
	var dialogBodyKids []render.HTML
	var dlgBodyOwn bool
	if p.TriggerOnly {
		slotAttrs := Internal(Mark(nil, "data-hui-fullscreen-slot"))
		Flag(slotAttrs, "hidden", true)
		slot = b.El("div", PartFullscreenSlot, slotAttrs)
		dialogBodyKids = []render.HTML{content}
		dlgBodyOwn = contentOwn
	} else {
		slot = b.El("div", PartFullscreenSlot, internalIf(contentOwn, Mark(nil, "data-hui-fullscreen-slot")), content)
		dlgBodyOwn = true
	}

	closeBody := p.CloseContent
	if closeBody == "" {
		closeBody = render.Text(closeLabel)
	}
	closeOwn := allOwn(p.CloseContent)
	closeAttrs := internalIf(closeOwn, Mark(Attrs(map[string]string{
		"type":       "button",
		"aria-label": closeLabel,
	}), "data-hui-fullscreen-close"))
	closeBtn := b.El("button", PartFullscreenClose, closeAttrs, closeBody)

	var dlgBarKids []render.HTML
	if p.Title != "" {
		dlgBarKids = append(dlgBarKids, b.El("span", PartFullscreenTitle, Internal(nil), render.Text(p.Title)))
	}
	dlgBarKids = append(dlgBarKids, closeBtn)
	dlgBar := b.El("div", PartFullscreenDialogBar, internalIf(closeOwn, nil), dlgBarKids...)

	dlgBody := b.El("div", PartFullscreenBody, internalIf(dlgBodyOwn, Mark(nil, "data-hui-fullscreen-body")), dialogBodyKids...)
	dialog := b.El("dialog", PartFullscreenDialog, internalIf(closeOwn && dlgBodyOwn, Mark(Attrs(map[string]string{
		"aria-label": dialogLabel,
	}), "data-hui-fullscreen-dialog")), dlgBar, dlgBody)

	return b.El("div", PartRoot, rootAttrs, bar, slot, dialog)
}

func registerSpec_fullscreen_1() {
	registerBuiltin(Spec{
		Name: "Fullscreen",
		Anatomy: []Part{
			PartRoot, PartFullscreenBar, PartFullscreenTrigger,
			PartFullscreenSlot, PartFullscreenContent,
			PartFullscreenDialog, PartFullscreenDialogBar, PartFullscreenTitle,
			PartFullscreenClose, PartFullscreenBody,
		},
		Hooks: []string{
			"data-hui-fullscreen",
			"data-hui-fullscreen-trigger",
			"data-hui-fullscreen-slot",
			"data-hui-fullscreen-content",
			"data-hui-fullscreen-dialog",
			"data-hui-fullscreen-body",
			"data-hui-fullscreen-close",
		},
		WithParts: func(s Classes, parts Parts) render.HTML {
			return Fullscreen(FullscreenProps{
				Title: "Workspace preview",
				Parts: parts,
			}, s, render.HTML("<p>Inline content.</p>"))
		},
		Cases: func(k Kit) []Case {
			s := k.Classes
			return []Case{{
				Name: "inline preview with fullscreen overlay dialog",
				Why:  "renders one live copy of the content inline and promotes that exact DOM node into a top-layer <dialog> on open, avoiding duplicate IDs and preserving interactive state",
				HTML: Fullscreen(FullscreenProps{
					Title: "Studio preview",
				}, s, render.HTML("<p>Live interactive workspace.</p>")),
			}, {
				Name: "trigger-only fullscreen launcher",
				Why:  "TriggerOnly hides the inline slot so heavy full-viewport shells can stay inside the dialog until the user clicks the launcher button",
				HTML: Fullscreen(FullscreenProps{
					Title:       "Launch full shell",
					TriggerOnly: true,
				}, s, render.HTML("<p>Full-viewport shell.</p>")),
			}}
		},
	})
}
