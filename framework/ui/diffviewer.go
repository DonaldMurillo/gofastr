package ui

import (
	"cmp"
	"context"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
)

// DiffMode picks the layout: DiffUnified or DiffSplit.
type DiffMode string

const (
	DiffUnified DiffMode = ""
	DiffSplit   DiffMode = "split"
)

// DiffViewerConfig configures a DiffViewer.
type DiffViewerConfig struct {
	// Ctx localizes the default labels; nil uses English.
	Ctx context.Context
	// Patch is the unified-diff body. Required.
	Patch string
	Mode  DiffMode
	// LeftLabel and RightLabel head the split columns ("Old", "New").
	LeftLabel  string
	RightLabel string
	// Label is the viewer's accessible name in place of "Code changes".
	Label string
	ID    string
	Class string
	// ExtraAttrs land on the root, minus class, id and data-cui-*.
	ExtraAttrs html.Attrs
}

// DiffViewer renders a unified-diff body, one column or split into
// removed and added. A ---/+++ line outside a hunk is a file header.
func DiffViewer(cfg DiffViewerConfig) render.HTML {
	if cfg.Patch == "" {
		panic("ui: DiffViewer requires Patch")
	}
	switch cfg.Mode {
	case DiffUnified, DiffSplit:
	default:
		panic("ui: DiffViewer unknown Mode " + string(cfg.Mode) +
			`. Pick one of: "" (unified), split`)
	}

	cls := "fui-diff-viewer"
	if cfg.Mode == DiffSplit {
		cls += " fui-diff-viewer--split"
	}
	if cfg.Class != "" {
		cls += " " + cfg.Class
	}

	lines := strings.Split(strings.TrimSuffix(cfg.Patch, "\n"), "\n")
	for index := range lines {
		lines[index] = strings.TrimSuffix(lines[index], "\r")
	}
	var sb strings.Builder
	sb.WriteString(`<div class="fui-diff-viewer__body" data-cui-internal="">`)
	if cfg.Mode == DiffSplit {
		writeSplitHeader(&sb, cmp.Or(cfg.LeftLabel, i18nui.DiffOld.Text(cfg.Ctx)), cmp.Or(cfg.RightLabel, i18nui.DiffNew.Text(cfg.Ctx)))
		writeSplit(&sb, lines, diffFileHeaders(lines))
	} else {
		writeUnified(&sb, lines, diffFileHeaders(lines))
	}
	sb.WriteString(`</div>`)

	attrs := html.SafeExtraAttrs(cfg.ExtraAttrs, "role", "tabindex", "aria-label")
	if attrs == nil {
		attrs = map[string]string{}
	}
	attrs["class"] = cls
	attrs["role"], attrs["tabindex"], attrs["aria-label"] = "group", "0", cmp.Or(cfg.Label, i18nui.DiffLabel.Text(cfg.Ctx))
	if cfg.ID != "" {
		attrs["id"] = cfg.ID
	}
	return diffViewerStyle.WrapHTML(render.Tag("div", attrs, render.HTML(sb.String())))
}

func writeSplitHeader(sb *strings.Builder, left, right string) {
	sb.WriteString(`<div class="fui-diff-viewer__header" data-cui-internal=""><div class="fui-diff-viewer__header-cell">`)
	sb.WriteString(render.Escape(left))
	sb.WriteString(`</div><div class="fui-diff-viewer__header-cell">`)
	sb.WriteString(render.Escape(right))
	sb.WriteString(`</div></div>`)
}

// writeDiffHeading writes a hunk or file line, which both layouts draw full width.
func writeDiffHeading(sb *strings.Builder, line string, file bool) bool {
	kind := "hunk"
	if !strings.HasPrefix(line, "@@") {
		if !file {
			return false
		}
		kind = "file"
	}
	sb.WriteString(`<div class="fui-diff-viewer__` + kind + `" data-cui-internal="">`)
	sb.WriteString(render.Escape(line))
	sb.WriteString(`</div>`)
	return true
}

