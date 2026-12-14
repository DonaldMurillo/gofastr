package appgen

import (
	"fmt"
	"strings"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
)

type goFields []string

func (f *goFields) str(key, v string) {
	if v != "" {
		*f = append(*f, fmt.Sprintf("%s: %q", key, v))
	}
}

func (f *goFields) flag(key string, on bool) {
	if on {
		*f = append(*f, key+": true")
	}
}

func (f *goFields) raw(key, expr string) { *f = append(*f, key+": "+expr) }

func (f *goFields) text(bp appspec.AppSpec, key, v string) {
	if v != "" {
		*f = append(*f, key+": "+appSpecTx(bp, v))
	}
}

func (f goFields) String() string { return strings.Join(f, ", ") }

func appSpecButtonVariantExpr(v string) string {
	switch strings.ToLower(v) {
	case "secondary":
		return "ui.ButtonSecondary"
	case "ghost":
		return "ui.ButtonGhost"
	case "danger":
		return "ui.ButtonDanger"
	}
	return "ui.ButtonPrimary"
}

func renderAppSpecControlBlock(bp appspec.AppSpec, block appspec.AppSpecBlock, childExprs []string) (string, bool) {
	kind := strings.ToLower(strings.TrimSpace(block.Kind))
	if !appspec.AppSpecControlKind(kind) {
		return "", false
	}
	switch kind {
	case "action_button":
		return appSpecActionButtonExpr(bp, block), true
	case "text_field", "number_field":
		return appSpecInputFieldExpr(bp, block, kind), true
	case "checkbox", "switch":
		return appSpecToggleExpr(bp, block, kind), true
	case "select_field":
		return appSpecSelectExpr(bp, block), true
	case "radio_group":
		return appSpecRadioGroupExpr(bp, block), true
	case "custom_form":
		return appSpecCustomFormExpr(bp, block, childExprs), true
	case "data_table":
		return appSpecDataTableExpr(bp, block), true
	case "item_list":
		return appSpecItemListExpr(block, childExprs), true
	case "nav_links":
		return appSpecNavLinksExpr(bp, block, childExprs), true
	}
	return "", false
}

func appSpecActionButtonExpr(bp appspec.AppSpec, block appspec.AppSpecBlock) string {
	var f goFields
	f.text(bp, "Label", appspec.AppSpecProp(block, "label"))
	f.raw("Variant", appSpecButtonVariantExpr(appspec.AppSpecProp(block, "variant")))
	typ := strings.ToLower(appspec.AppSpecProp(block, "type"))
	if typ == "" {
		typ = "button"
	}
	f.str("Type", typ)
	f.flag("Disabled", appspec.AppSpecBoolProp(block, "disabled"))
	f.raw("Ctx", "ctx")
	return "ui.Button(ui.ButtonConfig{" + f.String() + "})"
}

func appSpecInputFieldExpr(bp appspec.AppSpec, block appspec.AppSpecBlock, kind string) string {
	var f goFields
	f.raw("Ctx", "ctx")
	f.str("Name", appspec.AppSpecProp(block, "name"))
	f.text(bp, "Label", appspec.AppSpecProp(block, "label"))
	f.text(bp, "Placeholder", appspec.AppSpecProp(block, "placeholder"))
	f.text(bp, "Help", appspec.AppSpecProp(block, "help"))
	f.flag("Required", appspec.AppSpecBoolProp(block, "required"))
	f.flag("Disabled", appspec.AppSpecBoolProp(block, "disabled"))
	if kind == "number_field" {
		return "ui.NumberField(ui.NumberFieldConfig{" + f.String() + "})"
	}
	return "ui.TextField(ui.TextFieldConfig{" + f.String() + "})"
}

func appSpecToggleExpr(bp appspec.AppSpec, block appspec.AppSpecBlock, kind string) string {
	var f goFields
	f.raw("Ctx", "ctx")
	f.str("Name", appspec.AppSpecProp(block, "name"))
	f.text(bp, "Label", appspec.AppSpecProp(block, "label"))
	f.flag("Checked", appspec.AppSpecBoolProp(block, "checked"))
	f.flag("Disabled", appspec.AppSpecBoolProp(block, "disabled"))
	fn := "ui.Checkbox"
	if kind == "switch" {
		fn = "ui.Switch"
	}
	return fn + "(ui.ToggleConfig{" + f.String() + "})"
}

func appSpecChoiceExprs(bp appspec.AppSpec, block appspec.AppSpecBlock, labelKey, onKey string) string {
	choices, _ := appspec.AppSpecChoices(block)
	opts := make([]string, len(choices))
	for i, c := range choices {
		var o goFields
		o.str("Value", c.Value)
		o.text(bp, labelKey, c.Label)
		o.flag(onKey, c.On)
		opts[i] = "{" + o.String() + "}"
	}
	return strings.Join(opts, ", ")
}

