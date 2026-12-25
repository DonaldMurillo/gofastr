package main

import (
	"context"
	"errors"
	"image"
	"image/color"
	"image/draw"
	"net/http"
	"net/mail"
	"net/url"
	"strconv"
	"strings"
	"sync"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	fwimage "github.com/DonaldMurillo/gofastr/framework/image"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/ui/icons"
	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
)

const landingEditorialFont = `"Iowan Old Style", "Palatino Linotype", Palatino, Georgia, serif`

func landingOpts(d theme.Density, tr theme.ButtonTreatment, r theme.ButtonRadius, fl theme.FieldLayout, fr theme.FieldRadius) theme.ComponentOptions {
	return theme.ComponentOptions{
		Density: d,
		Button:  theme.ButtonOptions{Treatment: tr, Radius: r},
		Field:   theme.FieldOptions{Layout: fl, Radius: fr},
	}
}

var (
	landingTightOptions     = landingOpts(theme.Compact, theme.Outline, theme.Square, theme.Inline, theme.FieldSquare)
	landingRelaxedOptions   = landingOpts(theme.Comfortable, theme.Filled, theme.Round, theme.Stacked, theme.FieldRound)
	landingSoftOptions      = landingOpts(theme.Comfortable, theme.Soft, theme.Pill, theme.Stacked, theme.FieldRound)
	landingEditorialOptions = landingOpts(theme.Comfortable, theme.Filled, theme.Square, theme.Inline, theme.FieldSquare)
	landingContrastOptions  = landingOpts(theme.Compact, theme.Outline, theme.Pill, theme.Stacked, theme.FieldSquare)
)

func landingDark(pri, fg, bg, surf, soft, bdr, bdrS, txt, muted, sub, danger string) *theme.Overrides {
	return &theme.Overrides{
		Primary: pri, PrimaryFg: fg, Accent: pri,
		Background: bg, Surface: surf, SurfaceSoft: soft, Border: bdr, BorderStrong: bdrS,
		Text: txt, TextMuted: muted, TextSubtle: sub, Danger: danger,
	}
}

func landingTheme(pri, bg, surf, soft, bdr, bdrS, txt, muted, sub, danger string, rSm, rMd, rLg int, font string, dark *theme.Overrides, opts theme.ComponentOptions) style.Theme {
	o := theme.Overrides{
		Primary: pri, PrimaryFg: "#FFFFFF", Accent: pri,
		Background: bg, Surface: surf, SurfaceSoft: soft, Border: bdr, BorderStrong: bdrS,
		Text: txt, TextMuted: muted, TextSubtle: sub, Danger: danger,
		RadiusSm: rSm, RadiusMd: rMd, RadiusLg: rLg, FontBody: font, FontHeading: font,
		Dark: dark, Components: opts,
	}
	if danger != "" {
		o.DangerFg = "#FFFFFF"
	}
	return theme.Default(o)
}

func withLandingOptions(t style.Theme, o theme.ComponentOptions) style.Theme {
	t.Components = o.Complete().Flattened()
	return t
}

func registerLanding(t style.Theme) style.ThemeRef {
	t.Layout = createTheme().Layout
	return style.RegisterThemeOverride(t)
}

type landingRoute struct {
	Segment          string
	Name             string
	Ref, Twin, Other style.ThemeRef
}

var (
	landingRoutes       = buildLandingRoutes()
	landingRefFramework = landingRoutes[0].Ref
	landingRefDense     = landingRoutes[1].Ref
)

