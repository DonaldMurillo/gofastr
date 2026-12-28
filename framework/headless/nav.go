package headless

import (
	"encoding/json"
	"net/url"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/urlsafe"
	"github.com/DonaldMurillo/gofastr/core/render"
)

const (
	PartBadgeDismiss           Part = "badge-dismiss"
	PartToolbarGroup           Part = "toolbar-group"
	PartToolbarLabel           Part = "toolbar-label"
	PartToolbarSpacer          Part = "toolbar-spacer"
	PartToolbarSearch          Part = "toolbar-search"
	PartToolbarOverflow        Part = "toolbar-overflow"
	PartToolbarOverflowTrigger Part = "toolbar-overflow-trigger"
	PartToolbarOverflowPanel   Part = "toolbar-overflow-panel"
	PartPagination             Part = "pagination"
	PartPaginationLink         Part = "pagination-link"
	PartPaginationGap          Part = "pagination-gap"
	PartStep                   Part = "step"
	PartStepRow                Part = "step-row"
	PartStepText               Part = "step-text"
	PartStepHint               Part = "step-hint"
)

// BadgeTone selects a badge's colour; only the class map reads it.
type BadgeTone string

// BadgeProps is a badge: a status chip whose label is its whole meaning.
type BadgeProps struct {
	// Label is the visible text and the accessible name. Required.
	Label string
	// Icon renders before the label, aria-hidden.
	Icon render.HTML
	ID   string

	ExtraAttrs html.Attrs

	Parts Parts
}

// Badge renders a badge.
func Badge(p BadgeProps, s Classes) render.HTML {
	requireNonEmpty("Badge", "Label", p.Label, "")
	b := p.Parts.Box(s)
	var own html.Attrs
	if len(p.ExtraAttrs) > 0 || p.ID != "" {
		own = rootAttrs(p.ExtraAttrs, p.ID)
	}
	if p.Icon == "" {
		return b.El("span", PartRoot, own, render.Text(p.Label))
	}
	return b.El("span", PartRoot, own, b.El("span", PartIcon, kv("aria-hidden", "true"), p.Icon), render.Text(p.Label))
}

// TagProps is a badge-shaped chip standing in for an active filter, removable in place.
type TagProps struct {
	// Label is the visible text. Required.
	Label string
	// Icon renders before the label, aria-hidden.
	Icon render.HTML
	// DismissHref adds the × dismiss anchor, the removal that needs no script.
	DismissHref string
	// Island carries the dismiss with script. Required with DismissHref.
	Island Island
	// DismissMethod is the dismiss request's method: GET (empty), POST, PUT, PATCH or DELETE.
	DismissMethod string
	// DismissBody is a static JSON body sent with a DismissMethod other than GET.
	DismissBody string
	// DismissAriaLabel names the ×; empty says "Remove <Label>".
	DismissAriaLabel string
	// Href makes the whole chip an anchor, held to the anchor policy.
	Href string

	ID         string
	ExtraAttrs html.Attrs

	Parts   Parts
	Strings *Strings
}

// Tag renders a chip, optionally dismissible.
func Tag(p TagProps, s Classes) render.HTML {
	requireNonEmpty("Tag", "Label", p.Label, "")
	if p.Href != "" && urlsafe.CleanAnchor(p.Href) == "" {
		panic("headless: Tag Href " + strconv.Quote(p.Href) + " is not a URL the anchor policy allows")
	}
	b := p.Parts.Box(s)
	var icon, dismiss render.HTML
	if p.Icon != "" {
		icon = b.El("span", PartIcon, kv("aria-hidden", "true"), p.Icon)
	}
	if p.DismissHref != "" {
		dismiss = tagDismissEl(b, p)
	}
	own, tag := rootAttrs(p.ExtraAttrs, p.ID), "span"
	if p.Href != "" {
		tag, own["href"] = "a", urlsafe.CleanAnchor(p.Href)
	}
	return b.El(tag, PartRoot, own, icon, b.El("span", PartLabel, Internal(nil), render.Text(p.Label)), dismiss)
}

