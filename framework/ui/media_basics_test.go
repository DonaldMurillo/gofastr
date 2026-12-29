package ui

import (
	"context"
	"fmt"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core-ui/urlsafe"
	"github.com/DonaldMurillo/gofastr/core/markdown"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/file"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/ui/icons"
	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
	"github.com/DonaldMurillo/gofastr/internal/searchmode"
)

func TestAvatarNoStatusByDefault(t *testing.T) {
	t.Parallel()
	mustNotClass(t, string(Avatar(AvatarConfig{Name: "Ada Lovelace"})), "fui-avatar__status", "fui-avatar--has-status")
}

func TestAvatarStatusRendersDot(t *testing.T) {
	t.Parallel()
	out := string(Avatar(AvatarConfig{Name: "Ada Lovelace", Status: AvatarOnline}))
	mustContainS(t, out, "fui-avatar__status fui-avatar__status--online")
	mustClass(t, out, "fui-avatar--has-status")
	mustContainS(t, out, `role="img"`, `aria-label="Online"`)
}

func TestAvatarStatusVariants(t *testing.T) {
	t.Parallel()
	for _, s := range []AvatarStatus{AvatarOnline, AvatarAway, AvatarBusy, AvatarOffline} {
		out := string(Avatar(AvatarConfig{Name: "X", Status: s}))
		want := "fui-avatar__status--" + string(s)
		mustContainS(t, out, want)
	}
}

func TestAvatarStatusLabelOverride(t *testing.T) {
	t.Parallel()
	mustContain(t, Avatar(AvatarConfig{Name: "Ada", Status: AvatarBusy, StatusLabel: "In a meeting"}), `aria-label="In a meeting"`)
}

func TestAvatarStatusWithImage(t *testing.T) {
	t.Parallel()
	mustClass(t, string(Avatar(AvatarConfig{Name: "Ada", Src: "/a.png", Status: AvatarAway})), "fui-avatar__img", "fui-avatar__status--away")
}

func TestAvatarGroupRendersAll(t *testing.T) {
	t.Parallel()
	out := string(AvatarGroup(AvatarGroupConfig{Avatars: []AvatarConfig{{Name: "Alice"}, {Name: "Bob"}, {Name: "Carol"}}}))
	mustContainS(t, out, `role="group"`, `aria-label="Avatars"`, "Alice", "Bob", "Carol")
	mustNotClass(t, out, "fui-avatar-group__overflow")
}

func TestAvatarGroupOverflow(t *testing.T) {
	t.Parallel()
	avatars := []AvatarConfig{{Name: "Alice"}, {Name: "Bob"}, {Name: "Carol"}, {Name: "Dave"}, {Name: "Eve"}, {Name: "Frank"}, {Name: "Grace"}}
	out := string(AvatarGroup(AvatarGroupConfig{Avatars: avatars, Max: 5}))
	mustClass(t, out, "fui-avatar-group__overflow")
	mustContainS(t, out, ">+2<", `aria-label="2 more"`)
	mustNotContainS(t, out, "Frank", "Grace")
}

func TestAvatarGroupDefaultMaxFive(t *testing.T) {
	t.Parallel()
	avatars := make([]AvatarConfig, 7)
	for i := range avatars {
		avatars[i] = AvatarConfig{Name: string(rune('A'+i)) + "Person"}
	}
	out := string(AvatarGroup(AvatarGroupConfig{Avatars: avatars})) // Max=0 → 5
	mustContainS(t, out, ">+2<")
}

func TestAvatarGroupSizePropagates(t *testing.T) {
	t.Parallel()
	mustClass(t, string(AvatarGroup(AvatarGroupConfig{Avatars: []AvatarConfig{{Name: "Alice"}, {Name: "Bob"}}, Size: AvatarLg})), "fui-avatar-group--lg", "fui-avatar--lg")
}

func TestAvatarGroupChildSizeOverrides(t *testing.T) {
	t.Parallel()
	mustClass(t, string(AvatarGroup(AvatarGroupConfig{Avatars: []AvatarConfig{{Name: "Alice", Size: AvatarXl}, {Name: "Bob"}}, Size: AvatarLg})), "fui-avatar--xl")
}

func TestAvatarGroupPanicsOnEmpty(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { AvatarGroup(AvatarGroupConfig{}) })
}

func TestAvatarGroupCustomLabel(t *testing.T) {
	t.Parallel()
	mustContain(t, AvatarGroup(AvatarGroupConfig{Avatars: []AvatarConfig{{Name: "Alice"}}, Label: "Project team"}), `aria-label="Project team"`)
}

func TestAvatarGroupOverflowUsesAdaptiveSurfaceToken(t *testing.T) {
	t.Parallel()
	css := sheetCSS(&avatarGroupStyle)
	mustContainS(t, css, `background: var(--color-surface-soft, #F4F4F5)`, `margin-inline-start: calc(var(--ui-avatar-size, 2.5rem) * -0.25)`, `margin-inline-start: calc(var(--ui-avatar-size-sm, 1.5rem) * -0.25)`, `margin-inline-start: calc(var(--ui-avatar-size-lg, 3rem) * -0.25)`, `margin-inline-start: calc(var(--ui-avatar-size-xl, 4rem) * -0.25)`)
	mustNotContainS(t, css, `var(--color-muted`)
}

func TestAvatarPresenceDotIsInsetInsideCorner(t *testing.T) {
	t.Parallel()
	css := sheetCSS(&avatarStyle)
	mustContainS(t, css, `inset-block-end: 0.0625rem`, `inset-inline-end: 0.0625rem`, `inline-size: 25%`, `min-inline-size: var(--ui-avatar-status-min-size, 6px)`, `max-inline-size: var(--ui-avatar-status-max-size, 12px)`)
}

func TestAvatarGroupExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := AvatarGroup(AvatarGroupConfig{Avatars: []AvatarConfig{{Name: "A"}}, ExtraAttrs: map[string]string{"data-test": "hook"}})
	root := string(h)[:strings.Index(string(h), ">")+1]
	mustContainS(t, root, `data-test="hook"`)
}

func TestCarouselRequiresSlides(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { Carousel(CarouselConfig{Label: "x"}) })
}

func TestCarouselRequiresLabel(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { Carousel(CarouselConfig{Slides: []CarouselSlide{{Content: render.Text("x")}}}) })
}

func TestCarouselCSSRestoresTheOverlaidChrome(t *testing.T) {
	t.Parallel()
	css := flatCSS(sheetCSS(&carouselStyle))
	mustContainS(t, css, `[data-cui-comp="ui-carousel"] .fui-carousel__stage { position: relative; min-block-size: var(--spacing-touch-target, 44px); }`, "border-radius: var(--radii-full, 9999px);", ".fui-carousel__prev::before,", ".fui-carousel__dot::after {", "inline-size: var(--ui-carousel-dot-size, 10px);")
}

func TestCarouselArrowsFollowDirection(t *testing.T) {
	t.Parallel()
	css := sheetCSS(&carouselStyle)
	for _, want := range []struct{ button, angle string }{
		{"prev", "45deg"},
		{"next", "-135deg"},
	} {
		rule := `[data-cui-comp="ui-carousel"] .fui-carousel__` + want.button +
			`:dir(rtl)::before { transform: rotate(` + want.angle + `); }`
		mustContainS(t, css, rule)
	}
}

func TestCarouselSlideRequiresContent(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { Carousel(CarouselConfig{Label: "x", Slides: []CarouselSlide{{}}}) })
}

func TestCarouselRendersRegionAndSlideRoles(t *testing.T) {
	t.Parallel()
	h := string(Carousel(CarouselConfig{Label: "Featured products", Slides: []CarouselSlide{{Content: render.Text("one")}, {Content: render.Text("two")}}}))
	mustContainS(t, h, `role="region"`, `aria-roledescription="carousel"`)
	mustCount(t, h, `aria-roledescription="slide"`, 2)
}

func TestCarouselDotsByDefault(t *testing.T) {
	t.Parallel()
	h := string(Carousel(CarouselConfig{Label: "x", Slides: []CarouselSlide{{Content: render.Text("a")}, {Content: render.Text("b")}, {Content: render.Text("c")}}}))
	mustCount(t, h, `class="fui-carousel__dot"`, 3)
	mustContainS(t, h, `aria-current="true"`)
}

func TestCarouselNoDotsHidesPagination(t *testing.T) {
	t.Parallel()
	mustNotContain(t, Carousel(CarouselConfig{Label: "x", NoDots: true, Slides: []CarouselSlide{{Content: render.Text("a")}, {Content: render.Text("b")}}}), `class="fui-carousel__dot"`)
}

func TestCarouselArrowsByDefault(t *testing.T) {
	t.Parallel()
	mustContain(t, Carousel(CarouselConfig{Label: "x", Slides: []CarouselSlide{{Content: render.Text("a")}, {Content: render.Text("b")}}}), "fui-carousel__prev", "fui-carousel__next")
}

func TestCarouselAutoRotateMarker(t *testing.T) {
	t.Parallel()
	h := string(Carousel(CarouselConfig{Label: "x", AutoRotateMs: 4000, Slides: []CarouselSlide{{Content: render.Text("a")}, {Content: render.Text("b")}}}))
	mustContainS(t, h, `data-hui-carousel-rotate-ms="4000"`)
}

func TestCarouselLoopMarker(t *testing.T) {
	t.Parallel()
	mustContain(t, Carousel(CarouselConfig{Label: "x", Loop: true, Slides: []CarouselSlide{{Content: render.Text("a")}, {Content: render.Text("b")}}}), `data-hui-carousel-loop`)
}

func TestCarouselVisiblePerViewClampedAndApplied(t *testing.T) {
	t.Parallel()
	mustContain(t, Carousel(CarouselConfig{Label: "x", VisiblePerView: 99, Slides: []CarouselSlide{{Content: render.Text("a")}}}), "fui-carousel--cols-8")
}

func TestCarouselConcurrentRenderUniqueIDs(t *testing.T) {
	t.Parallel()
	const N = 32
	ids := make([]string, N)
	done := make(chan int, N)
	for i := range N {
		go func(i int) {
			h := string(Carousel(CarouselConfig{Label: "x", Slides: []CarouselSlide{{Content: render.Text("a")}, {Content: render.Text("b")}}}))
			marker := `id="ui-carousel-`
			_, after, ok := strings.Cut(h, marker)
			if !ok {
				ids[i] = ""
			} else {
				rest := after
				end := strings.Index(rest, `"`)
				ids[i] = rest[:end]
			}
			done <- i
		}(i)
	}
	for range N {
		<-done
	}
	seen := make(map[string]bool, N)
	for _, id := range ids {
		fatalIf(t, id == "", "missing carousel id in render output")
		fatalIf(t, seen[id], "duplicate carousel id %q under concurrent render — counter is racy", id)
		seen[id] = true
	}
}

func TestCarouselExtraAttrsCannotOverrideOwned(t *testing.T) {
	t.Parallel()
	h := Carousel(CarouselConfig{
		Label:      "Featured",
		Slides:     []CarouselSlide{{Content: render.Text("a")}},
		ExtraAttrs: map[string]string{"data-test": "hook", "aria-label": "evil", "Class": "evil"},
	})
	root := string(h)[:strings.Index(string(h), ">")+1]
	mustContainS(t, root, `data-test="hook"`, `aria-label="Featured"`)
	mustNotContainS(t, root, "evil", `role="presentation"`)
	mustContainS(t, root, `role="region"`)
}

func TestCarouselCSSControlsContract(t *testing.T) {
	t.Parallel()
	css := flatCSS(sheetCSS(&carouselStyle))
	mustContainS(t, css, `@media (scripting: none) { [data-cui-comp="ui-carousel"] :is(.fui-carousel__prev, .fui-carousel__next, .fui-carousel__dots, .fui-carousel__pause) { display: none; }`, "scrollbar-width: thin; touch-action: manipulation;", "cursor: pointer; touch-action: manipulation; transition:", "background: transparent; cursor: pointer; touch-action: manipulation; font-size: 0;", "color: var(--color-text-muted, #52525B); cursor: pointer; touch-action: manipulation;", ".fui-carousel__pause[aria-pressed=\"true\"]::before {", ":is(.fui-carousel__prev, .fui-carousel__next)[aria-disabled=\"true\"] {", "[data-cui-comp=\"ui-carousel\"] > .fui-carousel__pause { grid-column: 3; justify-self: end; }")
}

func TestCarouselAutoRotateDrawsThePauseButton(t *testing.T) {
	t.Parallel()
	h := string(Carousel(CarouselConfig{Label: "x", AutoRotateMs: 4000, Slides: []CarouselSlide{{Content: render.Text("a")}, {Content: render.Text("b")}}}))
	mustContainS(t, h, `class="fui-carousel__pause"`, `>Pause slides</button>`)
}

func TestCodeBlockDefaultStaysBarePre(t *testing.T) {
	t.Parallel()
	h := string(CodeBlock(CodeBlockConfig{Code: "x := 1"}))
	failIf(t, !strings.HasPrefix(strings.TrimSpace(h), "<pre"), "default CodeBlock should still be a bare <pre>:\n%s", h)
	mustNotClass(t, h, "fui-code-block__head")
}

func TestCodeBlockFilenameRendersHead(t *testing.T) {
	t.Parallel()
	h := string(CodeBlock(CodeBlockConfig{Filename: "main.go", Code: "x"}))
	mustContainS(t, h, `data-cui-comp="ui-code-block"`, "fui-code-block--framed", "fui-code-block__head", "fui-code-block__file", "main.go", "fui-code-block__body")
}

func TestCodeBlockShowCopyTargetsItsOwnBody(t *testing.T) {
	t.Parallel()
	h := string(CodeBlock(CodeBlockConfig{Filename: "main.go", Code: "x", ShowCopy: true}))
	fatalIf(t, !strings.Contains(h, "data-hui-copy-target"), "ShowCopy should emit a copy button:\n%s", h)
	target := regexp.MustCompile(`data-hui-copy-target="([^"]+)"`).FindStringSubmatch(h)
	fatalIf(t, target == nil, "could not find copy target:\n%s", h)
	mustContainS(t, h, `id="`+target[1]+`"`)
}

func TestCodeBlockLineNumbersWrapLines(t *testing.T) {
	t.Parallel()
	h := string(CodeBlock(CodeBlockConfig{Filename: "main.go", LineNumbers: true, Lines: []render.HTML{render.Text("line one"), render.Text("line two")}}))
	mustClass(t, h, "fui-code-block--numbered")
	if n := classTokenCount(h, "fui-code-block__line"); n < 2 {
		t.Errorf("each line should be wrapped (want >=2, got %d):\n%s", n, h)
	}
	mustContainS(t, h, "line one", "line two")
}

func TestCodeBlockLinesOverrideCode(t *testing.T) {
	t.Parallel()
	h := string(CodeBlock(CodeBlockConfig{Filename: "f", Code: "RAWCODE", Lines: []render.HTML{render.Text("LINE")}}))
	mustNotContainS(t, h, "RAWCODE")
	mustContainS(t, h, "LINE")
}

func TestCodeBlockScrollAddsModifierAndFrames(t *testing.T) {
	t.Parallel()
	mustClass(t, string(CodeBlock(CodeBlockConfig{Filename: "big.yml", Code: "x", Scroll: true})), "fui-code-block--scroll", "fui-code-block--framed")
}

func TestCodeBlockEscapesApostrophes(t *testing.T) {
	t.Parallel()
	h := string(CodeBlock(CodeBlockConfig{Code: "msg := \"it's quoted\""}))
	mustContainS(t, h, "it&#39;s quoted")
	mustNotContainS(t, h, "it's quoted")
}

func TestCodeBlockLabelNamesTheBlock(t *testing.T) {
	t.Parallel()
	named := string(CodeBlock(CodeBlockConfig{Code: "main.go:1", Language: "go", Label: `Call "stack"`}))
	if !strings.Contains(named, `aria-label="Call &#34;stack&#34;"`) && !strings.Contains(named, `aria-label="Call &quot;stack&quot;"`) {
		t.Errorf("Label did not name the block:\n%s", named)
	}
	mustCount(t, named, "aria-label=", 1)
	withCopy := string(CodeBlock(CodeBlockConfig{Code: "a", Label: "Call stack", ShowCopy: true}))
	mustContainS(t, withCopy, `aria-label="copy Call stack"`)
	mustNotContainS(t, string(CodeBlock(CodeBlockConfig{Code: "a", ShowCopy: true})), `aria-label="copy`)
	mustContain(t, CodeBlock(CodeBlockConfig{Code: "x"}), `aria-label="source code"`)
}

func TestParseLineRanges(t *testing.T) {
	t.Parallel()
	ok := []struct {
		in   string
		want []LineRange
	}{
		{"", nil},
		{"1", []LineRange{{From: 1, To: 0}}},
		{"2", []LineRange{{From: 2, To: 0}}},
		{"1,3-5", []LineRange{{From: 1, To: 0}, {From: 3, To: 5}}},
		{"1-1", []LineRange{{From: 1, To: 1}}},
		{" 1, 3-5 ", []LineRange{{From: 1, To: 0}, {From: 3, To: 5}}},
	}
	for _, c := range ok {
		got, err := ParseLineRanges(c.in)
		if err != nil {
			t.Errorf("ParseLineRanges(%q) unexpected error: %v", c.in, err)
			continue
		}
		mustTrue(t, rangesEqual(got, c.want), "ParseLineRanges(%q) = %v, want %v", c.in, got, c.want)
	}
	bad := []string{"0", "a", "5-3", "1,", "3-", "-5", "0-3", "2-0", "1-2-3", "1,,2"}
	for _, in := range bad {
		if got, err := ParseLineRanges(in); err == nil {
			t.Errorf("ParseLineRanges(%q) = %v, want an error", in, got)
		}
	}
}

func rangesEqual(a, b []LineRange) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestCodeBlockHighlightLineClasses(t *testing.T) {
	t.Parallel()
	ranges, err := ParseLineRanges("2,9-99")
	fatalIf(t, err != nil, "ParseLineRanges: %v", err)
	h := string(CodeBlock(CodeBlockConfig{Code: "one\ntwo\nthree", HighlightLines: ranges}))
	if want := `<span class="fui-code-block__line fui-code-block__line--highlight">two` + "\n</span>"; !strings.Contains(h, want) {
		t.Errorf("highlighted line missing its class:\n%s", h)
	}
	mustContainS(t, h, `<span class="fui-code-block__line">one`+"\n</span>", `<span class="fui-code-block__line">three</span>`)
}

func TestCodeBlockDiffLineClasses(t *testing.T) {
	t.Parallel()
	h := string(CodeBlock(CodeBlockConfig{Code: "+added\n-removed\n ctx\n+++ new.go\n--- old.go", Diff: true}))
	mustContainS(t, h, `class="fui-code-block__line fui-code-block__line--added">+added`, `class="fui-code-block__line fui-code-block__line--removed">-removed`, `class="fui-code-block__line"> ctx`, `class="fui-code-block__line fui-code-block__line--added">+++ new.go`, `class="fui-code-block__line fui-code-block__line--removed">--- old.go`)
}