func buildLandingRoutes() []landingRoute {
	editorial := landingTheme("#9F1239", "#FBF7F0", "#FFFFFF", "#F3ECE1", "#E4DACB", "#A8998A", "#1C1917", "#57534E", "#6F6963", "#B91C1C",
		0, 0, 2, landingEditorialFont,
		landingDark("#FDA4AF", "#4C0519", "#1A1613", "#231E1A", "#2E2722", "#3D342D", "#5C5046", "#F5EFE6", "#C8BFB3", "#A39A8E", "#F87171"),
		landingEditorialOptions)
	editorial.Radii.SM.Value, editorial.Radii.MD.Value = 0, 0

	specs := []struct {
		seg, name, other string
		t                style.Theme
		twinOpts         theme.ComponentOptions
	}{
		{"default", "Framework default", "dense", createTheme(), landingTightOptions},
		{"dense", "Dense", "default", landingTheme("#0F766E", "", "", "", "", "", "", "", "", "", 0, 0, 0, "",
			landingDark("#5EEAD4", "#042F2E", "#0C1A19", "#122422", "#1A2F2D", "#27403E", "#3E5B58", "#E6F5F3", "#A7C4C1", "#7FA3A0", ""),
			landingTightOptions), landingRelaxedOptions},
		{"soft", "Soft", "editorial", landingTheme("#6D28D9", "#FAF8FF", "#FFFFFF", "#EDE7FB", "#DDD6F3", "#B9AEDB", "#1E1B2E", "#5B5670", "#6E6887", "#B42318", 8, 14, 22, "",
			landingDark("#C4B5FD", "#1E1535", "#15111F", "#1E1A2B", "#2A2440", "#3A3354", "#564C78", "#EDE9FE", "#B3ABCB", "#8E86A8", "#F87171"),
			landingSoftOptions), landingTightOptions},
		{"editorial", "Editorial", "contrast", editorial, landingTightOptions},
		{"contrast", "High contrast", "soft", landingTheme("#0033CC", "#FFFFFF", "#FFFFFF", "#F2F2F2", "#000000", "#000000", "#000000", "#262626", "#404040", "#A30000", 4, 6, 10, "",
			landingDark("#FFD400", "#000000", "#000000", "#000000", "#141414", "#FFFFFF", "#FFFFFF", "#FFFFFF", "#E5E5E5", "#C7C7C7", "#FF8A8A"),
			landingContrastOptions), landingRelaxedOptions},
	}
	routes := make([]landingRoute, len(specs))
	bySeg := make(map[string]style.ThemeRef, len(specs))
	for i, sp := range specs {
		ref := registerLanding(sp.t)
		routes[i] = landingRoute{Segment: sp.seg, Name: sp.name, Ref: ref, Twin: registerLanding(withLandingOptions(sp.t, sp.twinOpts))}
		bySeg[sp.seg] = ref
	}
	for i, sp := range specs {
		routes[i].Other = bySeg[sp.other]
	}
	return routes
}

func landingOtherName(r landingRoute) string {
	for _, o := range landingRoutes {
		if o.Ref == r.Other {
			return o.Name
		}
	}
	return ""
}

func landingRouteFor(segment string) (landingRoute, bool) {
	for _, r := range landingRoutes {
		if r.Segment == segment {
			return r, true
		}
	}
	return landingRoute{}, false
}

func landingRoutePath(segment string) string { return "/examples/headless/" + segment + "/landing" }

func landingStaticPaths() []map[string]string {
	out := make([]map[string]string, len(landingRoutes))
	for i, r := range landingRoutes {
		out[i] = map[string]string{"theme": r.Segment}
	}
	return out
}

type HeadlessLandingScreen struct {
	Route     landingRoute
	Subscribe landingSubscribeState
}

func (s *HeadlessLandingScreen) ScreenTitle(context.Context) string {
	return "Headless landing · " + s.Route.Name + " theme"
}
func (s *HeadlessLandingScreen) ScreenDescription(context.Context) string {
	return "The theme layer and the Button rebuild on a real page: " + landingThemeCountWord() + " registered themes, option fixtures, nesting, and a cold LoadAuto insertion."
}
func (s *HeadlessLandingScreen) ScreenType() app.ScreenType { return app.ScreenPage }

func (s *HeadlessLandingScreen) SetParams(p map[string]string) {
	if r, ok := landingRouteFor(p["theme"]); ok {
		s.Route = r
	}
}

func (s *HeadlessLandingScreen) Load(ctx context.Context) error {
	if _, ok := landingRouteFor(s.Route.Segment); !ok {
		return errors.New("headless landing: unknown theme " + s.Route.Segment)
	}
	switch o := landingSubscribeOutcome(app.QueryFromContext(ctx).Get("subscribe")); o {
	case landingSubscribeOK:
		s.Subscribe = landingSubscribeState{Done: true}
	case landingSubscribeBlank, landingSubscribeInvalid:
		s.Subscribe = landingSubscribeState{Error: landingSubscribeMessage(o)}
	}
	return nil
}

