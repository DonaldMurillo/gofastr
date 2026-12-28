package main

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"path"
	"slices"
	"strings"
	"sync"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

//go:embed plugins/plugins.json
var pluginRegistryJSON []byte

type pluginRegistry struct {
	RegistryVersion string          `json:"registryVersion"`
	Comment         string          `json:"$comment,omitempty"`
	Description     string          `json:"description"`
	Framework       pluginFramework `json:"framework"`
	Plugins         []pluginEntry   `json:"plugins"`
	Release         *pluginRelease  `json:"release,omitempty"`
}

type pluginFramework struct {
	Name       string `json:"name"`
	ModulePath string `json:"modulePath"`
	Note       string `json:"note,omitempty"`
}

type pluginRelease struct {
	Tag       string `json:"tag"`
	Commit    string `json:"commit"`
	Published string `json:"published"`
	Source    string `json:"source"`
}

type pluginEntry struct {
	Name                 string   `json:"name"`
	ModulePath           string   `json:"modulePath"`
	Version              string   `json:"version"`
	Description          string   `json:"description"`
	Isolation            string   `json:"isolation"`
	Trusted              bool     `json:"trusted,omitempty"`
	Sandbox              []string `json:"sandbox,omitempty"`
	Capabilities         []string `json:"capabilities"`
	OptionalCapabilities []string `json:"optionalCapabilities,omitempty"`
	CSP                  []string `json:"csp,omitempty"`
	FrameworkCompat      string   `json:"frameworkCompat"`
	RoutePrefix          string   `json:"routePrefix"`
	Entry                string   `json:"entry"`
	Schema               string   `json:"schema"`
	MinHeight            string   `json:"minHeight"`
	Docs                 string   `json:"docs"`
}

func parsePluginRegistry(data []byte) (*pluginRegistry, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var reg pluginRegistry
	if err := dec.Decode(&reg); err != nil {
		return nil, fmt.Errorf("plugins.json: %w", err)
	}
	if reg.RegistryVersion != "1" {
		return nil, fmt.Errorf("plugins.json: registryVersion %q, this site renders version 1", reg.RegistryVersion)
	}
	if reg.Release == nil || reg.Release.Tag == "" {
		return nil, fmt.Errorf("plugins.json: no release stamp; vendor a published copy with scripts/vendor-plugins-json.sh")
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, fmt.Errorf("plugins.json: trailing data after the registry object")
	}
	if err := validatePluginRegistry(&reg); err != nil {
		return nil, err
	}
	return &reg, nil
}

func validatePluginRegistry(reg *pluginRegistry) error {
	if len(reg.Plugins) == 0 {
		return fmt.Errorf("plugins.json: no plugins")
	}
	if reg.Release.Commit == "" || reg.Release.Published == "" || !strings.HasPrefix(reg.Release.Source, "https://") {
		return fmt.Errorf("plugins.json: release stamp incomplete: %+v", *reg.Release)
	}
	seen, root := make(map[string]bool, len(reg.Plugins)), ""
	for _, p := range reg.Plugins {
		if seen[p.Name] {
			return fmt.Errorf("plugins.json: duplicate row %q", p.Name)
		}
		seen[p.Name] = true
		if err := validatePluginEntry(p); err != nil {
			return err
		}
		got := pluginRootModule(p.ModulePath)
		if root == "" {
			root = got
		} else if got != root {
			return fmt.Errorf("plugins.json: row %q lives in module %q, the rest in %q", p.Name, got, root)
		}
	}
	return nil
}

func validatePluginEntry(p pluginEntry) error {
	for _, kv := range [][2]string{{"name", p.Name}, {"modulePath", p.ModulePath}, {"version", p.Version}, {"description", p.Description}, {"frameworkCompat", p.FrameworkCompat}, {"routePrefix", p.RoutePrefix}} {
		if kv[1] == "" {
			return fmt.Errorf("plugins.json: row %q has an empty %s", p.Name, kv[0])
		}
	}
	switch p.Isolation {
	case "sandbox-iframe-opaque":
		if p.Trusted {
			return fmt.Errorf("plugins.json: sandboxed row %q is marked trusted", p.Name)
		}
		if slices.Contains(p.Sandbox, "allow-same-origin") {
			return fmt.Errorf("plugins.json: row %q grants allow-same-origin, which collapses the opaque origin", p.Name)
		}
	case "trusted-host-page":
		if !p.Trusted {
			return fmt.Errorf("plugins.json: trusted-host-page row %q lacks trusted:true", p.Name)
		}
		if len(p.Sandbox) != 0 {
			return fmt.Errorf("plugins.json: trusted row %q declares sandbox tokens %v", p.Name, p.Sandbox)
		}
	default:
		return fmt.Errorf("plugins.json: row %q has unknown isolation %q", p.Name, p.Isolation)
	}
	return nil
}

var (
	pluginRegOnce sync.Once
	pluginRegVal  *pluginRegistry
	pluginRegErr  error
)