func tagDismissEl(b Box, p TagProps) render.HTML {
	aria := p.DismissAriaLabel
	if aria == "" {
		w := p.Strings.readOnly()
		aria = w.fill(w.RemoveLabelled, "label", p.Label)
	}
	requireIsland("Tag with DismissHref", p.Island)
	if urlsafe.CleanAnchor(p.DismissHref) == "" {
		panic("headless: Tag DismissHref " + strconv.Quote(p.DismissHref) + " is not a URL the anchor policy allows")
	}
	method := orDefault(strings.ToUpper(p.DismissMethod), "GET")
	switch method {
	case "GET", "POST", "PUT", "PATCH", "DELETE":
	default:
		panic("headless: Tag DismissMethod " + strconv.Quote(p.DismissMethod) + " is not a method the runtime sends")
	}
	dismiss := Merge(kv("href", p.DismissHref, "aria-label", aria), p.Island.attrs(p.DismissHref, method))
	if p.DismissBody != "" {
		if method == "GET" {
			panic("headless: Tag DismissBody needs a DismissMethod other than GET — a GET sends no body")
		}
		if !json.Valid([]byte(p.DismissBody)) {
			panic("headless: Tag DismissBody is not JSON — the runtime sends it verbatim and the server refuses it")
		}
		dismiss["data-cui-rpc-body"] = p.DismissBody
	}
	return b.El("a", PartBadgeDismiss, Internal(dismiss), render.Text("×"))
}

// ToolbarProps configures a toolbar, which claims no role of its own.
type ToolbarProps struct {
	ID string
	// Overflow appends a hidden disclosure that headless-toolbar populates
	// with trailing unpinned children whenever the bar is narrower than its
	// contents. Without script the disclosure stays hidden and controls wrap.
	Overflow bool
	// OverflowLabel names the overflow trigger; defaults to Strings.ToolbarMore.
	OverflowLabel string
	// OverflowTrigger replaces the default "⋯" glyph inside the overflow trigger.
	OverflowTrigger render.HTML
	Strings         *Strings
	ExtraAttrs      html.Attrs
}

// ToolbarPinHooks returns the marker attribute that keeps a toolbar child
// visible on the bar while headless-toolbar collapses unpinned siblings into
// the overflow disclosure.
func ToolbarPinHooks() html.Attrs {
	return Mark(nil, "data-hui-toolbar-pin")
}

// Toolbar renders a row of control-height children: ToolbarGroup, ToolbarSpacer and ToolbarSearch.
func Toolbar(p ToolbarProps, s Classes, children ...render.HTML) render.HTML {
	ensureToolbarBehavior()
	own := rootAttrs(p.ExtraAttrs, p.ID)
	if !p.Overflow {
		return El("div", s, PartRoot, own, children...)
	}
	label := orDefault(p.OverflowLabel, p.Strings.readOnly().ToolbarMore)
	Mark(own, "data-hui-toolbar-overflow")
	triggerOwned := p.OverflowTrigger == "" || ownedSlot(p.OverflowTrigger)
	trigger := orDefaultHTML(p.OverflowTrigger, render.Tag("span", kv("aria-hidden", "true"), render.Text("⋯")))
	summaryAttrs := internalIf(triggerOwned, kv("aria-label", label))
	overflowAttrs := internalIf(triggerOwned, Mark(nil, "data-hui-disclosure", "data-hui-disclosure-dismiss", "data-hui-toolbar-overflow-menu", "hidden"))
	overflow := El("details", s, PartToolbarOverflow, overflowAttrs,
		El("summary", s, PartToolbarOverflowTrigger, summaryAttrs, trigger),
		El("div", s, PartToolbarOverflowPanel, Internal(Mark(nil, "data-hui-toolbar-overflow-panel"))))
	return El("div", s, PartRoot, own, append(append([]render.HTML{}, children...), overflow)...)
}

// ToolbarGroup clusters controls under a visible label; an empty label renders none.
func ToolbarGroup(s Classes, label string, children ...render.HTML) render.HTML {
	kids := make([]render.HTML, 0, len(children)+1)
	if label != "" {
		kids = append(kids, El("span", s, PartToolbarLabel, Internal(nil), render.Text(label)))
	}
	return El("div", s, PartToolbarGroup, nil, append(kids, children...)...)
}