func writeUnified(sb *strings.Builder, lines []string, fileHeaders []bool) {
	for index, ln := range lines {
		if writeDiffHeading(sb, ln, fileHeaders[index]) {
			continue
		}
		kind, gutter := "context", " "
		switch {
		case strings.HasPrefix(ln, "+"):
			kind, gutter = "add", "+"
		case strings.HasPrefix(ln, "-"):
			kind, gutter = "remove", "−"
		}
		sb.WriteString(`<div class="fui-diff-viewer__line fui-diff-viewer__line--` + kind + `" data-cui-internal=""><span class="fui-diff-viewer__gutter">` + gutter + `</span><pre class="fui-diff-viewer__code">`)
		sb.WriteString(render.Escape(diffText(ln)))
		sb.WriteString(`</pre></div>`)
	}
}

// diffText is a line without its marker.
func diffText(ln string) string {
	if ln != "" && strings.ContainsRune("+- ", rune(ln[0])) {
		return ln[1:]
	}
	return ln
}

func writeSplit(sb *strings.Builder, lines []string, fileHeaders []bool) {
	var removed, added []string
	flush := func() {
		flushSplit(sb, removed, added)
		removed, added = nil, nil
	}
	for i, ln := range lines {
		switch {
		case strings.HasPrefix(ln, "@@"), fileHeaders[i]:
			flush()
			writeDiffHeading(sb, ln, fileHeaders[i])
		case strings.HasPrefix(ln, "-"):
			removed = append(removed, ln[1:])
		case strings.HasPrefix(ln, "+"):
			added = append(added, ln[1:])
		default:
			flush()
			cell := `<div class="fui-diff-viewer__cell"><pre class="fui-diff-viewer__code">` + render.Escape(diffText(ln)) + `</pre></div>`
			sb.WriteString(`<div class="fui-diff-viewer__row fui-diff-viewer__row--context" data-cui-internal="">` + cell + cell + `</div>`)
		}
	}
	flush()
}

func diffFileHeaders(lines []string) []bool {
	headers := make([]bool, len(lines))
	inHunk := false
	oldRemaining, newRemaining := 0, 0
	for index, line := range lines {
		if strings.HasPrefix(line, "diff ") || strings.HasPrefix(line, "Index: ") {
			inHunk = false
		}
		if strings.HasPrefix(line, "@@") {
			oldRemaining, newRemaining = -1, -1
			fields := strings.Fields(line)
			if len(fields) >= 3 && strings.HasPrefix(fields[1], "-") && strings.HasPrefix(fields[2], "+") {
				oldRemaining = diffHunkCount(fields[1])
				newRemaining = diffHunkCount(fields[2])
			}
			inHunk = oldRemaining != 0 || newRemaining != 0
			continue
		}
		if !inHunk {
			headers[index] = strings.HasPrefix(line, "---") || strings.HasPrefix(line, "+++")
			continue
		}
		switch {
		case strings.HasPrefix(line, "-"):
			oldRemaining--
		case strings.HasPrefix(line, "+"):
			newRemaining--
		case strings.HasPrefix(line, "\\"):
			continue
		default:
			oldRemaining--
			newRemaining--
		}
		if oldRemaining == 0 && newRemaining == 0 {
			inHunk = false
		}
	}
	return headers
}

func diffHunkCount(field string) int {
	_, count, found := strings.Cut(field, ",")
	if !found {
		return 1
	}
	value, err := strconv.Atoi(count)
	if err != nil || value < 0 {
		return -1
	}
	return value
}

func flushSplit(sb *strings.Builder, removed, added []string) {
	if len(removed) == 0 && len(added) == 0 {
		return
	}
	n := max(len(added), len(removed))
	for i := range n {
		sb.WriteString(`<div class="fui-diff-viewer__row" data-cui-internal="">`)
		sb.WriteString(`<div class="fui-diff-viewer__cell fui-diff-viewer__cell--remove">`)
		if i < len(removed) {
			sb.WriteString(`<pre class="fui-diff-viewer__code">`)
			sb.WriteString(render.Escape(removed[i]))
			sb.WriteString(`</pre>`)
		}
		sb.WriteString(`</div>`)
		sb.WriteString(`<div class="fui-diff-viewer__cell fui-diff-viewer__cell--add">`)
		if i < len(added) {
			sb.WriteString(`<pre class="fui-diff-viewer__code">`)
			sb.WriteString(render.Escape(added[i]))
			sb.WriteString(`</pre>`)
		}
		sb.WriteString(`</div>`)
		sb.WriteString(`</div>`)
	}
}