func TestCodeBlockDiffLinesPathTags(t *testing.T) {
	t.Parallel()
	h := string(CodeBlock(CodeBlockConfig{
		Lines: []render.HTML{
			render.HTML(`<span class="tk-pn">-</span><span class="tk-str">gone</span>`),
			render.HTML(`<span class="tk-pn">+</span>back`),
			render.Text(" ctx"),
		},
		Diff: true,
	}))
	mustContainS(t, h, `fui-code-block__line--removed"><span class="tk-pn">-</span>`, `fui-code-block__line--added"><span class="tk-pn">+</span>`, `class="fui-code-block__line"> ctx`)
}

func TestCodeBlockWordMarksEscapeSafe(t *testing.T) {
	t.Parallel()
	h := string(CodeBlock(CodeBlockConfig{Code: `call <b> & done`, HighlightWords: []string{"<b>", "done"}}))
	if want := `<mark class="fui-code-block__mark">&lt;b&gt;</mark>`; !strings.Contains(h, want) {
		t.Errorf("source-looking word must be marked as escaped text:\n%s", h)
	}
	if want := `<mark class="fui-code-block__mark">done</mark>`; !strings.Contains(h, want) {
		t.Errorf("plain word must be marked:\n%s", h)
	}
	mustCount(t, h, "<mark", 2)
	mustNotContainS(t, h, "&amp;amp;")
}

func TestCodeBlockWordsNeverMarkAcrossTags(t *testing.T) {
	t.Parallel()
	line := render.HTML(`foo<span class="tk-str">bar</span>baz`)
	h := string(CodeBlock(CodeBlockConfig{Lines: []render.HTML{line}, HighlightWords: []string{"foobar"}}))
	mustNotContainS(t, h, "<mark")
	h = string(CodeBlock(CodeBlockConfig{Lines: []render.HTML{line}, HighlightWords: []string{"bar"}}))
	if want := `<span class="tk-str"><mark class="fui-code-block__mark">bar</mark></span>`; !strings.Contains(h, want) {
		t.Errorf("a word inside one text node must be marked in place:\n%s", h)
	}
}

func TestCodeBlockWrapModifier(t *testing.T) {
	t.Parallel()
	bare := string(CodeBlock(CodeBlockConfig{Code: "x", Wrap: true}))
	mustContainS(t, bare, `class="fui-code-block fui-code-block--wrap"`)
	framed := string(CodeBlock(CodeBlockConfig{Code: "x", Filename: "f", Wrap: true}))
	mustContainS(t, framed, `fui-code-block--framed fui-code-block--wrap`)
}

func TestCodeBlockZeroConfigUnchanged(t *testing.T) {
	t.Parallel()
	bare := string(CodeBlock(CodeBlockConfig{Code: "x := 1\ny := 2\nit's <tagged>"}))
	wantBare := "<pre aria-label=\"source code\" class=\"fui-code-block\" tabindex=\"0\" data-cui-comp=\"ui-code-block\"><code>x := 1\ny := 2\nit&#39;s &lt;tagged&gt;</code></pre>"
	mustTrue(t, bare == wantBare, "bare zero-config output changed:\n got: %s\nwant: %s", bare, wantBare)
	framed := string(CodeBlock(CodeBlockConfig{Filename: "main.go", Code: "x := 1", LineNumbers: true, ShowCopy: true, ID: "fixed-id"}))
	wantFramed := `<figure class="fui-code-block fui-code-block--framed fui-code-block--numbered" id="fixed-id" data-cui-comp="ui-code-block"><div class="fui-code-block__head" data-cui-internal=""><span aria-hidden="true" class="fui-code-block__status"></span><span class="fui-code-block__file">main.go</span><div class="fui-code-block__meta"><span class="fui-copy-btn-wrap" data-hui-copy="" data-hui-copy-back="copy" data-hui-copy-copied="copied" data-hui-copy-failed="Could not copy to the clipboard" data-hui-copy-name="fixed-id-code" data-hui-copy-sentence="Copied" data-hui-copy-target="fixed-id-code" data-cui-comp="ui-copy-btn"><button class="fui-copy-btn fui-code-block__copy" data-cui-internal="" type="button"><span class="fui-copy-btn__label">copy</span><span aria-hidden="true" class="fui-copy-btn__copied">copied</span><span aria-hidden="true" class="fui-copy-btn__failed">not copied</span></button><span aria-live="polite" class="fui-visually-hidden" data-cui-internal="" data-hui-copy-status="" role="status"></span></span></div></div><pre aria-label="source code" class="fui-code-block__body" data-cui-internal="" id="fixed-id-code" tabindex="0"><code>x := 1</code></pre></figure>`
	mustTrue(t, framed == wantFramed, "framed zero-config output changed:\n got: %s\nwant: %s", framed, wantFramed)
	lines := string(CodeBlock(CodeBlockConfig{Filename: "lines.go", Lines: []render.HTML{render.Text("a := 1"), render.Text("b := 2")}}))
	wantLines := `<figure class="fui-code-block fui-code-block--framed" data-cui-comp="ui-code-block"><div class="fui-code-block__head" data-cui-internal=""><span aria-hidden="true" class="fui-code-block__status"></span><span class="fui-code-block__file">lines.go</span><div class="fui-code-block__meta"><span>2 lines</span></div></div><pre aria-label="source code" class="fui-code-block__body" tabindex="0"><span class="fui-code-block__line">a := 1` + "\n" + `</span><span class="fui-code-block__line">b := 2</span></pre></figure>`
	mustTrue(t, lines == wantLines, "Lines zero-config output changed:\n got: %s\nwant: %s", lines, wantLines)
	mustContainS(t, string(CodeBlock(CodeBlockConfig{Filename: "one.go", Lines: []render.HTML{render.Text("a := 1")}})), "<span>1 line</span>")
}

func TestCodeBlockCSSPerLineRules(t *testing.T) {
	t.Parallel()
	css := sheetCSS(&codeBlockStyle)
	mustContainS(t, css, "--ui-code-block-highlight-bg", "--ui-code-block-added-bg", "--ui-code-block-removed-bg", "--ui-code-block-mark-bg", "var(--color-primary", "var(--color-success", "var(--color-danger", "var(--color-warning", "margin-inline: calc(-1 * var(--spacing-lg, 16px))", "padding-inline: var(--spacing-lg, 16px)")
	for _, line := range []string{"--highlight", "--added", "--removed"} {
		start := strings.Index(css, "fui-code-block__line"+line)
		fatalIf(t, start < 0, "no rule for %s lines", line)
		block := css[start : strings.Index(css[start:], "}")+start]
		mustContainS(t, block, "margin-inline", "padding-inline")
	}
	mustContainS(t, css, "white-space: pre-wrap")
}

func TestCodeBlockTrailingNewlineNoBlankRow(t *testing.T) {
	t.Parallel()
	out := string(CodeBlock(CodeBlockConfig{Code: "one\n", Diff: true}))
	if n := strings.Count(out, `class="fui-code-block__line`); n != 1 {
		t.Fatalf("line wrappers = %d, want 1 (a trailing newline is not a row):\n%s", n, out)
	}
}

func TestCodeBlockNumberedBandsReachGutter(t *testing.T) {
	t.Parallel()
	css := sheetCSS(&codeBlockStyle)
	mustContainS(t, css, `.fui-code-block--numbered .fui-code-block__line--highlight,`, `margin-inline-start: calc(-1 * (var(--spacing-lg, 16px) + var(--ui-code-block-gutter-width, 28px) + var(--spacing-md, 8px)));`, `.fui-code-block--numbered .fui-code-block__line--removed::before`, `inset-inline-start: var(--spacing-lg, 16px);`)
}

func TestFramedCodeBlockIDsAreUniqueAndCopyTargetsBody(t *testing.T) {
	t.Parallel()
	for _, cfg := range []CodeBlockConfig{{ID: "sample", Scroll: true}, {ID: "sample", Filename: "main.go"}, {ID: "sample", ShowCopy: true}, {ID: "sample", Lines: []render.HTML{render.Text("line")}}} {
		out := string(CodeBlock(cfg))
		if strings.Count(out, `id="sample"`) != 1 || strings.Count(out, `id="sample-code"`) != 1 {
			t.Fatalf("duplicate or missing ID: %s", out)
		}
		if cfg.ShowCopy && !strings.Contains(out, `data-hui-copy-target="sample-code"`) {
			t.Fatalf("copy does not target body: %s", out)
		}
	}
}

func TestCodeTabsRendersTabPerSample(t *testing.T) {
	t.Parallel()
	out := string(CodeTabs(CodeTabsConfig{Name: "install", Label: "Install"},
		CodeSample{Label: "Go", Language: "go", Code: "package main"},
		CodeSample{Label: "TypeScript", Language: "ts", Code: "const x = 1;"},
		CodeSample{Label: "curl", Language: "shell", Code: "curl -s https://x"},
	))
	for _, want := range []string{
		`data-cui-comp="ui-code-tabs"`, `data-hui-tabs=""`, `data-cui-signal-set="install:0"`,
		">Go</", ">TypeScript</", ">curl</",
		`href="#install-panel-0"`,
		"ui-code-block", // each panel is a real CodeBlock
	} {
		mustContainS(t, out, want)
	}
	mustCount(t, out, `role="tab"`, 3)
}

func TestCodeTabsEscapesSource(t *testing.T) {
	t.Parallel()
	mustNotContain(t, CodeTabs(CodeTabsConfig{Name: "x"}, CodeSample{Label: "JS", Language: "js", Code: `alert("<script>")`}), "<script>")
}

func TestCodeTabsPanics(t *testing.T) {
	t.Parallel()
	for _, fn := range map[string]func(){
		"no name":    func() { CodeTabs(CodeTabsConfig{}, CodeSample{Label: "a", Code: "b"}) },
		"no samples": func() { CodeTabs(CodeTabsConfig{Name: "x"}) },
		"no code":    func() { CodeTabs(CodeTabsConfig{Name: "x"}, CodeSample{Label: "a"}) },
	} {
		func() {
			mustPanic(t, func() { fn() })
		}()
	}
}

func TestCodeTabsExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := CodeTabs(CodeTabsConfig{Name: "install", ExtraAttrs: map[string]string{"data-test": "hook"}}, CodeSample{Label: "Go", Code: "x"})
	root := string(h)[:strings.Index(string(h), ">")+1]
	mustContainS(t, root, `data-test="hook"`)
}

func TestCodeTabsCSSLeavesPanelsToHiddenAndUnderlinesTheActiveTab(t *testing.T) {
	t.Parallel()
	css := codeTabsCSS(style.Theme{})
	mustContainS(t, css, `[data-cui-comp="ui-code-tabs"] .fui-code-tabs__nav {`, `flex-wrap: nowrap;`, `overflow-x: auto;`, `box-shadow: inset 0 calc(-1 * var(--stroke-thin, 1px)) 0 var(--color-border`, `[data-cui-comp="ui-code-tabs"] .fui-code-tabs__strip[data-active="1"] .fui-code-tabs__tab[data-cui-tab-index="1"]{color:var(--color-primary`)
	mustNotContainS(t, css, "fui-code-tabs__panel { display", "fui-code-tabs__panel[data-cui-tab-index")
}

func TestCodeTabsLabelNamesTablist(t *testing.T) {
	t.Parallel()
	out := string(CodeTabs(CodeTabsConfig{Name: "install", Label: "Install snippets"}, CodeSample{Label: "Go", Code: "go get x"}))
	i := strings.Index(out, `role="tablist"`)
	fatalIf(t, i < 0, "no tablist:\n%s", out)
	start := strings.LastIndex(out[:i], "<")
	tablist := out[start : i+strings.Index(out[i:], ">")+1]
	mustContainS(t, tablist, `aria-label="Install snippets"`)
	mustCount(t, out, `aria-label="Install snippets"`, 1)
}

func TestPageHeaderRequiresTitle(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { PageHeader(PageHeaderConfig{}) })
}

func TestPageHeaderRendersTitleAndOptionalParts(t *testing.T) {
	t.Parallel()
	h := PageHeader(PageHeaderConfig{Title: "Customers", Subtitle: "1,283 active", Eyebrow: "Admin", Actions: render.Text("ACTIONS_SLOT")})
	mustContain(t, h, "Customers", "1,283 active", "Admin", "ACTIONS_SLOT", `"fui-page-header`, `"fui-page-header__eyebrow`, `"fui-page-header__actions`)
}

func TestPageHeaderOmitsActionsWhenEmpty(t *testing.T) {
	t.Parallel()
	h := PageHeader(PageHeaderConfig{Title: "x"})
	mustNotContain(t, h, `"fui-page-header__actions"`)
}

func TestPageHeaderBadgeKeepsHeadingNameAndActionsSeparate(t *testing.T) {
	t.Parallel()
	h := string(PageHeader(PageHeaderConfig{
		Title: "Billing", Badge: StatusBadge(StatusBadgeConfig{Label: "On track"}),
		Subtitle: "Eight issues", Actions: Button(ButtonConfig{Label: "New issue"}),
	}))
	titleEnd := strings.Index(h, "</h1>")
	badge := strings.Index(h, "On track")
	subtitle := strings.Index(h, "Eight issues")
	actions := strings.Index(h, "New issue")
	fatalIf(t, titleEnd < 0 || badge < titleEnd || subtitle < badge || actions < subtitle, "badge must follow the heading, before supporting text and page actions: %s", h)
	mustContainS(t, h[:titleEnd], ">Billing")
}

func TestSectionRendersHeadingDescriptionBody(t *testing.T) {
	t.Parallel()
	h := Section(SectionConfig{Heading: "Settings", Description: "Account-wide"}, render.Text("BODY"))
	mustContain(t, h, "Settings", "Account-wide", "BODY", `"fui-section__body`)
}

func TestSectionEyebrowRendersBeforeHeadingAndIsDecorative(t *testing.T) {
	t.Parallel()
	h := Section(SectionConfig{Eyebrow: "01 / what it generates", Heading: "One entity call"}, render.Text("BODY"))
	s := string(h)
	mustContain(t, h, `"fui-section__eyebrow`, "01 / what it generates", `aria-hidden="true"`)
	eyebrowIdx := strings.Index(s, `"fui-section__eyebrow`)
	headingIdx := strings.Index(s, `"fui-section__heading`)
	failIf(t, eyebrowIdx == -1 || headingIdx == -1 || eyebrowIdx > headingIdx, "eyebrow must render before heading in source order:\n%s", s)
}

func TestSectionDescriptionHTMLOverridesDescription(t *testing.T) {
	t.Parallel()
	h := Section(SectionConfig{Heading: "Forms", Description: "plain", DescriptionHTML: render.Raw(`lede with <code>.gofastr/</code>`)}, render.Text("BODY"))
	mustContain(t, h, `<code>.gofastr/</code>`)
	mustNotContain(t, h, ">plain<")
}

func TestSectionLabelUsedWhenNoHeading(t *testing.T) {
	t.Parallel()
	h := Section(SectionConfig{Label: "State of the project"}, render.Text("BODY"))
	mustContain(t, h, `aria-label="State of the project"`)
	mustNotContain(t, h, `aria-label="Section"`)
}

func TestFormFieldRequiresLabelForInput(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { FormField(FormFieldConfig{}) })
}

func TestFormFieldRequiresInputBuilder(t *testing.T) {
	t.Parallel()
	defer func() {
		r := recover()
		fatalIf(t, r == nil, "expected panic on nil Input")
		mustContainS(t, r.(string), "builder")
	}()
	FormField(FormFieldConfig{Label: "n", For: "n"})
}

func TestFormFieldRequired(t *testing.T) {
	t.Parallel()
	h := FormField(FormFieldConfig{
		Label: "Name", For: "name", Required: true,
		Input: func(c headless.FieldControl) render.HTML {
			return Control(ControlConfig{Field: c, Type: "text", Name: "n"})
		},
	})
	mustContain(t, h, `for="name"`, "Name", `data-required`)
}

func TestFormFieldErrorSwitchesStyling(t *testing.T) {
	t.Parallel()
	h := FormField(FormFieldConfig{
		Label: "Name", For: "n", Error: "Required field",
		Help: "Your legal name",
		Input: func(c headless.FieldControl) render.HTML {
			return Control(ControlConfig{Field: c, Type: "text", Name: "n"})
		},
	})
	mustNotContain(t, h, `role="alert"`)
	mustContain(t, h, "Required field", "fui-field__hint", "Your legal name")
}

func TestFormFieldHelpRendersWhenNoError(t *testing.T) {
	t.Parallel()
	h := FormField(FormFieldConfig{Label: "x", For: "n", Help: "Hint",
		Input: func(c headless.FieldControl) render.HTML {
			return Control(ControlConfig{Field: c, Type: "text", Name: "n"})
		}})
	mustContain(t, h, "Hint", "fui-field__hint")
}

func TestFormFieldHelpRendersAlongsideError(t *testing.T) {
	t.Parallel()
	h := FormField(FormFieldConfig{
		Label: "Name", For: "n",
		Input: func(c headless.FieldControl) render.HTML {
			return Control(ControlConfig{Field: c, Type: "text", Name: "n"})
		},
		Help: "Enter your full name", Error: "Required",
	})
	s := string(h)
	errAt := strings.Index(s, `id="n-error"`)
	hintAt := strings.Index(s, `id="n-hint"`)
	fatalIf(t, errAt == -1 || hintAt == -1, "the error node or the hint node is missing (error at %d, hint at %d):\n%s", errAt, hintAt, s)
	if ctlAt := strings.Index(s, "<input"); !(hintAt < ctlAt && ctlAt < errAt) {
		t.Errorf("the hint must sit above the control and the error below it:\n%s", s)
	}
	mustContainS(t, s, `aria-describedby="n-error n-hint"`, "Required", "Enter your full name")
}

func TestFormFieldErrorAddsAriaInvalid(t *testing.T) {
	t.Parallel()
	h := FormField(FormFieldConfig{
		Label: "Name", For: "n", Error: "Required",
		Input: func(c headless.FieldControl) render.HTML {
			return Control(ControlConfig{Field: c, Type: "text", Name: "n"})
		},
	})
	s := string(h)
	mustContainS(t, s, `aria-invalid="true"`, `aria-describedby="n-error"`)
}

func TestFormFieldHelpAddsAriaDescribedBy(t *testing.T) {
	t.Parallel()
	h := FormField(FormFieldConfig{
		Label: "Name", For: "n", Help: "Use your full name.",
		Input: func(c headless.FieldControl) render.HTML {
			return Control(ControlConfig{Field: c, Type: "text", Name: "n"})
		},
	})
	s := string(h)
	mustContainS(t, s, `aria-describedby="n-hint"`)
}