// ToolbarSpacer pushes everything after it to the far end of the row.
func ToolbarSpacer(s Classes) render.HTML {
	return El("div", s, PartToolbarSpacer, Mark(nil, "data-hui-toolbar-spacer"))
}

// ToolbarSearchProps configures the toolbar's search form.
type ToolbarSearchProps struct {
	// Island is where the search goes. Required.
	Island Island
}

// ToolbarSearch wraps the search field in the GET form that submits it to the Island.
func ToolbarSearch(p ToolbarSearchProps, s Classes, child render.HTML) render.HTML {
	requireIsland("ToolbarSearch", p.Island)
	return El("form", s, PartToolbarSearch, Merge(kv("method", "get"), p.Island.attrs("", "GET")), child)
}

// PaginationProps configures a pagination bar.
type PaginationProps struct {
	// AriaLabel names the nav landmark. Required.
	AriaLabel string
	// Page is the current page, 1-based, within 1..Pages.
	Page int
	// Pages is the total number of pages, at least 1.
	Pages int

	// Path is the screen's own same-origin path with no query or fragment; empty is the current document.
	Path string
	// Query is the query the screen's URL carries; it survives a page turn.
	Query url.Values
	// PageParam names the page query parameter; empty is "p".
	PageParam string

	// Window is the number of pages shown each side of the current one; default 1.
	Window int
	// OmitPrevNext drops the Previous and Next anchors entirely.
	OmitPrevNext bool

	// PrevLabel and NextLabel default to "Previous" and "Next".
	PrevLabel string
	NextLabel string

	// Island, optional, makes the page anchors carry the RPC contract beside their hrefs.
	Island Island

	ID         string
	ExtraAttrs html.Attrs

	Parts   Parts
	Strings *Strings
}

// Pagination renders Previous, the numbered pages and Next inside a nav landmark.
func Pagination(p PaginationProps, s Classes) render.HTML {
	requireNonEmpty("Pagination", "AriaLabel", p.AriaLabel, "")
	if !p.Island.zero() {
		p.Island.check()
	}
	checkPathNoQuery("Pagination", p.Path, "the carry belongs in Query, where it survives the page turn; a Path query is silently replaced, and a value lost with no error is the defect this component exists to make structural")
	if p.Pages < 1 {
		panic("headless: Pagination requires Pages >= 1")
	}
	if p.Page < 1 || p.Page > p.Pages {
		panic("headless: Pagination Page " + strconv.Itoa(p.Page) + " outside 1.." + strconv.Itoa(p.Pages))
	}
	b, w := p.Parts.Box(s), p.Strings.readOnly()
	links := make([]render.HTML, 0, 10)
	if !p.OmitPrevNext {
		links = append(links, paginationLink(b, p, p.Page-1, orDefault(p.PrevLabel, w.Previous), p.Page == 1, false))
	}
	for _, n := range pageNumbers(p.Pages, p.Page, max(p.Window, 1)) {
		if n == 0 {
			links = append(links, b.El("span", PartPaginationGap, kv("aria-hidden", "true"), render.Text("…")))
			continue
		}
		links = append(links, paginationLink(b, p, n, w.Number(n), false, n == p.Page))
	}
	if !p.OmitPrevNext {
		links = append(links, paginationLink(b, p, p.Page+1, orDefault(p.NextLabel, w.Next), p.Page == p.Pages, false))
	}
	return b.El("nav", PartRoot, putKV(rootAttrs(p.ExtraAttrs, p.ID), "aria-label", p.AriaLabel),
		b.El("div", PartPagination, Internal(nil), links...))
}

func paginationLink(b Box, p PaginationProps, page int, label string, disabled, current bool) render.HTML {
	ensureBehavior()
	attrs := html.Attrs{}
	if current {
		attrs["aria-current"] = "page"
	}
	if disabled {
		putKV(attrs, "aria-disabled", "true", "tabindex", "-1")
	} else {
		href := pageHref(p, page)
		attrs["href"] = href
		if !p.Island.zero() {
			attrs = Merge(attrs, p.Island.attrs(href, "GET"))
			attrs["data-hui-page"] = strconv.Itoa(page)
		}
	}
	return b.El("a", PartPaginationLink, attrs, render.Text(label))
}

