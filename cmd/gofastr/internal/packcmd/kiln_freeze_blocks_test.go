package packcmd

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appgen"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	"github.com/DonaldMurillo/gofastr/kiln/freeze"
	"github.com/DonaldMurillo/gofastr/kiln/world"
)

func kilnText(s string) world.Node {
	return world.Node{Kind: "text", Props: map[string]any{"value": s}}
}

func kilnButton(label, variant string) world.Node {
	return world.Node{Kind: "link_button", Props: map[string]any{"label": label, "href": "/" + label, "variant": variant}}
}

// freezePage freezes a page holding n, generates the app, and returns the Go
// of its screens and what freeze says it left out.
func freezePage(t *testing.T, n world.Node) (screens, leftOut string) {
	t.Helper()
	w := world.New()
	w.App = world.AppConfig{Name: "forge", Module: "example.com/forge", DBDriver: "sqlite", DBURL: "forge.db"}
	w.Pages["/"] = &world.Page{Path: "/", Name: "home", Tree: world.Node{Kind: "stack", Children: []world.Node{n}}}
	buf, err := freeze.AppSpecYAML(w)
	if err != nil {
		t.Fatalf("AppSpecYAML: %v", err)
	}
	bp, err := decodeAppSpecString(string(buf))
	if err == nil {
		err = appspec.ValidateAppSpec(bp)
	}
	if err != nil {
		t.Fatalf("the generator refuses the frozen spec: %v\n%s", err, buf)
	}
	files, err := appgen.RenderAppSpecFiles(bp)
	if err != nil {
		t.Fatalf("render: %v\n%s", err, buf)
	}
	return allScreenContent(files), strings.Join(freeze.GraduationWarnings(w), "\n")
}

// Each prop the preview draws reaches the generated Go under every name it
// answers to, or freeze names it.
func TestFreezeCarriesOrNamesEveryBlockProp(t *testing.T) {
	for _, kind := range slices.Sorted(maps.Keys(world.BlockPropNames)) {
		for _, prop := range slices.Sorted(maps.Keys(world.BlockPropNames[kind])) {
			for _, name := range world.BlockPropNames[kind][prop] {
				node, want := nodeWithProp(kind, prop, name)
				screens, leftOut := freezePage(t, node)
				carried, named := strings.Contains(screens, want), strings.Contains(leftOut, "draw the "+prop+" of "+kind)
				if carried == named {
					t.Errorf("%s.%s set as %q: in the generated Go = %v, named as left out = %v; want exactly one\nleft out: %s",
						kind, prop, name, carried, named, leftOut)
				}
			}
		}
	}
}

// nodeWithProp returns a node of kind that sets prop under name, and what the
// generated Go says when it carries it.
func nodeWithProp(kind, prop, name string) (world.Node, string) {
	props := map[string]any{}
	switch kind {
	case "page_header", "callout":
		props["title"] = "T"
	case "link_button":
		props["label"], props["href"] = "L", "/x"
	case "stat_card":
		props["label"], props["value"] = "L", "1"
	}
	delete(props, prop)
	values := map[string]struct {
		set  any
		want string
	}{
		"gap": {"xl", "ui.GapXL"}, "align": {"center", "ui.AlignCenter"}, "justify": {"between", "ui.JustifyBetween"},
		"no_wrap": {true, "NoWrap: true"}, "min": {"9rem", `"9rem"`}, "href": {"/marker", "/marker"},
		"heading_level": {float64(3), "HeadingLevel: 3"}, "external": {true, "External: true"}, "value": {float64(1234567), `"1234567"`},
	}
	v, ok := values[prop]
	if !ok {
		v.set, v.want = "marker "+prop, "marker "+prop
	}
	props[name] = v.set
	return world.Node{Kind: kind, Props: props}, v.want
}

func TestFreezeCarriesOrNamesBlockParts(t *testing.T) {
	titled := func(kind string, children ...world.Node) world.Node {
		return world.Node{Kind: kind, Props: map[string]any{"title": "T"}, Children: children}
	}
	for name, tc := range map[string]struct {
		node    world.Node
		want    []string
		leftOut string
	}{
		"callout text":                {world.Node{Kind: "callout", Props: map[string]any{"title": "T", "text": "body words"}}, []string{"body words"}, ""},
		"callout with one text child": {titled("callout", kilnText("child words")), []string{"child words"}, ""},
		"callout with more":           {titled("callout", kilnButton("go", ""), kilnText("x")), nil, `children of callout "T"`},
		"card with description and text": {
			world.Node{Kind: "card", Props: map[string]any{"title": "the title", "description": "the description", "text": "the text"}},
			[]string{"the title", "the description", "the text"}, ""},
		"card with children": {titled("card", kilnButton("go", "")), []string{`"T"`, `"/go"`}, ""},
		"hero buttons":       {titled("hero", kilnButton("start", ""), kilnButton("more", "secondary")), []string{`"/start"`, `"/more"`}, ""},
		"hero with a button too many": {
			titled("hero", kilnButton("drop", "danger"), kilnButton("start", "primary")), []string{`"/start"`}, `children of hero "T"`},
		"page header actions": {titled("page_header", kilnButton("go", "")), nil, `children of page_header "T"`},
		"section in a plain element": {
			world.Node{Kind: "div", Children: []world.Node{{Kind: "section", Props: map[string]any{"heading": "H", "id": "s1"}}}},
			[]string{`"s1"`}, `heading of section "H"`},
		"actions": {
			world.Node{Kind: "button", Props: map[string]any{"label": "Go"}, Actions: map[string]world.Action{"click": {Kind: world.ActionNoop}}},
			[]string{`"Go"`}, `actions of button "Go"`},
	} {
		t.Run(name, func(t *testing.T) {
			screens, leftOut := freezePage(t, tc.node)
			for _, want := range tc.want {
				if !strings.Contains(screens, want) {
					t.Errorf("the generated Go lacks %s:\n%s", want, screens)
				}
			}
			if (leftOut == "") != (tc.leftOut == "") || !strings.Contains(leftOut, tc.leftOut) {
				t.Errorf("left out = %q, want %q", leftOut, tc.leftOut)
			}
		})
	}
}