func TestFormFieldReserveErrorRendersAnEmptyWiredNode(t *testing.T) {
	t.Parallel()
	h := FormField(FormFieldConfig{
		Label: "Token", For: "tok", ReserveError: true,
		Input: func(c headless.FieldControl) render.HTML {
			return Control(ControlConfig{Field: c, Type: "text", Name: "tok"})
		},
	})
	s := string(h)
	mustContainS(t, s, `id="tok-error"></p>`, `data-hui-field-error=""`)
	mustCount(t, s, "data-hui-", 2)
	mustContainS(t, s, `aria-describedby="tok-error"`, `id="tok-error"`)
	css := formFieldCSS(style.DefaultTheme())
	mustContainS(t, css, "min-block-size: 1lh;", "visibility: hidden;")
}

func TestButtonVariantsRenderClass(t *testing.T) {
	t.Parallel()
	for _, v := range []ButtonVariant{ButtonPrimary, ButtonSecondary, ButtonDanger, ButtonGhost} {
		h := Button(ButtonConfig{Label: "Action", Variant: v})
		want := "fui-button--" + string(v)
		mustContain(t, h, want, "Action")
	}
}

func TestButtonDefaultsToPrimary(t *testing.T) {
	t.Parallel()
	h := Button(ButtonConfig{Label: "x"})
	mustContain(t, h, "fui-button--primary")
}

func TestButtonRejectsUnknownVariant(t *testing.T) {
	t.Parallel()
	defer func() {
		r := recover()
		fatalIf(t, r == nil, "Button with unknown Variant should panic")
		msg, ok := r.(string)
		fatalIf(t, !ok, "panic was %T, want string: %v", r, r)
		mustContainS(t, msg, "tertiary")
	}()
	Button(ButtonConfig{Label: "Save", Variant: ButtonVariant("tertiary")})
}

func TestButtonDangerEmitsSingleMarker(t *testing.T) {
	t.Parallel()
	h := string(Button(ButtonConfig{Label: "Delete", Variant: ButtonDanger}))
	count := strings.Count(h, "data-cui-comp=")
	mustTrue(t, count == 1, "Button{Variant: ButtonDanger} should emit exactly 1 data-cui-comp marker, got %d in:\n%s", count, h)
	mustContainS(t, h, `data-cui-comp="ui-button"`)
}

func TestButtonSizeDefaultEmitsNoSizeClass(t *testing.T) {
	t.Parallel()
	mustNotContain(t, Button(ButtonConfig{Label: "x"}), "fui-button--small", "fui-button--large")
}

func TestButtonSizeSmallEmitsSmallClass(t *testing.T) {
	t.Parallel()
	mustContain(t, Button(ButtonConfig{Label: "x", Size: ButtonSizeSmall}), "fui-button--small")
}

func TestButtonSizeLargeEmitsLargeClass(t *testing.T) {
	t.Parallel()
	mustContain(t, Button(ButtonConfig{Label: "x", Size: ButtonSizeLarge}), "fui-button--large")
}

func TestLinkButtonRendersAnchorWithButtonClass(t *testing.T) {
	t.Parallel()
	mustContain(t, LinkButton(LinkButtonConfig{Label: "Get started", Href: "/get-started"}), `<a `, `href="/get-started"`, "fui-button fui-button--primary", `data-cui-comp="ui-button"`)
}

func TestLinkButtonExternalAddsTargetAndRel(t *testing.T) {
	t.Parallel()
	h := string(LinkButton(LinkButtonConfig{Label: "Repo", Href: "https://github.com/x", External: true}))
	mustContainS(t, h, `target="_blank"`, `rel="noopener noreferrer"`)
	smuggled := string(LinkButton(LinkButtonConfig{Label: "Repo", Href: "https://github.com/x", External: true, ExtraAttrs: html.Attrs{"TARGET": "_self", "REL": "opener"}}))
	mustNotContainS(t, smuggled, "_self", "opener\"")
	caller := string(LinkButton(LinkButtonConfig{Label: "Repo", Href: "https://example.com/x", ExtraAttrs: html.Attrs{"target": "framename"}}))
	mustContainS(t, caller, `target="framename"`)
	mustNotContainS(t, string(LinkButton(LinkButtonConfig{Label: "Repo", Href: "https://example.com"})), "target=")
}

func TestLinkButtonRefusesUnsafeSchemes(t *testing.T) {
	t.Parallel()
	bad := []string{
		"javascript:alert(1)", "  javascript:alert(1)", "JaVaScRiPt:alert(1)", "vbscript:msg", "data:text/html,<script>alert(1)</script>",
		"data:image/png;base64,xx", "data:application/javascript,alert(1)", "//evil.example/x", `/\evil.example/x`, "/\t/evil.example/x",
	}
	for _, href := range bad {
		func() {
			defer func() {
				if r := recover(); r == nil {
					t.Errorf("LinkButton must panic on unsafe Href %q", href)
				}
			}()
			LinkButton(LinkButtonConfig{Label: "x", Href: href})
		}()
	}
	ok := []string{"/docs/", "https://gh", "mailto:a@b", "tel:+1"}
	for _, href := range ok {
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("LinkButton must accept safe Href %q, panicked: %v", href, r)
				}
			}()
			LinkButton(LinkButtonConfig{Label: "x", Href: href})
		}()
	}
}

func TestLinkButtonRequiresHref(t *testing.T) {
	t.Parallel()
	defer func() {
		if r := recover(); r == nil {
			t.Fatal("LinkButton with empty Href should panic")
		}
	}()
	LinkButton(LinkButtonConfig{Label: "x"})
}

func TestButtonRejectsUnknownSize(t *testing.T) {
	t.Parallel()
	defer func() {
		r := recover()
		fatalIf(t, r == nil, "Button with unknown Size should panic")
		msg, _ := r.(string)
		mustContainS(t, msg, "huge")
	}()
	Button(ButtonConfig{Label: "x", Size: ButtonSize("huge")})
}

func TestStatusBadgeVariantsRenderClass(t *testing.T) {
	t.Parallel()
	for _, v := range []StatusVariant{StatusSuccess, StatusWarning, StatusDanger, StatusInfo, StatusNeutral} {
		h := StatusBadge(StatusBadgeConfig{Label: "x", Variant: v})
		want := ` fui-badge--` + string(v) + `"` // boundary: follows the base class
		mustContain(t, h, want)
	}
}

func TestStatusBadgeDefaultsToNeutral(t *testing.T) {
	t.Parallel()
	h := StatusBadge(StatusBadgeConfig{Label: "x"})
	mustContain(t, h, ` fui-badge--neutral"`)
}

func TestStatusBadgeRejectsUnknownVariant(t *testing.T) {
	t.Parallel()
	defer func() {
		if r := recover(); r == nil {
			t.Errorf("expected panic for unknown StatusBadge Variant, got none")
		}
	}()
	_ = StatusBadge(StatusBadgeConfig{Label: "x", Variant: "succes"})
}

func TestEmptyStateRendersTitleDescriptionAction(t *testing.T) {
	t.Parallel()
	h := EmptyState(EmptyStateConfig{Title: "No customers yet", Description: "Invite your first.", Action: render.Text("INVITE_BUTTON")})
	mustContain(t, h, "No customers yet", "Invite your first.", "INVITE_BUTTON", `"fui-empty-state__action`)
}

func TestEmptyStateHeadingLevel(t *testing.T) {
	t.Parallel()
	mustContainS(t, string(EmptyState(EmptyStateConfig{Title: "x"})), "<h3")
	if h := string(EmptyState(EmptyStateConfig{Title: "x", HeadingLevel: 2})); !strings.Contains(h, "<h2") {
		t.Fatalf("HeadingLevel: 2 should render <h2>; got %s", h)
	}
}

func TestEmptyStateCompact(t *testing.T) {
	t.Parallel()
	h := string(EmptyState(EmptyStateConfig{Title: "x", Compact: true, Class: "mine"}))
	mustContainS(t, h, `class="fui-empty-state fui-empty-state--compact mine"`)
	mustNotContainS(t, string(EmptyState(EmptyStateConfig{Title: "x"})), "--compact")
	mustContainS(t, sheetCSS(&emptyStateStyle), ".fui-empty-state--compact")
}

func TestCalloutCSSAvoidsSideStripe(t *testing.T) {
	t.Parallel()
	css := calloutCSS(style.Theme{})
	mustNotContainS(t, css, "border-inline-start-width", "border-inline-start-color", "border-left-width", "border-left:")
	mustContainS(t, css, "--ui-callout-accent", "::before", "--ui-callout-icon")
}

func TestCalloutRejectsUnknownVariant(t *testing.T) {
	t.Parallel()
	defer func() {
		if r := recover(); r == nil {
			t.Errorf("expected panic for unknown Callout Variant, got none")
		}
	}()
	_ = Callout(CalloutConfig{Variant: "succes"}, render.Text("hi"))
}

func TestCalloutRoleSwitchesForAlerts(t *testing.T) {
	t.Parallel()
	for _, v := range []StatusVariant{StatusDanger, StatusWarning} {
		h := Callout(CalloutConfig{Title: "x", Variant: v}, render.Text("body"))
		mustContain(t, h, `role="alert"`)
	}
	for _, v := range []StatusVariant{StatusDanger, StatusWarning} {
		h := Callout(CalloutConfig{Title: "x", Variant: v, Standing: true}, render.Text("body"))
		failIf(t, strings.Contains(string(h), "role=") || !strings.Contains(string(h), "fui-callout--"+string(v)), "%s: a Standing callout must keep its tone and claim no role:\n%s", v, h)
	}
	for _, v := range []StatusVariant{StatusInfo, StatusSuccess, StatusNeutral} {
		h := Callout(CalloutConfig{Title: "x", Variant: v}, render.Text("body"))
		mustNotContain(t, h, "role=")
	}
	h := Callout(CalloutConfig{Title: "Tip", Variant: StatusInfo}, render.Text("body"))
	failIf(t, strings.Contains(string(h), "<aside") || strings.Contains(string(h), "complementary"), "the aside shape survived the move to headless.Alert:\n%s", h)
	mustContain(t, h, "fui-callout--info")
}
func TestStatCardRequiresLabelAndValue(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { StatCard(StatCardConfig{Label: "x"}) })
}

func TestStatCardTrendDirection(t *testing.T) {
	t.Parallel()
	h := StatCard(StatCardConfig{Label: "Revenue", Value: "$12.4k", Trend: "+8%", Direction: TrendUp})
	mustContain(t, h, ` fui-stat-card__trend--up"`, `data-direction="up"`)
}

func TestStatCardLinksLabelAndHoldsAction(t *testing.T) {
	t.Parallel()
	h := StatCard(StatCardConfig{Label: "Invoices", Value: "75", Href: "/admin/entities/invoices",
		Icon: "receipt", Action: LinkButton(LinkButtonConfig{Label: "New", Href: "/admin/entities/invoices/create"})})
	mustContain(t, h, `<a class="fui-stat-card__link" href="/admin/entities/invoices">Invoices</a>`, `<span aria-hidden="true" class="fui-stat-card__icon">`, `href="/admin/entities/invoices/create"`)
	s := string(h)
	head, label, action := strings.Index(s, `fui-stat-card__head`), strings.Index(s, `Invoices</a></p>`), strings.Index(s, "/create")
	fatalIf(t, head < 0 || head > label || label > action, "want head, then the closed label, then the action:\n%s", h)
	mustContain(t, h, `New</a></div><p class="fui-stat-card__value"`)
}

func TestStatCardRefusesUnsafeHref(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { StatCard(StatCardConfig{Label: "x", Value: "1", Href: "javascript:alert(1)"}) })
}

func TestAvatarFallsBackToInitials(t *testing.T) {
	t.Parallel()
	h := Avatar(AvatarConfig{Name: "Donald Murillo"})
	mustContain(t, h, "DM", "fui-avatar__initials")
}

func TestAvatarUsesImageWhenSrcSet(t *testing.T) {
	t.Parallel()
	h := Avatar(AvatarConfig{Name: "Alice", Src: "/avatars/alice.png"})
	mustContain(t, h, `src="/avatars/alice.png"`, `alt="Alice"`)
}

func TestAvatarSizeVariantClass(t *testing.T) {
	t.Parallel()
	cases := map[AvatarSize]string{AvatarSm: "fui-avatar--sm", AvatarLg: "fui-avatar--lg", AvatarXl: "fui-avatar--xl"}
	for size, want := range cases {
		h := Avatar(AvatarConfig{Name: "x", Size: size})
		mustContain(t, h, want)
	}
	h := Avatar(AvatarConfig{Name: "x"})
	mustContain(t, h, "class=\"fui-avatar\"")
}

func TestInitialsHelper(t *testing.T) {
	t.Parallel()
	cases := map[string]string{"Donald Murillo": "DM", "alice": "A", "three name foo": "TF", "": ""}
	for in, want := range cases {
		got := initials(in)
		mustTrue(t, got == want, "initials(%q) = %q, want %q", in, got, want)
	}
}

func TestPageHeaderExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := PageHeader(PageHeaderConfig{Title: "x", ExtraAttrs: map[string]string{"data-test": "hook"}})
	wantRootHook(t, string(h), "PageHeader root")
}

func TestSectionExtraAttrsOnEveryRootShape(t *testing.T) {
	t.Parallel()
	extra := map[string]string{"data-test": "hook"}
	for _, h := range map[string]render.HTML{
		"heading": Section(SectionConfig{Heading: "x", ExtraAttrs: extra}, render.Text("b")),
		"label":   Section(SectionConfig{Label: "y", ExtraAttrs: extra}, render.Text("b")),
	} {
		root := string(h)[:strings.Index(string(h), ">")+1]
		mustContainS(t, root, `data-test="hook"`)
	}
}
func TestFormFieldExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := FormField(FormFieldConfig{
		Label: "Name", For: "f",
		Input: func(c headless.FieldControl) render.HTML {
			return Control(ControlConfig{Field: c, Type: "text", Name: "f"})
		},
		ExtraAttrs: map[string]string{"data-test": "hook"},
	})
	root := string(h)[:strings.Index(string(h), ">")+1]
	mustContainS(t, root, `data-test="hook"`)
}

func TestFormSectionExtraAttrsOnEveryRootShape(t *testing.T) {
	t.Parallel()
	extra := map[string]string{"data-test": "hook"}
	for _, h := range map[string]render.HTML{
		"div":      FormSection(FormSectionConfig{ExtraAttrs: extra}, render.Text("f")),
		"fieldset": FormSection(FormSectionConfig{Heading: "h", ExtraAttrs: extra}, render.Text("f")),
	} {
		root := string(h)[:strings.Index(string(h), ">")+1]
		mustContainS(t, root, `data-test="hook"`)
	}
}

func TestFormSectionLegendCarriesTheSheetHeadingClass(t *testing.T) {
	t.Parallel()
	h := FormSection(FormSectionConfig{Heading: "Access"}, render.Text("f"))
	mustContain(t, h, `<legend class="fui-form-section__heading" data-cui-internal="">`)
	css := sheetCSS(&formSectionStyle)
	mustContainS(t, css, ".fui-form-section__heading {", "display: flow-root;", "float: inline-start;", "clear: both;")
}

func TestStatusBadgeExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := StatusBadge(StatusBadgeConfig{Label: "ok", ExtraAttrs: map[string]string{"data-test": "hook"}})
	wantRootHook(t, string(h), "StatusBadge root")
}

func TestEmptyStateExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := EmptyState(EmptyStateConfig{Title: "No items", ExtraAttrs: map[string]string{"data-test": "hook"}})
	wantRootHook(t, string(h), "EmptyState root")
}

func TestStatCardExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := StatCard(StatCardConfig{Label: "l", Value: "1", ExtraAttrs: map[string]string{"data-test": "hook"}})
	wantRootHook(t, string(h), "StatCard root")
}
func TestCalloutExtraAttrsOnEveryRootShape(t *testing.T) {
	t.Parallel()
	extra := map[string]string{"data-test": "hook"}
	for _, h := range map[string]render.HTML{
		"titled":   Callout(CalloutConfig{Title: "t", ExtraAttrs: extra}, render.Text("b")),
		"alert":    Callout(CalloutConfig{Variant: StatusDanger, ExtraAttrs: extra}, render.Text("b")),
		"untitled": Callout(CalloutConfig{ExtraAttrs: extra}, render.Text("b")),
	} {
		root := string(h)[:strings.Index(string(h), ">")+1]
		mustContainS(t, root, `data-test="hook"`)
	}
}

func TestCodeBlockExtraAttrsCannotOverrideOwned(t *testing.T) {
	t.Parallel()
	h := CodeBlock(CodeBlockConfig{Code: "x", Language: "go", ExtraAttrs: map[string]string{"tabindex": "9", "ARIA-LABEL": "evil", "data-cui-comp": "spoof"}})
	root := string(h)[:strings.Index(string(h), ">")+1]
	mustNotContainS(t, root, `tabindex="9"`, `evil`, `spoof`)
	mustContain(t, h, `tabindex="0"`, `aria-label="go source"`)
}

func TestSkipLinkExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := SkipLink(SkipLinkConfig{ExtraAttrs: map[string]string{"data-test": "hook"}})
	root := string(h)[:strings.Index(string(h), ">")+1]
	mustContainS(t, root, `data-test="hook"`)
}

func TestSkipLinkTrimsHashAndFocusVisibleCSS(t *testing.T) {
	t.Parallel()
	h := string(SkipLink(SkipLinkConfig{Target: "#article body"}))
	mustContainS(t, h, `href="#article%20body"`)
	css := sheetCSS(&skipLinkStyle)
	mustContainS(t, css, "box-shadow: var(--shadow-md", ":focus-visible", "outline: var(--stroke-focus")
}

func TestButtonExtraAttrsCannotOverrideOwned(t *testing.T) {
	t.Parallel()
	h := Button(ButtonConfig{Label: "Save", ExtraAttrs: map[string]string{"data-test": "hook", "type": "evil", "Class": "evil", "aria-label": "evil"}})
	root := string(h)[:strings.Index(string(h), ">")+1]
	mustContainS(t, root, `data-test="hook"`, `type="button"`)
	mustNotContainS(t, root, "evil")
	mustContain(t, h, "Save")
}

func TestButtonDisabled(t *testing.T) {
	t.Parallel()
	h := string(Button(ButtonConfig{Label: "Save", Disabled: true}))
	mustContainS(t, h, "disabled")
	plain := string(Button(ButtonConfig{Label: "Save"}))
	mustNotContainS(t, plain, "disabled")
	for _, k := range []string{"disabled", "DISABLED"} {
		func() {
			defer func() {
				r := recover()
				if r == nil {
					t.Errorf("ExtraAttrs carrying %q must panic", k)
				} else if msg, ok := r.(string); !ok || !strings.Contains(msg, "Disabled") {
					t.Errorf("the panic for %q must point at the field: %v", k, r)
				}
			}()
			Button(ButtonConfig{Label: "Save", ExtraAttrs: html.Attrs{k: ""}})
		}()
	}
}

