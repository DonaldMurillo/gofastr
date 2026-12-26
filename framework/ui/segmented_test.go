package ui

import (
	"strconv"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
)

func TestSegmentedControlBasic(t *testing.T) {
	t.Parallel()
	out := string(SegmentedControl(SegmentedControlConfig{
		Name:  "view",
		Label: "View mode",
		Options: []SegmentedOption{
			{Label: "Day", Value: "day"},
			{Label: "Week", Value: "week"},
			{Label: "Month", Value: "month"},
		},
	}))
	wants := []string{
		`role="radiogroup"`,
		`aria-label="View mode"`,
		`type="radio"`,
		`name="view"`,
		`value="day"`,
		`value="week"`,
		`value="month"`,
		`checked`,
		`fui-segmented__indicator`,
		`data-count="3"`, // on the wrapper, picks the per-count minimum width
		`for="view--0"`,
	}
	for _, w := range wants {
		if !strings.Contains(out, w) {
			t.Errorf("SegmentedControl missing %q\nout: %s", w, out)
		}
	}
}

// inputTagFor returns the substring spanning a single <input ...> tag
// containing the literal value="<val>", used by tests to assert per-input attrs.
func inputTagFor(html, val string) string {
	for seg := range strings.SplitSeq(html, "<input") {
		if !strings.Contains(seg, `value="`+val+`"`) {
			continue
		}
		before, _, ok := strings.Cut(seg, ">")
		if !ok {
			continue
		}
		return before
	}
	return ""
}

func TestSegmentedControlSelected(t *testing.T) {
	t.Parallel()
	out := string(SegmentedControl(SegmentedControlConfig{
		Name:     "view",
		Label:    "View mode",
		Selected: "week",
		Options: []SegmentedOption{
			{Label: "Day", Value: "day"},
			{Label: "Week", Value: "week"},
		},
	}))
	weekTag := inputTagFor(out, "week")
	dayTag := inputTagFor(out, "day")
	if weekTag == "" || dayTag == "" {
		t.Fatalf("missing options, got: %s", out)
	}
	if !strings.Contains(weekTag, "checked") {
		t.Errorf("expected week to be checked, got tag: %s", weekTag)
	}
	if strings.Contains(dayTag, "checked") {
		t.Errorf("did not expect day to be checked, got tag: %s", dayTag)
	}
}

// A Selected no segment lists used to check the first segment, so the
// form submitted a value nobody chose. No segment can draw the value,
// so none is checked and the group submits nothing; an empty Selected
// still starts on the first segment.
func TestSegmentedUnlistedChecksNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ sel, want string }{{"garbage", ""}, {"", "day"}} {
		out := string(SegmentedControl(SegmentedControlConfig{
			Name:     "view",
			Label:    "View mode",
			Selected: tc.sel,
			Options: []SegmentedOption{
				{Label: "Day", Value: "day"},
				{Label: "Week", Value: "week"},
			},
		}))
		for _, v := range []string{"day", "week"} {
			if got := strings.Contains(inputTagFor(out, v), "checked"); got != (v == tc.want) {
				t.Errorf("Selected %q: %s checked = %v, want %v: %s", tc.sel, v, got, v == tc.want, inputTagFor(out, v))
			}
		}
	}
}

func TestSegmentedControlRPC(t *testing.T) {
	t.Parallel()
	out := string(SegmentedControl(SegmentedControlConfig{
		Name:      "view",
		Label:     "View mode",
		RPCPath:   "/views/set",
		RPCSignal: "current-view",
		Options: []SegmentedOption{
			{Label: "Day", Value: "day"},
			{Label: "Week", Value: "week"},
		},
	}))
	for _, w := range []string{
		`data-cui-rpc="/views/set"`,
		`data-cui-rpc-method="POST"`,
		`data-cui-rpc-signal="current-view"`,
	} {
		if !strings.Contains(out, w) {
			t.Errorf("missing %q in: %s", w, out)
		}
	}
}