func (s *HeadlessLandingScreen) StaticPaths(context.Context) []map[string]string {
	return landingStaticPaths()
}
func (s *HeadlessLandingScreen) Render() render.HTML                       { return s.render(context.Background()) }
func (s *HeadlessLandingScreen) RenderCtx(ctx context.Context) render.HTML { return s.render(ctx) }

func (s *HeadlessLandingScreen) render(ctx context.Context) render.HTML {
	r := s.Route
	return ui.Themed(r.Ref, container(
		ui.Stack(ui.StackConfig{Gap: ui.GapLG}, landingHero(r), landingThemeSwitcher(landingRoutePath, r.Segment)),
		landingContentSection(),
		landingNewsletterSection(r, s.Subscribe),
		landingFieldLayoutSection(),
		landingVariantsSection(),
		landingOptionsSection(r),
		landingNestingSection(r),
		landingSchemeSection(),
		landingBareSection(ctx),
		landingLateSection(),
	))
}

func landingThemeCountWord() string {
	words := []string{"no", "one", "two", "three", "four", "five", "six", "seven", "eight", "nine", "ten"}
	if n := len(landingRoutes); n < len(words) {
		return words[n]
	}
	return strconv.Itoa(len(landingRoutes))
}

func landingThemeSwitcher(pathFor func(string) string, current string) render.HTML {
	row := make([]render.HTML, 1, len(landingRoutes)+1)
	row[0] = ui.Muted(render.Text("Theme"))
	for _, r := range landingRoutes {
		cfg := ui.LinkButtonConfig{Label: r.Name, Href: pathFor(r.Segment), Variant: ui.ButtonSecondary}
		if r.Segment == current {
			cfg.Variant = ui.ButtonPrimary
			cfg.ExtraAttrs = html.Attrs{"aria-current": "page"}
		}
		row = append(row, ui.LinkButton(cfg))
	}
	return html.Nav(html.NavConfig{Label: "Themes", ID: "hl-theme-nav"},
		ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM, Align: ui.AlignCenter}, row...))
}

var (
	landingHeroImageOnce sync.Once
	landingHeroImageVal  struct{ fallback, placeholder string }
)

func landingHeroImage() (string, string) {
	landingHeroImageOnce.Do(func() {
		w, h := 960, 540
		canvas := image.NewNRGBA(image.Rect(0, 0, w, h))
		block := func(x0, y0, x1, y1 int, c color.NRGBA) {
			draw.Draw(canvas, image.Rect(x0, y0, x1, y1), &image.Uniform{C: c}, image.Point{}, draw.Src)
		}
		block(0, 0, w, h, color.NRGBA{0x1F, 0x1D, 0x1A, 0xFF})
		block(0, 0, w, h/7, color.NRGBA{0xF2, 0xB1, 0x4D, 0xFF})
		block(w/24, h/4, w/2, h-h/8, color.NRGBA{0x3A, 0x37, 0x33, 0xFF})
		block(w/2+w/24, h/4, w-w/24, h/2, color.NRGBA{0x14, 0xB8, 0xA6, 0xFF})
		block(w/2+w/24, h/2+h/24, w-w/24, h-h/8, color.NRGBA{0x6E, 0x7C, 0xF4, 0xFF})
		block(w/24, h-h/10, w/3, h-h/10+h/48, color.NRGBA{0xFA, 0xFA, 0xF9, 0xFF})
		src := fwimage.FromImage(canvas, fwimage.FormatPNG)
		full, err := src.JPEG(fwimage.JPEGOptions{Quality: 78}).DataURL()
		if err != nil {
			return
		}
		landingHeroImageVal.fallback = full
		if hash, err := src.BlurHash(4, 3); err == nil {
			if ph, err := fwimage.BlurHashDataURL(hash, fwimage.BlurHashRenderConfig{}); err == nil {
				landingHeroImageVal.placeholder = ph
			}
		}
	})
	return landingHeroImageVal.fallback, landingHeroImageVal.placeholder
}

