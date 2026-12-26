package ui

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
)

func TestProgressStepsRequiresAtLeastOneStep(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Fatal("ProgressSteps without Steps should panic")
		}
	}()
	ProgressSteps(ProgressStepsConfig{})
}

func TestProgressStepsRendersOLWithNav(t *testing.T) {
	t.Parallel()
	h := string(ProgressSteps(ProgressStepsConfig{
		Steps: []ProgressStep{{Label: "A"}, {Label: "B"}},
	}))
	if !strings.Contains(h, "<nav") {
		t.Errorf("ProgressSteps should wrap in <nav>:\n%s", h)
	}
	if !strings.Contains(h, "<ol") {
		t.Errorf("ProgressSteps inner list should be <ol>:\n%s", h)
	}
	if !strings.Contains(h, `aria-label="Progress"`) {
		t.Errorf("nav should default aria-label=Progress:\n%s", h)
	}
}

func TestProgressStepsCurrentEmitsAriaCurrent(t *testing.T) {
	t.Parallel()
	h := string(ProgressSteps(ProgressStepsConfig{
		Steps: []ProgressStep{
			{Label: "Done", Status: ProgressStepComplete},
			{Label: "Now", Status: ProgressStepCurrent},
			{Label: "Later"},
		},
	}))
	if !strings.Contains(h, `aria-current="step"`) {
		t.Errorf("current step should have aria-current=step:\n%s", h)
	}
	if !strings.Contains(h, `data-state="current"`) {
		t.Errorf("current step should have modifier class:\n%s", h)
	}
	if !strings.Contains(h, `data-state="done"`) {
		t.Errorf("complete step should have modifier class:\n%s", h)
	}
}

func TestProgressStepsCompleteWithHrefIsLink(t *testing.T) {
	t.Parallel()
	h := string(ProgressSteps(ProgressStepsConfig{
		Steps: []ProgressStep{
			{Label: "Done", Status: ProgressStepComplete, Href: "/back"},
			{Label: "Now", Status: ProgressStepCurrent},
		},
	}))
	if !strings.Contains(h, `href="/back"`) {
		t.Errorf("complete + Href should render an <a>:\n%s", h)
	}
}

// Complete steps and the immediate next upcoming step after the
// current step honor Href; the current step and later upcoming steps
// ignore it so users can step back or advance one step without skipping.
func TestProgressStepsLinksCompleteAndNextStepOnly(t *testing.T) {
	t.Parallel()
	h := string(ProgressSteps(ProgressStepsConfig{
		Steps: []ProgressStep{
			{Label: "Done", Status: ProgressStepComplete, Href: "/back"},
			{Label: "Now", Status: ProgressStepCurrent, Href: "/current"},
			{Label: "Next", Href: "/next"},
			{Label: "Later", Href: "/later"},
		},
	}))
	if !strings.Contains(h, `href="/back"`) {
		t.Errorf("complete + Href should render an <a>:\n%s", h)
	}
	if !strings.Contains(h, `href="/next"`) {
		t.Errorf("immediate next upcoming step + Href should render an <a>:\n%s", h)
	}
	if strings.Contains(h, `href="/current"`) {
		t.Errorf("current step's Href should be ignored:\n%s", h)
	}
	if strings.Contains(h, `href="/later"`) {
		t.Errorf("a later upcoming step's Href became an anchor:\n%s", h)
	}
	if n := strings.Count(h, "<a "); n != 2 {
		t.Errorf("expected exactly two anchors (complete + next), got %d:\n%s", n, h)
	}
}

func TestProgressStepsVerticalOrientation(t *testing.T) {
	t.Parallel()
	h := string(ProgressSteps(ProgressStepsConfig{
		Orientation: ProgressStepsVertical,
		Steps:       []ProgressStep{{Label: "A"}},
	}))
	if !strings.Contains(h, "fui-progress-steps--vertical") {
		t.Errorf("Vertical orientation should add modifier class:\n%s", h)
	}
}

func TestProgressStepsRejectsUnknownStatus(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Fatal("ProgressSteps with unknown Status should panic")
		}
	}()
	ProgressSteps(ProgressStepsConfig{
		Steps: []ProgressStep{{Label: "x", Status: ProgressStepStatus("bogus")}},
	})
}

// ExtraAttrs land on the <nav> root but never override what the
// component owns (#262): aria-label keeps its framework value; class
// and data-cui-* case-variants are dropped.
func TestProgressStepsExtraAttrsCannotOverrideOwned(t *testing.T) {
	t.Parallel()
	h := string(ProgressSteps(ProgressStepsConfig{
		Label: "Checkout", Class: "mine",
		Steps: []ProgressStep{{Label: "A"}},
		ExtraAttrs: map[string]string{
			"data-test": "hook", "aria-label": "evil", "Class": "evil", "data-cui-comp": "spoof",
		},
	}))
	root := h[:strings.Index(h, ">")+1]
	for _, banned := range []string{"evil", "spoof"} {
		if strings.Contains(root, banned) {
			t.Errorf("owned attr overridden by ExtraAttrs (%q):\n%s", banned, root)
		}
	}
	for _, want := range []string{
		`data-test="hook"`, `aria-label="Checkout"`, `class="fui-progress-steps mine"`,
	} {
		if !strings.Contains(root, want) {
			t.Errorf("nav missing %q:\n%s", want, root)
		}
	}
}

// The vertical connector spans from each item's marker centre down to
// the next item's marker centre so multi-line hints never detach the
// line from the circles.
func TestProgressStepsVerticalConnectorGeometry(t *testing.T) {
	t.Parallel()
	css := progressStepsCSS(style.Theme{})
	i := strings.Index(css, ".fui-progress-steps--vertical .fui-progress-steps__item:not(:last-child)::after")
	if i < 0 {
		t.Fatalf("the vertical connector rule is gone:\n%s", css)
	}
	rule := css[i:]
	rule = rule[:strings.Index(rule, "}")]
	for _, want := range []string{
		"inset-inline-start: calc(var(--ui-progress-steps-marker-size, 28px) / 2 - var(--stroke-thick, 2px) / 2)",
		"top: calc(var(--ui-progress-steps-marker-size, 28px) / 2)",
		"bottom: calc(-1 * var(--spacing-md, 8px) - var(--ui-progress-steps-marker-size, 28px) / 2)",
		"width: var(--stroke-thick, 2px)",
	} {
		if !strings.Contains(rule, want) {
			t.Errorf("the vertical connector lost %q:\n%s", want, rule)
		}
	}
}

// An upcoming step before the current one stays upcoming. The
// primitive derives "done" for every step before Current, so the
// adapter names each state explicitly instead of leaning on that.
func TestProgressStepsUpcomingBeforeCurrentIsTodo(t *testing.T) {
	t.Parallel()
	h := string(ProgressSteps(ProgressStepsConfig{
		Steps: []ProgressStep{
			{Label: "Skipped"},
			{Label: "Now", Status: ProgressStepCurrent},
		},
	}))
	first := h[:strings.Index(h, "Now")]
	if !strings.Contains(first, `data-state="todo"`) || strings.Contains(first, `data-state="done"`) || strings.Contains(first, "✓") {
		t.Errorf("the upcoming step before the current one rendered as done:\n%s", first)
	}
}
