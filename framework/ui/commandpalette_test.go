package ui

import (
	"context"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
)

func TestCommandPaletteTrigger(t *testing.T) {
	t.Parallel()
	trigger, _ := CommandPalette(CommandPaletteConfig{RPCPath: "/commands/search", FallbackHref: "/search"})
	out := string(trigger)
	wants := []string{
		`data-cui-open="command-palette"`,
		`data-hui-shortcut-click="Meta+K"`,
		`aria-label="Open command palette"`,
		`class="fui-visually-hidden"`,
	}
	for _, w := range wants {
		if !strings.Contains(out, w) {
			t.Errorf("CommandPalette trigger missing %q\nout: %s", w, out)
		}
	}
}

func TestCommandPaletteCustomShortcut(t *testing.T) {
	t.Parallel()
	trigger, _ := CommandPalette(CommandPaletteConfig{
		RPCPath:      "/cmds",
		Shortcut:     "Ctrl+/",
		FallbackHref: "/search",
	})
	if !strings.Contains(string(trigger), `data-hui-shortcut-click="Ctrl+/"`) {
		t.Errorf("expected custom shortcut, got: %s", trigger)
	}
}

func TestCommandPaletteSlotRendersCombobox(t *testing.T) {
	t.Parallel()
	_, b := CommandPalette(CommandPaletteConfig{
		Name:         "cp",
		RPCPath:      "/commands/search",
		Placeholder:  "Search…",
		DebounceMs:   100,
		FallbackHref: "/search",
	})
	d := b.Definition()
	if d.Role != "dialog" {
		t.Errorf("expected Role=dialog, got %q", d.Role)
	}
	if d.LabelledBy != "cp-title" {
		t.Errorf("expected LabelledBy=cp-title, got %q", d.LabelledBy)
	}
	if !d.Hidden {
		t.Error("expected Hidden")
	}
	if !d.Backdrop {
		t.Error("expected Backdrop (Modal preset)")
	}
	body := string(d.Slots[0].Component.Render())
	wants := []string{
		`role="combobox"`,
		`role="listbox"`,
		`id="cp-input"`,
		`id="cp-input-listbox"`,
		`data-cui-rpc="/commands/search"`,
		`data-cui-rpc-debounce-ms="100"`,
		`data-cui-rpc-signal="cp-results"`,
		`placeholder="Search…"`,
		`>Command palette</h2>`,
		`>Navigate<`,
		`>Select<`,
		`>Close<`,
		`>↑↓<`,
		`>↵<`,
		`>Esc<`,
	}
	for _, w := range wants {
		if !strings.Contains(body, w) {
			t.Errorf("CommandPalette body missing %q\nbody: %s", w, body)
		}
	}
}

func TestCommandPalettePanicsWithoutRPC(t *testing.T) {
	t.Parallel()
	defer func() {
		if r, _ := recover().(string); !strings.Contains(r, "requires RPCPath or Commands") {
			t.Errorf("panic %q, want the missing RPCPath or Commands named", r)
		}
	}()
	CommandPalette(CommandPaletteConfig{Name: "palette", FallbackHref: "/search"})
}

func TestCommandPaletteExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	_, b := CommandPalette(CommandPaletteConfig{
		RPCPath:      "/search",
		ExtraAttrs:   map[string]string{"data-test": "hook"},
		FallbackHref: "/search",
	})
	h := b.Definition().Slots[0].Component.Render()
	root := string(h)[:strings.Index(string(h), ">")+1]
	if !strings.Contains(root, `data-test="hook"`) {
		t.Errorf("palette root missing data-test:\n%s", root)
	}
}

// TestCommandPaletteSlotRootIsBare: the palette opts out of the
// centered-panel card chrome through .cui-slot-bare as a whole class
// token on its slot root — the generic escape hatch, so the
// always-shipped panel CSS names no framework/ui component.
func TestCommandPaletteSlotRootIsBare(t *testing.T) {
	t.Parallel()
	_, b := CommandPalette(CommandPaletteConfig{RPCPath: "/search", FallbackHref: "/search"})
	h := string(b.Definition().Slots[0].Component.Render())
	root := h[:strings.Index(h, ">")+1]
	if !classTokenPresent(root, "cui-slot-bare") {
		t.Errorf("palette slot root missing cui-slot-bare token:\n%s", root)
	}
	if !classTokenPresent(root, "fui-cmd-palette") {
		t.Errorf("palette slot root missing fui-cmd-palette token:\n%s", root)
	}
}