func TestButtonRoutesWiringThroughTheActionSeam(t *testing.T) {
	t.Parallel()
	h := string(Button(ButtonConfig{Label: "Edit", ExtraAttrs: html.Attrs{
		"data-cui-open": "user-edit", "data-cui-deeplink": "user_id=42", "data-cui-prefetch": "menu",
		"data-cui-signal-inc": "count:1", "data-hui-pane-open-control": "secondary", "data-cui-confirm": "Sure?", "data-site-ping": "1",
		"aria-pressed": "false", "data-cui-rpc": "/__site/x", "data-cui-rpc-method": "POST", "data-cui-rpc-signal": "xsig",
		"data-cui-push-state": "/after",
		"data-cui-toast":      `{"variant":"info","title":"Hi"}`,
		"data-hui-pane-close": "", "data-cui-rpc-close": "true",
		"data-cui-rpc-body":     `{"a":1}`,
		"data-cui-rpc-navigate": "/next",
	}}))
	mustContainS(t, h, `data-cui-open="user-edit"`, `data-cui-deeplink="user_id=42"`, `data-cui-prefetch="menu"`, `data-cui-signal-inc="count:1"`, `data-hui-pane-open-control="secondary"`, `data-cui-confirm="Sure?"`, `data-site-ping="1"`, `aria-pressed="false"`, `data-cui-rpc="/__site/x"`, `data-cui-rpc-method="POST"`, `data-cui-rpc-signal="xsig"`, `data-cui-push-state="/after"`, `data-cui-toast="{&quot;variant&quot;`, `data-hui-pane-close=""`, `data-cui-rpc-close="true"`, `data-cui-rpc-body="{&quot;a&quot;`, `data-cui-rpc-navigate="/next"`)
}

func TestButtonPanicsOnAWiringKeyOutsideTheVocabulary(t *testing.T) {
	t.Parallel()
	for _, k := range []string{"data-cui-comp", "data-cui-optimistic-endpoint", "data-cui-toggle-group", "data-cui-anything-else"} {
		func() {
			defer func() {
				r := recover()
				if r == nil {
					t.Errorf("%q outside the vocabulary must panic, not render dead", k)
				} else if msg, ok := r.(string); !ok || !strings.Contains(msg, k) {
					t.Errorf("the panic must name the key %q: %v", k, r)
				}
			}()
			Button(ButtonConfig{Label: "x", ExtraAttrs: html.Attrs{k: "y"}})
		}()
	}
}

func TestLinkButtonWiringVocabulary(t *testing.T) {
	t.Parallel()
	h := string(LinkButton(LinkButtonConfig{Label: "Docs", Href: "/docs", ExtraAttrs: html.Attrs{
		"data-cui-push-state": "/docs", "data-cui-prefetch": "menu",
		"data-cui-open": "help", "data-cui-ctx": "release",
		"data-cui-popover-anchor": "bottom", "data-cui-deeplink": "topic=ssh",
		"data-cui-rpc": "/x", "data-cui-signal-inc": "count", "data-cui-toast": `{"a":1}`,
	}}))
	mustContainS(t, h, `data-cui-push-state="/docs"`, `data-cui-prefetch="menu"`, `data-cui-open="help"`, `data-cui-ctx="release"`, `data-cui-popover-anchor="bottom"`, `data-cui-deeplink="topic=ssh"`)
	mustNotContainS(t, h, "data-cui-rpc", "data-cui-signal-inc", "data-cui-toast")
}

func TestButtonAriaLabelOverridesVisibleLabel(t *testing.T) {
	t.Parallel()
	h := string(Button(ButtonConfig{Label: "Revoke", AriaLabel: "Revoke admin from Alice", ExtraAttrs: map[string]string{"aria-label": "ignored"}}))
	root := h[:strings.Index(h, ">")+1]
	mustContainS(t, root, `aria-label="Revoke admin from Alice"`)
	mustNotContainS(t, root, "ignored")
	mustContainS(t, h, `>Revoke</button>`)
}

func TestButtonExtraAttrsCarriesWiring(t *testing.T) {
	t.Parallel()
	h := Button(ButtonConfig{Label: "Delete", ExtraAttrs: map[string]string{"data-cui-rpc": "/api/items/42", "data-cui-rpc-method": "DELETE", "data-cui-confirm": "Delete this item?"}})
	root := string(h)[:strings.Index(string(h), ">")+1]
	mustContainS(t, root, `data-cui-rpc="/api/items/42"`, `data-cui-rpc-method="DELETE"`, `data-cui-confirm="Delete this item?"`)
}

func TestLinkButtonExtraAttrsCannotOverrideOwned(t *testing.T) {
	t.Parallel()
	h := LinkButton(LinkButtonConfig{Label: "Go", Href: "/real", ExtraAttrs: map[string]string{"data-test": "hook", "href": "javascript:alert(1)", "Class": "evil"}})
	root := string(h)[:strings.Index(string(h), ">")+1]
	mustContainS(t, root, `data-test="hook"`, `href="/real"`)
	mustNotContainS(t, root, "evil", "javascript:")
}

func TestLinkButtonExternalDropsCaseVariantTargetRel(t *testing.T) {
	t.Parallel()
	h := LinkButton(LinkButtonConfig{Label: "Docs", Href: "https://example.com", External: true, ExtraAttrs: map[string]string{"TARGET": "evil", "REL": "evil"}})
	root := string(h)[:strings.Index(string(h), ">")+1]
	mustNotContainS(t, root, "evil")
	mustContainS(t, root, `target="_blank"`, `rel="noopener noreferrer"`)
}

func TestLinkButtonExternalOwnsTargetAndRel(t *testing.T) {
	t.Parallel()
	h := LinkButton(LinkButtonConfig{Label: "Docs", Href: "https://example.com", External: true, ExtraAttrs: map[string]string{"target": "evil", "rel": "evil"}})
	root := string(h)[:strings.Index(string(h), ">")+1]
	mustContainS(t, root, `target="_blank"`, `rel="noopener noreferrer"`)
	mustNotContainS(t, root, "evil")
}

func TestButtonExtraAttrsRefuseTwoSpellings(t *testing.T) {
	t.Parallel()
	for _, attrs := range []html.Attrs{{"data-cui-open": "a", "DATA-CUI-OPEN": "b"}, {"data-test": "a", "Data-Test": "b"}} {
		func() {
			defer func() {
				mustTrue(t, recover() != nil, "ExtraAttrs %v rendered instead of panicking on two spellings", attrs)
			}()
			Button(ButtonConfig{Label: "x", ExtraAttrs: attrs})
		}()
	}
}

func TestFormSectionIDRootsTheDescriptionID(t *testing.T) {
	t.Parallel()
	a := string(FormSection(FormSectionConfig{Heading: "Access", Description: "Who may sign in."}))
	b := string(FormSection(FormSectionConfig{Heading: "Access", Description: "Who may sign in.", ID: "access-2"}))
	mustContainS(t, a, `id="fieldset-access-desc"`, `aria-describedby="fieldset-access-desc"`)
	if !strings.Contains(b, `id="access-2-desc"`) || !strings.Contains(b, `aria-describedby="access-2-desc"`) || strings.Contains(b, "fieldset-access-desc") {
		t.Errorf("an explicit ID did not root the description id:\n%s", b)
	}
}

func TestEmptyStateAppliesClassOnTheRoot(t *testing.T) {
	t.Parallel()
	mustContain(t, EmptyState(EmptyStateConfig{Title: "No apps", Class: "hero"}), `class="fui-empty-state hero"`)
}

func TestSectionBandStepsHeadingUp(t *testing.T) {
	t.Parallel()
	h := string(Section(SectionConfig{Heading: "Setup", Band: true}))
	mustClass(t, h, "fui-section--band")
	mustNotClass(t, string(Section(SectionConfig{Heading: "Setup"})), "fui-section--band")
	css := sheetCSS(&sectionStyle)
	mustContainS(t, css, `.fui-section--band > .fui-section__head > .fui-section__heading,`)
}

func TestFullscreenStructureAndOptions(t *testing.T) {
	t.Parallel()
	h := string(Fullscreen(FullscreenConfig{
		ID: "fs-demo", Title: "Workbench studio", TriggerLabel: "Launch fullscreen", CloseLabel: "Close preview", Padded: true,
		Class:      "extra-cls",
		ExtraAttrs: html.Attrs{"data-test": "ok", "id": "spoof", "class": "spoof"},
	}, render.Text("Live app shell")))

	mustContainS(t, h, `data-cui-comp="ui-fullscreen"`, `class="fui-fullscreen fui-fullscreen--padded extra-cls"`, `id="fs-demo"`, `data-test="ok"`, `data-hui-fullscreen=""`, `data-hui-fullscreen-trigger=""`, `Launch fullscreen`, `data-hui-fullscreen-slot=""`, `data-hui-fullscreen-content=""`, `Live app shell`, `<dialog`, `data-hui-fullscreen-dialog=""`, `aria-label="Workbench studio"`, `data-hui-fullscreen-close=""`, `Close preview`, `data-hui-fullscreen-body=""`, `<svg`)
	mustNotContainS(t, h, "spoof")
	css := sheetCSS(&fullscreenStyle)
	mustContainS(t, css, `.fui-fullscreen__dialog[open]`, `100dvw`, `100dvh`, `.fui-box--bounded) > [data-cui-comp="ui-workbench"]`, `@media (pointer: coarse)`)
}

func TestFullscreenTriggerOnlyHidesInlineSlot(t *testing.T) {
	t.Parallel()
	h := string(Fullscreen(FullscreenConfig{Title: "Launch shell", TriggerOnly: true}, render.Text("Inside dialog")))
	mustContainS(t, h, `fui-fullscreen--trigger-only`, `data-hui-fullscreen-slot=""`, `hidden=""`)
}

func TestGalleryRequiresItems(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { Gallery(GalleryConfig{}) })
}

func TestGalleryItemRequiresAlt(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { Gallery(GalleryConfig{Items: []GalleryItem{{Src: "/a.jpg"}}}) })
}

func TestGalleryRendersUlOfLis(t *testing.T) {
	t.Parallel()
	h := string(Gallery(GalleryConfig{Items: []GalleryItem{{Src: "/a.jpg", Alt: "A"}, {Src: "/b.jpg", Alt: "B"}, {Src: "/c.jpg", Alt: "C"}}}))
	mustContainS(t, h, "<ul ")
	mustCount(t, h, "<li ", 3)
}

func TestGalleryDefaultAnchorIsExternal(t *testing.T) {
	t.Parallel()
	mustContain(t, Gallery(GalleryConfig{Items: []GalleryItem{{Src: "/full.jpg", Alt: "F"}}}), `href="/full.jpg"`, `target="_blank"`, `rel="noopener"`)
}

func TestGalleryLightboxModeEmitsTriggerAttrs(t *testing.T) {
	t.Parallel()
	h := string(Gallery(GalleryConfig{ID: "photos", Lightbox: "photo-viewer", Items: []GalleryItem{{Src: "/a.jpg", Alt: "A", Caption: "First"}}}))
	mustContainS(t, h, `data-cui-open="photo-viewer"`, "data-cui-deeplink=", "caption=First", `data-fui-lightbox-group="photos"`)
}

func TestGalleryHrefFnOverridesDefault(t *testing.T) {
	t.Parallel()
	h := string(Gallery(GalleryConfig{
		Items:  []GalleryItem{{Src: "/a.jpg", Alt: "A"}},
		HrefFn: func(i int, it GalleryItem) string { return "/detail/" + it.Alt },
	}))
	mustContainS(t, h, `href="/detail/A"`)
}

func TestGalleryStripVariantClass(t *testing.T) {
	t.Parallel()
	mustClass(t, string(Gallery(GalleryConfig{Variant: GalleryStrip, Items: []GalleryItem{{Src: "/a.jpg", Alt: "A"}}})), "fui-gallery--strip")
}

func TestGalleryMasonryVariantClass(t *testing.T) {
	t.Parallel()
	mustClass(t, string(Gallery(GalleryConfig{Variant: GalleryMasonry, Items: []GalleryItem{{Src: "/a.jpg", Alt: "A"}}})), "fui-gallery--masonry")
}

func TestGalleryColumnsClassClampedTo12(t *testing.T) {
	t.Parallel()
	mustClass(t, string(Gallery(GalleryConfig{Columns: 24, Items: []GalleryItem{{Src: "/a.jpg", Alt: "A"}}})), "fui-gallery--cols-12")
}

func TestGalleryCaptionOverlayClass(t *testing.T) {
	t.Parallel()
	mustClass(t, string(Gallery(GalleryConfig{CaptionMode: GalleryCaptionOverlay, Items: []GalleryItem{{Src: "/a.jpg", Alt: "A", Caption: "C"}}})), "fui-gallery--cap-overlay")
}

func TestGalleryCaptionOffSkipsFigcaption(t *testing.T) {
	t.Parallel()
	mustNotContain(t, Gallery(GalleryConfig{CaptionMode: GalleryCaptionOff, Items: []GalleryItem{{Src: "/a.jpg", Alt: "A", Caption: "C"}}}), "<figcaption")
}

func TestGalleryRejectsUnknownVariant(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() {
		Gallery(GalleryConfig{Variant: GalleryVariant("bogus"), Items: []GalleryItem{{Src: "/a.jpg", Alt: "A"}}})
	})
}

func TestGalleryColumnsAreResponsiveMaximum(t *testing.T) {
	t.Parallel()
	css := sheetCSS(&galleryStyle)
	mustNotContainS(t, css, "repeat(var(--_gallery-cols), 1fr)")
	mustContainS(t, css, "--ui-gallery-min", "repeat(auto-fill", "var(--_gallery-cols) - 1) * var(--_gallery-gap)", "column-width: var(--_gallery-min)")
}

func TestGalleryExtraAttrsCannotOverrideOwned(t *testing.T) {
	t.Parallel()
	h := Gallery(GalleryConfig{
		Label:      "Trips",
		Items:      []GalleryItem{{Src: "/a.jpg", Alt: "A trip"}},
		ExtraAttrs: map[string]string{"data-test": "hook", "aria-label": "evil", "Class": "evil"},
	})
	root := string(h)[:strings.Index(string(h), ">")+1]
	mustContainS(t, root, `data-test="hook"`, `aria-label="Trips"`)
	mustNotContainS(t, root, "evil")
}

func spanOf(class, text string) string {
	return `<span class="` + class + `">` + text + `</span>`
}

func highlightJoined(code, lang string) string {
	lines := HighlightLines(code, lang)
	parts := make([]string, len(lines))
	for i, l := range lines {
		parts[i] = string(l)
	}
	return strings.Join(parts, "\n")
}

func TestHighlightGoClassifiesTokens(t *testing.T) {
	t.Parallel()
	src := "package main\n\ntype Pong struct {\n\tStatus string `json:\"status\"`\n}\n\n" +
		"func h(req *http.Request, fs []schema.Field) error {\n" +
		"\t// a comment with \"quotes\"\n" +
		"\tp := Pong{Status: \"ok\"}\n" +
		"\treturn render.Text(p.Status, 42)\n}\n"
	h := highlightJoined(src, "go")
	for _, want := range []string{
		spanOf("tk-kw", "package"),
		spanOf("tk-kw", "type"),
		spanOf("tk-type", "Pong"),    // after `type` and as a composite literal
		spanOf("tk-type", "string"),  // predeclared
		spanOf("tk-type", "Request"), // *pkg.Type
		spanOf("tk-type", "Field"),   // []pkg.Type
		spanOf("tk-type", "error"),
		spanOf("tk-fn", "Text"), // call site
		spanOf("tk-com", "// a comment with &quot;quotes&quot;"),
		spanOf("tk-str", "&quot;ok&quot;"),
		spanOf("tk-num", "42"),
		spanOf("tk-str", "`json:&quot;status&quot;`"),
	} {
		mustContainS(t, h, want)
	}
	mustNotContainS(t, h, spanOf("tk-type", "Status"))
}

func TestHighlightJSONAndYAMLKeys(t *testing.T) {
	t.Parallel()
	j := highlightJoined(`{"name": "gofastr", "ok": true, "n": 3}`, "json")
	mustContainS(t, j, spanOf("tk-fn", "&quot;name&quot;"), spanOf("tk-str", "&quot;gofastr&quot;"), spanOf("tk-kw", "true"), spanOf("tk-num", "3"))

	y := highlightJoined("app:\n  name: Meridian # the flagship\n  max-age: 30\n  tags:\n    - name: x\n  note: don't break\n", "yaml")
	mustContainS(t, y, spanOf("tk-fn", "app"), spanOf("tk-fn", "name"), spanOf("tk-fn", "max-age"), spanOf("tk-com", "# the flagship"), spanOf("tk-num", "30"))
	mustNotContainS(t, y, spanOf("tk-fn", "Meridian"), `tk-str`)
}

func TestHighlightShellSQLAndJS(t *testing.T) {
	t.Parallel()
	sh := highlightJoined("$ go install ./cmd/gofastr # build\nmake test | tee out.log\n", "bash")
	mustContainS(t, sh, spanOf("tk-fn", "go"), spanOf("tk-fn", "make"), spanOf("tk-fn", "tee"), spanOf("tk-com", "# build"))
	mustNotContainS(t, sh, spanOf("tk-fn", "install"))

	sql := highlightJoined("SELECT id FROM posts WHERE title = 'a--b' -- trailing\n", "sql")
	mustContainS(t, sql, spanOf("tk-kw", "SELECT"), spanOf("tk-kw", "WHERE"), spanOf("tk-str", "&#39;a--b&#39;"), spanOf("tk-com", "-- trailing"))

	js := highlightJoined("const res = await fetch(url, { method: 'POST' });\nconst x = ok ? a : b;\n", "ts")
	for _, want := range []string{
		spanOf("tk-kw", "const"),
		spanOf("tk-kw", "await"),
		spanOf("tk-fn", "fetch"),
		spanOf("tk-fn", "method"), // object key
		spanOf("tk-str", "&#39;POST&#39;"),
	} {
		mustContainS(t, js, want)
	}
	mustNotContainS(t, js, spanOf("tk-fn", "a"))
}

func TestHighlightPlainAndEscaping(t *testing.T) {
	t.Parallel()
	got := HighlightLines("<b>&\n", "text")
	if len(got) != 1 || string(got[0]) != "&lt;b&gt;&amp;" {
		t.Fatalf("plain text should be escaped and untokenized, got %q", got)
	}
	lines := HighlightLines("/* one\ntwo */", "go")
	fatalIf(t, len(lines) != 2 || !strings.Contains(string(lines[1]), spanOf("tk-com", "two */")), "block comment did not keep its class across lines: %q", lines)
}

func TestIcon_BuiltInsRegistered(t *testing.T) {
	t.Parallel()
	for _, name := range []string{
		"check", "close", "menu", "search", "chevron-up", "chevron-down",
		"chevron-left", "chevron-right",
		"info", "warning", "danger", "success",
		"home", "user", "users", "file", "receipt", "card", "box", "layers",
		"activity", "shield", "key", "lock", "sliders", "chart", "calendar",
		"clock", "plus", "list", "grid", "database", "inbox", "folder", "tag",
		"mail", "bell", "globe", "repeat", "cpu", "star",
	} {
		mustTrue(t, IconRegistered(name), "expected built-in icon %q to be registered", name)
	}
}

