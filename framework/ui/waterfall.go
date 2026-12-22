package ui

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core-ui/urlsafe"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
)

// WaterfallTone names the color a step's bar takes.
type WaterfallTone string

const (
	WaterfallNeutral WaterfallTone = ""
	// WaterfallInfo marks a database or storage step.
	WaterfallInfo WaterfallTone = "info"
	// WaterfallSuccess marks a background job or queue step.
	WaterfallSuccess WaterfallTone = "success"
	// WaterfallWarning marks a slow or outbound external step.
	WaterfallWarning WaterfallTone = "warning"
	// WaterfallDanger marks a failed step.
	WaterfallDanger WaterfallTone = "danger"
)

const waterfallMaxDepth = 6

// WaterfallStep is one row.
type WaterfallStep struct {
	// Label names the step. Required.
	Label string
	// Detail is a muted line under the label: the query, the URL.
	Detail string
	// Start is when the step began, from the start of the whole.
	Start time.Duration
	Dur   time.Duration
	// Depth indents the label, up to six levels.
	Depth int
	Tone  WaterfallTone
	// Note says in words what Tone says in color ("Failed", "Slow", "SQL").
	Note string
	// Href, when set, turns the step's label into a link (e.g., to select
	// that span in an inspector pane).
	Href string
	// Selected highlights the active step row.
	Selected bool
}

// WaterfallConfig configures a Waterfall.
type WaterfallConfig struct {
	// Label is the table's visually hidden caption. Required.
	Label string
	// Total is the time axis's width; zero takes the latest step end.
	Total time.Duration
	Steps []WaterfallStep

	ID    string
	Class string
	// ExtraAttrs go on the root, less class, id and data-cui-*.
	ExtraAttrs html.Attrs
	// Ctx sets the locale of headings and durations; nil is English.
	Ctx context.Context
}

var waterfallTones = []WaterfallTone{WaterfallNeutral, WaterfallInfo, WaterfallSuccess, WaterfallWarning, WaterfallDanger}

// DurationText writes d as a latency ("412 µs", "3.1 ms", "1.24 s") in
// ctx's locale. A negative d reads as zero.
func DurationText(ctx context.Context, d time.Duration) string {
	d = max(d, 0)
	switch {
	case d < time.Millisecond:
		return i18nui.DurationMicros.Text(ctx, map[string]any{"n": i18n.Number(ctx, d.Microseconds())})
	case d < time.Second:
		return i18nui.DurationMillis.Text(ctx, map[string]any{"n": i18n.Number(ctx, float64(d.Microseconds())/1e3, i18n.MaxFraction(1))})
	default:
		return i18nui.DurationSeconds.Text(ctx, map[string]any{"n": i18n.Number(ctx, d.Seconds(), i18n.MaxFraction(2))})
	}
}

// Waterfall renders the steps of one piece of work as a table with a bar
// per step on a shared time axis.
func Waterfall(cfg WaterfallConfig) render.HTML {
	total := waterfallTotal(cfg)
	if len(cfg.Steps) == 0 {
		return chartEmpty(cfg.Ctx, cfg.ID, "", cfg.Class, i18nui.WaterfallEmpty.Text(cfg.Ctx), cfg.ExtraAttrs)
	}
	total = max(total, time.Nanosecond)

	var sb strings.Builder
	writeWaterfallHead(&sb, cfg.Ctx, cfg.Label)
	for _, s := range cfg.Steps {
		writeWaterfallRow(&sb, cfg.Ctx, s, total)
	}
	sb.WriteString(`</tbody></table>`)

	return waterfallStyle.WrapHTML(render.Tag("div", waterfallRootAttrs(cfg), render.HTML(sb.String())))
}

func waterfallTotal(cfg WaterfallConfig) time.Duration {
	if cfg.Label == "" {
		panic("ui: Waterfall needs a Label")
	}
	total := max(cfg.Total, 0)
	for _, s := range cfg.Steps {
		if s.Label == "" {
			panic("ui: Waterfall step needs a Label")
		}
		if !slices.Contains(waterfallTones, s.Tone) {
			panic("ui: Waterfall step needs one of the WaterfallTone constants, got " + strconv.Quote(string(s.Tone)))
		}
		if cfg.Total <= 0 {
			total = max(total, max(s.Start, 0)+max(s.Dur, 0))
		}
	}
	return total
}

