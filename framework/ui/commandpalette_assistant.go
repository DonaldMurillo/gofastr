package ui

import (
	"context"
	_ "embed"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/compute"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
	"github.com/DonaldMurillo/gofastr/internal/uiaction"
)

//go:embed paletteassistant.js
var paletteAssistantJS string

// The marker loads the module as the palette opens, so the Ask button
// needs no click replay; every page's behaviours block stays smaller.
var _ = registry.RegisterBehavior("palette-assistant", paletteAssistantJS,
	registry.Markers("[data-fui-palette-assistant]"),
	registry.Requires("compute"))

// PaletteAssistant lets a reader of a CommandPalette describe the page
// they want in plain words. The palette sends the words and one
// open_page tool, whose page argument is one of the Commands' labels, to
// a tool-calling model in a core-ui/compute worker, and opens the Href
// of the command the model names. A label the model invents opens
// nothing; its words never become a URL.
//
// The worker answers the palette's call like the Cactus Needle worker
// in gofastr-plugins/example: the payload carries prompt, systemPrompt
// and tools, and the result holds function_calls, at its top level or
// under parsed, each a name and arguments (an object or a JSON string).
type PaletteAssistant struct {
	// Worker is the registered compute worker that runs the model. Required.
	Worker string
	// Fn is the worker function the palette calls. Default "complete".
	Fn string
	// Payload adds JSON fields to every call, such as the model file
	// and asset paths the worker reads. It cannot set prompt,
	// systemPrompt or tools.
	Payload map[string]any
	// Hint replaces the localized line telling the reader they can ask
	// in plain words.
	Hint string
}

// paletteAssistantMaxRoutes bounds the open_page tool: every label
// rides each call's prompt, and a small on-device model has little room.
const paletteAssistantMaxRoutes = 64

const (
	paletteAssistantTool   = "open_page"
	paletteAssistantSystem = "You route a visitor to one page of this site. Call open_page with the page that best matches what they ask for."
)

var paletteAssistantReserved = []string{"prompt", "systemPrompt", "tools"}

// paletteAssistantRoute is one page the assistant may open.
type paletteAssistantRoute struct {
	label, href, meta string
}

// paletteAssistantRoutes keeps the Commands an assistant may open: a
// same-origin path, under a label no earlier command took.
func paletteAssistantRoutes(cmds []PaletteCommand) []paletteAssistantRoute {
	seen := map[string]bool{}
	var out []paletteAssistantRoute
	for _, c := range cmds {
		label := strings.TrimSpace(c.Label)
		key := strings.ToLower(label)
		if label == "" || seen[key] || !uiaction.SameOriginPath(c.Href) {
			continue
		}
		seen[key] = true
		out = append(out, paletteAssistantRoute{label: label, href: c.Href, meta: strings.TrimSpace(c.Meta)})
	}
	return out
}

func checkPaletteAssistant(cfg CommandPaletteConfig) {
	a := cfg.Assistant
	if a == nil {
		return
	}
	if !compute.ValidName(a.Worker) {
		panic("ui: CommandPalette Assistant Worker must be a compute worker name (1-64 lowercase letters, digits, - or _), not " + strconv.Quote(a.Worker))
	}
	if a.Fn != "" && strings.TrimSpace(a.Fn) != a.Fn {
		panic("ui: CommandPalette Assistant Fn " + strconv.Quote(a.Fn) + " has surrounding space")
	}
	for _, k := range paletteAssistantReserved {
		if _, ok := a.Payload[k]; ok {
			panic("ui: CommandPalette Assistant Payload cannot set " + k + " — the palette writes it on every call")
		}
	}
	if _, err := json.Marshal(a.Payload); err != nil {
		panic("ui: CommandPalette Assistant Payload does not encode as JSON: " + err.Error())
	}
	n := len(paletteAssistantRoutes(cfg.Commands))
	if n == 0 {
		panic("ui: CommandPalette Assistant needs Commands with a same-origin Href — they are the only pages it may open")
	}
	if n > paletteAssistantMaxRoutes {
		panic("ui: CommandPalette Assistant routes to at most " + strconv.Itoa(paletteAssistantMaxRoutes) + " Commands, got " + strconv.Itoa(n) + " — every label rides each call to a small model")
	}
}