func landingHero(r landingRoute) render.HTML {
	fallback, placeholder := landingHeroImage()
	return ui.Hero(ui.HeroConfig{
		Eyebrow:   "framework/ui on framework/headless",
		Title:     "One page, " + landingThemeCountWord() + " themes, zero bespoke CSS",
		Subtitle:  "Every control below reads its look from the route's registered theme: palette tokens for colour, component options for density, treatment and radius. Same markup, same classes, different theme boundary.",
		AriaLabel: "Headless landing, " + r.Name + " theme",
		Actions: []render.HTML{
			ui.LinkButton(ui.LinkButtonConfig{Label: "Get started", Href: "/get-started"}),
			ui.LinkButton(ui.LinkButtonConfig{Label: "How theming works", Href: "/docs/theming", Variant: ui.ButtonSecondary}),
		},
		Media: ui.PipelineImage(ui.PipelineImageConfig{
			Fallback: fallback, Placeholder: placeholder, Width: 960, Height: 540, Aspect: ui.ImageAspect16x9, Rounded: true,
			Alt: "A generated dashboard mockup standing in for a product shot, drawn through the framework's image pipeline.",
		}),
	})
}

const landingContentMarkdown = `This page is the living proof for two documents: [headless
components](/docs/ui-headless) own structure, and [theming](/docs/theming)
owns the look. Nothing between the hero and this sentence carries a
site-authored style; every value resolves through a theme variable.

### Why two layers

A component's structure — its tags, roles, label wiring — changes with the
design system's semantics, not with its palette. Splitting the two means a
re-skin is a theme edit, and an accessibility fix never re-opens a colour
decision. The [Button rebuild](/docs/ui-new-components) is the first
component to ship on that split.

### What the fixtures below prove

- **Options, not palette.** The "same palette" fixture changes only the
  option set; the colours are the page's own.
- **Nesting by inheritance.** Theme boundaries declare the option
  variables, component rules consume them, so A → B → A ends on A without
  a single descendant rule.
- **Demand loading.** The late fragment's stylesheet is not on the page
  until the runtime sees its marker.`

func landingContentSection() render.HTML {
	return ui.Section(ui.SectionConfig{
		ID: "hl-content", Heading: "The page under the theme",
		Description: "Long-form content, headings and links, all reading theme tokens.",
	}, ui.Markdown(ui.MarkdownConfig{Source: landingContentMarkdown}))
}

const (
	landingSubscribePath   = "/__site/headless/subscribe"
	landingLatePath        = "/__site/headless/late"
	landingSubscribeSignal = "hl-subscribe"
	landingLateSignal      = "hl-late"
)

type landingSubscribeState struct {
	Email, Error string
	Done         bool
}

type landingSubscribeOutcome string

const (
	landingSubscribeOK      landingSubscribeOutcome = "ok"
	landingSubscribeBlank   landingSubscribeOutcome = "blank"
	landingSubscribeInvalid landingSubscribeOutcome = "invalid"
)

func landingValidateEmail(email string) landingSubscribeOutcome {
	email = strings.TrimSpace(email)
	if email == "" {
		return landingSubscribeBlank
	}
	if _, err := mail.ParseAddress(email); err != nil {
		return landingSubscribeInvalid
	}
	return landingSubscribeOK
}

func landingSubscribeMessage(o landingSubscribeOutcome) string {
	switch o {
	case landingSubscribeBlank:
		return "Enter an email address."
	case landingSubscribeInvalid:
		return "That address does not parse as an email."
	}
	return ""
}