func writeWaterfallHead(sb *strings.Builder, ctx context.Context, label string) {
	sb.WriteString(`<table data-cui-internal="" class="fui-waterfall__table"><caption class="fui-waterfall__caption">`)
	sb.WriteString(string(render.Text(label)))
	sb.WriteString(`</caption><thead><tr><th scope="col">`)
	sb.WriteString(string(render.Text(i18nui.WaterfallStep.Text(ctx))))
	sb.WriteString(`</th><th scope="col" class="fui-waterfall__num fui-waterfall__start">`)
	sb.WriteString(string(render.Text(i18nui.WaterfallStart.Text(ctx))))
	sb.WriteString(`</th><th scope="col" class="fui-waterfall__num">`)
	sb.WriteString(string(render.Text(i18nui.WaterfallTook.Text(ctx))))
	sb.WriteString(`</th><th scope="col" class="fui-waterfall__lane"><span class="fui-waterfall__caption">`)
	sb.WriteString(string(render.Text(i18nui.WaterfallTimeline.Text(ctx))))
	sb.WriteString(`</span></th></tr></thead><tbody>`)
}

func writeWaterfallRow(sb *strings.Builder, ctx context.Context, s WaterfallStep, total time.Duration) {
	const axis, minBar = 1000.0, 4.0
	start, dur := max(s.Start, 0), max(s.Dur, 0)
	w := min(max(float64(dur)/float64(total)*axis, minBar), axis)
	x := min(float64(start)/float64(total)*axis, axis-w)

	if s.Selected {
		sb.WriteString(`<tr class="fui-waterfall__row--selected" aria-current="true"><th scope="row" class="fui-waterfall__step fui-waterfall__step--d`)
	} else {
		sb.WriteString(`<tr><th scope="row" class="fui-waterfall__step fui-waterfall__step--d`)
	}
	href := urlsafe.CleanAnchor(s.Href)
	sb.WriteString(strconv.Itoa(min(max(s.Depth, 0), waterfallMaxDepth)))
	sb.WriteString(`"><span class="fui-waterfall__name">`)
	if href != "" {
		sb.WriteString(`<a class="fui-waterfall__link" href="`)
		sb.WriteString(render.Escape(href))
		sb.WriteString(`">`)
		sb.WriteString(string(render.Text(s.Label)))
		sb.WriteString(`</a>`)
	} else {
		sb.WriteString(string(render.Text(s.Label)))
	}
	writeWaterfallNote(sb, s.Note, s.Tone)
	sb.WriteString(`</span>`)
	if s.Detail != "" {
		sb.WriteString(`<span class="fui-waterfall__detail">`)
		sb.WriteString(string(render.Text(s.Detail)))
		sb.WriteString(`</span>`)
	}
	sb.WriteString(`</th><td class="fui-waterfall__num fui-waterfall__start">`)
	sb.WriteString(string(render.Text(DurationText(ctx, start))))
	sb.WriteString(`</td><td class="fui-waterfall__num">`)
	writeWaterfallDuration(sb, ctx, dur, href)
	sb.WriteString(`</td><td class="fui-waterfall__lane">`)
	writeWaterfallBar(sb, s, href, x, w)
	sb.WriteString(`</td></tr>`)
}

func writeWaterfallNote(sb *strings.Builder, note string, tone WaterfallTone) {
	if note == "" {
		return
	}
	sb.WriteString(` <span class="fui-waterfall__note`)
	if tone != WaterfallNeutral {
		sb.WriteString(` fui-waterfall__note--`)
		sb.WriteString(string(tone))
	}
	sb.WriteString(`">`)
	sb.WriteString(string(render.Text(note)))
	sb.WriteString(`</span>`)
}

func writeWaterfallDuration(sb *strings.Builder, ctx context.Context, dur time.Duration, href string) {
	text := string(render.Text(DurationText(ctx, dur)))
	if href == "" {
		sb.WriteString(text)
		return
	}
	sb.WriteString(`<a class="fui-waterfall__link" href="`)
	sb.WriteString(render.Escape(href))
	sb.WriteString(`">`)
	sb.WriteString(text)
	sb.WriteString(`</a>`)
}