func TestIcon_RendersInlineSVG(t *testing.T) {
	t.Parallel()
	got := string(Icon("check", IconConfig{}))
	mustContainS(t, got, "<svg")
	if !strings.Contains(got, `stroke="currentColor"`) && !strings.Contains(got, `fill="currentColor"`) {
		t.Errorf("expected currentColor on stroke or fill, got: %s", got)
	}
	mustContainS(t, got, `viewBox=`)
}

func TestIcon_DefaultIsAriaHidden(t *testing.T) {
	t.Parallel()
	mustContain(t, Icon("check", IconConfig{}), `aria-hidden="true"`)
}

func TestIcon_AriaLabelSetsRoleImg(t *testing.T) {
	t.Parallel()
	got := string(Icon("check", IconConfig{AriaLabel: "Saved"}))
	mustContainS(t, got, `role="img"`, `aria-label="Saved"`)
	mustNotContainS(t, got, `aria-hidden="true"`)
}

func TestIcon_SizeOverridesDefault(t *testing.T) {
	t.Parallel()
	mustContain(t, Icon("check", IconConfig{Size: "1.25rem"}), `width="1.25rem"`, `height="1.25rem"`)
}

func TestIcon_CustomClass(t *testing.T) {
	t.Parallel()
	got := string(Icon("check", IconConfig{Class: "my-icon"}))
	failIf(t, !classTokenPresent(got, "fui-icon") || !classTokenPresent(got, "my-icon"), "expected base + custom class, got: %s", got)
}

func TestIcon_UnknownNameRendersEmpty(t *testing.T) {
	t.Parallel()
	got := string(Icon("does-not-exist", IconConfig{}))
	mustTrue(t, got == "", "expected empty render for unknown icon, got: %s", got)
}

func TestRegisterIcon_AddsCustomIcon(t *testing.T) {
	t.Parallel()
	RegisterIcon("test-square", `<rect x="2" y="2" width="20" height="20" stroke="currentColor" stroke-width="2"/>`)
	fatalIf(t, !IconRegistered("test-square"), "expected test-square to be registered")
	mustContain(t, Icon("test-square", IconConfig{}), "<rect")
}

func TestIconExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := Icon("check", IconConfig{ExtraAttrs: map[string]string{"data-test": "hook"}})
	root := string(h)[:strings.Index(string(h), ">")+1]
	mustContainS(t, root, `data-test="hook"`)
}

func TestIconBuiltinOverrideKeepsAliasIndependent(t *testing.T) {
	before := string(Icon(icons.Check, IconConfig{}))
	alias := string(Icon("success", IconConfig{}))
	fatalIf(t, before == "" || alias != before, "check and success must initially share a built-in drawing")
	iconRegistryMu.RLock()
	previous, existed := iconRegistry[icons.Check]
	iconRegistryMu.RUnlock()
	t.Cleanup(func() {
		iconRegistryMu.Lock()
		defer iconRegistryMu.Unlock()
		if existed {
			iconRegistry[icons.Check] = previous
		} else {
			delete(iconRegistry, icons.Check)
		}
	})
	RegisterIcon(icons.Check, `<path d="M2 2h3"/>`)
	if got := string(Icon(icons.Check, IconConfig{})); !strings.Contains(got, `d="M2 2h3"`) || got == before {
		t.Fatal("application registration did not override the built-in")
	}
	if got := string(Icon("success", IconConfig{})); got != alias {
		t.Fatal("overriding check changed the independent success name")
	}
}

func TestPlaceholderStoredIsPainted(t *testing.T) {
	t.Parallel()
	for _, c := range []string{
		"data:image/png;base64,AAAA", "DATA:image/webp,AAAA", "data:image/svg+xml;base64,AAAA",
		"data:text/html,<b>", " data:image/png,AAAA", "data:image/png,%0d%0aX", `data:image/png,a\b`,
		"https://evil.example/px.gif", "/uploads/px.gif", "data:image/png", "",
	} {
		stored := (&file.ImageDerivatives{Placeholder: c}).Validate() == nil && c != ""
		painted := placeholderImage(c) != ""
		failIf(t, stored != painted || painted != urlsafe.InlineRaster(c), "placeholder %q: stored %v, painted %v, InlineRaster %v", c, stored, painted, urlsafe.InlineRaster(c))
	}
}

const testPlaceholder = "data:image/jpeg;base64,/9j/4AAQSkZJRg=="

func TestOptimizedImagePlaceholderPaints(t *testing.T) {
	t.Parallel()
	out := string(OptimizedImage(OptimizedImageConfig{Src: "/hero.jpg", Alt: "Hero", Width: 800, Height: 600, Placeholder: testPlaceholder}))
	assertPlaceholderPainted(t, out)
}

func TestPipelineImagePlaceholderPaints(t *testing.T) {
	t.Parallel()
	out := string(PipelineImage(PipelineImageConfig{
		Fallback: "/hero.jpg", Alt: "Hero", Width: 800, Height: 600,
		Sources:     []PipelineSource{{URL: "/hero.webp", Width: 800, Type: "image/webp"}},
		Placeholder: testPlaceholder,
	}))
	assertPlaceholderPainted(t, out)
	mustTrue(t, classTokenIndex(out, "fui-image__lqip") <= strings.Index(out, "<picture"), "placeholder must be emitted before <picture>")
}

func assertPlaceholderPainted(t *testing.T, out string) {
	t.Helper()
	mustContainS(t, out, `class="fui-image__lqip"`, testPlaceholder)
	mustClass(t, out, "fui-image--placeheld")
	mustContainS(t, out, `aria-hidden="true"`, `role="presentation"`)
	mustNotContainS(t, out, "data-placeholder", "data-blurhash")
}

func TestPlaceholderIsNotLazyOrAsync(t *testing.T) {
	t.Parallel()
	out := string(OptimizedImage(OptimizedImageConfig{Src: "/hero.jpg", Alt: "Hero", Width: 800, Height: 600, Placeholder: testPlaceholder}))
	start := classTokenIndex(out, "fui-image__lqip")
	fatalIf(t, start < 0, "no placeholder element rendered: %s", out)
	lqip := out[start:]
	lqip = lqip[:strings.IndexByte(lqip, '>')]
	mustNotContainS(t, lqip, `loading="lazy"`, `decoding="async"`)
	mustContainS(t, lqip, `decoding="sync"`)
}

func TestBadPlaceholderDegradesSilently(t *testing.T) {
	cases := []struct{ name, placeholder string }{
		{"raw blurhash", "LEHV6nWB2yk8pyo0adR*.7kCMdnj"},
		{"html data url", "data:text/html;base64,PHNjcmlwdD4="},
		{"svg data url", "data:image/svg+xml,<svg onload=alert(1)>"},
		{"javascript url", "javascript:alert(1)"},
		{"remote url", "https://evil.example.com/track.gif"},
		{"garbage", "not a url at all"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out string
			func() {
				defer func() {
					if r := recover(); r != nil {
						t.Fatalf("a bad placeholder must not panic, got %v", r)
					}
				}()
				out = string(OptimizedImage(OptimizedImageConfig{Src: "/hero.jpg", Alt: "Hero", Width: 8, Height: 6, Placeholder: tc.placeholder}))
			}()
			mustNotClass(t, out, "fui-image__lqip", "fui-image--placeheld")
			mustNotContainS(t, out, tc.placeholder)
			mustContainS(t, out, `src="/hero.jpg"`)
		})
	}
}

func TestNoPlaceholderMeansNoExtraElement(t *testing.T) {
	t.Parallel()
	out := string(OptimizedImage(OptimizedImageConfig{Src: "/hero.jpg", Alt: "Hero", Width: 8, Height: 6}))
	failIf(t, classTokenPresent(out, "fui-image__lqip") || classTokenPresent(out, "placeheld"), "unexpected placeholder markup: %s", out)
}

func TestPipelineImageSanitizesFallback(t *testing.T) {
	t.Parallel()
	out := string(PipelineImage(PipelineImageConfig{Fallback: "javascript:alert(1)", Alt: "x", Width: 8, Height: 6}))
	mustNotContainS(t, out, "javascript:")
	mustContainS(t, out, "/__gofastr/blank.png")
}

func TestPipelineImageSanitizesSources(t *testing.T) {
	t.Parallel()
	out := string(PipelineImage(PipelineImageConfig{
		Fallback: "/ok.jpg", Alt: "x", Width: 8, Height: 6,
		Sources: []PipelineSource{{URL: "javascript:alert(1)", Width: 320, Type: "image/webp"}, {URL: "/good.webp", Width: 640, Type: "image/webp"}},
	}))
	mustNotContainS(t, out, "javascript:")
	mustContainS(t, out, "/good.webp")
}

func TestOptimizedImageEscapesSrcsetCommas(t *testing.T) {
	t.Parallel()
	out := string(OptimizedImage(OptimizedImageConfig{Src: "/a.jpg", Alt: "x", Width: 8, Height: 6, Sources: []ImageSource{{URL: "/img/a,b.jpg", Width: 320}}}))
	mustNotContainS(t, out, "a,b.jpg")
	mustContainS(t, out, "a%2Cb.jpg")
}

func TestImageSrcAcceptsRasterDataURL(t *testing.T) {
	t.Parallel()
	t.Run("OptimizedImage", func(t *testing.T) {
		out := string(OptimizedImage(OptimizedImageConfig{Src: testPlaceholder, Alt: "Generated", Width: 20, Height: 20}))
		mustNotContainS(t, out, "/__gofastr/blank.png")
		mustContainS(t, out, testPlaceholder)
	})
	t.Run("PipelineImage", func(t *testing.T) {
		out := string(PipelineImage(PipelineImageConfig{Fallback: testPlaceholder, Alt: "Generated", Width: 20, Height: 20}))
		mustNotContainS(t, out, "/__gofastr/blank.png")
	})
	t.Run("srcset", func(t *testing.T) {
		out := string(OptimizedImage(OptimizedImageConfig{Src: "/a.jpg", Alt: "x", Width: 20, Height: 20, Sources: []ImageSource{{URL: testPlaceholder, Width: 20}}}))
		mustContainS(t, out, "srcset", "data:image/jpeg")
	})
}

func TestImageSrcRejectsNonRasterDataURL(t *testing.T) {
	t.Parallel()
	out := string(OptimizedImage(OptimizedImageConfig{Src: "data:text/html,<script>alert(1)</script>", Alt: "x", Width: 8, Height: 6}))
	mustNotContainS(t, out, "text/html")
	mustContainS(t, out, "/__gofastr/blank.png")
}

func TestGalleryThumbAcceptsRasterDataURL(t *testing.T) {
	t.Parallel()
	out := string(Gallery(GalleryConfig{Items: []GalleryItem{{Src: "/full.jpg", Thumb: testPlaceholder, Alt: "Generated"}}}))
	mustNotContainS(t, out, "/__gofastr/blank.png")
	mustContainS(t, out, testPlaceholder)
}

func TestGalleryThumbRejectsUnsafeScheme(t *testing.T) {
	t.Parallel()
	out := string(Gallery(GalleryConfig{Items: []GalleryItem{{Src: "/full.jpg", Thumb: "javascript:alert(1)", Alt: "x"}}}))
	mustNotContainS(t, out, "javascript:")
	mustContainS(t, out, "/__gofastr/blank.png")
}

func TestAvatarAcceptsRasterDataURL(t *testing.T) {
	t.Parallel()
	mustContain(t, Avatar(AvatarConfig{Name: "Ada Lovelace", Src: testPlaceholder}), testPlaceholder)
}

func TestOptimizedImageRequiresSrc(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { OptimizedImage(OptimizedImageConfig{Alt: "x", Width: 1, Height: 1}) })
}

func TestOptimizedImageRequiresAlt(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { OptimizedImage(OptimizedImageConfig{Src: "/x.png", Width: 1, Height: 1}) })
}

func TestOptimizedImageRequiresWidthAndHeight(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { OptimizedImage(OptimizedImageConfig{Src: "/x.png", Alt: "x"}) })
}

func TestOptimizedImageEmitsLazyLoadingByDefault(t *testing.T) {
	t.Parallel()
	h := OptimizedImage(OptimizedImageConfig{Src: "/x.png", Alt: "x", Width: 100, Height: 50})
	mustContain(t, h, `loading="lazy"`, `decoding="async"`, `width="100"`, `height="50"`)
}

func TestOptimizedImageEagerLoading(t *testing.T) {
	t.Parallel()
	h := OptimizedImage(OptimizedImageConfig{Src: "/x.png", Alt: "x", Width: 1, Height: 1, Eager: true})
	mustContain(t, h, `loading="eager"`)
}

func TestOptimizedImageHighPriority(t *testing.T) {
	t.Parallel()
	h := OptimizedImage(OptimizedImageConfig{Src: "/x.png", Alt: "x", Width: 1, Height: 1, HighPriority: true})
	mustContain(t, h, `fetchpriority="high"`)
}

func TestOptimizedImagePictureWithSrcset(t *testing.T) {
	t.Parallel()
	h := OptimizedImage(OptimizedImageConfig{
		Src: "/x@1x.png", Alt: "x", Width: 200, Height: 100,
		Sources: []ImageSource{{URL: "/x@1x.png", Width: 200}, {URL: "/x@2x.png", Width: 400}},
	})
	mustContain(t, h, "<picture", `srcset="/x@1x.png 200w, /x@2x.png 400w"`, `sizes="100vw"`)
}

func TestOptimizedImageCustomSizes(t *testing.T) {
	t.Parallel()
	h := OptimizedImage(OptimizedImageConfig{
		Src: "/a.png", Alt: "x", Width: 1, Height: 1,
		Sources: []ImageSource{{URL: "/a.png", Width: 200}},
		Sizes:   "(min-width: 768px) 50vw, 100vw",
	})
	mustContain(t, h, `sizes="(min-width: 768px) 50vw, 100vw"`)
}

func TestOptimizedImageAspectAndFitClasses(t *testing.T) {
	t.Parallel()
	h := OptimizedImage(OptimizedImageConfig{Src: "/a.png", Alt: "x", Width: 1, Height: 1, Aspect: ImageAspect16x9, Fit: ImageFitContain, Rounded: true})
	mustContain(t, h, "fui-image--aspect-16-9", "fui-image--fit-contain", "fui-image--rounded")
}

func TestOptimizedImageDecorativeAllowsEmptyAlt(t *testing.T) {
	t.Parallel()
	h := OptimizedImage(OptimizedImageConfig{Src: "/a.png", Alt: "", Width: 1, Height: 1, Class: "fui-image--decorative"})
	mustContain(t, h, `alt=""`)
}

func TestOptimizedImageExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	extra := map[string]string{"data-test": "hook"}
	for _, h := range map[string]render.HTML{
		"single":  OptimizedImage(OptimizedImageConfig{Src: "/a.png", Alt: "a", Width: 1, Height: 1, ExtraAttrs: extra}),
		"picture": OptimizedImage(OptimizedImageConfig{Src: "/a.png", Alt: "a", Width: 1, Height: 1, Sources: []ImageSource{{URL: "/a-2x.png", Width: 2}}, ExtraAttrs: extra}),
	} {
		root := string(h)[:strings.Index(string(h), ">")+1]
		mustContainS(t, root, `data-test="hook"`)
	}
}

func TestImageHighPriorityLoadsEagerly(t *testing.T) {
	t.Parallel()
	for name, h := range map[string]render.HTML{
		"optimized": OptimizedImage(OptimizedImageConfig{Src: "/x.png", Alt: "x", Width: 1, Height: 1, HighPriority: true}),
		"pipeline":  PipelineImage(PipelineImageConfig{Fallback: "/x.png", Alt: "x", Width: 1, Height: 1, HighPriority: true}),
	} {
		t.Run(name, func(t *testing.T) {
			mustContain(t, h, `fetchpriority="high"`, `loading="eager"`)
			mustNotContain(t, h, `loading="lazy"`)
		})
	}
}

func TestImageLowPriority(t *testing.T) {
	t.Parallel()
	for name, h := range map[string]render.HTML{
		"optimized": OptimizedImage(OptimizedImageConfig{Src: "/x.png", Alt: "x", Width: 1, Height: 1, LowPriority: true}),
		"pipeline":  PipelineImage(PipelineImageConfig{Fallback: "/x.png", Alt: "x", Width: 1, Height: 1, LowPriority: true}),
	} {
		t.Run(name, func(t *testing.T) { mustContain(t, h, `fetchpriority="low"`, `loading="lazy"`) })
	}
	both := OptimizedImage(OptimizedImageConfig{Src: "/x.png", Alt: "x", Width: 1, Height: 1, HighPriority: true, LowPriority: true})
	mustNotContain(t, both, `fetchpriority="low"`)
}

func TestAvatarImageHasDimensions(t *testing.T) {
	t.Parallel()
	for size, px := range map[AvatarSize]string{AvatarSm: "24", AvatarMd: "40", AvatarLg: "48", AvatarXl: "64"} {
		h := Avatar(AvatarConfig{Name: "Ada", Src: "/a.png", Size: size})
		mustContain(t, h, `width="`+px+`"`, `height="`+px+`"`, `loading="lazy"`)
	}
}

func TestInlineCodeEscapesText(t *testing.T) {
	t.Parallel()
	mustContain(t, InlineCode(`a < "b"`), `<code`, `data-cui-comp="ui-code"`, `a &lt; &quot;b&quot;`)
}

func TestInlineCodeDangerTone(t *testing.T) {
	t.Parallel()
	mustContain(t, InlineCodeDanger(`smtp: 451 <greylisted>`), `class="fui-code fui-code--danger"`, "&lt;greylisted&gt;")
}

func TestTabsRendersSignalSetOnButtons(t *testing.T) {
	t.Parallel()
	cfg := TabsConfig{SignalName: "activeTab", Tabs: []TabItem{{Label: "First"}, {Label: "Second"}, {Label: "Third"}}}
	html := Tabs(cfg)
	for i, _ := range cfg.Tabs {
		want := `data-cui-signal-set="activeTab:` + strconv.Itoa(i) + `"`
		mustContain(t, html, want)
	}
}

func TestTabsWrapperHasSignalAttr(t *testing.T) {
	t.Parallel()
	cfg := TabsConfig{SignalName: "tab", Tabs: []TabItem{{Label: "A"}}}
	html := Tabs(cfg)
	mustContain(t, html, `data-cui-signal="tab"`, `data-cui-signal-mode="attr"`, `data-cui-signal-attr="data-active"`, `data-active="0"`)

	mustContain(t, html, `<div class="fui-tabs-content" data-cui-internal="">`)
}

func TestTabsRendersAllPanels(t *testing.T) {
	t.Parallel()
	cfg := TabsConfig{SignalName: "p", Tabs: []TabItem{{Label: "A", Content: render.Text("Content A")}, {Label: "B", Content: render.Text("Content B")}}}
	html := Tabs(cfg)
	mustContain(t, html, "Content A", "Content B", `data-cui-tab-index="0"`, `data-cui-tab-index="1"`)
}