func renderLandingSubscribe(r landingRoute, state landingSubscribeState) render.HTML {
	if state.Done {
		detail := "A confirmation would go to " + state.Email + ". This demo keeps no list: the round trip is the point."
		if state.Email == "" {
			detail = "You are on the list. This demo keeps no list: the round trip is the point."
		}
		return ui.Callout(ui.CalloutConfig{Variant: ui.StatusSuccess, ID: "hl-subscribe-done", Title: "Subscribed"}, render.Text(detail))
	}
	var errs ui.FieldErrors
	if state.Error != "" {
		errs = ui.FieldErrors{"email": state.Error}
	}
	return ui.Form(ui.FormConfig{
		Action: landingSubscribePath, Method: "POST", ID: "hl-subscribe", SubmitLabel: "Subscribe",
		Errors: errs, FieldIDs: map[string]string{"email": "hl-subscribe-email"},
		FieldLabels: map[string]string{"email": "Email address"}, FieldOrder: []string{"email"}, NoValidate: true,
		ExtraAttrs: interactive.Post(landingSubscribePath).OnSuccess(interactive.SetSignal(landingSubscribeSignal)).Attrs(),
	},
		ui.TextField(ui.TextFieldConfig{
			Name: "email", Label: "Email address", ID: "hl-subscribe-email", Value: state.Email,
			Placeholder: "you@example.com", AutoComplete: "email", Required: true, Error: state.Error,
			Help: "One field, server-side validation, island round trip with script, plain POST without.",
		}),
		html.Input(html.InputConfig{Type: "hidden", Name: "theme", Value: r.Segment}),
	)
}

func landingNewsletterSection(r landingRoute, state landingSubscribeState) render.HTML {
	return ui.Section(ui.SectionConfig{
		ID: "hl-newsletter-section", Heading: "A form with a real round trip",
		Description: "Server-validated. With the runtime: an island swap and focus lands on the summary. Without script: the same POST redirects back and this page re-renders the answer.",
	}, interactive.BindHTML(html.Div(html.DivConfig{ID: "hl-newsletter"}, renderLandingSubscribe(r, state)), landingSubscribeSignal))
}

func serveHeadlessSubscribe(w http.ResponseWriter, r *http.Request) {
	var email, segment string
	island := strings.HasPrefix(r.Header.Get("Content-Type"), "application/json")
	if island {
		var body struct {
			Email string `json:"email"`
			Theme string `json:"theme"`
		}
		if !decodeStrictJSON(w, r, 4<<10, &body) {
			return
		}
		email, segment = body.Email, body.Theme
	} else {
		if !parseCappedForm(w, r, 4<<10, "invalid form body") {
			return
		}
		email, segment = r.PostForm.Get("email"), r.PostForm.Get("theme")
	}
	route, ok := landingRouteFor(segment)
	if !ok {
		http.Error(w, "unknown theme", http.StatusBadRequest)
		return
	}
	outcome := landingValidateEmail(email)
	state := landingSubscribeState{Email: strings.TrimSpace(email), Error: landingSubscribeMessage(outcome), Done: outcome == landingSubscribeOK}
	if island {
		render.RespondHTML(w, renderLandingSubscribe(route, state))
		return
	}
	http.Redirect(w, r, landingRoutePath(route.Segment)+"?"+url.Values{"subscribe": {string(outcome)}}.Encode(), http.StatusSeeOther)
}

func landingVariantsSection() render.HTML {
	variants := []struct {
		name    string
		variant ui.ButtonVariant
	}{
		{"Primary", ui.ButtonPrimary}, {"Secondary", ui.ButtonSecondary},
		{"Danger", ui.ButtonDanger}, {"Ghost", ui.ButtonGhost},
	}
	sizes := []struct {
		name string
		size ui.ButtonSize
	}{
		{"default", ui.ButtonSizeDefault}, {"small", ui.ButtonSizeSmall}, {"large", ui.ButtonSizeLarge},
	}
	rows := make([]render.HTML, 0, len(variants)+1)
	for _, v := range variants {
		buttons := make([]render.HTML, 0, len(sizes))
		for _, s := range sizes {
			id := ""
			if v.variant == ui.ButtonPrimary && s.size == ui.ButtonSizeDefault {
				id = "hl-variant-primary"
			}
			buttons = append(buttons, ui.Button(ui.ButtonConfig{Label: v.name + " · " + s.name, Variant: v.variant, Size: s.size, ID: id}))
		}
		rows = append(rows, ui.Stack(ui.StackConfig{Gap: ui.GapSM},
			html.Heading(html.HeadingConfig{Level: 3}, render.Text(v.name)),
			ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM}, buttons...)))
	}
	rows = append(rows, ui.Stack(ui.StackConfig{Gap: ui.GapSM},
		html.Heading(html.HeadingConfig{Level: 3}, render.Text("States and links")),
		ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM},
			ui.Button(ui.ButtonConfig{Label: "Disabled", Variant: ui.ButtonPrimary, Disabled: true}),
			ui.LinkButton(ui.LinkButtonConfig{Label: "With an icon", Href: "/docs/theming", Variant: ui.ButtonSecondary, Icon: icons.ArrowRight}),
			ui.LinkButton(ui.LinkButtonConfig{Label: "External ↗", Href: "https://github.com/DonaldMurillo/gofastr", Variant: ui.ButtonSecondary, External: true, Icon: icons.ArrowRight}),
		)))
	return ui.Section(ui.SectionConfig{
		ID: "hl-variants", Heading: "Every variant, every size",
		Description: "Variant is what a button means; treatment is how the theme draws it. One disabled, one with an icon, one external link.",
	}, ui.Stack(ui.StackConfig{}, rows...))
}