func writeWaterfallBar(sb *strings.Builder, s WaterfallStep, href string, x, w float64) {
	if href != "" {
		sb.WriteString(`<a class="fui-waterfall__link" href="`)
		sb.WriteString(render.Escape(href))
		sb.WriteString(`" aria-label="`)
		sb.WriteString(render.Escape(s.Label))
		sb.WriteString(`">`)
	}
	sb.WriteString(`<svg aria-hidden="true" focusable="false" class="fui-waterfall__svg" xmlns="http://www.w3.org/2000/svg" viewBox="0 0 1000 10" preserveAspectRatio="none"><rect class="fui-waterfall__track" x="0" y="0" width="1000" height="10"/><rect class="fui-waterfall__bar`)
	if s.Tone != WaterfallNeutral {
		sb.WriteString(` fui-waterfall__bar--`)
		sb.WriteString(string(s.Tone))
	}
	sb.WriteString(`" x="`)
	sb.WriteString(ftoa(x))
	sb.WriteString(`" y="0" width="`)
	sb.WriteString(ftoa(w))
	sb.WriteString(`" height="10"/></svg>`)
	if href != "" {
		sb.WriteString(`</a>`)
	}
}

func waterfallRootAttrs(cfg WaterfallConfig) html.Attrs {
	attrs := html.SafeExtraAttrs(cfg.ExtraAttrs)
	if attrs == nil {
		attrs = html.Attrs{}
	}
	cls := "fui-waterfall"
	if cfg.Class != "" {
		cls += " " + cfg.Class
	}
	attrs["class"] = cls
	if cfg.ID != "" {
		attrs["id"] = cfg.ID
	}
	return attrs
}

var waterfallStyle = registry.RegisterStyle("ui-waterfall", waterfallCSS)

