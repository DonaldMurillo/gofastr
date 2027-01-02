package browser

import (
	"fmt"
	"strings"
	"sync/atomic"

	"github.com/DonaldMurillo/gofastr/framework/testkit/temporal"
)

var inputSamples = []string{
	"meridian",
	"ada@example.com",
	"42",
	"O'Connor & Co. <test>",
	"日本語テスト",
	"   ",
}

// Clicks generates click actions for every visible hit-tested target in st.
func Clicks() temporal.Generator[State, Action] {
	return func(st State) temporal.Tree[Action] {
		acts := make([]Action, 0, len(st.ClickTargets))
		for _, t := range st.ClickTargets {
			acts = append(acts, Action{
				Kind:         ActionClick,
				Tag:          t.Tag,
				Label:        t.Label,
				Href:         t.Href,
				X:            t.X,
				Y:            t.Y,
				IsFormSubmit: t.IsFormSubmit,
			})
		}
		return temporal.Leaves(acts...)
	}
}

// Hovers generates hover actions for visible hover targets in st.
func Hovers() temporal.Generator[State, Action] {
	return func(st State) temporal.Tree[Action] {
		acts := make([]Action, 0, len(st.HoverTargets))
		for _, t := range st.HoverTargets {
			acts = append(acts, Action{
				Kind:  ActionHover,
				Tag:   t.Tag,
				Label: t.Label,
				X:     t.X,
				Y:     t.Y,
			})
		}
		return temporal.Leaves(acts...)
	}
}

// Inputs generates text insertions and navigation keys when a text input is focused.
func Inputs() temporal.Generator[State, Action] {
	return func(st State) temporal.Tree[Action] {
		if !st.HasFocusedInput {
			return temporal.Empty[Action]()
		}
		acts := make([]Action, 0, len(inputSamples)+3)
		for _, s := range inputSamples {
			acts = append(acts, Action{Kind: ActionType, Text: s})
		}
		acts = append(acts,
			Action{Kind: ActionKey, Key: "Escape"},
			Action{Kind: ActionKey, Key: "Backspace"},
			Action{Kind: ActionKey, Key: "Tab"},
		)
		return temporal.Leaves(acts...)
	}
}

// Scroll generates mouse-wheel scrolling down or back up when the page overflows vertically.
func Scroll() temporal.Generator[State, Action] {
	return func(st State) temporal.Tree[Action] {
		if st.ScrollHeight <= st.ViewportHeight+8 {
			return temporal.Empty[Action]()
		}
		cx := float64(st.ViewportWidth) / 2
		cy := float64(st.ViewportHeight) / 2
		var acts []Action
		if st.ScrollY+st.ViewportHeight < st.ScrollHeight-4 {
			acts = append(acts, Action{Kind: ActionScroll, X: cx, Y: cy, DeltaY: 320})
		}
		if st.ScrollY > 4 {
			acts = append(acts, Action{Kind: ActionScroll, X: cx, Y: cy, DeltaY: -320})
		}
		return temporal.Leaves(acts...)
	}
}

// Viewports resizes the viewport around stylesheet media-query width breakpoints.
func Viewports() temporal.Generator[State, Action] {
	return func(st State) temporal.Tree[Action] {
		if len(st.MediaWidths) == 0 {
			return temporal.Empty[Action]()
		}
		seen := make(map[int]bool, len(st.MediaWidths)*3)
		acts := make([]Action, 0, len(st.MediaWidths)*3)
		for _, bp := range st.MediaWidths {
			for _, w := range []int{bp - 1, bp, bp + 1} {
				if w >= 360 && w <= 1440 && w != st.ViewportWidth && !seen[w] {
					seen[w] = true
					acts = append(acts, Action{Kind: ActionViewport, Width: w, Height: st.ViewportHeight})
				}
			}
		}
		return temporal.Leaves(acts...)
	}
}

// Navigation generates browser Back, Forward, and Reload actions.
func Navigation() temporal.Generator[State, Action] {
	return func(st State) temporal.Tree[Action] {
		var acts []Action
		if st.BackCount > 0 {
			acts = append(acts, Action{Kind: ActionBack})
		}
		if st.ForwardCount > 0 {
			acts = append(acts, Action{Kind: ActionForward})
		}
		if st.LastAction == nil || st.LastAction.Kind != ActionReload {
			acts = append(acts, Action{Kind: ActionReload})
		}
		return temporal.Leaves(acts...)
	}
}

// WaitOnce generates a short wait unless the immediately preceding action was a wait.
func WaitOnce() temporal.Generator[State, Action] {
	return func(st State) temporal.Tree[Action] {
		if st.LastAction != nil && st.LastAction.Kind == ActionWait {
			return temporal.Empty[Action]()
		}
		return temporal.Leaf(Action{Kind: ActionWait})
	}
}