func pluginReg() (*pluginRegistry, error) {
	pluginRegOnce.Do(func() { pluginRegVal, pluginRegErr = parsePluginRegistry(pluginRegistryJSON) })
	return pluginRegVal, pluginRegErr
}

func pluginByName(name string) (pluginEntry, bool) {
	reg, err := pluginReg()
	if err != nil {
		return pluginEntry{}, false
	}
	for _, p := range reg.Plugins {
		if p.Name == name {
			return p, true
		}
	}
	return pluginEntry{}, false
}

func pluginRootModule(modulePath string) string {
	parts := strings.SplitN(modulePath, "/", 4)
	if len(parts) < 3 {
		return modulePath
	}
	return strings.Join(parts[:3], "/")
}

func pluginDocsURL(reg *pluginRegistry, p pluginEntry) string {
	if p.Docs == "" || reg.Release == nil {
		return ""
	}
	return strings.TrimSuffix(reg.Release.Source, "/") + "/blob/" + reg.Release.Tag + "/" + p.Docs
}

func pluginSummary(desc string) string {
	const limit = 180
	if i := strings.Index(desc, ". "); i > 0 && i+1 <= limit {
		return desc[:i+1]
	}
	if len(desc) <= limit {
		return desc
	}
	cut := strings.LastIndex(desc[:limit], " ")
	if cut <= 0 {
		cut = limit
	}
	return desc[:cut] + "…"
}

func pluginPills(p pluginEntry) render.HTML {
	iso := ui.StatusPill(ui.StatusPillConfig{Label: "sandboxed iframe", Tone: ui.StatusPillAccent, Dot: true})
	if p.Isolation == "trusted-host-page" {
		iso = ui.StatusPill(ui.StatusPillConfig{Label: "trusted host page", Dot: true})
	}
	return ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM}, ui.StatusPill(ui.StatusPillConfig{Label: "v" + p.Version}), iso)
}

func pluginPage(blocks ...render.HTML) render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.GapXL}, blocks...)
}

type PluginsScreen struct{}

func (*PluginsScreen) ScreenTitle(context.Context) string { return "Plugins" }
func (*PluginsScreen) ScreenDescription(context.Context) string {
	reg, err := pluginReg()
	if err != nil {
		return "Officially maintained heavy-JavaScript plugins for GoFastr."
	}
	return fmt.Sprintf("%d officially maintained heavy-JavaScript plugins for GoFastr, from the gofastr-plugins registry at %s. Each is one go get away and runs isolated from the host by default.", len(reg.Plugins), reg.Release.Tag)
}
func (*PluginsScreen) ScreenType() app.ScreenType { return app.ScreenPage }

func (*PluginsScreen) Render() render.HTML {
	reg, err := pluginReg()
	if err != nil {
		return pluginPage(ui.Callout(ui.CalloutConfig{Title: "Registry unavailable", Variant: ui.StatusWarning},
			render.Text("The vendored plugins.json did not parse: "+err.Error())))
	}
	cards := make([]render.HTML, len(reg.Plugins))
	for i, p := range reg.Plugins {
		cards[i] = ui.Card(ui.CardConfig{
			Heading: p.Name, HeadingLevel: 2, Description: pluginSummary(p.Description),
			Href: "/plugins/" + p.Name, Footer: pluginPills(p),
		})
	}
	return pluginPage(
		ui.PageHeader(ui.PageHeaderConfig{
			Eyebrow:  "gofastr-plugins · " + reg.Release.Tag,
			Title:    fmt.Sprintf("%d plugins, each one go get away", len(reg.Plugins)),
			Subtitle: "The heavy-JavaScript features that would break the core's runtime budget live in a sibling repo. Most run in an opaque-origin sandboxed iframe and reach the host only over a versioned postMessage bridge; the few that must touch the host page say so.",
		}),
		ui.Grid(ui.GridConfig{Min: "20rem", Gap: ui.GapLG}, cards...),
		ui.Section(ui.SectionConfig{
			ID: "registry", Heading: "Where this list comes from",
			Description: fmt.Sprintf("Built from the plugins.json file in the gofastr-plugins %s release (%s). Nothing looks plugins up at runtime: go get the package and mount it with app.RegisterPlugin.",
				reg.Release.Tag, strings.SplitN(reg.Release.Published, "T", 2)[0]),
		},
			ui.CodeBlock(ui.CodeBlockConfig{Language: "bash", Code: "curl -fsSL -O " + strings.TrimSuffix(reg.Release.Source, "/") + "/releases/download/" + reg.Release.Tag + "/plugins.json"}),
			html.Paragraph(html.TextConfig{},
				render.Text("How the sandbox, capabilities and trusted mounts work: "),
				ui.Link(ui.LinkConfig{Href: "/docs/plugin-platform", Text: "the plugin platform doc"}),
				render.Text(". Plugin source: "),
				ui.Link(ui.LinkConfig{Href: reg.Release.Source, Text: "gofastr-plugins on GitHub", ExtraAttrs: html.Attrs{"rel": "external"}}),
				render.Text("."),
			),
		),
	)
}

type PluginScreen struct{ name string }