func appSpecSelectExpr(bp appspec.AppSpec, block appspec.AppSpecBlock) string {
	var f goFields
	f.raw("Ctx", "ctx")
	f.str("Name", appspec.AppSpecProp(block, "name"))
	f.text(bp, "Label", appspec.AppSpecProp(block, "label"))
	f.raw("Options", "[]ui.SelectOption{"+appSpecChoiceExprs(bp, block, "Text", "Selected")+"}")
	f.flag("Required", appspec.AppSpecBoolProp(block, "required"))
	f.flag("Disabled", appspec.AppSpecBoolProp(block, "disabled"))
	return "ui.Select(ui.SelectConfig{" + f.String() + "})"
}

func appSpecRadioGroupExpr(bp appspec.AppSpec, block appspec.AppSpecBlock) string {
	var f goFields
	f.raw("Ctx", "ctx")
	f.str("Name", appspec.AppSpecProp(block, "name"))
	f.text(bp, "Legend", appspec.AppSpecProp(block, "legend"))
	f.raw("Options", "[]ui.RadioGroupOption{"+appSpecChoiceExprs(bp, block, "Label", "Checked")+"}")
	f.flag("Required", appspec.AppSpecBoolProp(block, "required"))
	return "ui.RadioGroup(ui.RadioGroupConfig{" + f.String() + "})"
}

func appSpecCustomFormExpr(bp appspec.AppSpec, block appspec.AppSpecBlock, childExprs []string) string {
	var f goFields
	f.str("Action", appspec.AppSpecProp(block, "action"))
	f.str("Method", strings.ToUpper(appspec.AppSpecProp(block, "method")))
	f.text(bp, "SubmitLabel", appspec.AppSpecProp(block, "submit"))
	f.flag("HideSubmit", appspec.AppSpecBoolProp(block, "hide_submit"))
	f.raw("Ctx", "ctx")
	return "ui.Form(" + joinCallArgs("ui.FormConfig{"+f.String()+"}", childExprs) + ")"
}

func appSpecDataTableExpr(bp appspec.AppSpec, block appspec.AppSpecBlock) string {
	columns, _ := appspec.AppSpecStringList(block, "columns")
	rows, _ := appspec.AppSpecTableRows(block)
	cols := make([]string, len(columns))
	for i, c := range columns {
		cols[i] = fmt.Sprintf("{Key: %q, Header: %s}", fmt.Sprintf("c%d", i), appSpecTx(bp, c))
	}
	rowExprs := make([]string, len(rows))
	for i, r := range rows {
		cells := make([]string, len(r))
		for j, cell := range r {
			cells[j] = fmt.Sprintf("%q: render.Text(%s)", fmt.Sprintf("c%d", j), appSpecTx(bp, cell))
		}
		rowExprs[i] = "{Cells: map[string]render.HTML{" + strings.Join(cells, ", ") + "}}"
	}
	var f goFields
	f.text(bp, "Caption", appspec.AppSpecProp(block, "caption"))
	f.flag("CaptionHidden", appspec.AppSpecBoolProp(block, "caption_hidden"))
	f.str("ID", appspec.AppSpecProp(block, "id"))
	f.raw("Ctx", "ctx")
	return fmt.Sprintf("ui.DataTableRows(ui.DataTableConfig{%s}, []ui.Column{%s}, []ui.Row{%s})", f.String(), strings.Join(cols, ", "), appSpecLines(rowExprs))
}

func appSpecItemListExpr(block appspec.AppSpecBlock, childExprs []string) string {
	items := make([]string, len(childExprs))
	for i, c := range childExprs {
		items[i] = "html.ListItem(html.ListItemConfig{}, " + c + ")"
	}
	fn := "html.UnorderedList"
	if appspec.AppSpecBoolProp(block, "ordered") {
		fn = "html.OrderedList"
	}
	return fn + "(" + joinCallArgs("html.ListConfig{}", items) + ")"
}

func appSpecNavLinksExpr(bp appspec.AppSpec, block appspec.AppSpecBlock, childExprs []string) string {
	gap := appspec.AppSpecProp(block, "gap")
	if gap == "" {
		gap = "md"
	}
	row := "ui.Cluster(" + joinCallArgs("ui.ClusterConfig{Gap: "+appSpecGapExpr(gap)+"}", childExprs) + ")"
	return fmt.Sprintf("html.Nav(html.NavConfig{Label: %s}, %s)", appSpecTx(bp, appspec.AppSpecProp(block, "label")), row)
}

func joinCallArgs(first string, rest []string) string {
	if len(rest) == 0 {
		return first
	}
	return first + "," + appSpecLines(rest)
}

func appSpecLines(items []string) string {
	if len(items) == 0 {
		return ""
	}
	return "\n" + strings.Join(items, ",\n") + ",\n"
}