func waterfallCSS(_ style.Theme) string {
	return `[data-cui-comp="ui-waterfall"] {
  container-type: inline-size;
  font-size: var(--text-sm, 0.875rem);
}
[data-cui-comp="ui-waterfall"] .fui-waterfall__table {
  inline-size: 100%;
  border-collapse: collapse;
  table-layout: fixed;
}
[data-cui-comp="ui-waterfall"] .fui-waterfall__caption {
  position: absolute;
  inline-size: 1px;
  block-size: 1px;
  padding: 0;
  margin: -1px;
  overflow: clip;
  clip-path: inset(50%);
  white-space: nowrap;
}
[data-cui-comp="ui-waterfall"] th,
[data-cui-comp="ui-waterfall"] td {
  padding: var(--spacing-sm, 4px) var(--spacing-md, 8px);
  border-bottom: var(--stroke-thin, 1px) solid var(--color-border, #E4E4E7);
  text-align: start;
  vertical-align: middle;
}
[data-cui-comp="ui-waterfall"] tbody tr:last-child > * { border-bottom: none; }
[data-cui-comp="ui-waterfall"] thead th {
  font-weight: var(--font-weight-medium);
  color: var(--color-text-muted, #52525B);
}
[data-cui-comp="ui-waterfall"] .fui-waterfall__num {
  inline-size: var(--ui-waterfall-num-width, 6.5rem);
  text-align: end;
  white-space: nowrap;
  font-variant-numeric: tabular-nums;
}
[data-cui-comp="ui-waterfall"] .fui-waterfall__lane {
  inline-size: var(--ui-waterfall-lane, 45%);
}
[data-cui-comp="ui-waterfall"] .fui-waterfall__step {
  font-weight: var(--font-weight-medium);
  color: var(--color-text, #09090B);
  overflow-wrap: anywhere;
}
[data-cui-comp="ui-waterfall"] .fui-waterfall__step--d1 { padding-inline-start: calc(var(--spacing-md, 8px) + var(--ui-waterfall-indent, var(--spacing-lg, 16px))); }
[data-cui-comp="ui-waterfall"] .fui-waterfall__step--d2 { padding-inline-start: calc(var(--spacing-md, 8px) + 2 * var(--ui-waterfall-indent, var(--spacing-lg, 16px))); }
[data-cui-comp="ui-waterfall"] .fui-waterfall__step--d3 { padding-inline-start: calc(var(--spacing-md, 8px) + 3 * var(--ui-waterfall-indent, var(--spacing-lg, 16px))); }
[data-cui-comp="ui-waterfall"] .fui-waterfall__step--d4 { padding-inline-start: calc(var(--spacing-md, 8px) + 4 * var(--ui-waterfall-indent, var(--spacing-lg, 16px))); }
[data-cui-comp="ui-waterfall"] .fui-waterfall__step--d5 { padding-inline-start: calc(var(--spacing-md, 8px) + 5 * var(--ui-waterfall-indent, var(--spacing-lg, 16px))); }
[data-cui-comp="ui-waterfall"] .fui-waterfall__step--d6 { padding-inline-start: calc(var(--spacing-md, 8px) + 6 * var(--ui-waterfall-indent, var(--spacing-lg, 16px))); }
[data-cui-comp="ui-waterfall"] .fui-waterfall__name { display: block; }
[data-cui-comp="ui-waterfall"] .fui-waterfall__note {
  font-size: var(--text-xs, 0.75rem);
  font-weight: var(--font-weight-medium);
  color: var(--color-text-muted, #52525B);
}
[data-cui-comp="ui-waterfall"] .fui-waterfall__row--selected > * {
  background-color: var(--color-surface-soft, #F4F4F5);
}
[data-cui-comp="ui-waterfall"] .fui-waterfall__link {
  color: inherit;
  text-decoration: none;
}
[data-cui-comp="ui-waterfall"] .fui-waterfall__link:hover,
[data-cui-comp="ui-waterfall"] .fui-waterfall__link:focus-visible {
  text-decoration: underline;
}
[data-cui-comp="ui-waterfall"] .fui-waterfall__note--info { color: var(--color-info, #1D4ED8); }
[data-cui-comp="ui-waterfall"] .fui-waterfall__note--success { color: var(--color-success, #166534); }
[data-cui-comp="ui-waterfall"] .fui-waterfall__note--warning { color: var(--color-warning, #854D0E); }
[data-cui-comp="ui-waterfall"] .fui-waterfall__note--danger { color: var(--color-danger, #B91C1C); }
[data-cui-comp="ui-waterfall"] .fui-waterfall__detail {
  display: block;
  font-weight: var(--font-weight-normal);
  font-size: var(--text-xs, 0.75rem);
  color: var(--color-text-muted, #52525B);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}
[data-cui-comp="ui-waterfall"] .fui-waterfall__svg {
  display: block;
  inline-size: 100%;
  block-size: var(--ui-waterfall-bar-size, 0.75rem);
}
[data-cui-comp="ui-waterfall"] .fui-waterfall__track { fill: var(--color-surface-soft, #F4F4F5); }
[data-cui-comp="ui-waterfall"] .fui-waterfall__bar { fill: var(--color-primary, #18181B); }
[data-cui-comp="ui-waterfall"] .fui-waterfall__bar--info { fill: var(--color-info, #1D4ED8); }
[data-cui-comp="ui-waterfall"] .fui-waterfall__bar--success { fill: var(--color-success, #166534); }
[data-cui-comp="ui-waterfall"] .fui-waterfall__bar--warning { fill: var(--color-warning, #854D0E); }
[data-cui-comp="ui-waterfall"] .fui-waterfall__bar--danger { fill: var(--color-danger, #B91C1C); }
/* A narrow table keeps the name, how long, and the bar: when a step
   started is what the bar's position already says. */
@container (max-width: 36rem) {
  [data-cui-comp="ui-waterfall"] .fui-waterfall__start { display: none; }
  [data-cui-comp="ui-waterfall"] .fui-waterfall__num { inline-size: var(--ui-waterfall-num-width-narrow, 4.5rem); }
  /* The detail is what tells one step from the next (six SELECTs that
     differ in their last word): cut to one line here it shows a few
     characters, so it wraps. */
  [data-cui-comp="ui-waterfall"] .fui-waterfall__detail { white-space: normal; overflow-wrap: anywhere; }
  [data-cui-comp="ui-waterfall"] .fui-waterfall__lane { inline-size: var(--ui-waterfall-lane, 30%); }
}`
}