// TestCommandPaletteCloseControl pins the visible close affordance
// (#325): a real <button> wired through the framework's declarative
// widget-dismiss hook (data-cui-action="close", the same wiring the
// section-menu drawer uses), named for assistive tech, decorative
// icon — and not swallowed by an aria-hidden footer.
func TestCommandPaletteCloseControl(t *testing.T) {
	t.Parallel()
	_, b := CommandPalette(CommandPaletteConfig{Name: "cp", RPCPath: "/commands/search", FallbackHref: "/search"})
	h := string(b.Definition().Slots[0].Component.Render())

	for _, w := range []string{
		`data-cui-action="close"`,
		`aria-label="Close"`,
		`class="fui-cmd-palette__close"`,
		`type="button"`,
		`class="fui-icon fui-cmd-palette__close-icon"`,
	} {
		if !strings.Contains(h, w) {
			t.Errorf("close control missing %q\nbody: %s", w, h)
		}
	}
	if n := strings.Count(h, `data-cui-action="close"`); n != 1 {
		t.Errorf("expected exactly one dismiss hook, found %d\nbody: %s", n, h)
	}

	// The footer hosts the close button now, so it must stay in the
	// accessibility tree; the decorative kbd hints carry aria-hidden
	// on their own row instead.
	// The marker is a class value, so the tag it belongs to starts at the
	// nearest "<" BEFORE it and ends at the next ">". Both bounds matter:
	//
	//   - slicing from the document start (h[:i+...]) drags in every earlier
	//     element, which makes the hints assertion vacuous — it passes the
	//     moment anything earlier carries aria-hidden.
	//   - slicing forward from the marker misses attributes sorted ahead of
	//     class, and serializeExtraAttrs sorts, so aria-hidden lands before
	//     it. That direction reports the attribute missing when it is there.
	//
	// Both mistakes were made here in turn; this reads the whole tag.
	openTag := func(marker string) string {
		i := strings.Index(h, marker)
		if i == -1 {
			t.Fatalf("marker %q not found in body:\n%s", marker, h)
		}
		start := strings.LastIndex(h[:i], "<")
		end := strings.Index(h[i:], ">")
		if start == -1 || end == -1 {
			t.Fatalf("marker %q is not inside a tag:\n%s", marker, h)
		}
		return h[start : i+end+1]
	}
	if foot := openTag(`fui-cmd-palette__footer`); strings.Contains(foot, "aria-hidden") {
		t.Errorf("footer must not be aria-hidden (it hosts the close button):\n%s", foot)
	}
	if hints := openTag(`fui-cmd-palette__hints`); !strings.Contains(hints, "aria-hidden") {
		t.Errorf("hints row must stay decorative (aria-hidden) now that the footer is exposed:\n%s", hints)
	}
}

func TestCommandPaletteFallbackHrefRefusals(t *testing.T) {
	t.Parallel()
	for name, href := range map[string]string{
		"#": "#",
		// `/\evil.example` starts with / and so reads same-origin to a
		// prefix check; the URL parser normalises the backslash to a
		// slash and the trigger navigates cross-origin.
		"backslash after the leading slash": `/\evil.example`,
		"backslash anywhere":                `/x\evil.example`,
		"cross-origin":                      "//evil.example/x",
		"scheme":                            "javascript:alert(1)",
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s FallbackHref should have been refused", name)
				}
			}()
			CommandPalette(CommandPaletteConfig{RPCPath: "/s", FallbackHref: href})
		}()
	}
}

func TestCommandPaletteCSSPadsTheInputRow(t *testing.T) {
	t.Parallel()
	css := commandPaletteCSS(style.Theme{})
	// Item 22's contract: the row that directly wraps the input (the
	// carrier — the no-script FORM wears the same combobox class, so
	// the sheet selects by :has) carries the padding and the seam, and
	// the input keeps its touch-target height. The retired rules
	// targeted .combobox__* classes nothing renders and matched nothing.
	for _, want := range []string{
		"[data-cui-comp=\"ui-cmd-palette\"] .fui-cmd-palette__combobox:has(> .fui-cmd-palette__input) {",
		"padding: var(--spacing-md, 8px);",
		"[data-cui-comp=\"ui-cmd-palette\"] .fui-cmd-palette__input {",
		"min-block-size: var(--spacing-touch-target, 44px);",
	} {
		if !strings.Contains(css, want) {
			t.Errorf("commandPaletteCSS lost %q — the input row lost its chrome:\n%s", want, css)
		}
	}
	if strings.Contains(css, ".combobox__") {
		t.Errorf("the palette sheet still targets retired .combobox__* classes nothing renders:\n%s", css)
	}
}

func TestCommandPaletteSearchMarksListbox(t *testing.T) {
	t.Parallel()
	cmds := []PaletteCommand{{Label: "Docs", Href: "/docs"}}
	_, b := CommandPalette(CommandPaletteConfig{Commands: cmds, Search: true, FallbackHref: "/docs"})
	h := string(b.Definition().Slots[0].Component.Render())
	i := strings.Index(h, `role="listbox"`)
	if i < 0 {
		t.Fatalf("no listbox:\n%s", h)
	}
	open := h[strings.LastIndex(h[:i], "<"):]
	open = open[:strings.Index(open, ">")]
	for _, want := range []string{`data-search=""`, `data-search-loading="Loading…"`, `data-search-empty="No matches"`} {
		if !strings.Contains(open, want) {
			t.Errorf("Search listbox lacks %s: %s", want, open)
		}
	}
	_, b = CommandPalette(CommandPaletteConfig{Commands: cmds, FallbackHref: "/docs"})
	if strings.Contains(string(b.Definition().Slots[0].Component.Render()), "data-search") {
		t.Error("a palette without Search carries data-search")
	}
}