func TestTabsFirstButtonActive(t *testing.T) {
	t.Parallel()
	cfg := TabsConfig{SignalName: "t", Tabs: []TabItem{{Label: "First"}, {Label: "Second"}}}
	html := Tabs(cfg)
	mustContain(t, html, `data-active="0"`, `aria-selected="true"`)

	count := strings.Count(string(html), `aria-selected="true"`)
	mustTrue(t, count == 1, "expected 1 aria-selected=\"true\", got %d", count)
	mustNotContain(t, html, `fui-tab--active`)
}

func TestTabsActiveHighlightFollowsSignal(t *testing.T) {
	t.Parallel()
	css := tabsStyle.Entry().CSSFor(style.Theme{})
	for i := range 3 {
		btnRule := fmt.Sprintf(`[data-cui-comp="fui-tabs"][data-active="%d"]>.fui-tabs-nav>.fui-tab[data-cui-tab-index="%d"]`, i, i)
		mustContainS(t, css, btnRule)
	}
	mustNotContainS(t, css, ".fui-tab-panel{display", ".fui-tab-panel[data-cui-tab-index")
}

func TestTabsPanelRuleCoversManyTabs(t *testing.T) {
	t.Parallel()
	css := tabsStyle.Entry().CSSFor(style.Theme{})
	last := tabsMaxPanels - 1
	rule := fmt.Sprintf(`[data-cui-comp="fui-tabs"][data-active="%d"]>.fui-tabs-nav>.fui-tab[data-cui-tab-index="%d"]`, last, last)
	mustContainS(t, css, rule)
}

func TestTabsStripScrollsRatherThanWraps(t *testing.T) {
	t.Parallel()
	css := tabsStyle.Entry().CSSFor(style.Theme{})
	i := strings.Index(css, `.fui-tabs-nav{`)
	fatalIf(t, i < 0, "no tab strip rule:\n%s", css)
	rule := css[i : i+strings.Index(css[i:], "}")]
	mustContainS(t, rule, "flex-wrap:nowrap", "overflow-x:auto", "max-inline-size:100%")
}

func TestTabsRejectsTooManyTabs(t *testing.T) {
	t.Parallel()
	defer func() {
		r := recover()
		fatalIf(t, r == nil, "expected panic for too many tabs")
		mustContainS(t, fmt.Sprintf("%v", r), "at most")
	}()
	tabs := make([]TabItem, tabsMaxPanels+1)
	for i := range tabs {
		tabs[i] = TabItem{Label: strconv.Itoa(i)}
	}
	Tabs(TabsConfig{SignalName: "t", Tabs: tabs})
}

func TestTabsSecondButtonNotActive(t *testing.T) {
	t.Parallel()
	cfg := TabsConfig{SignalName: "t", Tabs: []TabItem{{Label: "A"}, {Label: "B"}}}
	html := Tabs(cfg)
	count := strings.Count(string(html), `aria-selected="false"`)
	mustTrue(t, count == 1, "expected 1 aria-selected=\"false\", got %d", count)
}

func TestTabsPanicMissingSignalName(t *testing.T) {
	t.Parallel()
	defer func() {
		r := recover()
		fatalIf(t, r == nil, "expected panic for empty SignalName")
		mustContainS(t, fmt.Sprintf("%v", r), "SignalName")
	}()
	Tabs(TabsConfig{Tabs: []TabItem{{Label: "X"}}})
}

func TestTabsPanicEmptyTabs(t *testing.T) {
	t.Parallel()
	defer func() {
		r := recover()
		fatalIf(t, r == nil, "expected panic for empty Tabs")
		mustContainS(t, fmt.Sprintf("%v", r), "TabItem")
	}()
	Tabs(TabsConfig{SignalName: "x"})
}

func TestTabsCustomClass(t *testing.T) {
	t.Parallel()
	cfg := TabsConfig{SignalName: "t", Tabs: []TabItem{{Label: "A"}}, Class: "my-extra"}
	html := Tabs(cfg)
	mustContain(t, html, `class="fui-tabs my-extra"`)
}

func TestTabsHasCompMarker(t *testing.T) {
	t.Parallel()
	cfg := TabsConfig{SignalName: "t", Tabs: []TabItem{{Label: "A"}}}
	html := Tabs(cfg)
	mustContain(t, html, `data-cui-comp="fui-tabs"`)
}

func TestTabsRoleSemantics(t *testing.T) {
	t.Parallel()
	cfg := TabsConfig{SignalName: "t", Tabs: []TabItem{{Label: "A"}, {Label: "B"}}}
	html := Tabs(cfg)
	mustContain(t, html, `role="tablist"`)
	mustTrue(t, strings.Count(string(html), `role="tab"`) == 2, "expected 2 role=tab, got %d", strings.Count(string(html), `role="tab"`))
	mustTrue(t, strings.Count(string(html), `role="tabpanel"`) == 2, "expected 2 role=tabpanel, got %d", strings.Count(string(html), `role="tabpanel"`))
}

func TestTabsSingleTab(t *testing.T) {
	t.Parallel()
	cfg := TabsConfig{SignalName: "t", Tabs: []TabItem{{Label: "Only"}}}
	html := Tabs(cfg)
	mustContain(t, html, `data-cui-signal-set="t:0"`, "Only", `data-active="0"`)
}

func TestTabsExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	html := Tabs(TabsConfig{SignalName: "t", Tabs: []TabItem{{Label: "A"}}, ExtraAttrs: map[string]string{"data-test": "hook"}})
	root := string(html)[:strings.Index(string(html), ">")+1]
	mustContainS(t, root, `data-test="hook"`)
}

func TestLightboxRequiresName(t *testing.T) {
	mustPanic(t, func() { Lightbox(LightboxConfig{}) })
}

func TestLightboxReturnsHiddenModalByName(t *testing.T) {
	b := Lightbox(LightboxConfig{Name: "photo-viewer"})
	fatalIf(t, b == nil, "Lightbox should return non-nil *widget.Builder")
	d := b.Definition()
	mustTrue(t, d.Name == "photo-viewer", "widget Name should match Lightbox Name; got %q", d.Name)
	mustTrue(t, d.Hidden, "Lightbox modal should be Hidden by default (data-cui-open opens it)")
}

func TestLightboxDeepLinkParams(t *testing.T) {
	b := Lightbox(LightboxConfig{Name: "x"})
	d := b.Definition()
	got := map[string]bool{}
	for _, p := range d.DeepLinkParams {
		got[p] = true
	}
	for _, want := range []string{"src", "alt", "caption", "group"} {
		mustTrue(t, got[want], "Lightbox must declare DeepLinkParam %q", want)
	}
}

func TestLightboxSlotRendersSignalBoundImg(t *testing.T) {
	slot := &lightboxSlot{name: "x", label: "Viewer"}
	h := string(slot.Render())
	mustContainS(t, h, `data-cui-signal="src"`, `data-cui-signal-mode="attr"`, `data-cui-signal-attr="src"`)
}

func TestLightboxNavArrowsAddsButtons(t *testing.T) {
	off := string((&lightboxSlot{name: "x", label: "x"}).Render())
	mustNotContainS(t, off, "fui-lightbox__nav--prev")
	on := string((&lightboxSlot{name: "x", label: "x", navArrows: true}).Render())
	mustContainS(t, on, "fui-lightbox__nav--prev", "fui-lightbox__nav--next", `data-fui-lightbox-prev="x"`, `data-fui-lightbox-next="x"`)
}

func renderSlot(mods ...func(*lightboxSlot)) string {
	s := lightboxSlot{name: "x", label: "x"}
	for _, mod := range mods {
		mod(&s)
	}
	return string(s.Render())
}

func TestLightboxShowCaptionAddsFigcaption(t *testing.T) {
	off := renderSlot()
	mustNotContainS(t, off, "<figcaption")
	on := renderSlot(func(s *lightboxSlot) { s.showCaption = true })
	mustContainS(t, on, "<figcaption", `data-cui-signal="caption"`)
}

func TestLightboxAllowDownloadAddsAnchor(t *testing.T) {
	off := renderSlot()
	mustNotContainS(t, off, "fui-lightbox__download")
	on := renderSlot(func(s *lightboxSlot) { s.allowDownload = true })
	mustContainS(t, on, `class="fui-lightbox__download"`, `data-cui-signal-attr="href"`)
}

func TestLightboxLabelledByPointsToCaptionTitle(t *testing.T) {
	b := Lightbox(LightboxConfig{Name: "myview"})
	d := b.Definition()
	mustTrue(t, d.LabelledBy == "myview-title", "LabelledBy should point to <name>-title; got %q", d.LabelledBy)
	mustContainS(t, string((&lightboxSlot{name: "myview", label: "L"}).Render()), `id="myview-title"`)
}

func TestLightboxExtraAttrsOnViewerRoot(t *testing.T) {
	b := Lightbox(LightboxConfig{Name: "zoom", ExtraAttrs: map[string]string{"data-test": "hook", "data-fui-lightbox": "spoof", "data-hui-lightbox": "spoof"}})
	body := string(b.Definition().Slots[0].Component.Render())
	root := body[:strings.Index(body, ">")+1]
	mustContainS(t, root, `data-test="hook"`, `data-fui-lightbox="zoom"`)
	mustNotContainS(t, root, "data-hui-lightbox", "spoof")
}

func TestLightboxSlotRootIsBare(t *testing.T) {
	body := string((&lightboxSlot{name: "x", label: "x"}).Render())
	root := body[:strings.Index(body, ">")+1]
	mustClass(t, root, "cui-slot-bare", "fui-lightbox")
}

func TestLightboxViewerCarriesExactlyOneVocabulary(t *testing.T) {
	h := string((&lightboxSlot{name: "lb", label: "L", navArrows: true}).Render())
	mustContainS(t, h, `data-fui-lightbox="lb"`, `data-fui-lightbox-nav="true"`, `data-fui-lightbox-image=""`, `data-fui-lightbox-viewport=""`, `data-fui-lightbox-prev="lb"`, `data-fui-lightbox-next="lb"`)
	mustNotContainS(t, h, `data-hui-lightbox=`, `data-hui-lightbox-nav`, `data-hui-lightbox-image`, `data-hui-lightbox-prev`, `data-hui-lightbox-next`, `class="ui-lightbox__`)
}

var lightboxJSLineComment = regexp.MustCompile(`//[^\n]*`)
var lightboxJSBlockComment = regexp.MustCompile(`(?s)/\*.*?\*/`)

func lightboxZoomJSWithoutComments() string {
	return lightboxJSLineComment.ReplaceAllString(lightboxJSBlockComment.ReplaceAllString(lightboxZoomJS, " "), " ")
}

func TestLightboxZoomTargetAgreesBetweenMarkupAndModule(t *testing.T) {
	h := string((&lightboxSlot{name: "lb", label: "L"}).Render())
	mustContainS(t, h, `data-fui-lightbox-image=""`)
	code := lightboxZoomJSWithoutComments()
	mustContainS(t, code, "[data-fui-lightbox-image]")
	mustNotContainS(t, lightboxZoomJS, ".fui-lightbox__full'", `".fui-lightbox__full"`)
}

func TestLightboxBehaviorRegistration(t *testing.T) {
	e, ok := registry.LookupBehavior("lightbox")
	fatalIf(t, !ok, "lightbox behaviour not registered — the module this package embeds is unreachable")
	if want := []string{"[data-fui-lightbox]"}; !reflect.DeepEqual(e.Markers, want) {
		t.Errorf("markers = %v, want %v (the viewer's own attribute; data-cui-comp keeps its one job, fetching the sheet)", e.Markers, want)
	}
	if want := []string{"widgets", "lightbox-zoom"}; !reflect.DeepEqual(e.Requires, want) {
		t.Errorf("requires = %v, want %v", e.Requires, want)
	}
	zoom, ok := registry.LookupBehavior("lightbox-zoom")
	fatalIf(t, !ok || !zoom.OnRequest, "zoom must load as a dependency of the lightbox behaviour")
	want := []registry.Interaction{
		{Event: "click", Selector: "[data-fui-lightbox-prev],[data-fui-lightbox-next]"},
		{Event: "keydown", Scope: "[data-cui-widget]:not([hidden]) [data-fui-lightbox]", Keys: []string{"ArrowLeft", "ArrowRight"}},
		{Event: "keydown", Scope: "[data-cui-widget]:not([hidden]) [data-fui-lightbox-viewport]:focus", Keys: []string{"Enter"}},
	}
	mustTrue(t, reflect.DeepEqual(e.Interactions, want), "interactions = %#v, want %#v", e.Interactions, want)
	failIf(t, strings.Contains(e.Source, "data-cui-comp") || strings.Contains(e.Source, "ui-lightbox__full"), "the module still binds by the kernel's comp marker or by a class — the registered-module contract forbids both")
}

func TestLightboxRegistrationShapeIsRefusedWhenMalformed(t *testing.T) {
	cases := []struct {
		name string
		opts []registry.BehaviorOption
		want string
	}{
		{"class marker", []registry.BehaviorOption{registry.Markers(".fui-lightbox")}, "must be an attribute selector"},
		{"click without selector", []registry.BehaviorOption{registry.Markers("[data-hui-probe]"), registry.Interactions(registry.Interaction{Event: "click"})}, "Selector is empty"},
		{"keydown without scope", []registry.BehaviorOption{registry.Markers("[data-hui-probe]"), registry.Interactions(registry.Interaction{Event: "keydown", Keys: []string{"Enter"}})}, "Scope is empty"},
		{"unknown event", []registry.BehaviorOption{
			registry.Markers("[data-hui-probe]"),
			registry.Interactions(registry.Interaction{Event: "pointerdown", Selector: "[data-hui-probe]"})}, "not one the bridge retains"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			defer func() {
				r := recover()
				fatalIf(t, r == nil, "the malformed registration was accepted")
				mustContainS(t, strings.TrimSpace(stringifyPanic(r)), c.want)
			}()
			registry.IsolateForTest(t)
			registry.RegisterBehavior("lightbox-probe", "(()=>{})()", c.opts...)
		})
	}
}

func stringifyPanic(r any) string {
	type stringer interface{ String() string }
	if s, ok := r.(stringer); ok {
		return s.String()
	}
	if s, ok := r.(string); ok {
		return s
	}
	return ""
}

func TestMarkdownMeasureCapsLineLength(t *testing.T) {
	t.Parallel()
	h := string(Markdown(MarkdownConfig{Source: "Hello.", Measure: true}))
	mustContainS(t, h, "fui-markdown--measure")
	mustNotContainS(t, string(Markdown(MarkdownConfig{Source: "Hello."})), "--measure")
	css := sheetCSS(&markdownStyle)
	mustContainS(t, css, `.fui-markdown--measure { max-inline-size: var(--ui-markdown-measure, 72ch); }`)
}

func TestMarkdownRequiresSource(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { Markdown(MarkdownConfig{}) })
}

