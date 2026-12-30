package ui

import (
	"context"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core-ui/widget/preset"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
	"github.com/DonaldMurillo/gofastr/internal/uiaction"
)

// CommandPaletteConfig configures the command palette.
type CommandPaletteConfig struct {
	// Name identifies the modal widget. Default "command-palette".
	Name string
	// RPCPath is the search endpoint answering option rows. Required unless Commands is set.
	RPCPath string
	// Placeholder is the input placeholder. Default "Type a command or search…".
	Placeholder string
	// Shortcut is the chord that opens the palette. Default "Meta+K".
	Shortcut string
	// DebounceMs is the search debounce window. Default 150.
	DebounceMs int
	// TriggerLabel is the trigger's accessible name. Default "Open command palette".
	TriggerLabel string
	// Trigger picks how the trigger draws. Default PaletteTriggerHidden.
	Trigger PaletteTrigger
	// TriggerText is the field trigger's visible text. Default: the placeholder.
	TriggerText string
	// EmptyHTML is the fallback listbox HTML rendered at first paint when Commands is empty.
	EmptyHTML string
	// AutoHighlight makes the first enabled option active whenever the listbox
	// opens or receives remote results, so Enter activates the top match.
	AutoHighlight bool
	// FetchOnFocus asks RPCPath for initial suggestions when the palette opens
	// with an empty listbox. Requires RPCPath.
	FetchOnFocus bool
	// Commands is the initial list shown on open. Without RPCPath it is
	// filtered client-side; with RPCPath it renders at first paint until
	// the reader types.
	Commands []PaletteCommand
	// Search adds battery/sitesearch full-text results after the Commands;
	// it requires Commands and cannot be combined with RPCPath.
	Search bool
	// SearchPage is the same-origin search page the last result row opens; it requires Search.
	SearchPage string
	// FallbackHref is the same-origin page the trigger links to without script. Required.
	FallbackHref string
	// Ctx resolves the trigger CommandPalette returns. Nil uses English.
	Ctx context.Context
	// ExtraAttrs land on the palette panel; class, id and data-cui-* are dropped.
	ExtraAttrs html.Attrs
}

// PaletteCommand is one entry in a static command-palette list, or
// one result row a search endpoint answers through PaletteResults.
type PaletteCommand struct {
	Label string
	Href  string
	Meta  string
}

// PaletteTrigger names how CommandPalette draws its trigger.
type PaletteTrigger string

const (
	// PaletteTriggerHidden is a visually hidden link carrying the shortcut.
	PaletteTriggerHidden PaletteTrigger = ""
	// PaletteTriggerField is a visible search field with the shortcut's keycaps.
	PaletteTriggerField PaletteTrigger = "field"
)

// CommandPalette returns a trigger resolved with cfg.Ctx and the Modal
// preset to mount once. It panics on a config no palette can draw.
func CommandPalette(cfg CommandPaletteConfig) (render.HTML, *widget.Builder) {
	return commandPalette(cfg, nil)
}

// CommandPaletteFunc is CommandPalette with the body built per request
// by build; the widget's Name and Shortcut come from
// build(context.Background()).
func CommandPaletteFunc(build func(ctx context.Context) CommandPaletteConfig) *widget.Builder {
	if build == nil {
		panic("ui.CommandPaletteFunc: build is nil")
	}
	_, b := commandPalette(build(context.Background()), build)
	return b
}