func TestCommandPaletteSearchNeedsCommands(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Error("Search without Commands did not panic")
		}
	}()
	CommandPalette(CommandPaletteConfig{RPCPath: "/s", Search: true, FallbackHref: "/s"})
}

// SearchPage marks the listbox with the page the last row opens.
func TestCommandPaletteSearchPageMarks(t *testing.T) {
	t.Parallel()
	cmds := []PaletteCommand{{Label: "Docs", Href: "/docs"}}
	_, b := CommandPalette(CommandPaletteConfig{Commands: cmds, Search: true, SearchPage: "/search", FallbackHref: "/search"})
	h := string(b.Definition().Slots[0].Component.Render())
	for _, want := range []string{`data-search-all="/search"`, `data-search-all-label="See all results for “{{q}}”"`} {
		if !strings.Contains(h, want) {
			t.Errorf("listbox lacks %s", want)
		}
	}
	_, b = CommandPalette(CommandPaletteConfig{Commands: cmds, Search: true, FallbackHref: "/docs"})
	if strings.Contains(string(b.Definition().Slots[0].Component.Render()), "data-search-all") {
		t.Error("a palette with no SearchPage carries data-search-all")
	}
}

func TestCommandPaletteSearchPageRefused(t *testing.T) {
	t.Parallel()
	cmds := []PaletteCommand{{Label: "Docs", Href: "/docs"}}
	for _, c := range []struct {
		search bool
		page   string
	}{{false, "/search"}, {true, "search"}, {true, "//evil.example"}, {true, "/s?x=1"}, {true, `/\evil`}, {true, "https://x/y"}} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("Search %v SearchPage %q did not panic", c.search, c.page)
				}
			}()
			CommandPalette(CommandPaletteConfig{Commands: cmds, Search: c.search, SearchPage: c.page, FallbackHref: "/docs"})
		}()
	}
}

func TestCommandPaletteSearchRefusesRPCPath(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Error("Search combined with RPCPath did not panic")
		}
	}()
	CommandPalette(CommandPaletteConfig{
		Commands:     []PaletteCommand{{Label: "Docs", Href: "/docs"}},
		Search:       true,
		RPCPath:      "/api/search",
		FallbackHref: "/docs",
	})
}

func TestCommandPaletteEmptyHTMLFallback(t *testing.T) {
	t.Parallel()
	emptyRow := `<li role="option" aria-disabled="true" class="fui-cmd-palette__option">Type to search…</li>`
	_, b := CommandPalette(CommandPaletteConfig{
		RPCPath:      "/api/search",
		FallbackHref: "/search",
		EmptyHTML:    emptyRow,
	})
	h := string(b.Definition().Slots[0].Component.Render())
	if !strings.Contains(h, emptyRow) {
		t.Errorf("RPC-only palette did not render EmptyHTML:\n%s", h)
	}
	if !strings.Contains(h, `data-cui-rpc="/api/search"`) {
		t.Errorf("RPC-only palette with EmptyHTML lost RPC wiring:\n%s", h)
	}

	_, withCmds := CommandPalette(CommandPaletteConfig{
		RPCPath:      "/api/search",
		FallbackHref: "/search",
		Commands:     []PaletteCommand{{Label: "Inbox", Href: "/inbox"}},
		EmptyHTML:    emptyRow,
	})
	hc := string(withCmds.Definition().Slots[0].Component.Render())
	if strings.Contains(hc, "Type to search…") {
		t.Errorf("Commands should take precedence over EmptyHTML:\n%s", hc)
	}
	if !strings.Contains(hc, `data-value="Inbox"`) || !strings.Contains(hc, `data-cui-rpc="/api/search"`) {
		t.Errorf("Commands + RPCPath missing initial option or RPC wiring:\n%s", hc)
	}
}

func TestCommandPaletteFuncCommandsWithRPCPath(t *testing.T) {
	t.Parallel()
	type userKey struct{}
	b := CommandPaletteFunc(func(ctx context.Context) CommandPaletteConfig {
		who, _ := ctx.Value(userKey{}).(string)
		if who == "" {
			who = "Guest"
		}
		return CommandPaletteConfig{
			Name:         "hub",
			RPCPath:      "/hub/search",
			FallbackHref: "/hub",
			Commands:     []PaletteCommand{{Label: who + " home", Href: "/home"}},
		}
	})
	h := renderBody(t, b, context.WithValue(context.Background(), userKey{}, "Ada"))
	for _, want := range []string{`data-value="Ada home"`, `data-cui-rpc="/hub/search"`, `data-cui-signal="hub-results"`} {
		if !strings.Contains(h, want) {
			t.Errorf("CommandPaletteFunc body missing %q:\n%s", want, h)
		}
	}
}
