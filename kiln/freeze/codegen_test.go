package freeze

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/kiln/world"
)

func TestLookForGofastrReports(t *testing.T) {
	err := LookForGofastr()
	if err != nil && !strings.Contains(err.Error(), "gofastr") {
		t.Fatalf("expected error to mention gofastr binary, got %v", err)
	}
}

func TestFreezeAndGenerateAlwaysWritesAppSpecBeforeCommand(t *testing.T) {
	w := world.New()
	w.App.Name = "demo"
	w.Entities["posts"] = &world.Entity{Name: "posts", Fields: []world.Field{{Name: "title", Type: "string"}}}
	dir := t.TempDir()

	// An empty PATH makes the command phase deterministic while still
	// proving the new graduation artifact is written first.
	t.Setenv("PATH", "")
	err := FreezeAndGenerate(context.Background(), w, dir, "")
	if err == nil || !strings.Contains(err.Error(), "gofastr") {
		t.Fatalf("want missing gofastr error, got %v", err)
	}
	for _, want := range []string{"gofastr.yml", "world.json"} {
		if _, statErr := os.Stat(filepath.Join(dir, want)); statErr != nil {
			t.Errorf("missing %s after command lookup failure: %v", want, statErr)
		}
	}
}

// A generator that exits while a child it started still holds the
// output pipe wedged CombinedOutput until that child exited too: no
// context and no WaitDelay bounded it (2026-10-27 K19).
func TestFreezeGenerateBoundsAHeldPipe(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake generator is a shell script")
	}
	bin := t.TempDir()
	fake := "#!/bin/sh\nsleep 30 &\nexit 0\n"
	if err := os.WriteFile(filepath.Join(bin, "gofastr"), []byte(fake), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	w := world.New()
	w.App.Name = "demo"
	start := time.Now()
	_ = FreezeAndGenerate(context.Background(), w, t.TempDir(), "")
	if d := time.Since(start); d > 15*time.Second {
		t.Fatalf("FreezeAndGenerate took %s behind a held pipe, want it bounded by WaitDelay", d)
	}
}

func TestFreezeGenerateSucceedsWhenItLeavesAProgramRunning(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake generator is a shell script")
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "gofastr"), []byte("#!/bin/sh\nsleep 5 &\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	w := world.New()
	w.App.Name = "demo"
	if err := FreezeAndGenerate(context.Background(), w, t.TempDir(), ""); err != nil {
		t.Fatal(err)
	}
}

func TestFreezeNodeArrangesDesignBlocksForTheAppSpec(t *testing.T) {
	button := func(label, href, variant string) world.Node {
		props := map[string]any{"label": label, "href": href}
		if variant != "" {
			props["variant"] = variant
		}
		return world.Node{Kind: "link_button", Props: props}
	}
	texts := func(children ...world.Node) world.Node { return world.Node{Kind: "callout", Children: children} }
	for _, tc := range []struct {
		name  string
		node  world.Node
		block string
		left  string
	}{
		{"callout takes its one paragraph as text", world.Node{Kind: "callout", Props: map[string]any{"title": "Heads up"}, Children: []world.Node{{Kind: "paragraph", Props: map[string]any{"text": "Read this"}}}},
			"map[kind:callout props:map[title:Heads up] text:Read this]", ""},
		{"callout text node spelled content", texts(world.Node{Kind: "text", Props: map[string]any{"content": "c"}}), "map[kind:callout text:c]", ""},
		{"callout variant has no place in the spec", world.Node{Kind: "callout", Props: map[string]any{"text": "Plain", "variant": "warning"}},
			"map[kind:callout props:map[variant:warning] text:Plain]", "does not draw the variant of callout"},
		{"callout keeps two children", texts(world.Node{Kind: "text", Props: map[string]any{"value": "a"}}, world.Node{Kind: "span", Props: map[string]any{"text": "b"}}),
			"map[children:[map[kind:text props:map[value:a]] map[kind:span props:map[text:b]]] kind:callout]", "does not draw the children of callout"},
		{"callout keeps a child that is not plain text", texts(world.Node{Kind: "div", Props: map[string]any{"text": "a"}}),
			"map[children:[map[kind:div props:map[text:a]]] kind:callout]", "does not draw the children of callout"},
		{"callout keeps a child whose text is not a string", texts(world.Node{Kind: "span", Props: map[string]any{"text": 5}}),
			"map[children:[map[kind:span props:map[text:5]]] kind:callout]", "does not draw the children of callout"},
		{"hero takes one button per slot", world.Node{Kind: "Hero", Props: map[string]any{"title": "Ship"}, Children: []world.Node{button("Start", "/start", ""), button("Docs", "/docs", "secondary"), button("More", "/more", "")}},
			"map[children:[map[kind:link_button props:map[href:/more label:More]]] kind:Hero props:map[cta_href:/start cta_text:Start secondary_href:/docs secondary_text:Docs title:Ship]]", `does not draw the children of hero "Ship"`},
		{"hero leaves buttons it cannot hold", world.Node{Kind: "hero", Children: []world.Node{button("Docs", "/docs", "secondary"), button("", "/x", ""), {Kind: "link_button", Props: map[string]any{"label": "A", "href": "/a", "size": "lg"}}}},
			"map[children:[map[kind:link_button props:map[href:/x label:]] map[kind:link_button props:map[href:/a label:A size:lg]]] kind:hero props:map[secondary_href:/docs secondary_text:Docs]]", "does not draw the children of hero"},
		{"card with description moves its text to a child", world.Node{Kind: "card", Props: map[string]any{"title": "T", "description": "D", "text": "Body"}},
			"map[children:[map[kind:text props:map[text:Body]]] kind:card props:map[heading:T text:D]]", ""},
		{"stat row with a wide gap becomes a grid", world.Node{Kind: "stat_row", Props: map[string]any{"gap": "lg"}}, "map[kind:stat_grid props:map[gap:lg]]", ""},
		{"stat row with the default gap stays a row", world.Node{Kind: "stat_row", Props: map[string]any{"gap": "md"}}, "map[kind:stat_row props:map[gap:md]]", ""},
		{"page header draws no children", world.Node{Kind: "page_header", Props: map[string]any{"title": "Orders", "level": float64(2)}, Children: []world.Node{{Kind: "div"}}},
			"map[children:[map[kind:div]] kind:page_header props:map[level:2 title:Orders]]", `does not draw the heading_level, children of page_header "Orders"`},
	} {
		block, left := freezeNode(tc.node, false)
		if got := fmt.Sprint(block); got != tc.block {
			t.Errorf("%s:\n got %s\nwant %s", tc.name, got, tc.block)
		}
		if (tc.left == "") != (len(left) == 0) || !strings.Contains(strings.Join(left, "\n"), tc.left) {
			t.Errorf("%s: left out %q, want %q", tc.name, left, tc.left)
		}
	}
}