func checkCommandPalette(cfg CommandPaletteConfig) {
	if cfg.RPCPath == "" && len(cfg.Commands) == 0 {
		panic("ui: CommandPalette requires RPCPath or Commands")
	}
	if cfg.FetchOnFocus && cfg.RPCPath == "" {
		panic("ui: CommandPalette FetchOnFocus requires RPCPath")
	}
	if cfg.Search && len(cfg.Commands) == 0 {
		panic("ui: CommandPalette Search requires Commands — they are the list a reader sees before typing")
	}
	if cfg.Search && cfg.RPCPath != "" {
		panic("ui: CommandPalette Search cannot be combined with RPCPath — Search uses battery/sitesearch, RPCPath searches an app endpoint")
	}
	if cfg.SearchPage != "" && (!cfg.Search || !uiaction.SameOriginPath(cfg.SearchPage) || strings.ContainsAny(cfg.SearchPage, "?#")) {
		panic("ui: CommandPalette SearchPage needs Search and a same-origin path starting with /, not " + strconv.Quote(cfg.SearchPage))
	}
	if cfg.FallbackHref == "" {
		panic("ui: CommandPalette requires FallbackHref — a modal trigger with no ordinary navigation path is a button a scriptless reader cannot use")
	}
	if cfg.FallbackHref == "#" {
		panic("ui: CommandPalette FallbackHref must be a real same-origin destination, not #")
	}
	if !uiaction.SameOriginPath(cfg.FallbackHref) {
		panic("ui: CommandPalette FallbackHref must be same-origin and start with /, not " + cfg.FallbackHref)
	}
}

// CommandPaletteTrigger renders the palette's trigger with ctx, not
// cfg.Ctx, resolving its default words.
func CommandPaletteTrigger(ctx context.Context, cfg CommandPaletteConfig) render.HTML {
	checkCommandPalette(cfg)
	ctx = bgCtx(ctx)
	name := cfg.Name
	if name == "" {
		name = "command-palette"
	}
	placeholder := palettePlaceholder(ctx, cfg)
	shortcut := cfg.Shortcut
	if shortcut == "" {
		shortcut = "Meta+K"
	}
	triggerLabel := cfg.TriggerLabel
	if triggerLabel == "" {
		triggerLabel = i18nui.CommandPaletteOpen.Text(ctx)
	}
	triggerAttrs := map[string]string{
		"href":                    cfg.FallbackHref,
		"class":                   "fui-visually-hidden",
		"data-cui-open":           name,
		"data-hui-shortcut-click": shortcut,
		"aria-label":              triggerLabel,
	}
	var trigger render.HTML
	switch cfg.Trigger {
	case PaletteTriggerHidden:
		trigger = render.Tag("a", triggerAttrs, render.Text(triggerLabel))
	case PaletteTriggerField:
		text := cfg.TriggerText
		if text == "" {
			text = placeholder
		}
		triggerAttrs["class"] = "fui-cmd-trigger"
		trigger = commandPaletteTriggerStyle.WrapHTML(render.Tag("a", triggerAttrs,
			headless.Own(Icon("search", IconConfig{Class: "fui-cmd-trigger__icon"})),
			html.Span(html.TextConfig{Class: "fui-cmd-trigger__text", ExtraAttrs: html.Attrs{"data-cui-internal": ""}}, render.Text(text)),
			html.Kbd(html.TextConfig{Class: "fui-cmd-trigger__kbd", ExtraAttrs: html.Attrs{"aria-hidden": "true", "data-cui-internal": ""}},
				render.Text(shortcutGlyphs(shortcut))),
		))
	default:
		panic("ui: CommandPalette unknown Trigger " + strconv.Quote(string(cfg.Trigger)) + "; use PaletteTriggerHidden or PaletteTriggerField")
	}
	return trigger
}

func commandPalette(cfg CommandPaletteConfig, build func(context.Context) CommandPaletteConfig) (render.HTML, *widget.Builder) {
	trigger := CommandPaletteTrigger(cfg.Ctx, cfg)
	name := cfg.Name
	if name == "" {
		name = "command-palette"
	}
	slot := requestSlot{build: func(ctx context.Context) component.Component {
		c := cfg
		if build != nil {
			c = build(ctx)
			checkCommandPalette(c)
		}
		debounce := c.DebounceMs
		if debounce <= 0 {
			debounce = 150
		}
		return &commandPaletteSlot{
			widgetName:    name,
			rpcPath:       c.RPCPath,
			fallbackHref:  c.FallbackHref,
			placeholder:   palettePlaceholder(ctx, c),
			debounceMs:    debounce,
			emptyHTML:     c.EmptyHTML,
			autoHighlight: c.AutoHighlight,
			fetchOnFocus:  c.FetchOnFocus,
			search:        c.Search,
			options:       paletteCommandsToOptions(c.Commands),
			title:         i18nui.CommandPaletteTitle.Text(ctx),
			navigateLabel: i18nui.CommandPaletteNavigate.Text(ctx),
			selectLabel:   i18nui.CommandPaletteSelect.Text(ctx),
			closeLabel:    i18nui.CommandPaletteClose.Text(ctx),
			escKey:        i18nui.KeyEsc.Text(ctx),
			loadingLabel:  i18nui.HuiComboboxLoading.Text(ctx),
			emptyLabel:    i18nui.HuiComboboxNoResults.Text(ctx),
			searchPage:    c.SearchPage,
			allLabel:      i18nui.SearchResultsAll.Text(ctx),
			words:         stringsForReadOnly(ctx),
			extraAttrs:    html.SafeExtraAttrs(c.ExtraAttrs),
		}
	}}
	b := preset.Modal(name).
		Hidden().
		Role("dialog").
		LabelledBy(name+"-title").
		Slot("body", slot)
	return trigger, b
}