func landingLabelStack(label, note string, body ...render.HTML) render.HTML {
	items := []render.HTML{html.Heading(html.HeadingConfig{Level: 3}, render.Text(label))}
	if note != "" {
		items = append(items, html.Paragraph(html.TextConfig{}, render.Text(note)))
	}
	return ui.Stack(ui.StackConfig{Gap: ui.GapSM}, append(items, body...)...)
}

func landingOptionsSection(r landingRoute) render.HTML {
	pair := func() render.HTML {
		return ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM},
			ui.Button(ui.ButtonConfig{Label: "Primary", Variant: ui.ButtonPrimary}),
			ui.Button(ui.ButtonConfig{Label: "Danger", Variant: ui.ButtonDanger}))
	}
	return ui.Section(ui.SectionConfig{
		ID: "hl-options", Heading: "Same palette, two option sets",
		Description: "The right panel is a nested ui.Themed whose theme keeps this page's tokens and changes only the options. Colour stays; density, treatment and radius flip.",
	}, ui.Grid(ui.GridConfig{Min: "18rem"},
		landingLabelStack("This page's theme", "Density, treatment and radius as registered for the route.", pair()),
		ui.Themed(r.Twin, ui.Card(ui.CardConfig{},
			landingLabelStack("The other option set", "Same palette, the flipped option set: the option compiler's work isolated from the tokens.", pair()))),
	))
}

func landingNestLevel(label, note string) render.HTML {
	return landingLabelStack(label, note, ui.Button(ui.ButtonConfig{Label: label, Variant: ui.ButtonPrimary}))
}

func landingNestingSection(r landingRoute) render.HTML {
	inner := ui.Themed(r.Ref, ui.Card(ui.CardConfig{},
		landingNestLevel(r.Name+" again", "The innermost scope redeclares the complete option set, so it wins by proximity: A → B → A ends on A.")))
	middle := ui.Themed(r.Other, ui.Card(ui.CardConfig{}, ui.Stack(ui.StackConfig{Gap: ui.GapSM},
		landingNestLevel(landingOtherName(r), "The other registered theme, nested inside the page's scope."), inner)))
	return ui.Section(ui.SectionConfig{
		ID: "hl-nesting", Heading: "Nesting A → B → A",
		Description: "Three primary buttons. Each boundary declares the full option set; read the computed values and the innermost A matches the outer A.",
	}, ui.Stack(ui.StackConfig{Gap: ui.GapSM}, landingNestLevel(r.Name, "The page's theme: the outer A."), middle))
}

func landingSchemeSection() render.HTML {
	return ui.Section(ui.SectionConfig{
		ID: "hl-scheme", Heading: "Light, dark, system",
		Description: "The pill forces a scheme independent of the OS setting; Auto follows it. Scoped dark palettes flip with the document, not the wrapper.",
	}, ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM}, ui.ThemeToggle(ui.ThemeToggleConfig{Variant: ui.ThemeTogglePill, ID: "hl-scheme-toggle"})))
}