func TestMarkdownHTMLDrawsProseAsMarkdownDoes(t *testing.T) {
	source := "# Bread\n\n```go title=\"main.go\"\nx := 1\n```\n\n| a | b |\n|---|--:|\n| 1 | 2 |\n"
	want := Markdown(MarkdownConfig{Source: source, Measure: true})
	ids := regexp.MustCompile(`ui-code-block-\d+`)
	got := MarkdownHTML(MarkdownConfig{Measure: true}, markdown.RenderHTML(source))
	if ids.ReplaceAllString(string(got), "id") != ids.ReplaceAllString(string(want), "id") {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	mustPanic(t, func() { MarkdownHTML(MarkdownConfig{}, "") })
	mustPanic(t, func() { MarkdownHTML(MarkdownConfig{Source: "x"}, "<p>x</p>") })
}

func TestMarkdownRendersHeadingsAndParas(t *testing.T) {
	t.Parallel()
	mustContain(t, Markdown(MarkdownConfig{Source: "# Title\n\nHello **world**.\n"}), "<h1", "<p", "<strong")
}

func TestMarkdownCompactClass(t *testing.T) {
	t.Parallel()
	mustClass(t, string(Markdown(MarkdownConfig{Source: "Hello.", Compact: true})), "fui-markdown--compact")
}

func TestMarkdownDataFuiComp(t *testing.T) {
	t.Parallel()
	mustContain(t, Markdown(MarkdownConfig{Source: "Hi"}), `data-cui-comp="ui-markdown"`)
}

func TestMarkdownFenceOptionsReachTheCodeBlock(t *testing.T) {
	t.Parallel()
	h := string(Markdown(MarkdownConfig{Source: "```go title=\"main.go\" showLineNumbers\nfunc main() {}\n```\n"}))
	mustContainS(t, h, `class="fui-code-block__file">main.go<`)
	mustClass(t, h, "fui-code-block--numbered")
	mustContainS(t, h, `class="tk-kw"`)
}

func TestMarkdownPlainFenceUnaffected(t *testing.T) {
	t.Parallel()
	h := string(Markdown(MarkdownConfig{Source: "```go\nfunc main() {}\n```\n"}))
	mustContainS(t, h, `class="tk-kw"`)
	mustNotContainS(t, h, "data-meta")
}

func TestMarkdownFenceScrollForwards(t *testing.T) {
	t.Parallel()
	mustClass(t, string(Markdown(MarkdownConfig{Source: "```go scroll\nx := 1\n```\n"})), "fui-code-block--scroll")
}

func TestMarkdownFenceHighlightForwards(t *testing.T) {
	t.Parallel()
	for _, meta := range []string{"highlight=2", "{2}"} {
		h := string(Markdown(MarkdownConfig{Source: "```txt " + meta + "\nalpha\nbeta\n```\n"}))
		mustContainS(t, h, `class="fui-code-block__line fui-code-block__line--highlight">beta<`)
		mustNotContainS(t, h, `--highlight">alpha`)
	}
}

func TestMarkdownFenceDiffForwards(t *testing.T) {
	t.Parallel()
	h := string(Markdown(MarkdownConfig{Source: "```diff title=\"p.diff\" diff\n--- a/main.go\n+++ b/main.go\n ctx\n-old\n+new\n```\n"}))
	mustContainS(t, h, `--removed">--- a/main.go`, `--added">+++ b/main.go`, `--removed">-old`, `--added">+new`, `class="fui-code-block__line"> ctx`)
	langOnly := string(Markdown(MarkdownConfig{Source: "```diff\n-x\n```\n"}))
	failIf(t, classTokenPrefixPresent(langOnly, "fui-code-block__line--"), "lang diff must not imply diff marking:\n%s", langOnly)
}

func TestMarkdownFenceWordsForwards(t *testing.T) {
	t.Parallel()
	mustContain(t, Markdown(MarkdownConfig{Source: "```txt words=\"beta\"\nalpha beta\n```\n"}), `<mark class="fui-code-block__mark">beta</mark>`)
}

func TestMarkdownFenceWrapForwards(t *testing.T) {
	t.Parallel()
	mustClass(t, string(Markdown(MarkdownConfig{Source: "```txt wrap\nalpha\n```\n"})), "fui-code-block--wrap")
}

func TestMarkdownUnknownMetaKeptInDataMeta(t *testing.T) {
	t.Parallel()
	mustContain(t, Markdown(MarkdownConfig{Source: "```txt foo=bar title=\"t.txt\"\nx\n```\n"}), `data-meta="foo=bar title=&quot;t.txt&quot;"`)
}

func TestParseFenceMeta(t *testing.T) {
	t.Parallel()
	cases := []struct {
		in       string
		filename string
		lines    bool
		scroll   bool
		diff     bool
		wrap     bool
		hl       []LineRange
		words    []string
	}{
		{in: ``},
		{in: `title="main.go"`, filename: "main.go"},
		{in: `title=main.go`, filename: "main.go"},
		{in: `title="cmd/api/main.go" showLineNumbers`, filename: "cmd/api/main.go", lines: true},
		{in: `showLineNumbers title="a b.go"`, filename: "a b.go", lines: true},
		{in: `showLineNumbers=false`},
		{in: `scroll diff wrap`, scroll: true, diff: true, wrap: true},
		{in: `wrap=false`},
		{in: `nowrap`},
		{in: `diff=false`},
		{in: `{1,3-5}`, hl: []LineRange{{From: 1}, {From: 3, To: 5}}},
		{in: `highlight=1,3-5`, hl: []LineRange{{From: 1}, {From: 3, To: 5}}},
		{in: `{1,3-5} highlight=2`, hl: []LineRange{{From: 2}}},
		{in: `highlight=5-3`},
		{in: `words="a,b"`, words: []string{"a", "b"}},
		{in: `words=a,b`, words: []string{"a", "b"}},
		{in: `foo=bar`}, // unknown token: ignored, never fatal
	}
	for _, c := range cases {
		got := parseFenceMeta(c.in)
		if got.filename != c.filename || got.lineNumbers != c.lines ||
			got.scroll != c.scroll || got.diff != c.diff || got.wrap != c.wrap ||
			!rangesEqual(got.highlight, c.hl) || !slicesEqual(got.words, c.words) {
			t.Errorf("parseFenceMeta(%q) = %+v, want {filename:%q lines:%v scroll:%v diff:%v wrap:%v hl:%v words:%v}",
				c.in, got, c.filename, c.lines, c.scroll, c.diff, c.wrap, c.hl, c.words)
		}
	}
}

func slicesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestMarkdownExtraAttrsCannotOverrideOwned(t *testing.T) {
	t.Parallel()
	h := Markdown(MarkdownConfig{Source: "hi", ID: "real", ExtraAttrs: map[string]string{"data-test": "hook", "id": "evil", "Class": "evil"}})
	root := string(h)[:strings.Index(string(h), ">")+1]
	mustContainS(t, root, `data-test="hook"`, `id="real"`)
	mustClass(t, root, "fui-markdown")
	mustNotContainS(t, root, "evil")
}

func TestMarkdownTableScrollsInItsOwnBox(t *testing.T) {
	t.Parallel()
	h := string(Markdown(MarkdownConfig{Source: "| A | B |\n|---|---|\n| 1 | 2 |\n\n| C |\n|---|\n| 3 |\n"}))
	mustCount(t, h, `<div class="fui-markdown__table" tabindex="0"><table>`, 2)
	mustCount(t, h, "</table></div>", 2)
	css := flatCSS(sheetCSS(&markdownStyle))
	mustContainS(t, css, ".fui-markdown__table { overflow-x: auto; margin-block-start: 1.5em; container-type: inline-size;", "max-inline-size: 70cqi; overflow-wrap: break-word;")
}

func TestMarkdownTopLevelLowersEveryHeading(t *testing.T) {
	t.Parallel()
	src := "# One\n\n### Three\n\n###### Six\n\n`<h1>` stays"
	got := string(Markdown(MarkdownConfig{Source: src, TopLevel: 2}))
	mustContainS(t, got, `<h2 id="one">One</h2>`, `<h4 id="three">Three</h4>`, `<h6 id="six">Six</h6>`, "&lt;h1&gt;")
	mustContainS(t, string(Markdown(MarkdownConfig{Source: src})), `<h1 id="one">One</h1>`)
}

func TestMarkdownInlineCodeWrapsInANarrowColumn(t *testing.T) {
	t.Parallel()
	css := sheetCSS(&markdownStyle)
	_, rule, _ := strings.Cut(css, "[data-cui-comp=\"ui-markdown\"] code {")
	rule, _, _ = strings.Cut(rule, "}")
	mustContainS(t, rule, "overflow-wrap: break-word;")
}

func TestMarkdownTitleWithoutLanguage(t *testing.T) {
	t.Parallel()
	got := string(Markdown(MarkdownConfig{Source: "```title=\"release notes.txt\" showLineNumbers\nhello\n```"}))
	if !strings.Contains(got, `release notes.txt`) || !strings.Contains(got, `fui-code-block--numbered`) || strings.Contains(got, `language-title`) {
		t.Fatalf("option-only fence did not use the native code component: %s", got)
	}
}

func TestMutedMarksAndWraps(t *testing.T) {
	t.Parallel()
	out := string(Muted(render.Text("3 drafts")))
	mustContainS(t, out, `data-cui-comp="ui-muted"`)
	if !strings.Contains(out, `class="fui-muted"`) || !strings.Contains(out, "3 drafts") {
		t.Fatalf("Muted output wrong: %s", out)
	}
}

func TestEmptyValueIsMutedDash(t *testing.T) {
	t.Parallel()
	out := string(EmptyValue())
	fatalIf(t, !strings.Contains(out, "—") || !strings.Contains(out, "fui-muted"), "EmptyValue should be a muted em dash: %s", out)
}

func TestMutedCSSUsesToken(t *testing.T) {
	t.Parallel()
	css := sheetCSS(&mutedStyle)
	mustContainS(t, css, "var(--color-text-muted")
}

func TestPipelineImageRequiresFallback(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { PipelineImage(PipelineImageConfig{Alt: "x", Width: 1, Height: 1}) })
}

func TestPipelineImageRequiresAlt(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { PipelineImage(PipelineImageConfig{Fallback: "/x.jpg", Width: 1, Height: 1}) })
}

func TestPipelineImageOnlyWidthMissing(t *testing.T) {
	t.Parallel()
	h := PipelineImage(PipelineImageConfig{Fallback: "/p.jpg", Alt: "x", Height: 200})
	out := string(h)
	mustNotContainS(t, out, `width=`)
	mustContainS(t, out, `height="200"`)
}

func TestPipelineImageOnlyHeightMissing(t *testing.T) {
	t.Parallel()
	h := PipelineImage(PipelineImageConfig{Fallback: "/p.jpg", Alt: "x", Width: 300})
	out := string(h)
	mustContainS(t, out, `width="300"`)
	mustNotContainS(t, out, `height=`)
}

func TestPipelineImageZeroDimensionsRendersGracefully(t *testing.T) {
	t.Parallel()
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("zero dims should not panic; got %v", r)
		}
	}()
	h := PipelineImage(PipelineImageConfig{Fallback: "/x.jpg", Alt: "x"})
	out := string(h)
	mustContainS(t, out, "/x.jpg")
	mustNotContainS(t, out, `width="0"`, `height="0"`)
}

func TestPipelineImageEmitsOneSourcePerType(t *testing.T) {
	t.Parallel()
	h := PipelineImage(PipelineImageConfig{
		Fallback: "/photo-md.jpg", Alt: "scenic",
		Width: 800, Height: 600,
		Sources: []PipelineSource{
			{URL: "/photo-sm.webp", Width: 320, Type: "image/webp"},
			{URL: "/photo-md.webp", Width: 800, Type: "image/webp"},
			{URL: "/photo-lg.webp", Width: 1600, Type: "image/webp"},
			{URL: "/photo-sm.jpg", Width: 320, Type: "image/jpeg"},
			{URL: "/photo-md.jpg", Width: 800, Type: "image/jpeg"},
			{URL: "/photo-lg.jpg", Width: 1600, Type: "image/jpeg"},
		},
	})
	out := string(h)
	mustCount(t, out, "<source", 2)
	mustContain(t, h, `type="image/webp"`, `type="image/jpeg"`, "/photo-sm.webp 320w, /photo-md.webp 800w, /photo-lg.webp 1600w", "/photo-sm.jpg 320w, /photo-md.jpg 800w, /photo-lg.jpg 1600w")
	if iWebP, iJPEG := strings.Index(out, "image/webp"), strings.Index(out, "image/jpeg"); iWebP < 0 || iJPEG < 0 || iWebP > iJPEG {
		t.Errorf("WebP source must precede JPEG source; got webp@%d jpeg@%d", iWebP, iJPEG)
	}
}

func TestPipelineImageRendersPlaceholderDataURL(t *testing.T) {
	t.Parallel()
	h := PipelineImage(PipelineImageConfig{Fallback: "/p.jpg", Alt: "x", Width: 100, Height: 50, Placeholder: "data:image/jpeg;base64,Zm9v"})
	mustContain(t, h, `class="fui-image__lqip"`, `src="data:image/jpeg;base64,Zm9v"`)
}

func TestPipelineImageRefusesRawBlurHash(t *testing.T) {
	t.Parallel()
	h := PipelineImage(PipelineImageConfig{Fallback: "/p.jpg", Alt: "x", Width: 100, Height: 50, Placeholder: "LEHV6nWB2yk8pyo0adR*.7kCMdnj"})
	out := string(h)
	mustNotContainS(t, out, "LEHV6nWB")
	mustNotClass(t, out, "fui-image__lqip")
}

func TestPipelineImageHonoursSizes(t *testing.T) {
	t.Parallel()
	h := PipelineImage(PipelineImageConfig{
		Fallback: "/p.jpg", Alt: "x", Width: 100, Height: 50,
		Sources: []PipelineSource{{URL: "/p.webp", Width: 100, Type: "image/webp"}},
		Sizes:   "(min-width: 1024px) 1024px, 100vw",
	})
	mustContain(t, h, `sizes="(min-width: 1024px) 1024px, 100vw"`)
}

func TestPipelineImageDefaultsToLazyLoading(t *testing.T) {
	t.Parallel()
	h := PipelineImage(PipelineImageConfig{Fallback: "/p.jpg", Alt: "x", Width: 1, Height: 1})
	mustContain(t, h, `loading="lazy"`)
}

func TestPipelineImageEagerFlipsLoading(t *testing.T) {
	t.Parallel()
	h := PipelineImage(PipelineImageConfig{Fallback: "/p.jpg", Alt: "x", Width: 1, Height: 1, Eager: true})
	mustContain(t, h, `loading="eager"`)
}

func TestPipelineImageSortsByWidthWithinType(t *testing.T) {
	t.Parallel()
	h := PipelineImage(PipelineImageConfig{
		Fallback: "/p.jpg", Alt: "x", Width: 1, Height: 1,
		Sources: []PipelineSource{
			{URL: "/p-lg.webp", Width: 1600, Type: "image/webp"},
			{URL: "/p-sm.webp", Width: 320, Type: "image/webp"},
			{URL: "/p-md.webp", Width: 800, Type: "image/webp"},
		},
	})
	mustContain(t, h, "/p-sm.webp 320w, /p-md.webp 800w, /p-lg.webp 1600w")
}

func TestPipelineSourcesFromHeaders(t *testing.T) {
	t.Parallel()
	headers := []HeaderInfo{{Name: "photo-sm.jpg", Width: 320, MIME: "image/jpeg"}, {Name: "photo-md.webp", Width: 800, MIME: "image/webp"}}
	got := PipelineSourcesFromHeaders(headers, func(name string) string { return "/uploads/" + name })
	fatalIf(t, len(got) != 2, "len=%d, want 2", len(got))
	if got[0] != (PipelineSource{URL: "/uploads/photo-sm.jpg", Width: 320, Type: "image/jpeg"}) {
		t.Errorf("got[0] = %+v", got[0])
	}
	if got[1] != (PipelineSource{URL: "/uploads/photo-md.webp", Width: 800, Type: "image/webp"}) {
		t.Errorf("got[1] = %+v", got[1])
	}
}

func TestPipelineImageDedupesIdenticalSources(t *testing.T) {
	t.Parallel()
	h := PipelineImage(PipelineImageConfig{
		Fallback: "/p.jpg", Alt: "x", Width: 1, Height: 1,
		Sources: []PipelineSource{{URL: "/a.webp", Width: 100, Type: "image/webp"}, {URL: "/a.webp", Width: 100, Type: "image/webp"}},
	})
	mustContain(t, h, "/a.webp 100w")
	mustEq(t, strings.Count(string(h), "/a.webp 100w"), 1)
}

func TestPipelineImageEncodesSrcsetURLCommas(t *testing.T) {
	t.Parallel()
	h := PipelineImage(PipelineImageConfig{
		Fallback: "/p.jpg", Alt: "x", Width: 1, Height: 1,
		Sources: []PipelineSource{
			{URL: "/uploads/2024,Q1/photo-100.webp", Width: 100, Type: "image/webp"},
			{URL: "/uploads/2024,Q1/photo-200.webp", Width: 200, Type: "image/webp"},
		},
	})
	s := string(h)
	mustNotContainS(t, s, "2024,Q1")
	mustContain(t, h, "/uploads/2024%2CQ1/photo-100.webp 100w", "/uploads/2024%2CQ1/photo-200.webp 200w")
}

func TestPipelineImageTypeEscaped(t *testing.T) {
	t.Parallel()
	h := PipelineImage(PipelineImageConfig{
		Fallback: "/x.jpg", Alt: "x", Width: 1, Height: 1,
		Sources: []PipelineSource{{URL: "/a.webp", Width: 100, Type: `image/webp"><script>alert(1)</script>`}},
	})
	s := string(h)
	mustNotContainS(t, s, "<script>")
	if !strings.Contains(s, "&lt;script&gt;") && !strings.Contains(s, "&quot;") {
		t.Fatalf("expected escaped output; got: %s", s)
	}
}

func TestPipelineImageSkipsInvalidSources(t *testing.T) {
	t.Parallel()
	h := PipelineImage(PipelineImageConfig{
		Fallback: "/p.jpg", Alt: "x", Width: 1, Height: 1,
		Sources: []PipelineSource{
			{URL: "", Width: 100, Type: "image/webp"},        // empty URL
			{URL: "/p.webp", Width: 0, Type: "image/webp"},   // zero width
			{URL: "/p.webp", Width: 100, Type: ""},           // empty type
			{URL: "/p.webp", Width: 100, Type: "image/webp"}, // valid
		},
	})
	mustContain(t, h, "/p.webp 100w")
	out := string(h)
	mustCount(t, out, "<source ", 1)
}

const pngDataURL = "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg=="

func TestSrcsetKeepsDataURIDelimiter(t *testing.T) {
	t.Parallel()
	fatalIf(t, safeImageURL(pngDataURL) == "", "precondition: safeImageURL must admit an inline raster data: URI")
	out := string(OptimizedImage(OptimizedImageConfig{Src: "/fallback.png", Alt: "x", Width: 10, Height: 10, Sources: []ImageSource{{URL: pngDataURL, Width: 10}}}))

	mustContainS(t, out, "srcset=")
	mustNotContainS(t, out, "base64%2C")
	mustContainS(t, out, pngDataURL)
}

func TestSrcsetEscapesDataPayloadCommas(t *testing.T) {
	t.Parallel()
	const dataURL = "data:image/png,payload,"
	fatalIf(t, safeImageURL(dataURL) == "", "precondition: safeImageURL must admit the inline raster data URI")
	tests := map[string]string{
		"optimized": string(OptimizedImage(OptimizedImageConfig{
			Src: "/fallback.png", Alt: "x", Width: 10, Height: 10,
			Sources: []ImageSource{{URL: dataURL, Width: 640}, {URL: "/real-1280.png", Width: 1280}},
		})),
		"pipeline": string(PipelineImage(PipelineImageConfig{
			Fallback: "/fallback.png", Alt: "x", Width: 10, Height: 10,
			Sources: []PipelineSource{{URL: dataURL, Width: 640, Type: "image/png"}, {URL: "/real-1280.png", Width: 1280, Type: "image/png"}},
		})),
	}
	for name, out := range tests {
		t.Run(name, func(t *testing.T) {
			const want = `srcset="data:image/png,payload%2C 640w, /real-1280.png 1280w"`
			mustContainS(t, out, want)
		})
	}
}

func TestPipelineImageExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := PipelineImage(PipelineImageConfig{Fallback: "/img.jpg", Alt: "A", Width: 10, Height: 10, ExtraAttrs: map[string]string{"data-test": "hook"}})
	root := string(h)[:strings.Index(string(h), ">")+1]
	mustContainS(t, root, `data-test="hook"`)
}

func sweepBasicsPanics(fn func()) (panicked bool) {
	defer func() { panicked = recover() != nil }()
	fn()
	return false
}

func TestSweepBasicsSheetsOnlyConsumeOptionVariables(t *testing.T) {
	t.Parallel()
	th := style.DefaultTheme()
	decl := regexp.MustCompile(`(?:^|[;{\s])(--fui-[a-z0-9-]+)\s*:`)
	sheets := map[string]string{"buttonCSS": buttonCSS(th), "formFieldCSS": formFieldCSS(th)}
	for _, d := range componentOptionsCSS(theme.DefaultOptions.Flattened()) {
		for name, css := range sheets {
			for _, m := range decl.FindAllStringSubmatch(css, -1) {
				mustTrue(t, m[1] != d.Name, "%s redeclares the option variable %s, which blocks its inheritance from the theme boundary", name, d.Name)
			}
		}
	}
}

func TestSweepBasicsCodeBlockEmptyWordNeverMarks(t *testing.T) {
	t.Parallel()
	done := make(chan string, 1)
	go func() {
		done <- string(CodeBlock(CodeBlockConfig{Code: "ab", HighlightWords: []string{"", "b"}}))
	}()
	select {
	case out := <-done:
		mustCount(t, out, "<mark", 1)
	case <-time.After(5 * time.Second):
		t.Fatal("an empty highlight word never advances the scan")
	}
}

func TestSweepBasicsCodeBlockLongestWordWins(t *testing.T) {
	t.Parallel()
	out := string(CodeBlock(CodeBlockConfig{Code: "error", HighlightWords: []string{"err", "error"}}))
	if !strings.Contains(out, `<mark class="fui-code-block__mark">error</mark>`) || strings.Count(out, "<mark") != 1 {
		t.Errorf("overlapping words must mark the longest once:\n%s", out)
	}
}

