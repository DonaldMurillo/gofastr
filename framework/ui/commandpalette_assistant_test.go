package ui

import (
	"encoding/json"
	"fmt"
	stdhtml "html"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/compute"
	"github.com/DonaldMurillo/gofastr/core-ui/urlprefix"
)

func init() {
	for _, name := range []string{"router-model", "m"} {
		compute.RegisterWorker(name, []byte("self.onmessage = () => {};"))
	}
}

func assistantBody(t *testing.T, cfg CommandPaletteConfig) string {
	t.Helper()
	_, b := CommandPalette(cfg)
	return string(b.Definition().Slots[0].Component.Render())
}

// attrValue returns the first value of attr in h, unescaped.
func attrValue(t *testing.T, h, attr string) string {
	t.Helper()
	i := strings.Index(h, " "+attr+`="`)
	if i < 0 {
		t.Fatalf("no %s in:\n%s", attr, h)
	}
	v := h[i+len(attr)+3:]
	return stdhtml.UnescapeString(v[:strings.IndexByte(v, '"')])
}

type assistantWire struct {
	Worker  string         `json:"worker"`
	Fn      string         `json:"fn"`
	Payload map[string]any `json:"payload"`
	System  string         `json:"system"`
	Tool    struct {
		Name       string `json:"name"`
		Parameters struct {
			Properties struct {
				Page struct {
					Description string   `json:"description"`
					Enum        []string `json:"enum"`
				} `json:"page"`
			} `json:"properties"`
			Required []string `json:"required"`
		} `json:"parameters"`
	} `json:"tool"`
	Routes []string          `json:"routes"`
	Words  map[string]string `json:"words"`
}

// The bar offers only Commands with a same-origin path, once per
// label, as both the tool's enum and the routes the module opens.
func TestPaletteAssistantBarCarriesRoutes(t *testing.T) {
	h := assistantBody(t, CommandPaletteConfig{
		Commands: []PaletteCommand{
			{Label: "Theming", Href: "/docs/theming", Meta: "Colours and tokens"},
			{Label: "theming", Href: "/elsewhere"},
			{Label: "Off site", Href: "https://example.com/"},
			{Label: "Nowhere"},
			{Label: "Search", Href: "/search"},
		},
		FallbackHref: "/search",
		Assistant:    &PaletteAssistant{Worker: "router-model", Payload: map[string]any{"modelFile": "needle3.cact"}},
	})
	var w assistantWire
	if err := json.Unmarshal([]byte(attrValue(t, h, "data-fui-palette-assistant-config")), &w); err != nil {
		t.Fatal(err)
	}
	if w.Worker != "router-model" || w.Fn != "complete" || w.Payload["modelFile"] != "needle3.cact" || w.System == "" {
		t.Errorf("call fields: %+v", w)
	}
	if want := []string{"Theming", "Search"}; !slices.Equal(w.Routes, want) {
		t.Errorf("routes = %v, want %v", w.Routes, want)
	}
	// Each route's href rides a hidden link, in route order, so page
	// rewrites (locale prefix, static base path) reach it.
	links := `<span data-fui-palette-assistant-routes="" hidden=""><a href="/docs/theming" tabindex="-1">Theming</a><a href="/search" tabindex="-1">Search</a></span>`
	if !strings.Contains(h, links) {
		t.Errorf("no hidden route links %s in:\n%s", links, h)
	}
	page := w.Tool.Parameters.Properties.Page
	if w.Tool.Name != "open_page" || !slices.Equal(page.Enum, []string{"Theming", "Search"}) || !slices.Equal(w.Tool.Parameters.Required, []string{"page"}) {
		t.Errorf("tool = %+v", w.Tool)
	}
	if !strings.Contains(page.Description, "Theming: Colours and tokens.") {
		t.Errorf("the page description drops the command's Meta: %q", page.Description)
	}
	for _, k := range []string{"hint", "asking", "loading", "none", "error"} {
		if w.Words[k] == "" {
			t.Errorf("no %q words", k)
		}
	}
	if got := attrValue(t, h, "aria-describedby"); got != "command-palette-input-assist" {
		t.Errorf("input aria-describedby = %q", got)
	}
	for _, want := range []string{
		`id="command-palette-input-assist"`, `role="status"`, `data-fui-palette-assistant="command-palette-input"`,
		`Not sure where it is? Describe it in plain words.`, `>No matching command. Press Enter to ask the assistant.<`, `data-fui-palette-ask=""`, `type="button"`, `>Ask<`, `⌘↵`,
	} {
		if !strings.Contains(h, want) {
			t.Errorf("assistant bar lacks %s:\n%s", want, h)
		}
	}
}