// DefaultActions returns the standard weighted exploration generator for web UIs.
func DefaultActions() temporal.Generator[State, Action] {
	return temporal.Weighted(
		temporal.WeightedEntry[State, Action]{Weight: 100, Generator: Clicks()},
		temporal.WeightedEntry[State, Action]{Weight: 40, Generator: Inputs()},
		temporal.WeightedEntry[State, Action]{Weight: 30, Generator: Scroll()},
		temporal.WeightedEntry[State, Action]{Weight: 20, Generator: Hovers()},
		temporal.WeightedEntry[State, Action]{Weight: 15, Generator: Viewports()},
		temporal.WeightedEntry[State, Action]{Weight: 10, Generator: Navigation()},
		temporal.WeightedEntry[State, Action]{Weight: 5, Generator: WaitOnce()},
	)
}

func formValueForField(f FormField, seq int64, hostile bool) string {
	if hostile {
		return hostileFormValue(f, seq)
	}
	if v, ok := typedFormValue(f.Type, seq); ok {
		return v
	}
	name := strings.ToLower(f.Name)
	switch {
	case strings.Contains(name, "email"):
		return fmt.Sprintf("temporal-%d@example.com", seq)
	case strings.Contains(name, "amount") || strings.Contains(name, "price") || strings.Contains(name, "cents"):
		return "1250"
	case strings.Contains(name, "url"):
		return "https://example.com/hook"
	default:
		return fmt.Sprintf("Temporal Item %d", seq)
	}
}

func hostileFormValue(f FormField, seq int64) string {
	switch f.Type {
	case "email":
		return fmt.Sprintf("xss+%d@example.com", seq)
	case "date":
		return "2027-02-28"
	case "datetime-local":
		return "2027-02-28T23:59"
	case "time":
		return "23:59"
	case "month":
		return "2027-02"
	case "week":
		return "2027-W08"
	case "color":
		return "#000000"
	case "range", "number":
		return "0"
	case "tel":
		return "555-0100"
	case "url":
		return "https://example.com/edge?q=1"
	case "checkbox":
		return "false"
	case "radio":
		return ""
	}
	name := strings.ToLower(f.Name)
	switch {
	case strings.Contains(name, "email"):
		return fmt.Sprintf("xss+%d@example.com", seq)
	case strings.Contains(name, "amount") || strings.Contains(name, "price") || strings.Contains(name, "cents"):
		return "0"
	case strings.Contains(name, "url"):
		return "https://example.com/edge?q=1"
	default:
		return fmt.Sprintf("O'Connor <b>%d</b>", seq)
	}
}

func typedFormValue(fieldType string, seq int64) (string, bool) {
	switch fieldType {
	case "checkbox":
		return "true", true
	case "radio":
		return "", true
	case "email":
		return fmt.Sprintf("temporal-%d@example.com", seq), true
	case "date":
		return "2027-01-15", true
	case "datetime-local":
		return "2027-01-15T10:30", true
	case "time":
		return "09:30", true
	case "month":
		return "2027-01", true
	case "week":
		return "2027-W03", true
	case "color":
		return "#2563eb", true
	case "range":
		return "50", true
	case "tel":
		return "555-0100", true
	case "number":
		return "1250", true
	case "url":
		return "https://example.com/hook", true
	case "password":
		return "TemporalPass!123", true
	default:
		return "", false
	}
}

// SubmitForms generates complete multi-field form submissions (both valid and
// special-character payloads) for visible forms discovered in st.
func SubmitForms() temporal.Generator[State, Action] {
	var seq atomic.Int64
	return func(st State) temporal.Tree[Action] {
		acts := make([]Action, 0, len(st.FormTargets)*2)
		for _, f := range st.FormTargets {
			n := seq.Add(1)
			validVals := make(map[string]string, len(f.Fields))
			hostileVals := make(map[string]string, len(f.Fields))
			for _, fld := range f.Fields {
				validVals[fld.Name] = formValueForField(fld, n, false)
				hostileVals[fld.Name] = formValueForField(fld, n, true)
			}
			acts = append(acts,
				Action{Kind: ActionSubmitForm, Label: f.Label + " (valid)", Href: f.Action, FormIndex: f.Index, FormValues: validVals, IsSPAForm: f.IsSPAForm},
				Action{Kind: ActionSubmitForm, Label: f.Label + " (edge)", Href: f.Action, FormIndex: f.Index, FormValues: hostileVals, IsSPAForm: f.IsSPAForm},
			)
		}
		return temporal.Leaves(acts...)
	}
}

// DefaultActionsWithForms combines [DefaultActions] with [SubmitForms] so
// autonomous runs exercise end-to-end form mutations as well as navigation.
func DefaultActionsWithForms() temporal.Generator[State, Action] {
	return temporal.Weighted(
		temporal.WeightedEntry[State, Action]{Weight: 100, Generator: DefaultActions()},
		temporal.WeightedEntry[State, Action]{Weight: 35, Generator: SubmitForms()},
	)
}