func palettePlaceholder(ctx context.Context, cfg CommandPaletteConfig) string {
	if cfg.Placeholder != "" {
		return cfg.Placeholder
	}
	return i18nui.CommandPalettePlaceholder.Text(ctx)
}

func shortcutGlyphs(chord string) string {
	glyph := map[string]string{"meta": "⌘", "mod": "⌘", "cmd": "⌘", "ctrl": "Ctrl ", "control": "Ctrl ", "alt": "⌥", "option": "⌥", "shift": "⇧"}
	var b strings.Builder
	for _, part := range strings.Split(chord, "+") {
		if g, ok := glyph[strings.ToLower(part)]; ok {
			b.WriteString(g)
			continue
		}
		b.WriteString(strings.ToUpper(part))
	}
	return b.String()
}

// PaletteResults renders the option rows a palette search endpoint
// answers for the named palette. A safe Href renders a link.
// With no commands it renders one disabled row with a localized default.
func PaletteResults(ctx context.Context, name string, cmds []PaletteCommand, empty string) render.HTML {
	ctx = bgCtx(ctx)
	if name == "" {
		name = "command-palette"
	}
	opts := paletteCommandsToOptions(cmds)
	if len(opts) == 0 {
		if empty == "" {
			empty = i18nui.HuiComboboxNoResults.Text(ctx)
		}
		opts = []headless.ComboboxOption{{Label: empty, Disabled: true}}
	}
	listboxID := name + "-input-listbox"
	for i := range opts {
		opts[i].ID = listboxID + "-res-" + strconv.Itoa(i)
	}
	return headless.ComboboxRows(listboxID, opts, paletteComboboxClasses.get())
}

func paletteCommandsToOptions(cmds []PaletteCommand) []headless.ComboboxOption {
	if len(cmds) == 0 {
		return nil
	}
	opts := make([]headless.ComboboxOption, 0, len(cmds))
	for _, c := range cmds {
		opts = append(opts, headless.ComboboxOption{Label: c.Label, Value: c.Label, Href: c.Href, Meta: c.Meta})
	}
	return opts
}

var paletteComboboxClasses = lazyClasses{fn: func() headless.Classes {
	return headless.Classes{
		headless.PartRoot: "fui-cmd-palette__field", headless.PartLabel: "fui-visually-hidden",
		headless.PartComboboxInput: "fui-cmd-palette__input", headless.PartComboboxForm: "fui-cmd-palette__combobox",
		headless.PartComboboxListbox: "fui-cmd-palette__listbox", headless.PartComboboxOption: "fui-cmd-palette__option",
		headless.PartComboboxEmpty: "fui-cmd-palette__empty", headless.PartText: "fui-cmd-palette__option-label",
		headless.PartComboboxMeta: "fui-cmd-palette__option-meta", headless.PartComboboxStatus: "fui-visually-hidden",
	}
}}

type commandPaletteSlot struct {
	widgetName    string
	fallbackHref  string
	rpcPath       string
	placeholder   string
	debounceMs    int
	emptyHTML     string
	autoHighlight bool
	fetchOnFocus  bool
	search        bool
	options       []headless.ComboboxOption
	title         string
	navigateLabel string
	selectLabel   string
	closeLabel    string
	escKey        string
	loadingLabel  string
	emptyLabel    string
	searchPage    string
	allLabel      string
	words         *headless.Strings
	extraAttrs    html.Attrs
}