// A Ctrl shortcut names Ctrl on the Ask keycap; Hint replaces the line.
func TestPaletteAssistantCtrlKeyAndHint(t *testing.T) {
	h := assistantBody(t, CommandPaletteConfig{
		Commands: []PaletteCommand{{Label: "Docs", Href: "/docs"}}, FallbackHref: "/docs", Shortcut: "Ctrl+K",
		Assistant: &PaletteAssistant{Worker: "m", Fn: "route", Hint: "Say where to go."},
	})
	for _, want := range []string{"Ctrl ↵", ">Say where to go.<", `&quot;fn&quot;:&quot;route&quot;`} {
		if !strings.Contains(h, want) {
			t.Errorf("missing %s:\n%s", want, h)
		}
	}
}

func TestPaletteWithoutAssistantHasNoBar(t *testing.T) {
	h := assistantBody(t, CommandPaletteConfig{Commands: []PaletteCommand{{Label: "Docs", Href: "/docs"}}, FallbackHref: "/docs"})
	for _, absent := range []string{"data-fui-palette-assistant", "aria-describedby", "fui-cmd-palette__assist"} {
		if strings.Contains(h, absent) {
			t.Errorf("a palette with no Assistant carries %s", absent)
		}
	}
}

func TestPaletteAssistantRefusals(t *testing.T) {
	docs := []PaletteCommand{{Label: "Docs", Href: "/docs"}}
	many := make([]PaletteCommand, 65)
	for i := range many {
		many[i] = PaletteCommand{Label: fmt.Sprint("Page ", i), Href: fmt.Sprint("/p/", i)}
	}
	for _, tc := range []struct {
		name string
		cmds []PaletteCommand
		a    PaletteAssistant
		want string
	}{
		{"no worker", docs, PaletteAssistant{}, "Worker must be"},
		{"bad worker", docs, PaletteAssistant{Worker: "Router Model"}, "Worker must be"},
		{"spaced fn", docs, PaletteAssistant{Worker: "m", Fn: " complete"}, "surrounding space"},
		{"payload sets prompt", docs, PaletteAssistant{Worker: "m", Payload: map[string]any{"prompt": "x"}}, "cannot set prompt"},
		{"payload sets tools", docs, PaletteAssistant{Worker: "m", Payload: map[string]any{"tools": nil}}, "cannot set tools"},
		{"payload not JSON", docs, PaletteAssistant{Worker: "m", Payload: map[string]any{"f": func() {}}}, "does not encode"},
		{"no same-origin command", []PaletteCommand{{Label: "Out", Href: "https://example.com/"}}, PaletteAssistant{Worker: "m"}, "needs Commands"},
		{"too many commands", many, PaletteAssistant{Worker: "m"}, "at most 64"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				r, _ := recover().(string)
				if !strings.Contains(r, tc.want) {
					t.Errorf("panic = %q, want %q", r, tc.want)
				}
			}()
			a := tc.a
			CommandPalette(CommandPaletteConfig{Commands: tc.cmds, FallbackHref: "/docs", Assistant: &a})
		})
	}
}

func TestPaletteAssistantNeedsRegisteredWorker(t *testing.T) {
	cfg := CommandPaletteConfig{
		Commands:     []PaletteCommand{{Label: "Docs", Href: "/docs"}},
		FallbackHref: "/docs",
		Assistant:    &PaletteAssistant{Worker: "never-registered"},
	}
	defer func() {
		r, _ := recover().(string)
		if !strings.Contains(r, `"never-registered" is not a registered compute worker`) {
			t.Errorf("panic = %q, want the unregistered worker named", r)
		}
	}()
	assistantBody(t, cfg)
}

// A locale prefix rewrites the links the assistant opens, as it does
// every row's link; the JSON config, which nothing rewrites, holds no
// href at all.
func TestPaletteAssistantRoutesTakeLocalePrefix(t *testing.T) {
	h := assistantBody(t, CommandPaletteConfig{
		Commands:     []PaletteCommand{{Label: "Theming", Href: "/docs/theming"}},
		FallbackHref: "/search",
		Assistant:    &PaletteAssistant{Worker: "m"},
	})
	out := string(urlprefix.HTML([]byte(h), urlprefix.Rule{Prefix: "/es", Locales: []string{"en", "es"}}))
	if !strings.Contains(out, `<a href="/es/docs/theming" tabindex="-1">Theming</a>`) {
		t.Errorf("the route link missed the locale prefix:\n%s", out)
	}
	if strings.Contains(attrValue(t, h, "data-fui-palette-assistant-config"), "/docs/theming") {
		t.Error("the config carries an href the locale rewrite cannot reach")
	}
}