func (s *PluginScreen) SetParams(p map[string]string) { s.name = p["name"] }
func (*PluginScreen) ScreenType() app.ScreenType      { return app.ScreenPage }
func (s *PluginScreen) ScreenTitle(context.Context) string {
	if p, ok := pluginByName(s.name); ok {
		return p.Name + " plugin"
	}
	return "Plugin"
}
func (s *PluginScreen) ScreenDescription(context.Context) string {
	if p, ok := pluginByName(s.name); ok {
		return p.Description
	}
	return "A gofastr-plugins entry."
}
func (s *PluginScreen) Load(context.Context) error {
	if _, ok := pluginByName(s.name); !ok {
		return fmt.Errorf("plugins: no registry entry for %q", s.name)
	}
	return nil
}
func (*PluginScreen) StaticPaths(context.Context) []map[string]string {
	reg, err := pluginReg()
	if err != nil {
		return nil
	}
	out := make([]map[string]string, len(reg.Plugins))
	for i, p := range reg.Plugins {
		out[i] = map[string]string{"name": p.Name}
	}
	return out
}

func (s *PluginScreen) Render() render.HTML {
	reg, err := pluginReg()
	p, ok := pluginByName(s.name)
	if err != nil || !ok {
		return pluginPage(ui.EmptyState(ui.EmptyStateConfig{Title: "No such plugin", Description: "That name is not in the vendored registry.", HeadingLevel: 1}),
			html.Link(html.LinkConfig{Href: "/plugins", Text: "Back to the plugin list"}))
	}
	mount := fmt.Sprintf("go get %s@%s\n\nimport %q\n\napp.RegisterPlugin(%s.New())", pluginRootModule(p.ModulePath), reg.Release.Tag, p.ModulePath, path.Base(p.ModulePath))
	list := func(v []string) render.HTML {
		if len(v) == 0 {
			return html.Span(html.TextConfig{}, render.Text("none"))
		}
		return render.Text(strings.Join(v, ", "))
	}
	extLink := func(href, text string) render.HTML {
		return html.LinkHTML(html.LinkHTMLConfig{Href: href, ExtraAttrs: html.Attrs{"rel": "external"}, Content: render.Text(text)})
	}
	items := []ui.DetailItem{
		{Label: "Module path", Value: extLink("https://pkg.go.dev/"+p.ModulePath, p.ModulePath)},
		{Label: "Plugin version", Value: render.Text(p.Version)},
		{Label: "Framework compat", Value: render.Text(p.FrameworkCompat)},
		{Label: "Isolation", Value: render.Text(p.Isolation)},
		{Label: "Capabilities", Value: list(p.Capabilities)},
		{Label: "Optional capabilities", Value: list(p.OptionalCapabilities)},
		{Label: "Route prefix", Value: codeText(p.RoutePrefix)},
		{Label: "Entry", Value: codeText(p.Entry)},
		{Label: "Schema", Value: render.Text(p.Schema)},
		{Label: "Min height", Value: render.Text(p.MinHeight)},
	}
	if p.Isolation != "trusted-host-page" {
		items = slices.Insert(items, 4,
			ui.DetailItem{Label: "Sandbox tokens", Value: list(p.Sandbox)},
			ui.DetailItem{Label: "CSP additions", Value: list(p.CSP)})
	}
	if u := pluginDocsURL(reg, p); u != "" {
		items = append(items, ui.DetailItem{Label: "Docs", Value: extLink(u, p.Docs)})
	}
	posture := ui.Callout(ui.CalloutConfig{Title: "Runs in an opaque-origin iframe", Variant: ui.StatusInfo},
		render.Text("The frame never gets allow-same-origin, so it cannot reach host cookies, the database, or the host DOM. It talks to the host only over the versioned postMessage bridge, limited to the capabilities listed below."))
	if p.Isolation == "trusted-host-page" {
		posture = ui.Callout(ui.CalloutConfig{Title: "Runs in the host page", Variant: ui.StatusWarning},
			render.Text("This plugin is not sandboxed. It has full DOM access because its job needs it, and the app owner who compiles it in vouches for it. Its capability names still gate its server endpoints."))
	}
	return pluginPage(
		ui.PageHeader(ui.PageHeaderConfig{Eyebrow: "gofastr-plugins · " + reg.Release.Tag, Title: p.Name, Subtitle: p.Description, Actions: pluginPills(p)}),
		ui.Section(ui.SectionConfig{ID: "install", Heading: "Install and mount", Compact: true}, ui.CodeBlock(ui.CodeBlockConfig{Language: "go", Code: mount, ShowCopy: true})),
		ui.Section(ui.SectionConfig{ID: "posture", Heading: "Isolation", Compact: true}, posture),
		ui.Section(ui.SectionConfig{ID: "manifest", Heading: "Manifest", Compact: true}, ui.DetailList(ui.DetailListConfig{Items: items})),
		html.Paragraph(html.TextConfig{}, html.Link(html.LinkConfig{Href: "/plugins", Text: "All plugins"})),
	)
}