func landingBareSection(ctx context.Context) render.HTML {
	return ui.Section(ui.SectionConfig{
		ID: "hl-bare", Heading: "Bare headless, styled ui",
		Description: "The left button is headless.Button with a nil Classes: structure, roles, no classes, no stylesheet. The right one is ui.Button on the same page. The banner beneath is headless.SystemBanner with its Strings resolved from the request through ui.StringsFor — English words here, the reader's locale the moment the site installs a translator.",
	}, ui.Grid(ui.GridConfig{Min: "18rem"},
		landingLabelStack("headless.Button, nil Classes", "", headless.Button(headless.ButtonProps{Label: "Bare headless button", Type: "button", ID: "hl-bare-button"}, nil)),
		landingLabelStack("ui.Button", "", ui.Button(ui.ButtonConfig{Label: "Styled ui button", Variant: ui.ButtonPrimary, ID: "hl-styled-button"})),
		landingLabelStack("headless.SystemBanner, ui.StringsFor(ctx)", "", headless.SystemBanner(headless.SystemBannerProps{
			ID: "hl-bare-banner", Tone: "info", Title: "Strings from the request", Shown: true, Strings: ui.StringsFor(ctx),
			Text: "The tone word and the dismiss name are headless.Strings fields; ui.StringsFor resolves them per request.",
		}, nil)),
	))
}

func landingLateSection() render.HTML {
	button := ui.Button(ui.ButtonConfig{
		Label: "Load the late fragment", ID: "hl-late-button",
		ExtraAttrs: interactive.Get(landingLatePath).OnSuccess(interactive.SetSignal(landingLateSignal)).Attrs(),
	})
	region := interactive.BindHTML(html.Div(html.DivConfig{ID: "hl-late-region"},
		html.Paragraph(html.TextConfig{}, render.Text("Nothing loaded yet. The fragment's component stylesheet is not on this page."))), landingLateSignal)
	return ui.Section(ui.SectionConfig{
		ID: "hl-late", Heading: "A cold LoadAuto insertion",
		Description: "Button is LoadAlways and proves nothing about demand loading. The fragment below arrives with a ui.Callout, whose sheet is LoadAuto and absent here: the runtime must fetch it when the marker appears.",
	}, ui.Stack(ui.StackConfig{Gap: ui.GapSM}, button, region))
}

func landingFieldLayoutSection() render.HTML {
	return ui.Section(ui.SectionConfig{
		ID: "hl-field-layout-section", Heading: "Field layouts under constraint",
		Description: "The dense route lays labels out inline; below the sheet's width, in a narrow container as much as a narrow viewport, the rows stack instead of overflowing.",
	}, ui.Grid(ui.GridConfig{Min: "20rem"},
		ui.TextField(ui.TextFieldConfig{
			Name: "hl-layout-long", ID: "hl-field-long",
			Label: "Primary disaster recovery contact for this region, including out-of-hours escalation",
			Help:  "A label this long wraps rather than widening its track.",
		}),
		ui.TextField(ui.TextFieldConfig{
			Name: "hl-layout-both", ID: "hl-field-both", Label: "Port", Value: "65536",
			Help: "The rule: 1–65535.", Error: "The violation: 65536 is outside the range.",
		}),
		ui.FormField(ui.FormFieldConfig{
			Label: "Monthly budget", For: "hl-field-group", Help: "A field whose control is an input group.",
			Input: func(c headless.FieldControl) render.HTML {
				return ui.InputGroup(ui.InputGroupConfig{
					Prepend: render.Text("$"), Append: render.Text("USD"),
					Input: ui.Control(ui.ControlConfig{Field: c, Type: "number", Name: "hl-layout-budget"}),
				})
			},
		}),
		ui.InputGroup(ui.InputGroupConfig{
			Append: render.Text("items"),
			Input: ui.TextField(ui.TextFieldConfig{
				Name: "hl-layout-quantity", Label: "Quantity", ID: "hl-field-in-group", Help: "A whole field inside a group.",
			}),
		}),
		ui.Checkbox(ui.ToggleConfig{Name: "hl-layout-copy", Label: "Email me a copy of every alert", Value: "on", ID: "hl-field-checkbox"}),
	))
}

func serveHeadlessLate(w http.ResponseWriter, _ *http.Request) {
	render.RespondHTML(w, ui.Callout(ui.CalloutConfig{
		Variant: ui.StatusInfo, ID: "hl-late-fragment", Title: "Late fragment",
	}, render.Text("This callout arrived after a click, and its stylesheet was fetched on arrival: the marker the runtime scans for is what loaded it, not the page.")))
}