func (s *commandPaletteSlot) Render() render.HTML {
	titleID := s.widgetName + "-title"
	signalName := s.widgetName + "-results"
	inputID := s.widgetName + "-input"
	title := s.title
	if title == "" {
		title = i18nui.CommandPaletteTitle.Text(context.Background())
	}
	escKey := s.escKey
	if escKey == "" {
		escKey = i18nui.KeyEsc.Text(context.Background())
	}
	closeLabel := s.closeLabel
	if closeLabel == "" {
		closeLabel = i18nui.CommandPaletteClose.Text(context.Background())
	}

	srTitle := html.Heading(html.HeadingConfig{
		Level: 2, ID: titleID, Class: "fui-visually-hidden",
	}, render.Text(title))

	var island *headless.Island
	if s.rpcPath != "" {
		island = &headless.Island{Endpoint: s.rpcPath, Signal: signalName}
	}
	opts := make([]headless.ComboboxOption, len(s.options))
	for i, o := range s.options {
		opts[i] = headless.ComboboxOption{Value: o.Value, Label: o.Label, Href: o.Href, Meta: o.Meta}
	}
	var parts headless.Parts
	if s.search {
		parts.Attrs = headless.PartAttrs{headless.PartComboboxListbox: {
			"data-search":         "",
			"data-search-loading": s.loadingLabel,
			"data-search-empty":   s.emptyLabel,
		}}
		if s.searchPage != "" {
			parts.Attrs[headless.PartComboboxListbox]["data-search-all"] = s.searchPage
			parts.Attrs[headless.PartComboboxListbox]["data-search-all-label"] = s.allLabel
		}
	}
	combo := headless.Combobox(headless.ComboboxProps{
		ID:             inputID,
		Name:           "q",
		Label:          title,
		Placeholder:    s.placeholder,
		Island:         island,
		NoScriptAction: s.fallbackHref,
		DebounceMS:     s.debounceMs,
		Options:        opts,
		EmptyHTML:      render.HTML(s.emptyHTML),
		Inline:         true,
		AutoHighlight:  s.autoHighlight,
		FetchOnFocus:   s.fetchOnFocus,
		Parts:          parts,
		Strings:        s.words,
	}, paletteComboboxClasses.get())

	closeBtn := render.Tag("button", map[string]string{
		"class":           "fui-cmd-palette__close",
		"type":            "button",
		"data-cui-action": "close",
		"aria-label":      closeLabel,
	}, Icon("close", IconConfig{Class: "fui-cmd-palette__close-icon"}))

	hints := html.Div(html.DivConfig{
		Class:      "fui-cmd-palette__hints",
		ExtraAttrs: html.Attrs{"aria-hidden": "true"},
	},
		hintChip("↑↓", s.navigateLabel),
		hintChip("↵", s.selectLabel),
		hintChip(escKey, closeLabel),
	)
	footer := html.Div(html.DivConfig{Class: "fui-cmd-palette__footer"},
		closeBtn,
		hints,
	)

	return commandPaletteStyle.WrapHTML(html.Div(html.DivConfig{
		Class:      "fui-cmd-palette cui-slot-bare",
		ExtraAttrs: s.extraAttrs,
	}, srTitle, combo, footer))
}

func hintChip(key, label string) render.HTML {
	return html.Span(html.TextConfig{Class: "fui-cmd-palette__hint"},
		html.Kbd(html.TextConfig{Class: "fui-cmd-palette__kbd"}, render.Text(key)),
		html.Span(html.TextConfig{Class: "fui-cmd-palette__hint-label"}, render.Text(label)),
	)
}

var _ component.Component = (*commandPaletteSlot)(nil)

var commandPaletteStyle = registry.LazyStyle{Name: "ui-cmd-palette", CSS: commandPaletteCSS}

func commandPaletteCSS(_ style.Theme) string {
	return staticCSS("commandPalette.css") + style.TouchFloor("var(--text-base, 1rem)") + staticCSS("commandPalette_2.css")
}

var commandPaletteTriggerStyle = registerStaticCSS("ui-cmd-palette-trigger", "commandPaletteTrigger.css")