func pageHref(p PaginationProps, page int) string {
	q := scrubbedQuery(p.Query)
	q.Set(orDefault(p.PageParam, "p"), strconv.Itoa(page))
	return queryHref("Pagination", p.Path, q)
}

func queryHref(component, path string, q url.Values) string {
	href := "?" + q.Encode()
	if path != "" {
		u, err := url.Parse(path)
		if err != nil {
			panic("headless: " + component + " Path " + strconv.Quote(path) + " does not parse as a URL: " + err.Error())
		}
		u.RawQuery = q.Encode()
		href = u.String()
	}
	if urlsafe.CleanAnchor(href) == "" {
		panic("headless: " + component + " Path " + strconv.Quote(path) + " is not a URL the anchor policy allows")
	}
	return href
}

func pageNumbers(pages, page, window int) []int {
	// Compare against the required window without doubling it.
	if window >= (pages-4)/2 {
		out := make([]int, pages)
		for i := range out {
			out[i] = i + 1
		}
		return out
	}
	left, right := max(2, page-window), page+min(window, pages-1-page)
	out := []int{1}
	if left > 2 {
		out = append(out, 0)
	}
	for n := left; n <= right; n++ {
		out = append(out, n)
	}
	if right < pages-1 {
		out = append(out, 0)
	}
	return append(out, pages)
}

// Step is one entry on a Steps rail.
type Step struct {
	// Label is the step's name. Required.
	Label string
	// Hint is the supporting line under the label.
	Hint string
	// Href makes the step a link, held to the anchor policy.
	Href string
	// Marker overrides the aria-hidden glyph in the marker circle.
	Marker render.HTML
	// State overrides the state derived from Current: done, current or todo.
	State string
}

// StepsProps configures a step indicator.
type StepsProps struct {
	// Steps are the entries in order. At least one.
	Steps []Step
	// Current is the 1-based step in progress; 0 means none has started.
	Current int

	ID         string
	ExtraAttrs html.Attrs

	Strings *Strings
}

// Steps renders a progress rail of states, of which at most one is current.
func Steps(p StepsProps, s Classes) render.HTML {
	validateStepsProps(p)
	w := p.Strings.readOnly()
	items := make([]render.HTML, len(p.Steps))
	for i, st := range p.Steps {
		items[i] = stepItemEl(s, w, p.Current, i, st)
	}
	return El("ol", s, PartRoot, rootAttrs(p.ExtraAttrs, p.ID), items...)
}

func validateStepsProps(p StepsProps) {
	if len(p.Steps) == 0 {
		panic("headless: Steps requires Steps")
	}
	if p.Current < 0 || p.Current > len(p.Steps) {
		panic("headless: Steps Current " + strconv.Itoa(p.Current) + " outside 0.." + strconv.Itoa(len(p.Steps)))
	}
	explicit := -1
	for i, st := range p.Steps {
		if st.State == "current" {
			if explicit >= 0 {
				panic("headless: Steps marks steps " + strconv.Itoa(explicit+1) + " and " +
					strconv.Itoa(i+1) + " current — exactly one step may be current")
			}
			explicit = i
		}
	}
	if explicit >= 0 && p.Current > 0 && p.Current != explicit+1 {
		panic("headless: Steps Current is " + strconv.Itoa(p.Current) + " and step " +
			strconv.Itoa(explicit+1) + " says State current — exactly one step may be current")
	}
}

func resolveStepState(st Step, idx, current int) string {
	if st.State != "" {
		if st.State != "done" && st.State != "current" && st.State != "todo" {
			panic("headless: Step State " + strconv.Quote(st.State) + ` is not one of: "" (derived), done, current, todo`)
		}
		return st.State
	}
	if idx+1 < current {
		return "done"
	}
	if idx+1 == current {
		return "current"
	}
	return "todo"
}

