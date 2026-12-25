package ui

import (
	"strings"
	"testing"
)

func TestLinkRequiresHref(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Fatal("Link without Href should panic")
		}
	}()
	Link(LinkConfig{Text: "Go"})
}

func TestLinkRequiresText(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Fatal("Link without Text should panic")
		}
	}()
	Link(LinkConfig{Href: "/"})
}

func TestLinkInlineEmitsBaseClassOnly(t *testing.T) {
	t.Parallel()
	h := string(Link(LinkConfig{Href: "/x", Text: "Edit"}))
	if !strings.Contains(h, `class="fui-link"`) {
		t.Errorf("Link should emit .fui-link:\n%s", h)
	}
	if strings.Contains(h, `class="fui-link fui-link--action"`) ||
		strings.Contains(h, `class="fui-link fui-link--muted"`) {
		t.Errorf("inline variant should not emit modifier class:\n%s", h)
	}
}

func TestLinkActionEmitsActionModifier(t *testing.T) {
	t.Parallel()
	h := string(Link(LinkConfig{Href: "/x", Text: "Edit", Variant: LinkAction}))
	if !strings.Contains(h, `class="fui-link fui-link--action"`) {
		t.Errorf("Variant: LinkAction should emit .fui-link--action:\n%s", h)
	}
}

func TestLinkMutedEmitsMutedModifier(t *testing.T) {
	t.Parallel()
	h := string(Link(LinkConfig{Href: "/x", Text: "Edit", Variant: LinkMuted}))
	if !strings.Contains(h, `class="fui-link fui-link--muted"`) {
		t.Errorf("Variant: LinkMuted should emit .fui-link--muted:\n%s", h)
	}
}

func TestLinkTitleEmitsTitleModifier(t *testing.T) {
	t.Parallel()
	h := string(Link(LinkConfig{Href: "/x", Text: "INV-1", Variant: LinkTitle}))
	if !strings.Contains(h, `class="fui-link fui-link--title"`) {
		t.Errorf("Variant: LinkTitle should emit .fui-link--title:\n%s", h)
	}
}

func TestLinkRejectsUnknownVariant(t *testing.T) {
	t.Parallel()
	defer func() {
		r := recover()
		if r == nil {
			t.Fatal("Link with unknown Variant should panic")
		}
		msg, _ := r.(string)
		if !strings.Contains(msg, "bogus") {
			t.Errorf("panic should name the bogus variant: %q", msg)
		}
	}()
	Link(LinkConfig{Href: "/x", Text: "y", Variant: LinkVariant("bogus")})
}

func TestLinkEmitsAnchorAndHref(t *testing.T) {
	t.Parallel()
	h := string(Link(LinkConfig{Href: "/customers/42", Text: "Edit"}))
	if !strings.Contains(h, `<a `) {
		t.Errorf("Link should render an <a> tag:\n%s", h)
	}
	if !strings.Contains(h, `href="/customers/42"`) {
		t.Errorf("Link should emit Href:\n%s", h)
	}
	if !strings.Contains(h, ">Edit<") {
		t.Errorf("Link should emit Text content:\n%s", h)
	}
}

func TestLinkActionEmitsCompMarker(t *testing.T) {
	t.Parallel()
	// linkStyle.WrapHTML should attach data-cui-comp so the runtime
	// auto-loads the link CSS sheet on first appearance.
	h := string(Link(LinkConfig{Href: "/x", Text: "y", Variant: LinkAction}))
	if !strings.Contains(h, `data-cui-comp="ui-link"`) {
		t.Errorf("Link should emit data-cui-comp=ui-link:\n%s", h)
	}
}

func TestLinkExtraAttrsCarriesWiring(t *testing.T) {
	t.Parallel()
	// Link is a wiring carrier: uinoderender's ActionRef links ship an
	// href fallback plus a data-cui-rpc upgrade through ExtraAttrs.
	h := Link(LinkConfig{Href: "/m/mod/act", Text: "Act", ExtraAttrs: map[string]string{
		"data-cui-rpc": "/m/mod/act",
	}})
	root := rootOpeningTag(t, string(h))
	if !strings.Contains(root, `data-cui-rpc="/m/mod/act"`) {
		t.Errorf("wiring attr dropped from carrier link:\n%s", root)
	}
}

func TestLinkExtraAttrsCannotOverrideOwned(t *testing.T) {
	t.Parallel()
	h := Link(LinkConfig{Href: "/real", Text: "Edit", ExtraAttrs: map[string]string{
		"data-test": "hook", "href": "javascript:alert(1)", "Class": "evil", "onclick": "evil()",
	}})
	root := string(h)[:strings.Index(string(h), ">")+1]
	if !strings.Contains(root, `data-test="hook"`) {
		t.Errorf("root missing data-test:\n%s", root)
	}
	if !strings.Contains(root, `href="/real"`) {
		t.Errorf("sanitized framework href lost:\n%s", root)
	}
	for _, banned := range []string{"evil", "javascript:"} {
		if strings.Contains(root, banned) {
			t.Errorf("owned attr overridden by ExtraAttrs (%q):\n%s", banned, root)
		}
	}
}

func TestLinkExternalSetsBlankAndNoopenerAndOwnsTargetRel(t *testing.T) {
	t.Parallel()
	h := string(Link(LinkConfig{
		Href:     "https://pkg.go.dev/github.com/DonaldMurillo/gofastr/framework/ui",
		Text:     "Package docs",
		External: true,
		ExtraAttrs: map[string]string{
			"target": "_self",
			"rel":    "opener",
		},
	}))
	root := rootOpeningTag(t, h)
	for _, want := range []string{`target="_blank"`, `rel="noopener noreferrer"`} {
		if !strings.Contains(root, want) {
			t.Errorf("External link missing %s:\n%s", want, root)
		}
	}
	for _, banned := range []string{"_self", `"opener"`} {
		if strings.Contains(root, banned) {
			t.Errorf("External link allowed ExtraAttrs override %q:\n%s", banned, root)
		}
	}
}