var diffViewerStyle = registry.RegisterStyle("ui-diff-viewer", diffViewerCSS)

func diffViewerCSS(_ style.Theme) string {
	return `[data-cui-comp="ui-diff-viewer"] {
  font-family: var(--font-mono, ui-monospace, monospace);
  font-size: var(--text-sm, 0.875rem);
  line-height: var(--leading-normal, 1.5);
  border: var(--stroke-thin, 1px) solid var(--color-border, #E4E4E7);
  border-radius: var(--radii-md, 8px);
  overflow-x: auto;
  background: var(--color-surface, #FFFFFF);
}
[data-cui-comp="ui-diff-viewer"]:focus-visible {
  outline: var(--stroke-focus, 2px) solid var(--color-text-subtle);
  outline-offset: var(--stroke-focus-offset, 2px);
}
[data-cui-comp="ui-diff-viewer"] .fui-diff-viewer__body {
  inline-size: max-content;
  min-inline-size: 100%;
}
[data-cui-comp="ui-diff-viewer"] .fui-diff-viewer__hunk {
  padding: var(--spacing-sm, 4px) var(--spacing-md, 8px);
  background: var(--color-surface-soft, #F4F4F5);
  color: var(--color-text-muted, #52525B);
  font-size: var(--text-xs, 0.75rem);
  border-block: var(--stroke-thin, 1px) solid var(--color-border, #E4E4E7);
}
[data-cui-comp="ui-diff-viewer"] .fui-diff-viewer__file {
  padding: var(--spacing-sm, 4px) var(--spacing-md, 8px);
  color: var(--color-text, #09090B);
  font-weight: var(--font-weight-semibold);
  font-size: var(--text-sm, 0.875rem);
  border-block-end: var(--stroke-thin, 1px) solid var(--color-border, #E4E4E7);
}
[data-cui-comp="ui-diff-viewer"] .fui-diff-viewer__line {
  display: grid;
  grid-template-columns: 2ch 1fr;
  gap: var(--spacing-sm, 4px);
  padding-inline: var(--spacing-md, 8px);
}
[data-cui-comp="ui-diff-viewer"] .fui-diff-viewer__gutter {
  user-select: none;
  text-align: end;
  color: var(--color-text-muted, #52525B);
}
[data-cui-comp="ui-diff-viewer"] .fui-diff-viewer__code {
  margin: 0;
  padding: 0;
  font: inherit;
  white-space: pre;
}
[data-cui-comp="ui-diff-viewer"] .fui-diff-viewer__line--add {
  background: color-mix(in oklab, var(--color-success, #166534) 12%, transparent);
}
[data-cui-comp="ui-diff-viewer"] .fui-diff-viewer__line--remove {
  background: color-mix(in oklab, var(--color-danger, #B91C1C) 12%, transparent);
}

/* Split layout */
.fui-diff-viewer--split .fui-diff-viewer__header,
.fui-diff-viewer--split .fui-diff-viewer__row {
  display: grid;
  grid-template-columns: 1fr 1fr;
}
.fui-diff-viewer--split .fui-diff-viewer__header-cell {
  padding: var(--spacing-sm, 4px) var(--spacing-md, 8px);
  background: var(--color-surface-soft, #F4F4F5);
  color: var(--color-text-muted, #52525B);
  font-weight: var(--font-weight-semibold);
  border-block-end: var(--stroke-thin, 1px) solid var(--color-border, #E4E4E7);
}
.fui-diff-viewer--split .fui-diff-viewer__header-cell + .fui-diff-viewer__header-cell {
  border-inline-start: var(--stroke-thin, 1px) solid var(--color-border, #E4E4E7);
}
.fui-diff-viewer--split .fui-diff-viewer__cell {
  padding: 0 var(--spacing-md, 8px);
}
.fui-diff-viewer--split .fui-diff-viewer__cell + .fui-diff-viewer__cell {
  border-inline-start: var(--stroke-thin, 1px) solid var(--color-border, #E4E4E7);
}
.fui-diff-viewer--split .fui-diff-viewer__cell--add {
  background: color-mix(in oklab, var(--color-success, #166534) 12%, transparent);
}
.fui-diff-viewer--split .fui-diff-viewer__cell--remove {
  background: color-mix(in oklab, var(--color-danger, #B91C1C) 12%, transparent);
}`
}