func stepItemEl(s Classes, w *Strings, current, i int, st Step) render.HTML {
	requireNonEmpty("Step", "Label", st.Label, "")
	state := resolveStepState(st, i, current)
	marker := st.Marker
	if marker == "" {
		if state == "done" {
			marker = render.Text("✓")
		} else {
			marker = render.Text(w.Number(i + 1))
		}
	}
	attrs := kv("data-state", state)
	if state == "current" {
		attrs["aria-current"] = "step"
	}
	var hintEl render.HTML
	if st.Hint != "" {
		hintEl = El("span", s, PartStepHint, nil, render.Text(st.Hint))
	}
	rowAttrs, tag := html.Attrs{}, "span"
	if st.Href != "" {
		href := urlsafe.CleanAnchor(st.Href)
		if href == "" {
			panic("headless: Step Href " + strconv.Quote(st.Href) + " is not a URL the anchor policy allows")
		}
		tag, rowAttrs["href"] = "a", href
	}
	stepOwn, textOwn := internalIf(st.Marker == "", attrs), internalIf(st.Marker != "", nil)
	return El("li", s, PartStep, stepOwn,
		El(tag, s, PartStepRow, rowAttrs,
			El("span", s, PartMarker, kv("aria-hidden", "true"), marker),
			El("span", s, PartStepText, textOwn, El("span", s, PartLabel, nil, render.Text(st.Label)), hintEl),
		))
}

// BackToTopProps configures the page's way back to its top.
type BackToTopProps struct {
	// Href is the same-origin anchor the link goes to. Required.
	Href string
	// Target is the id of the element the module scrolls to: an id, not a selector.
	Target string
	// Label is the accessible name; empty takes Strings.BackToTop.
	Label string
	// Icon replaces the default arrow glyph.
	Icon render.HTML
	// Threshold is the scroll offset in CSS pixels past which the link shows; zero is the module's default.
	Threshold int
	// Smooth asks for smooth scrolling, which reduced motion downgrades.
	Smooth bool

	ID         string
	ExtraAttrs html.Attrs

	Parts   Parts
	Strings *Strings
}

// BackToTop renders the jump link the headless-navigation module shows past the threshold.
func BackToTop(p BackToTopProps, s Classes) render.HTML {
	ensureNavigationBehavior()
	requireNonEmpty("BackToTop", "Href", p.Href, "a jump control with no destination is a dead link on the no-script page")
	href := urlsafe.CleanAnchor(p.Href)
	if href == "" {
		panic("headless: BackToTop Href " + strconv.Quote(p.Href) + " is not a URL the anchor policy allows")
	}
	if p.Target != "" && (strings.ContainsAny(p.Target, " \t\n\r") || strings.HasPrefix(p.Target, "#")) {
		panic("headless: BackToTop Target " + strconv.Quote(p.Target) + " is not an element id — an id, not a selector")
	}
	checkNonNegative("BackToTop", "Threshold", p.Threshold, "an offset before the top of the page is no threshold")

	b, label := p.Parts.Box(s), orDefault(p.Label, p.Strings.readOnly().BackToTop)
	own := Flag(Mark(putKV(rootAttrs(p.ExtraAttrs, p.ID, "href"),
		"href", href, "aria-label", label, "data-hui-back-to-top-target", p.Target),
		"data-hui-back-to-top"), "data-hui-back-to-top-smooth", p.Smooth)
	if p.Threshold > 0 {
		own["data-hui-back-to-top-threshold"] = strconv.Itoa(p.Threshold)
	}
	icon := orDefaultHTML(p.Icon, render.Text("↑"))
	return b.El("a", PartRoot, own,
		b.El("span", PartIcon, internalIf(p.Icon == "" || ownedSlot(p.Icon), kv("aria-hidden", "true")), icon),
		b.El("span", PartLabel, Internal(nil), render.Text(label)),
	)
}

