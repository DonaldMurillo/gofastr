package ui

import (
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
)

// DetailItem is one label/value row.
type DetailItem struct {
	Label string
	Value render.HTML
}

// DetailListConfig configures a DetailList.
type DetailListConfig struct {
	Items []DetailItem
	Class string
	// Inline keeps short pairs on one line in a narrow pane.
	Inline bool
	// Stacked draws each value boxed under its label like a locked
	// form field.
	Stacked bool
	// Spread draws side-column facts: label at the start, value at the
	// end, one line. Inline, Stacked and Spread are exclusive.
	Spread bool
	// ExtraAttrs land on the <dl>; class, id, style and data-cui-* are
	// the component's.
	ExtraAttrs html.Attrs
}

var detailListClasses = headless.Classes{
	headless.PartRoot:        "fui-detail-list",
	headless.PartDetailRow:   "fui-detail-list__row",
	headless.PartDetailTerm:  "fui-detail-list__label",
	headless.PartDetailValue: "fui-detail-list__value",
}

// DetailList renders a label/value <dl> on headless.DetailList. An item
// with no Value draws the empty-value mark; no items renders nothing.
func DetailList(cfg DetailListConfig) render.HTML {
	if len(cfg.Items) == 0 {
		return render.HTML("")
	}
	rows := make([]headless.DetailRow, 0, len(cfg.Items))
	for _, it := range cfg.Items {
		value := it.Value
		if value == "" {
			value = headless.Own(EmptyValue())
		}
		rows = append(rows, headless.DetailRow{Label: it.Label, Value: value})
	}
	attrs := headless.Safe(cfg.ExtraAttrs, "class", "id")
	if attrs == nil {
		attrs = html.Attrs{}
	}
	if (cfg.Inline && cfg.Stacked) || (cfg.Spread && (cfg.Inline || cfg.Stacked)) {
		panic("ui: DetailList Inline, Stacked and Spread are exclusive")
	}
	class := ""
	switch {
	case cfg.Inline:
		class = "fui-detail-list--inline"
	case cfg.Stacked:
		class = "fui-detail-list--stacked"
	case cfg.Spread:
		class = "fui-detail-list--spread"
	}
	if cfg.Class != "" {
		class = strings.TrimSpace(class + " " + cfg.Class)
	}
	if class != "" {
		attrs["class"] = class
	}
	return detailListStyle.WrapHTML(headless.DetailList(headless.DetailListProps{
		Rows: rows,
		Parts: headless.Parts{Attrs: headless.PartAttrs{
			headless.PartRoot: attrs,
		}},
	}, detailListClasses))
}

var detailListStyle = registry.RegisterStyle("ui-detail-list", detailListCSS)