func TestSegmentedDisabledOptionDoesNotHoverHighlight(t *testing.T) {
	t.Parallel()
	css := segmentedCSS(style.Theme{})
	want := `.fui-segmented__option:not(:has(.fui-segmented__input:disabled)):hover`
	if !strings.Contains(css, want) {
		t.Errorf("segmentedCSS must exclude disabled segments from hover highlight (%q):\n%s", want, css)
	}
}

// TestSegmentedControlRPCCarriesSelectionContract is the Go half of #194:
// when RPCPath is set, EVERY option's <input> must carry name + value +
// data-cui-rpc together. The runtime serializes new FormData(radio.form) for a
// form control (core-ui/runtime/segmented_rpc_e2e_test.go proves that path),
// which only carries the chosen segment if the radio has a name and value to
// submit. A radio missing name/value would post an empty selection even after
// the rpc.js fix: this pins the markup half of the contract.
func TestSegmentedControlRPCCarriesSelectionContract(t *testing.T) {
	t.Parallel()
	out := string(SegmentedControl(SegmentedControlConfig{
		Name:      "view",
		Label:     "View mode",
		RPCPath:   "/views/set",
		RPCSignal: "current-view",
		Options: []SegmentedOption{
			{Label: "Day", Value: "day"},
			{Label: "Week", Value: "week"},
			{Label: "Month", Value: "month"},
		},
	}))
	for _, val := range []string{"day", "week", "month"} {
		tag := inputTagFor(out, val)
		if tag == "" {
			t.Errorf("option value=%q missing its <input> tag", val)
			continue
		}
		for _, want := range []string{
			`name="view"`,               // the form-submit name the handler reads
			`value="` + val + `"`,       // the segment's submit value
			`data-cui-rpc="/views/set"`, // the dispatch trigger
			`data-cui-rpc-signal="current-view"`,
			`data-cui-rpc-method="POST"`,
		} {
			if !strings.Contains(tag, want) {
				t.Errorf("radio value=%q missing %q in tag: %s", val, want, tag)
			}
		}
	}
}

func TestSegmentedControlDisabled(t *testing.T) {
	t.Parallel()
	out := string(SegmentedControl(SegmentedControlConfig{
		Name:  "x",
		Label: "x",
		Options: []SegmentedOption{
			{Label: "A", Value: "a"},
			{Label: "B", Value: "b", Disabled: true},
		},
	}))
	bTag := inputTagFor(out, "b")
	if !strings.Contains(bTag, "disabled") {
		t.Errorf("expected disabled on B option, got tag: %s", bTag)
	}
}

func TestSegmentedControlPanics(t *testing.T) {
	t.Parallel()
	cases := []func(){
		func() {
			SegmentedControl(SegmentedControlConfig{Name: "x", Options: []SegmentedOption{{Label: "A", Value: "a"}}})
		}, // < 2 options
		func() {
			SegmentedControl(SegmentedControlConfig{Options: []SegmentedOption{{Label: "A", Value: "a"}, {Label: "B", Value: "b"}}})
		}, // no Name
		func() {
			SegmentedControl(SegmentedControlConfig{Name: "x", Options: []SegmentedOption{{Label: "", Value: "a"}, {Label: "B", Value: "b"}}})
		}, // empty Label
	}
	for i, fn := range cases {
		t.Run("case-"+strconv.Itoa(i), func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Error("expected panic")
				}
			}()
			fn()
		})
	}
}

func TestSegmentedExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := SegmentedControl(SegmentedControlConfig{
		Name:    "view",
		Options: []SegmentedOption{{Label: "A", Value: "a"}, {Label: "B", Value: "b"}},
		ExtraAttrs: map[string]string{
			"data-test": "hook",
		},
	})
	root := string(h)[:strings.Index(string(h), ">")+1]
	if !strings.Contains(root, `data-test="hook"`) {
		t.Errorf("SegmentedControl root missing data-test:\n%s", root)
	}
}