func TestSweepBasicsUnnamedCopyBlocksTargetTheirOwnBody(t *testing.T) {
	t.Parallel()
	target := regexp.MustCompile(`data-hui-copy-target="([^"]+)"`)
	a := string(CodeBlock(CodeBlockConfig{Code: "a", ShowCopy: true}))
	b := string(CodeBlock(CodeBlockConfig{Code: "b", ShowCopy: true}))
	ta, tb := target.FindStringSubmatch(a), target.FindStringSubmatch(b)
	fatalIf(t, ta == nil || tb == nil || ta[1] == tb[1], "two unnamed copy blocks must target distinct bodies:\n%s\n%s", a, b)
	mustContainS(t, a, `id="`+ta[1]+`"`)
}

func TestSweepBasicsButtonShortcutNeedsID(t *testing.T) {
	t.Parallel()
	if !sweepBasicsPanics(func() { Button(ButtonConfig{Label: "Save", Shortcut: "Mod+S"}) }) {
		t.Error("a Button Shortcut without ID must panic: the chord names the button by its id")
	}
}

func TestSweepBasicsIconOnlyNeedsARegisteredIcon(t *testing.T) {
	t.Parallel()
	for name, fn := range map[string]func(){
		"Button":     func() { Button(ButtonConfig{Label: "Close", Icon: "no-such-icon", IconOnly: true}) },
		"LinkButton": func() { LinkButton(LinkButtonConfig{Label: "Close", Href: "/", IconOnly: true}) },
	} {
		mustTrue(t, sweepBasicsPanics(fn), "%s IconOnly with no registered icon must panic instead of drawing an empty button", name)
	}
}

func TestSweepBasicsIconOwnsItsAccessibilityAttrs(t *testing.T) {
	t.Parallel()
	out := string(Icon("check", IconConfig{AriaLabel: "Done", ExtraAttrs: map[string]string{"aria-hidden": "true", "role": "presentation"}}))
	if strings.Contains(out, `aria-hidden`) || !strings.Contains(out, `role="img"`) {
		t.Errorf("a labelled icon must keep role=img and drop a caller's aria-hidden:\n%s", out)
	}
}

func TestSweepBasicsButtonSheetLoadsOnEveryPage(t *testing.T) {
	t.Parallel()
	mustTrue(t, buttonStyle.Entry().Load == registry.LoadAlways, "the ui-button sheet must be LoadAlways, or a button paints as a native control before its sheet arrives")
}

func TestSweepBasicsAvatarRootDoesNotClip(t *testing.T) {
	t.Parallel()
	root := ruleBody(t, sheetCSS(&avatarStyle), `[data-cui-comp="ui-avatar"]`)
	failIf(t, strings.Contains(root, "overflow: hidden") || !strings.Contains(root, "position: relative"), "the avatar root must be position: relative without overflow: hidden, or the presence dot is clipped:\n%s", root)
}

func TestSweepBasicsPageHeaderClaimsNoRole(t *testing.T) {
	t.Parallel()
	mustNotContain(t, PageHeader(PageHeaderConfig{Title: "Orders", ExtraAttrs: map[string]string{"role": "banner"}}), "role=")
}

func TestSweepMediaAvatarGroupOverflowIsANamedImage(t *testing.T) {
	t.Parallel()
	out := string(AvatarGroup(AvatarGroupConfig{Avatars: []AvatarConfig{{Name: "Ada"}, {Name: "Grace"}, {Name: "Joan"}}, Max: 1}))
	i := classTokenIndex(out, "fui-avatar-group__overflow")
	fatalIf(t, i < 0, "no overflow pill:\n%s", out)
	open := out[strings.LastIndex(out[:i], "<"):]
	open = open[:strings.Index(open, ">")+1]
	mustContainS(t, open, `role="img"`, `aria-label="2 more"`)
	mustContainS(t, out, `<span aria-hidden="true">+2</span>`)
}

func TestSweepMediaGalleryLightboxWinsOverHrefFn(t *testing.T) {
	t.Parallel()
	out := string(Gallery(GalleryConfig{
		Items:    []GalleryItem{{Src: "/a.jpg", Alt: "A"}},
		Lightbox: "viewer",
		HrefFn:   func(int, GalleryItem) string { return "/detail/a" },
	}))
	mustNotContainS(t, out, "/detail/a")
	mustContainS(t, out, `data-cui-open="viewer"`)
}

func TestSweepMediaGalleryThumbsLoadLazily(t *testing.T) {
	t.Parallel()
	out := string(Gallery(GalleryConfig{Items: []GalleryItem{{Src: "/a.jpg", Alt: "A"}}}))
	i := strings.Index(out, "<img")
	fatalIf(t, i < 0, "no thumb:\n%s", out)
	img := out[i : i+strings.Index(out[i:], ">")+1]
	mustContainS(t, img, `loading="lazy"`)
}

func TestSweepMediaHighlightStringHidesCommentMarkers(t *testing.T) {
	t.Parallel()
	h := highlightJoined(`u := "http://a" // c`, "go")
	if !strings.Contains(h, spanOf("tk-str", "&quot;http://a&quot;")) || !strings.Contains(h, spanOf("tk-com", "// c")) {
		t.Errorf("a // inside a string was read as a comment:\n%s", h)
	}
}

func TestSweepMediaHighlightUnterminatedQuoteStopsAtLineEnd(t *testing.T) {
	t.Parallel()
	lines := HighlightLines("a := \"oops\nb := 1\n", "go")
	failIf(t, len(lines) != 2 || !strings.Contains(string(lines[1]), spanOf("tk-num", "1")), "an unterminated string swallowed the next line: %q", lines)
}

func TestSweepMediaHighlightHashCommentNeedsWordBoundary(t *testing.T) {
	t.Parallel()
	for lang, src := range map[string]string{"bash": "echo ${#x} a#b\n", "yaml": "key: a#b\n"} {
		mustNotContainS(t, highlightJoined(src, lang), "tk-com")
	}
}

func TestSweepMediaHighlightLanguageFamilies(t *testing.T) {
	t.Parallel()
	h := highlightJoined("# note\nx = 'a' + 12\n", "python")
	mustContainS(t, h, spanOf("tk-com", "# note"), spanOf("tk-str", "&#39;a&#39;"), spanOf("tk-num", "12"))
	for _, lang := range []string{"", "text", "plain"} {
		mustNotContainS(t, highlightJoined("x = 'a' // 1", lang), "<span")
	}
}

func TestSweepMediaHighlightDropsTrailingBlankLine(t *testing.T) {
	t.Parallel()
	if lines := HighlightLines("a\nb\n", "go"); len(lines) != 2 {
		t.Errorf("lines = %q, want two: a trailing newline is not a row", lines)
	}
}

func TestSweepMediaCodeTabsCSSCoversEveryPanelIndex(t *testing.T) {
	t.Parallel()
	css := codeTabsCSS(style.Theme{})
	for i := range headless.TabsMaxPanels() {
		mustContainS(t, css, fmt.Sprintf(`.fui-code-tabs__strip[data-active="%d"] .fui-code-tabs__tab[data-cui-tab-index="%d"]{`, i, i))
	}
}

func TestSweepMediaFenceMetaKeepsEarlierValidValue(t *testing.T) {
	t.Parallel()
	got := parseFenceMeta(`{1,3} highlight=5-3 words=a words=`)
	if !rangesEqual(got.highlight, []LineRange{{From: 1}, {From: 3}}) {
		t.Errorf("an invalid later highlight replaced a valid one: %v", got.highlight)
	}
	if !slicesEqual(got.words, []string{"a"}) {
		t.Errorf("an empty later words spec changed the words: %v", got.words)
	}
}

func TestSweepMediaThemeToggleButtonsCarryLoaderMarker(t *testing.T) {
	t.Parallel()
	for _, v := range []ThemeToggleVariant{ThemeToggleIcon, ThemeToggleLabel, ThemeTogglePill} {
		out := string(ThemeToggle(ThemeToggleConfig{Variant: v}))
		root := out[:strings.Index(out, ">")+1]
		mustContainS(t, root, `data-hui-theme-toggle=""`)
	}
}

func TestSweepMediaPricingHeadingLevelFallsBack(t *testing.T) {
	t.Parallel()
	for level, want := range map[int]string{0: "<h3", 9: "<h3", 2: "<h2"} {
		out := string(PricingCard(PricingCardConfig{Name: "Pro", Price: "$9", HeadingLevel: level}))
		mustContainS(t, out, want+` class="fui-pricing-card__name"`)
	}
}

func TestSweepMediaOptimizedImageLeavesCallerSourcesAlone(t *testing.T) {
	t.Parallel()
	sources := []ImageSource{{URL: "javascript:alert(1)", Width: 320}, {URL: "/a.jpg", Width: 640}}
	OptimizedImage(OptimizedImageConfig{Src: "/a.jpg", Alt: "A", Width: 8, Height: 6, Sources: sources})
	mustTrue(t, sources[0].URL == "javascript:alert(1)", "OptimizedImage rewrote the caller's Sources slice: %v", sources)
}

func TestSweepMediaCommentThreadMarksAnEmptyCommentAboveHeldReplies(t *testing.T) {
	t.Parallel()
	out := string(CommentThread(CommentThreadConfig{Label: "Comments", Comments: []Comment{{Replies: []Comment{{Body: render.HTML(`<i ` + sentinelAttr + `="1"></i>`)}}}}}))
	for _, v := range markingViolations(out) {
		t.Error(v)
	}
}

func TestSweepMediaStepWizardClassesAreStyled(t *testing.T) {
	t.Parallel()
	out := string(StepWizard(StepWizardConfig{Action: "/w", Steps: []StepWizardStep{{Heading: "A", Description: "d"}, {Heading: "B"}}}))
	css := stepWizardCSS(style.Theme{})
	for _, m := range regexp.MustCompile(`class="([^"]*)"`).FindAllStringSubmatch(out, -1) {
		for _, tok := range strings.Fields(m[1]) {
			failIf(t, strings.HasPrefix(tok, "fui-step-wizard") && !strings.Contains(css, "."+tok), "StepWizard emits class %s that its sheet never selects", tok)
		}
	}
}

func TestSweepMediaSourcesFromHeadersSkipIncomplete(t *testing.T) {
	t.Parallel()
	got := PipelineSourcesFromHeaders([]HeaderInfo{
		{Name: "a", Width: 320, MIME: "image/webp"}, {Name: "b", Width: 640, MIME: "image/webp"},
		{Name: "c", Width: 0, MIME: "image/webp"}, {Name: "d", Width: 800, MIME: ""},
	},
		func(name string) string {
			if name == "a" {
				return ""
			}
			return "/" + name
		})
	failIf(t, len(got) != 1 || got[0].URL != "/b", "an incomplete header was kept: %v", got)
}

func TestSweepMediaPipelineImageOneSourcePerType(t *testing.T) {
	t.Parallel()
	out := string(PipelineImage(PipelineImageConfig{Fallback: "/a.jpg", Alt: "A", Width: 8, Height: 6, Sources: []PipelineSource{
		{URL: "/a.webp", Width: 320, Type: "image/webp"}, {URL: "/b.webp", Width: 640, Type: "image/webp"},
		{URL: "/a.jpg", Width: 320, Type: "image/jpeg"},
	}}))
	mustCount(t, out, "<source", 2)
}

func TestTerminalBlockRendersHeadDotBodyAndLines(t *testing.T) {
	t.Parallel()
	h := string(TerminalBlock(TerminalBlockConfig{Label: "$ install"}, render.Text("$ go install ...\n"), TerminalOK("→ done\n")))
	mustContainS(t, h, `data-cui-comp="ui-terminal-block"`, "fui-terminal-block__head", "fui-terminal-block__dot", "$ install", "fui-terminal-block__body", "$ go install ...", "→ done")
}

func TestTerminalLineTones(t *testing.T) {
	t.Parallel()
	mustClass(t, string(TerminalOut("x")), "fui-terminal-block__out")
	mustClass(t, string(TerminalOK("y")), "fui-terminal-block__ok")
	mustClass(t, string(TerminalErr("z")), "fui-terminal-block__err")
	mustContainS(t, flatCSS(sheetCSS(&terminalBlockStyle)), ".fui-terminal-block__err { color: var(--ui-terminal-block-err-color, var(--color-danger")
}

func TestTerminalBlockRequiresLabel(t *testing.T) {
	t.Parallel()
	defer func() {
		if r := recover(); r == nil {
			t.Fatal("TerminalBlock with empty Label should panic")
		}
	}()
	TerminalBlock(TerminalBlockConfig{})
}

func TestTerminalBlockExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := TerminalBlock(TerminalBlockConfig{Label: "$ install", ExtraAttrs: map[string]string{"data-test": "hook"}}, render.Text("go install"))
	wantRootHook(t, string(h), "wrapper div")
}

func TestThumbnailDrawsTheImage(t *testing.T) {
	t.Parallel()
	got := string(Thumbnail(ThumbnailConfig{Src: "/p.png", Alt: "Drill", Size: ThumbnailSM}))
	mustContainS(t, got, `data-cui-comp="ui-thumbnail"`, "fui-thumbnail--sm", `src="/p.png"`, `alt="Drill"`, `loading="lazy"`)
}

func TestThumbnailRefusesUnsafeSrc(t *testing.T) {
	t.Parallel()
	for _, src := range []string{"", "javascript:alert(1)", "data:image/svg+xml,<svg onload=alert(1)>", "data:text/html,x"} {
		mustEq(t, Thumbnail(ThumbnailConfig{Src: src, Alt: "x"}), "")
	}
}

func TestVideoReservesItsBoxAndWaitsForPlay(t *testing.T) {
	t.Parallel()
	out := string(Video(VideoConfig{
		Sources: []VideoSource{{URL: "/v/intro.webm", Type: "video/webm"}, {URL: "/v/intro.mp4", Type: "video/mp4"}},
		Width:   1280, Height: 720,
		Poster: "/v/intro.jpg", Label: "Product tour",
		Tracks: []VideoTrack{{URL: "/v/intro.en.vtt", Lang: "en", Label: "English", Default: true}},
	}))
	mustContainS(t, out, `data-cui-comp="ui-video"`, `controls`, `playsinline`, `width="1280"`, `height="720"`, `preload="none"`, `poster="/v/intro.jpg"`, `aria-label="Product tour"`, `src="/v/intro.webm"`, `type="video/webm"`, `src="/v/intro.mp4"`, `type="video/mp4"`, `kind="captions"`, `srclang="en"`, `label="English"`, `default`)
	mustTrue(t, strings.Index(out, "intro.webm") <= strings.Index(out, "intro.mp4"), "sources must keep the caller's order: %s", out)
	mustContainS(t, string(Video(VideoConfig{Sources: []VideoSource{{URL: "/v.mp4"}}, Width: 1, Height: 1, Eager: true})), `preload="metadata"`)
}

func TestVideoDropsUnsafeURLsAndKeepsItsOwnAttributes(t *testing.T) {
	t.Parallel()
	out := string(Video(VideoConfig{
		Sources: []VideoSource{{URL: "javascript:alert(1)"}, {URL: "/ok.mp4"}},
		Width:   16, Height: 9,
		Poster:     "javascript:alert(2)",
		Tracks:     []VideoTrack{{URL: "javascript:alert(3)"}},
		ExtraAttrs: html.Attrs{"preload": "auto", "poster": "/evil.png", "src": "/evil.mp4", "data-cui-x": "1", "Width": "1", "HEIGHT": "1", "Controls": "x", "title": "kept"},
	}))
	failIf(t, strings.Contains(out, "javascript:") || strings.Contains(out, "evil") || strings.Contains(out, "data-cui-x") || strings.Contains(out, "<track"), "SECURITY: an unsafe URL or a protected attribute reached the video: %s", out)
	if strings.Contains(out, `Width=`) || strings.Contains(out, `HEIGHT=`) || strings.Contains(out, `Controls=`) || !strings.Contains(out, `title="kept"`) {
		t.Errorf("a case variant of an owned attribute survived, or an unrelated extra was dropped: %s", out)
	}
	mustContainS(t, out, `src="/ok.mp4"`, `preload="none"`)
}

func TestVideoPanicsOnMissingRequiredFields(t *testing.T) {
	t.Parallel()
	for name, cfg := range map[string]VideoConfig{
		"no sources": {Width: 1, Height: 1},
		"no size":    {Sources: []VideoSource{{URL: "/v.mp4"}}},
		"bad kind":   {Sources: []VideoSource{{URL: "/v.mp4"}}, Width: 1, Height: 1, Tracks: []VideoTrack{{URL: "/t.vtt", Kind: "caption"}}},
	} {
		t.Run(name, func(t *testing.T) {
			mustPanic(t, func() { Video(cfg) })
		})
	}
}

func TestHighlightMarksLiteralsTypesAndCallsPerLanguage(t *testing.T) {
	t.Parallel()
	kw, typ, fn := func(s string) string { return spanOf("tk-kw", s) }, func(s string) string { return spanOf("tk-type", s) }, func(s string) string { return spanOf("tk-fn", s) }
	for _, tc := range []struct {
		lang, code string
		want       []string
	}{
		{"go", "x := true || nil == iota", []string{kw("true"), kw("nil"), kw("iota")}},
		{"ts", "const p: Promise<Record<string, Array<Foo>>> = new Widget()", []string{typ("Promise"), typ("Record"), typ("Array"), kw("new") + " " + fn("Widget")}},
		{"ts", "class Box extends Base {}", []string{kw("class") + " " + typ("Box"), kw("extends") + " " + typ("Base")}},
		{"sql", "CREATE TABLE t (id bigserial, n serial); SELECT count(x) FROM t", []string{typ("bigserial"), typ("serial"), fn("count") + "(x)"}},
		{"bash", "export A=1\nlocal b\nfunction f { return; }\nunset A", []string{kw("export"), kw("local"), kw("function"), kw("return"), kw("unset")}},
		{"go", `s := "a\"b` + "\n" + `t := "open`, []string{spanOf("tk-str", `&quot;a\&quot;b`), spanOf("tk-str", `&quot;open`)}},
	} {
		mustContainS(t, highlightJoined(tc.code, tc.lang), tc.want...)
	}
}

func TestContentOnlyMarkdownKeepsCodeAsWrittenUnderItsFilename(t *testing.T) {
	t.Parallel()
	const src = "```go title=\"main.go\"\nx := 1\n```\n\n```\nplain\n```\n"
	full := string(Markdown(MarkdownConfig{Source: src}))
	mustContainS(t, full, `<span class="fui-code-block__file">main.go</span>`, "fui-copy-btn", `<span class="tk-num">1</span>`)
	bare := string(Markdown(MarkdownConfig{Source: src, Ctx: searchmode.WithContentOnly(context.Background())}))
	mustContainS(t, bare, `<span>main.go</span> <pre tabindex="0"><code class="language-go"`, "x := 1\n</code></pre>", "<pre tabindex=\"0\"><code>plain\n</code></pre>")
	mustNotContainS(t, bare, "fui-code-block", "fui-copy-btn", "tk-num")
	untitled := string(Markdown(MarkdownConfig{Source: "```\nplain\n```\n", Ctx: searchmode.WithContentOnly(context.Background())}))
	mustContainS(t, untitled, "<pre tabindex=\"0\"><code>plain\n</code></pre>")
	mustNotContainS(t, untitled, "<span>")
}
