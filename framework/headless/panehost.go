package headless

import (
	"strings"
	"unicode/utf8"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
)

const (
	PartPane Part = "pane"
)

// PaneHostProps configures the host.
type PaneHostProps struct {
	// Primary is the always-visible pane. Required.
	Primary render.HTML
	// Secondary is the first optional side pane.
	Secondary render.HTML
	// Tertiary is the second optional side pane.
	Tertiary render.HTML
	// SecondaryOpen / TertiaryOpen set the SSR initial open state.
	SecondaryOpen bool
	TertiaryOpen  bool
	// SecondaryLabel / TertiaryLabel name the side panes' regions; empty takes Strings.
	SecondaryLabel string
	TertiaryLabel  string
	// DeepLinkParam names the query parameter carrying pane state; it must be a bare token.
	DeepLinkParam string

	ID         string
	ExtraAttrs html.Attrs

	Parts   Parts
	Strings *Strings
}

// PaneHost renders the shell.
func PaneHost(p PaneHostProps, s Classes) render.HTML {
	ensurePaneHostBehavior()
	requireNonEmpty("PaneHost", "Primary", string(p.Primary), "the host is the primary pane's frame; without it there is no host")
	if p.DeepLinkParam != "" {
		checkNoControlBytes("PaneHost", "DeepLinkParam", p.DeepLinkParam)
		if !utf8.ValidString(p.DeepLinkParam) || strings.ContainsAny(p.DeepLinkParam, " \t\n\r\v\f") {
			panic("headless: PaneHost DeepLinkParam must be a bare token, not " + p.DeepLinkParam)
		}
	}
	b := p.Parts.Box(s)
	secondaryOpen := p.Secondary != "" && p.SecondaryOpen
	tertiaryOpen := p.Tertiary != "" && p.TertiaryOpen

	root := Mark(Merge(Safe(p.ExtraAttrs, "class"), html.Attrs{"id": p.ID}), "data-hui-panehost")
	open := make([]string, 0, 2)
	if secondaryOpen {
		open = append(open, "secondary")
	}
	if tertiaryOpen {
		open = append(open, "tertiary")
	}
	putKV(root, "data-hui-pane-open", strings.Join(open, " "), "data-hui-pane-deeplink", p.DeepLinkParam)

	children := []render.HTML{b.El("div", PartPane, kv("data-hui-pane", "primary", "class", b.Classes.Variant(PartPane, "primary")), p.Primary)}
	w := p.Strings.readOnly()
	if p.Secondary != "" {
		children = append(children, paneHostSlot(b, "secondary", w.PaneSecondary, p.SecondaryLabel, secondaryOpen, p.Secondary))
	}
	if p.Tertiary != "" {
		children = append(children, paneHostSlot(b, "tertiary", w.PaneTertiary, p.TertiaryLabel, tertiaryOpen, p.Tertiary))
	}
	return b.El("div", PartRoot, root, children...)
}

func paneHostSlot(b Box, slot, defLabel, label string, open bool, content render.HTML) render.HTML {
	if label != "" && strings.TrimSpace(label) == "" {
		panic("headless: PaneHost " + slot + " label is only whitespace — a region's label has to say something")
	}
	own := Flag(kv("role", "region", "aria-label", scrubControlBytes(orDefault(label, defLabel)), "data-hui-pane", slot, "class", b.Classes.Variant(PartPane, slot)), "hidden", !open)
	return b.El("div", PartPane, own, content)
}

func registerSpec_panehost_1() {
	registerBuiltin(Spec{
		Name: "PaneHost", Anatomy: []Part{PartRoot, PartPane},
		Hooks: []string{"data-hui-panehost", "data-hui-pane-open", "data-hui-pane-deeplink", "data-hui-pane", "data-hui-pane-open-control", "data-hui-pane-host-target"},
		WithParts: func(s Classes, parts Parts) render.HTML {
			return PaneHost(PaneHostProps{Primary: render.Text("The list"), Parts: parts}, s)
		},
		Cases: func(k Kit) []Case {
			s := k.Classes
			return []Case{
				specCase("a primary pane alone", "the host is the primary pane's frame; with no side panes there is nothing to open and no script needed",
					PaneHost(PaneHostProps{Primary: render.Text("Customers")}, s)),
				specCase("a secondary pane, open, with a deep link", "the open state ships in the markup so first paint matches the server, and the deep-link parameter names the query key the runtime records the open pane in",
					PaneHost(PaneHostProps{Primary: render.Text("Customers"), Secondary: render.Text("Ticket detail"), SecondaryOpen: true, SecondaryLabel: "Details", DeepLinkParam: "pane"}, s)),
				specCase("an outside trigger addressing its host by id", "a trigger beyond every host (a toolbar above the panes) drives the host its data-hui-pane-host-target names — the control attribute beside it is the same one an in-host trigger carries",
					render.Join(
						PaneHost(PaneHostProps{ID: "host", Primary: render.Text("Customers"), Secondary: render.Text("Ticket detail")}, s),
						Button(ButtonProps{Label: "Ticket detail", Action: html.Attrs{"data-hui-pane-open-control": "secondary", "data-hui-pane-host-target": "host"}}, k.For("Button")))),
				specCase("two side panes named by Strings", "a side pane with no label of its own is named by the Strings default (Secondary, Tertiary), so a translated page names its regions in its own language",
					PaneHost(PaneHostProps{Primary: render.Text("Customers"), Secondary: render.Text("Ticket detail"), Tertiary: render.Text("Customer detail")}, s)),
			}
		},
	})
}