// paletteAssistantConfig is the JSON the palette-assistant module reads
// off the assistant bar.
func paletteAssistantConfig(ctx context.Context, a *PaletteAssistant, cmds []PaletteCommand) string {
	routes := paletteAssistantRoutes(cmds)
	labels := make([]string, len(routes))
	var pages strings.Builder
	pages.WriteString("The page to open, by its exact name.")
	for i, r := range routes {
		labels[i] = r.label
		if r.meta != "" {
			pages.WriteString(" " + r.label + ": " + r.meta + ".")
		}
	}
	fn := a.Fn
	if fn == "" {
		fn = "complete"
	}
	wire := map[string]any{
		"worker":  a.Worker,
		"fn":      fn,
		"payload": a.Payload,
		"system":  paletteAssistantSystem,
		"tool": map[string]any{
			"name":        paletteAssistantTool,
			"description": "Open one page of this site",
			"parameters": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"page": map[string]any{"type": "string", "description": pages.String(), "enum": labels},
				},
				"required": []string{"page"},
			},
		},
		"routes": labels,
		"words": map[string]string{
			"hint":    paletteAssistantHint(ctx, a),
			"asking":  i18nui.CommandPaletteAsking.Text(ctx),
			"loading": i18nui.CommandPaletteAssistLoad.Text(ctx),
			"none":    i18nui.CommandPaletteAssistNone.Text(ctx),
			"error":   i18nui.CommandPaletteAssistError.Text(ctx),
		},
	}
	b, err := json.Marshal(wire)
	if err != nil {
		panic("ui: CommandPalette Assistant config does not encode as JSON: " + err.Error())
	}
	return string(b)
}

func paletteAssistantHint(ctx context.Context, a *PaletteAssistant) string {
	if a.Hint != "" {
		return a.Hint
	}
	return i18nui.CommandPaletteAssistHint.Text(ctx)
}

// paletteAssistantView is what one request renders of an assistant.
type paletteAssistantView struct {
	config, hint, ask, askKey string
	routes                    []paletteAssistantRoute
}

func newPaletteAssistantView(ctx context.Context, cfg CommandPaletteConfig) *paletteAssistantView {
	if cfg.Assistant == nil {
		return nil
	}
	// Checked at render, not at config: workers register in init, and a
	// palette built before them would refuse a name that will exist.
	if _, ok := compute.LookupWorker(cfg.Assistant.Worker); !ok {
		panic("ui: CommandPalette Assistant Worker " + strconv.Quote(cfg.Assistant.Worker) + " is not a registered compute worker — register it with compute.RegisterWorker or compute.RegisterWorkerWithOptions")
	}
	shortcut := cfg.Shortcut
	if shortcut == "" {
		shortcut = "Meta+K"
	}
	mod := "Meta"
	if lower := strings.ToLower(shortcut); strings.Contains(lower, "ctrl") || strings.Contains(lower, "control") {
		mod = "Ctrl"
	}
	return &paletteAssistantView{
		config: paletteAssistantConfig(ctx, cfg.Assistant, cfg.Commands),
		hint:   paletteAssistantHint(ctx, cfg.Assistant),
		ask:    i18nui.CommandPaletteAsk.Text(ctx),
		askKey: shortcutGlyphs(mod) + "↵",
		routes: paletteAssistantRoutes(cfg.Commands),
	}
}

// render draws the assistant bar between the list and the footer: the hint,
// which the module rewrites as the answer comes, the Ask button, and one
// hidden link per route. The module opens a route's link href, not the
// Href itself, so a locale prefix or a static export's base path, which
// rewrite every link in the page, reach the assistant's pages too.
func (v *paletteAssistantView) render(inputID string) render.HTML {
	statusID := inputID + "-assist"
	links := make([]render.HTML, len(v.routes))
	for i, r := range v.routes {
		links[i] = render.Tag("a", map[string]string{"href": r.href, "tabindex": "-1"}, render.Text(r.label))
	}
	bar := map[string]string{
		"class":                             "fui-cmd-palette__assist",
		"data-fui-palette-assistant":        inputID,
		"data-fui-palette-assistant-config": v.config,
	}
	return render.Tag("div", bar,
		headless.Own(Icon("compass", IconConfig{Class: "fui-cmd-palette__assist-icon"})),
		render.Tag("p", map[string]string{
			"id":                                statusID,
			"class":                             "fui-cmd-palette__assist-text",
			"role":                              "status",
			"data-fui-palette-assistant-status": "",
		}, render.Text(v.hint)),
		render.Tag("button", map[string]string{
			"type":                 "button",
			"class":                "fui-cmd-palette__assist-ask",
			"data-fui-palette-ask": "",
		},
			render.Text(v.ask),
			render.Tag("kbd", map[string]string{"class": "fui-cmd-palette__kbd", "aria-hidden": "true"}, render.Text(v.askKey)),
		),
		render.Tag("span", map[string]string{"hidden": "", "data-fui-palette-assistant-routes": ""}, links...),
	)
}
