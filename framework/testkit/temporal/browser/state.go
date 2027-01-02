package browser

import "github.com/DonaldMurillo/gofastr/framework/testkit/temporal"

// ActionKind identifies the kind of browser interaction.
type ActionKind string

const (
	ActionClick      ActionKind = "click"
	ActionHover      ActionKind = "hover"
	ActionType       ActionKind = "type"
	ActionKey        ActionKind = "key"
	ActionScroll     ActionKind = "scroll"
	ActionViewport   ActionKind = "viewport"
	ActionBack       ActionKind = "back"
	ActionForward    ActionKind = "forward"
	ActionReload     ActionKind = "reload"
	ActionWait       ActionKind = "wait"
	ActionSubmitForm ActionKind = "submit_form"
)

// Action is one concrete browser interaction that can be executed, recorded,
// replayed, and shrunk.
type Action struct {
	Kind         ActionKind        `json:"kind"`
	Label        string            `json:"label,omitempty"`
	Tag          string            `json:"tag,omitempty"`
	Href         string            `json:"href,omitempty"`
	X            float64           `json:"x,omitempty"`
	Y            float64           `json:"y,omitempty"`
	DeltaY       float64           `json:"delta_y,omitempty"`
	Text         string            `json:"text,omitempty"`
	Key          string            `json:"key,omitempty"`
	Width        int               `json:"width,omitempty"`
	Height       int               `json:"height,omitempty"`
	FormIndex    int               `json:"form_index"`
	FormValues   map[string]string `json:"form_values,omitempty"`
	IsFormSubmit bool              `json:"is_form_submit,omitempty"`
	IsSPAForm    bool              `json:"is_spa_form,omitempty"`
}

// Target describes a visible, hit-tested DOM element discovered on the page.
type Target struct {
	Tag          string  `json:"tag"`
	Label        string  `json:"label,omitempty"`
	Href         string  `json:"href,omitempty"`
	X            float64 `json:"x"`
	Y            float64 `json:"y"`
	IsFormSubmit bool    `json:"is_form_submit,omitempty"`
}

// FormField describes an editable control inside a discovered HTML form.
type FormField struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	Required bool   `json:"required,omitempty"`
}

// FormTarget describes a visible HTML form with an enabled submit control.
type FormTarget struct {
	Index     int         `json:"index"`
	Action    string      `json:"action,omitempty"`
	Method    string      `json:"method,omitempty"`
	Label     string      `json:"label,omitempty"`
	IsSPAForm bool        `json:"is_spa_form,omitempty"`
	Fields    []FormField `json:"fields,omitempty"`
}

// HTTPError records an HTTP response with status >= 400 observed during a step.
type HTTPError struct {
	URL    string `json:"url"`
	Status int    `json:"status"`
}

// State is the observable browser state captured after Init and after each Apply.
type State struct {
	URL                   string         `json:"url"`
	Path                  string         `json:"path"`
	ContentType           string         `json:"content_type,omitempty"`
	Title                 string         `json:"title"`
	TimeOrigin            float64        `json:"time_origin"`
	HasRuntimeScript      bool           `json:"has_runtime_script"`
	RuntimeLoaded         bool           `json:"runtime_loaded"`
	DoubleAssertiveAlerts int            `json:"double_assertive_alerts"`
	OverflowPx            int            `json:"overflow_px"`
	ViewportWidth         int            `json:"viewport_width"`
	ViewportHeight        int            `json:"viewport_height"`
	ScrollHeight          int            `json:"scroll_height"`
	ScrollY               int            `json:"scroll_y"`
	HasFocusedInput       bool           `json:"has_focused_input"`
	LiveDOMNodes          int            `json:"live_dom_nodes"`
	DOMNodes              int            `json:"dom_nodes"`
	JSEventListeners      int            `json:"js_event_listeners"`
	JSHeapUsed            float64        `json:"js_heap_used"`
	BackCount             int            `json:"back_count"`
	ForwardCount          int            `json:"forward_count"`
	UncaughtExceptions    []string       `json:"uncaught_exceptions,omitempty"`
	ConsoleErrors         []string       `json:"console_errors,omitempty"`
	HTTPErrors            []HTTPError    `json:"http_errors,omitempty"`
	ClickTargets          []Target       `json:"click_targets,omitempty"`
	HoverTargets          []Target       `json:"hover_targets,omitempty"`
	FormTargets           []FormTarget   `json:"form_targets,omitempty"`
	MediaWidths           []int          `json:"media_widths,omitempty"`
	LastAction            *Action        `json:"last_action,omitempty"`
	RecoveredOffOrigin    bool           `json:"recovered_off_origin,omitempty"`
	FormDispatched        bool           `json:"form_dispatched,omitempty"`
	Custom                map[string]any `json:"custom,omitempty"`
}

// TraceSummary aggregates coverage and resource ceilings from a recorded browser run.
type TraceSummary struct {
	Paths        int
	Forms        int
	MaxListeners int
	MaxLiveDOM   int
}

// SummarizeTrace computes distinct visited paths, dispatched form submissions,
// and peak listener/DOM counts from tr.
func SummarizeTrace(tr temporal.Trace[State, Action]) TraceSummary {
	var out TraceSummary
	seen := make(map[string]bool)
	for _, s := range tr.Steps {
		if s.State.Path != "" {
			seen[s.State.Path] = true
		}
		if s.Action != nil && s.Action.Kind == ActionSubmitForm && s.State.FormDispatched {
			out.Forms++
		}
		out.MaxListeners = max(out.MaxListeners, s.State.JSEventListeners)
		out.MaxLiveDOM = max(out.MaxLiveDOM, s.State.LiveDOMNodes)
	}
	out.Paths = len(seen)
	return out
}