func registerSpec_nav_1() {
	registerBuiltin(Spec{
		Name: "Badge", Anatomy: []Part{PartRoot, PartIcon},
		WithParts: func(s Classes, parts Parts) render.HTML { return Badge(BadgeProps{Label: "running", Parts: parts}, s) },
		Cases: func(k Kit) []Case {
			s := k.Classes
			return []Case{
				specCase("plain", "a badge is a word, and the word is the accessible name — which is why the icon beside it is hidden rather than read twice", Badge(BadgeProps{Label: "running"}, s)),
				specCase("with an icon", "the icon adds emphasis and no meaning: anything it means that the label does not say belongs in the label", Badge(BadgeProps{Label: "degraded", Icon: SpecimenGlyph}, s)),
			}
		},
	})
	registerBuiltin(Spec{
		Name: "Tag", Anatomy: []Part{PartRoot, PartIcon, PartLabel, PartBadgeDismiss},
		WithParts: func(s Classes, parts Parts) render.HTML { return Tag(TagProps{Label: "env=prod", Parts: parts}, s) },
		Cases: func(k Kit) []Case {
			s := k.Classes
			return []Case{
				specCase("removable", "the × names what it removes — twelve controls all called Remove tell a screen reader user nothing — and it is an anchor that keeps its href for no script while carrying the island contract, because dropping a filter is an in-page state change and never a route",
					Tag(TagProps{Label: "env=prod", DismissHref: "/apps?env=", Island: Island{Endpoint: "/island/apps", Signal: "apps"}}, s)),
				specCase("fixed", "a tag with nothing to navigate to renders no control at all rather than a dead ×, and its icon is hidden from assistive technology exactly as a badge's is, because a tag is a badge with a dismiss control and the two must not drift",
					Tag(TagProps{Label: "leader", Icon: SpecimenGlyph}, s)),
			}
		},
	})
	registerBuiltin(Spec{
		Name: "Pagination", Anatomy: []Part{PartRoot, PartPagination, PartPaginationLink, PartPaginationGap}, Hooks: []string{"data-hui-page"},
		WithParts: func(s Classes, parts Parts) render.HTML {
			return Pagination(PaginationProps{Page: 1, Pages: 2, Path: "/apps", AriaLabel: "Pages", Island: Island{Endpoint: "/island/apps", Signal: "apps"}, Parts: parts}, s)
		},
		Cases: func(k Kit) []Case {
			s, isl := k.Classes, Island{Endpoint: "/island/apps", Signal: "apps"}
			return []Case{
				specCase("plain, on a list screen", "the URL is the truth for a list and a pager on it is list state: the page anchors are plain navigations the client router intercepts, and no data-hui-page renders without an Island — a hook nothing reads is markup carried for no one",
					Pagination(PaginationProps{Page: 2, Pages: 3, Path: "/apps", AriaLabel: "Application pages, plain"}, s)),
				specCase("middle of a long run, an island pager", "the gap is a span and not a link, the current page says aria-current=page rather than being told apart by weight, and an embedded pager's anchors carry the RPC contract beside their hrefs — the page without script, the region update with it — plus the data-hui-page the module restores focus through",
					Pagination(PaginationProps{Page: 5, Pages: 12, Path: "/apps", AriaLabel: "Application pages, middle", Island: isl}, s)),
				specCase("at the first page", "Previous stays visible and named with no href — removing it moves every other control one place left — and a disabled end carries no island contract, because a control that goes nowhere fires nothing",
					Pagination(PaginationProps{Page: 1, Pages: 3, Path: "/apps", AriaLabel: "Application pages, first", Island: isl}, s)),
			}
		},
	})
	registerBuiltin(Spec{
		Name: "Steps", Anatomy: []Part{PartRoot, PartStep, PartStepRow, PartMarker, PartStepText, PartLabel, PartStepHint},
		Cases: func(k Kit) []Case {
			s := k.Classes
			return []Case{
				specCase("part way", "a rail of states, not a set of controls: each step's data-state drives both its marker and the line drawn between markers, so the picture cannot disagree with the states",
					Steps(StepsProps{Steps: []Step{{Label: "Source"}, {Label: "Build", Hint: "About a minute"}, {Label: "Deploy"}}, Current: 2}, s)),
				specCase("not started", "zero is a real value — nothing has begun — and is not the same as being on the first step",
					Steps(StepsProps{Steps: []Step{{Label: "Source"}, {Label: "Build"}, {Label: "Deploy"}}}, s)),
				specCase("a completed step links back", "a step that is done is somewhere the reader may want to return to, and the link keeps its href for a reader with no script",
					Steps(StepsProps{Steps: []Step{{Label: "Source", Href: "/setup/source", Marker: "01"}, {Label: "Build", Marker: "02"}}, Current: 2}, s)),
			}
		},
	})
	registerBuiltin(Spec{
		Name: "Toolbar", Anatomy: []Part{PartRoot, PartToolbarOverflow, PartToolbarOverflowTrigger, PartToolbarOverflowPanel},
		Hooks: []string{"data-hui-toolbar-overflow", "data-hui-toolbar-overflow-menu", "data-hui-toolbar-overflow-panel", "data-hui-toolbar-pin", "data-hui-disclosure", "data-hui-disclosure-dismiss"},
		Cases: func(k Kit) []Case {
			s := k.Classes
			return []Case{
				specCase("controls in a row", "no role=toolbar: that role promises arrow-key roving with a single tab stop, and a promise a script-free component cannot keep is worse than saying nothing",
					Toolbar(ToolbarProps{}, s, Button(ButtonProps{Label: "New app", Variant: "secondary"}, k.For("Button")), Button(ButtonProps{Label: "Refresh", Variant: "secondary"}, k.For("Button")))),
				specCase("collapsible overflow", "opt-in overflow renders a single DOM with a hidden disclosure populated by headless-toolbar on narrow viewports while pinned children stay on the bar",
					Toolbar(ToolbarProps{Overflow: true}, s, render.Tag("div", ToolbarPinHooks(), Button(ButtonProps{Label: "Bold", Variant: "secondary"}, k.For("Button"))), Button(ButtonProps{Label: "Export", Variant: "secondary"}, k.For("Button")))),
			}
		},
	})
	registerBuiltin(Spec{
		Name: "ToolbarGroup", Anatomy: []Part{PartToolbarGroup, PartToolbarLabel},
		Cases: func(k Kit) []Case {
			return []Case{specCase("labelled group", "the label names what the group of controls acts on, so the controls inside can stay short without becoming ambiguous",
				ToolbarGroup(k.Classes, "Sort", Button(ButtonProps{Label: "Name", Variant: "secondary"}, k.For("Button"))))}
		},
	})
	registerBuiltin(Spec{
		Name: "ToolbarSpacer", Anatomy: []Part{PartToolbarSpacer}, Hooks: []string{"data-hui-toolbar-spacer"},
		Cases: func(k Kit) []Case {
			return []Case{specCase("gap", "an empty element that pushes what follows to the far end — it renders nothing, says nothing, and is in the markup only because the layout needs a thing to grow", ToolbarSpacer(k.Classes))}
		},
	})
	registerBuiltin(Spec{
		Name: "ToolbarSearch", Anatomy: []Part{PartToolbarSearch},
		Cases: func(k Kit) []Case {
			return []Case{specCase("search slot", "the search field is the one control in a toolbar that should grow, so its wrapper is the GET form that submits it — an island update with script, the page's own query without",
				ToolbarSearch(ToolbarSearchProps{Island: Island{Endpoint: "/island/apps", Signal: "apps"}}, k.Classes, Input(InputProps{Type: "search", Name: "q", AriaLabel: "Search apps"}, k.For("Input"))))}
		},
	})
	registerBuiltin(Spec{
		Name: "BackToTop", Anatomy: []Part{PartRoot, PartIcon, PartLabel},
		Hooks: []string{"data-hui-back-to-top", "data-hui-back-to-top-target", "data-hui-back-to-top-threshold", "data-hui-back-to-top-smooth"},
		WithParts: func(s Classes, parts Parts) render.HTML {
			return BackToTop(BackToTopProps{Href: "#main-content", Label: "Back to top", Parts: parts}, s)
		},
		Cases: func(k Kit) []Case {
			s := k.Classes
			return []Case{
				specCase("to the page top", "the anchor is a real same-origin link, so the no-script page jumps exactly where it says; the module only adds the threshold, the scroll and the focus return",
					BackToTop(BackToTopProps{Href: "#main-content", Label: "Back to top"}, s)),
				specCase("the default name", "a jump control with no label of its own still names itself — the default word is the one Strings carries, and a translated page says it in the reader's language",
					BackToTop(BackToTopProps{Href: "#top"}, s)),
				specCase("an explicit target and threshold", "the target is an element id, never a selector — the module resolves it — and a threshold of zero would be the module's default, so an explicit one is the caller tuning when the link becomes true",
					BackToTop(BackToTopProps{Href: "#toc", Target: "toc", Label: "Back to contents", Threshold: 480, Smooth: true}, s)),
			}
		},
	})
}
