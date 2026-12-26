package ui

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
)

func TestHeroSplitRendersBothColumns(t *testing.T) {
	t.Parallel()
	h := string(HeroSplit(HeroSplitConfig{
		Copy:      render.Raw(`<h1>Hello</h1>`),
		Media:     render.Raw(`<pre>code</pre>`),
		AriaLabel: "Hero",
	}))
	for _, want := range []string{
		`data-cui-comp="ui-hero-split"`,
		`aria-label="Hero"`,
		`class="fui-hero-split__copy"`,
		`<h1>Hello</h1>`,
		`class="fui-hero-split__media"`,
		`<pre>code</pre>`,
	} {
		if !strings.Contains(h, want) {
			t.Errorf("HeroSplit missing %q\n%s", want, h)
		}
	}
}

func TestHeroSplitEqualRatioOmitsModifier(t *testing.T) {
	t.Parallel()
	h := string(HeroSplit(HeroSplitConfig{Copy: render.Raw("a"), Media: render.Raw("b"), AriaLabel: "x"}))
	if classTokenPrefixPresent(h, "fui-hero-split--") {
		t.Errorf("equal ratio should not emit a modifier class:\n%s", h)
	}
}

func TestHeroSplitCopyWideEmitsModifier(t *testing.T) {
	t.Parallel()
	h := string(HeroSplit(HeroSplitConfig{
		Copy: render.Raw("a"), Media: render.Raw("b"),
		Ratio: HeroSplitCopyWide, AriaLabel: "x",
	}))
	if !classTokenPresent(h, "fui-hero-split--copy") {
		t.Errorf("CopyWide should emit --copy modifier:\n%s", h)
	}
}

func TestHeroSplitMediaWideEmitsModifier(t *testing.T) {
	t.Parallel()
	h := string(HeroSplit(HeroSplitConfig{
		Copy: render.Raw("a"), Media: render.Raw("b"),
		Ratio: HeroSplitMediaWide, AriaLabel: "x",
	}))
	if !classTokenPresent(h, "fui-hero-split--media") {
		t.Errorf("MediaWide should emit --media modifier:\n%s", h)
	}
}

func TestHeroSplitCSSCollapsesInNarrowContainers(t *testing.T) {
	t.Parallel()
	css := heroSplitCSS(style.Theme{})
	if !strings.Contains(css, "@container fui-hero-split (inline-size <= 980px)") {
		t.Fatalf("HeroSplit must collapse to a single column in narrow containers (≤980px):\n%s", css)
	}
	// minmax(0, 1fr), not a bare 1fr: a bare 1fr track's minimum is its
	// content, so a long unbreakable line in the media column (an
	// install command) widens the page past the viewport on phones.
	mobile := css[strings.Index(css, "@container fui-hero-split (inline-size <= 980px)"):]
	if !strings.Contains(mobile, "grid-template-columns: minmax(0, 1fr)") {
		t.Errorf("HeroSplit mobile branch must set minmax(0, 1fr) columns:\n%s", mobile)
	}
	if strings.Contains(mobile, "grid-template-columns: 1fr") {
		t.Errorf("HeroSplit mobile branch must not use a bare 1fr track:\n%s", mobile)
	}
}

func TestHeroSplitGridChildrenSetMinInlineSizeZero(t *testing.T) {
	t.Parallel()
	// Load-bearing: without min-inline-size:0 on grid items, intrinsic
	// content size (long code blocks, wide images) forces the grid
	// past the viewport. See the home hero: heroCodeBlock would
	// blow out the layout without this.
	css := heroSplitCSS(style.Theme{})
	if !strings.Contains(css, "min-inline-size: 0") {
		t.Errorf("HeroSplit grid items must declare min-inline-size:0 "+
			"to allow content shrinkage:\n%s", css)
	}
}

func TestHeroSplitRejectsUnknownRatio(t *testing.T) {
	t.Parallel()
	defer func() {
		if r := recover(); r == nil {
			t.Fatal("expected panic for unknown Ratio")
		}
	}()
	HeroSplit(HeroSplitConfig{Copy: render.Raw("a"), Media: render.Raw("b"), Ratio: "huge"})
}

func TestHeroSplitExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := HeroSplit(HeroSplitConfig{
		Copy:       render.Raw("c"),
		Media:      render.Raw("m"),
		ExtraAttrs: map[string]string{"data-test": "hook"},
	})
	root := string(h)[:strings.Index(string(h), ">")+1]
	if !strings.Contains(root, `data-test="hook"`) {
		t.Errorf("hero split root missing data-test:\n%s", root)
	}
}