func detailListCSS(_ style.Theme) string {
	return `[data-cui-comp="ui-detail-list"] {
  display: flex;
  flex-direction: column;
  container: fui-detail-list / inline-size;
  max-width: var(--ui-detail-list-max-width, 44rem);
  margin: 0;
  font-size: var(--text-sm, 0.875rem);
}
[data-cui-comp="ui-detail-list"] .fui-detail-list__row {
  display: grid;
  /* --ui-detail-list-label-track lets a narrow container (a side
     panel) cap the label column: the default track grows to 13rem
     before the value column gets any width. */
  grid-template-columns: var(--ui-detail-list-label-track, minmax(7rem, 13rem)) 1fr;
  gap: var(--spacing-lg, 16px);
  align-items: baseline;
  padding: var(--spacing-md, 8px) 0;
  border-bottom: var(--stroke-thin, 1px) solid var(--color-border, #E4E4E7);
}
[data-cui-comp="ui-detail-list"] .fui-detail-list__row:last-child { border-bottom: none; }
[data-cui-comp="ui-detail-list"] .fui-detail-list__label {
  margin: 0;
  color: var(--color-text-muted, inherit);
}
[data-cui-comp="ui-detail-list"] .fui-detail-list__value {
  margin: 0;
  color: var(--color-text, inherit);
  font-weight: var(--font-weight-medium);
}
@container fui-detail-list (inline-size <= 30rem) {
  [data-cui-comp="ui-detail-list"] .fui-detail-list__row { grid-template-columns: 1fr; gap: var(--spacing-xs, 2px); }
}
[data-cui-comp="ui-detail-list"].fui-detail-list--inline .fui-detail-list__row { grid-template-columns: minmax(0, 2fr) minmax(0, 3fr); gap: var(--spacing-sm); }
[data-cui-comp="ui-detail-list"].fui-detail-list--inline .fui-detail-list__value { min-inline-size: 0; overflow-wrap: anywhere; }
/* Spread: side-column facts, label start, value end, one line. */
[data-cui-comp="ui-detail-list"].fui-detail-list--spread { --ui-detail-list-max-width: none; }
[data-cui-comp="ui-detail-list"].fui-detail-list--spread .fui-detail-list__row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: var(--spacing-md, 8px);
  min-block-size: var(--fui-density-control-h, 2rem);
  padding: 0;
  border-bottom: none;
}
[data-cui-comp="ui-detail-list"].fui-detail-list--spread .fui-detail-list__label { flex: none; }
[data-cui-comp="ui-detail-list"].fui-detail-list--spread .fui-detail-list__value {
  display: flex;
  align-items: center;
  justify-content: flex-end;
  gap: var(--spacing-xs, 2px);
  min-inline-size: 0;
  max-inline-size: 100%;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
[data-cui-comp="ui-detail-list"].fui-detail-list--spread .fui-detail-list__value > :first-child {
  min-inline-size: 0;
  overflow: hidden;
  text-overflow: ellipsis;
}
[data-cui-comp="ui-detail-list"].fui-detail-list--spread .fui-detail-list__value > :not(:first-child) { flex: none; }
@container fui-detail-list (inline-size <= 20rem) {
  [data-cui-comp="ui-detail-list"].fui-detail-list--spread .fui-detail-list__row {
    flex-wrap: wrap;
    row-gap: var(--spacing-xs, 2px);
    padding-block: var(--spacing-xs, 2px);
  }
  [data-cui-comp="ui-detail-list"].fui-detail-list--spread .fui-detail-list__value {
    white-space: normal;
    overflow: visible;
    text-align: end;
    overflow-wrap: anywhere;
  }
}
/* Stacked: a form field's anatomy, the value boxed like a control. */
[data-cui-comp="ui-detail-list"].fui-detail-list--stacked {
  --ui-detail-list-max-width: none;
  gap: var(--spacing-lg, 16px);
}
[data-cui-comp="ui-detail-list"].fui-detail-list--stacked .fui-detail-list__row {
  grid-template-columns: minmax(0, 1fr);
  gap: var(--fui-density-gap, var(--spacing-sm, 4px));
  padding: 0;
  border-bottom: none;
}
[data-cui-comp="ui-detail-list"].fui-detail-list--stacked .fui-detail-list__label {
  font-weight: var(--font-weight-medium);
  color: var(--color-text, #09090B);
}
[data-cui-comp="ui-detail-list"].fui-detail-list--stacked .fui-detail-list__value {
  display: flex;
  align-items: center;
  box-sizing: border-box;
  min-height: var(--fui-density-control-h, var(--spacing-touch-target, 44px));
  padding: var(--ui-control-padding-y, 10px) calc(var(--spacing-sm, 4px) * 3);
  border: var(--stroke-thin, 1px) solid var(--color-border);
  border-radius: var(--fui-field-radius, var(--radii-md, 8px));
  background: var(--color-surface-soft);
  color: var(--color-text-muted);
  font-weight: var(--font-weight-normal, 400);
  min-inline-size: 0;
  overflow-wrap: anywhere;
}
`
}
