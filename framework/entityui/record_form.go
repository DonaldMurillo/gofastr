package entityui

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"net/url"
	"slices"
	"strconv"
	"strings"

	appui "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/dsl"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/file"
	"github.com/DonaldMurillo/gofastr/framework/filter"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/internal/fieldtext"
)

func (b *RecordBuilder) createScreen(ctx context.Context, m *meta, base string) render.HTML {
	if !canRead(ctx, m.ch) || (m.hasAPI && !m.ch.CanCreateScoped(ctx)) {
		return accessDenied(ctx, m.plural(ctx), m.plural(ctx), 1)
	}
	q := appui.QueryFromContext(ctx)
	values := createPrefillValues(m, b.prefill, q)
	if dup := q.Get("duplicate"); dup != "" && !applyDuplicateValues(ctx, m, dup, values) {
		return m.notFound(ctx)
	}
	fillDefaults(m, values)
	cfg := ui.PageHeaderConfig{Title: i18nui.EntityNew.Text(ctx, map[string]any{"entity": m.singular(ctx)})}
	if !m.hasAPI {
		return render.Join(drawerBar(ctx, "", ""), ui.PageHeader(cfg), readOnlyNotice(ctx, m))
	}
	cfg.Actions = ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM, Align: ui.AlignCenter},
		ui.LinkButton(ui.LinkButtonConfig{Label: i18nui.EntityCancel.Text(ctx), Href: base, Variant: ui.ButtonGhost}),
		saveButton(ctx, m, true),
	)
	return render.Join(drawerBar(ctx, "", ""), ui.PageHeader(cfg), b.drawForm(ctx, m, nil, nil, nil, values, base))
}

func createPrefillValues(m *meta, prefill map[string]string, q url.Values) map[string]string {
	values := map[string]string{}
	for k, v := range prefill {
		values[k] = v
	}
	for name, vs := range q {
		field, ok := strings.CutPrefix(name, "prefill_")
		if !ok || len(vs) == 0 {
			continue
		}
		if f, ok := m.field(field); ok && mayQueryPrefill(m, f) {
			values[f.Name] = vs[0]
		}
	}
	return values
}

func fillDefaults(m *meta, values map[string]string) {
	for _, f := range m.fields {
		if _, set := values[f.Name]; !set && f.Default != nil && mayCreateSet(m, f) {
			values[f.Name] = fieldtext.Form(f, f.Default)
		}
	}
}

func mayQueryPrefill(m *meta, f schema.Field) bool { return mayCreateSet(m, f) && !isFile(f) }

func applyDuplicateValues(ctx context.Context, m *meta, dup string, values map[string]string) bool {
	if !canReadRecord(ctx, m.ch, dup) {
		return false
	}
	hooked, herr := m.getRow(ctx, dup)
	if herr != nil || hooked == nil {
		return false
	}
	row, err := m.getRowUnhooked(ctx, dup)
	if err != nil || row == nil {
		return false
	}
	copied := duplicateValues(m, row, changedFields(m, row, hooked, nil))
	dropDerivedColumns(m, copied)
	for _, f := range m.fields {
		if v, ok := copied[f.Name]; ok {
			setDuplicateValue(f, v, values)
		}
	}
	return true
}

func duplicateValues(m *meta, row map[string]any, masked map[string]bool) map[string]string {
	blank := uniqueBlank(m)
	copied := make(map[string]string, len(m.fields))
	for _, f := range m.fields {
		if !mayCreateSet(m, f) || (masked[f.Name] && !blank[f.Name]) {
			continue
		}
		v := ""
		if !blank[f.Name] {
			v = fieldtext.Form(f, m.rowValue(row, f.Name))
		}
		if isFile(f) && !file.IsExternalURL(v) {
			continue
		}
		copied[f.Name] = v
	}
	return copied
}

func dropDerivedColumns(m *meta, copied map[string]string) {
	for _, f := range m.fields {
		if copied[f.Name] != "" && !m.uploads() {
			continue
		}
		for _, name := range crud.DerivedColumns(f) {
			delete(copied, name)
		}
	}
}

func setDuplicateValue(f schema.Field, v string, values map[string]string) {
	if v == "" && f.Type != schema.String && f.Type != schema.Text {
		return
	}
	if _, set := values[f.Name]; v != "" || !set {
		values[f.Name] = v
	}
}

func uniqueBlank(m *meta) map[string]bool {
	out := map[string]bool{}
	for _, f := range m.fields {
		if f.Unique {
			out[f.Name] = true
		}
	}
	if len(m.keys) > 0 {
		markUniqueCols(m, m.keys, out)
	}
	for _, ix := range m.e.Config.Indices {
		if ix.Unique && ix.Expression == "" {
			markUniqueCols(m, ix.Columns, out)
		}
	}
	return out
}

func markUniqueCols(m *meta, cols []string, out map[string]bool) {
	onlyRelations := !slices.ContainsFunc(cols, func(c string) bool {
		f, ok := m.field(c)
		return ok && f.Type != schema.Relation
	})
	for _, c := range cols {
		if f, ok := m.field(c); ok && (onlyRelations || f.Type != schema.Relation) {
			out[c] = true
		}
	}
}

func readOnlyNotice(ctx context.Context, m *meta) render.HTML {
	return ui.Callout(ui.CalloutConfig{Variant: ui.StatusInfo},
		render.Text(i18nui.EntityReadOnly.Text(ctx, map[string]any{"entity": m.singular(ctx)})))
}

func mayCreateSet(m *meta, f schema.Field) bool {
	return !f.Hidden && !m.createLocked(f) && !m.omitted(f.Name)
}

func (b *RecordBuilder) editTab(ctx context.Context, m *meta, raw, hooked map[string]any, masked map[string]bool, base string) render.HTML {
	return b.drawForm(ctx, m, raw, hooked, masked, nil, base)
}

func (b *RecordBuilder) drawForm(ctx context.Context, m *meta, raw, hooked map[string]any, masked map[string]bool, createValues map[string]string, base string) render.HTML {
	form := b.form
	if form == nil {
		form = m.d.Form
	}
	if masked == nil {
		masked = map[string]bool{}
	}
	writable := createValues != nil || canUpdate(ctx, m, b.id)
	locked := map[string]bool{}
	if !writable {
		for _, f := range b.editableFields(m) {
			locked[f.Name] = true
		}
	}
	fb := formBuilder{b: b, m: m, row: raw, displayRow: hooked, masked: masked, locked: locked, create: createValues != nil, values: createValues}
	main, side, err := fb.walk(ctx, form)
	if err != nil {
		return slotFailed(ctx)
	}
	if !fb.create {
		if d := fb.details(ctx); d != "" {
			side = append(side, d)
		}
		side = append(side, fb.sidePanels(ctx)...)
	}
	body := render.Join(main...)
	if len(side) > 0 {
		body = ui.FormFrame(ui.FormFrameConfig{Main: main, Side: side, SidePanel: true, SideWidth: ui.FormFrameSideWide})
	}
	if !writable {
		return body
	}
	return b.wrapWritableForms(ctx, m, &fb, base, len(side) > 0, body)
}

func (b *RecordBuilder) wrapWritableForms(ctx context.Context, m *meta, fb *formBuilder, base string, wide bool, body render.HTML) render.HTML {
	action, native := m.api, m.api
	rpc := interactive.Post(m.api)
	toast := i18nui.EntityCreated.Text(ctx, map[string]any{"entity": m.singular(ctx)})
	dest := cmp.Or(appui.OverlayOriginFromContext(ctx), base)
	if !fb.create {
		action = m.api + "/" + m.idPath(b.id)
		rpc = interactive.Put(action)
		toast = i18nui.EntitySaved.Text(ctx)
		dest = under(base, m.idPath(b.id))
		native = b.ui.saveAction(action, dest)
	}
	forms := []render.HTML{ui.Form(ui.FormConfig{
		Action: native, Method: "POST", ID: recordFormID(m), Ctx: ctx,
		HideSubmit: true, Multipart: true, Wide: wide,
		ExtraAttrs:       rpc.OnSuccessToast(toast).OnSuccess(interactive.Navigate(dest)).Attrs(),
		LeaveGuard:       i18nui.EntityLeaveGuard.Text(ctx),
		LeaveGuardTitle:  i18nui.EntityLeaveGuardTitle.Text(ctx),
		LeaveGuardAccept: i18nui.EntityLeaveGuardAccept.Text(ctx),
	}, body)}
	for _, name := range fb.replace {
		forms = append(forms, ui.Form(ui.FormConfig{
			Action: native, Method: "POST", ID: fb.replaceFormID(name), Ctx: ctx,
			HideSubmit: true, Multipart: true,
			ExtraAttrs: interactive.Put(action).
				OnSuccessToast(i18nui.EntitySaved.Text(ctx)).
				OnSuccess(interactive.Navigate(dest)).
				Attrs(),
		}))
	}
	return render.Join(forms...)
}

func (b *RecordBuilder) editableFields(m *meta) []schema.Field {
	var out []schema.Field
	for _, f := range m.fields {
		if m.system(f) || m.serverOwned(f.Name) || m.omitted(f.Name) || m.hint(f.Name).Omit || slices.Contains(b.omit, f.Name) {
			continue
		}
		out = append(out, f)
	}
	return out
}

func submitLabel(ctx context.Context, m *meta, create bool) string {
	if create {
		return i18nui.EntityCreate.Text(ctx, map[string]any{"entity": m.singular(ctx)})
	}
	return i18nui.EntitySave.Text(ctx)
}

type formBuilder struct {
	b          *RecordBuilder
	m          *meta
	row        map[string]any // the raw row: what the inputs prefill from
	displayRow map[string]any
	masked     map[string]bool
	locked     map[string]bool
	create     bool
	values     map[string]string
	placed     map[string]bool
	replace    []string
	compact    bool
}

func (fb *formBuilder) replaceFormID(field string) string {
	return "eui-" + fb.m.name + "-replace-" + field
}

func (fb *formBuilder) activeRow() map[string]any {
	if fb.displayRow != nil {
		return fb.displayRow
	}
	return fb.row
}

func (fb *formBuilder) sidePanels(ctx context.Context) []render.HTML {
	m, rec := fb.m, Record{ID: fb.b.id, Values: fb.activeRow()}
	out := make([]render.HTML, 0, len(m.ext.Side))
	for _, p := range m.ext.Side {
		body := containComponent(ctx, m.name, "side "+p.Key, "side panel body is nil", func(cctx context.Context) (component.Component, error) {
			return p.Build(RecordContext{Ctx: cctx, UI: fb.b.ui, Entity: m.name, Record: rec})
		})
		title := p.Key
		if !p.Title.IsZero() {
			title = p.Title.Text(ctx)
		}
		out = append(out, ui.Section(ui.SectionConfig{Ctx: ctx, ID: "eui-side-" + p.Key, Heading: title, Overline: true, Compact: true}, body))
	}
	return out
}

func (fb *formBuilder) walk(ctx context.Context, f *entity.EntityForm) (main, side []render.HTML, err error) {
	fb.placed = map[string]bool{}
	if f == nil {
		f = &entity.EntityForm{}
	}
	if main, err = fb.items(ctx, f.Main, 0); err != nil {
		return nil, nil, err
	}
	if side, err = fb.items(ctx, f.Side, 0); err != nil {
		return nil, nil, err
	}
	for _, fl := range fb.b.editableFields(fb.m) {
		if !fb.placed[fl.Name] && !fb.m.guarded(fl.Name) {
			if h := fb.field(ctx, fl); h != "" {
				main = append(main, h)
			}
		}
	}
	return main, side, nil
}

func (fb *formBuilder) details(ctx context.Context) render.HTML {
	m, row := fb.m, fb.activeRow()
	if row == nil {
		return ""
	}
	var items []ui.DetailItem
	if id := fieldtext.Cell(m.rowValue(row, m.pk)); m.pk != "" && id != "" {
		target := "eui-" + m.name + "-id"
		items = append(items, ui.DetailItem{
			Label: i18nui.EntityID.Text(ctx),
			Value: render.Join(
				html.Code(html.TextConfig{ID: target, ExtraAttrs: html.Attrs{"title": id}}, render.Text(id)),
				ui.CopyButton(ui.CopyButtonConfig{
					Target: target, IconOnly: true, Icon: "copy", Inline: true, Ctx: ctx,
					AriaLabel: i18nui.CopyToClipboard.Text(ctx),
				})),
		})
	}
	names := []string{"created_at", "updated_at"}
	if m.states != nil {
		names = append(names, m.states.Guarded()[1:]...)
	}
	for _, name := range names {
		f, ok := m.field(name)
		if !ok || f.Hidden || fb.placed[name] || fb.skipped(name) {
			continue
		}
		items = append(items, ui.DetailItem{Label: m.label(ctx, name), Value: cmp.Or(fb.display(ctx, f, row), muted())})
	}
	if len(items) == 0 {
		return ""
	}
	return ui.Section(ui.SectionConfig{Ctx: ctx, Heading: i18nui.EntityDetails.Text(ctx), Overline: true, Compact: true},
		ui.DetailList(ui.DetailListConfig{Spread: true, Items: items}))
}

func (fb *formBuilder) items(ctx context.Context, items []entity.FormItem, depth int) ([]render.HTML, error) {
	var out []render.HTML
	for _, it := range items {
		h, err := fb.item(ctx, it, depth)
		if err != nil {
			return nil, err
		}
		if h != "" {
			out = append(out, h)
		}
	}
	return out, nil
}

func (fb *formBuilder) item(ctx context.Context, it entity.FormItem, depth int) (render.HTML, error) {
	switch {
	case it.Field != "":
		return fb.namedField(ctx, it.Field), nil
	case len(it.Row) > 0:
		var cells []render.HTML
		for _, name := range it.Row {
			if h := fb.namedField(ctx, name); h != "" {
				cells = append(cells, h)
			}
		}
		if len(cells) == 0 {
			return "", nil
		}
		return ui.Grid(ui.GridConfig{}, cells...), nil
	case it.Section != "":
		return fb.section(ctx, it, depth)
	default:
		return "", nil
	}
}

func (fb *formBuilder) namedField(ctx context.Context, name string) render.HTML {
	f, ok := fb.m.field(name)
	if !ok || fb.skipped(name) {
		return ""
	}
	return fb.field(ctx, f)
}

func (fb *formBuilder) skipped(name string) bool {
	return fb.m.omitted(name) || slices.Contains(fb.b.omit, name)
}

func (fb *formBuilder) section(ctx context.Context, it entity.FormItem, depth int) (render.HTML, error) {
	body, err := fb.items(ctx, it.Items, depth+1)
	if err != nil || len(body) == 0 {
		return "", err
	}
	heading := i18nui.SectionLabel(ctx, fb.m.tr, fb.m.name, it.Section, "")
	if it.Collapsed {
		inner := body
		if it.Help != "" {
			inner = append([]render.HTML{html.Paragraph(html.TextConfig{}, render.Text(it.Help))}, inner...)
		}
		return ui.Collapsible(ui.CollapsibleConfig{Summary: heading, ID: "eui-sec-" + it.Section}, inner...), nil
	}
	return ui.Section(ui.SectionConfig{Ctx: ctx, Heading: heading, Description: it.Help}, body...), nil
}

func (fb *formBuilder) value(f schema.Field) string {
	if fb.create {
		if fb.values != nil {
			return fb.values[f.Name]
		}
		return ""
	}
	if fb.row == nil {
		return ""
	}
	return fieldtext.Form(f, fb.m.rowValue(fb.row, f.Name))
}

func (fb *formBuilder) field(ctx context.Context, f schema.Field) render.HTML {
	if fb.placed[f.Name] {
		return ""
	}
	fb.placed[f.Name] = true
	label := fb.m.label(ctx, f.Name)
	cond, hasCond := fb.showWhenCond(f.Name)
	if hasCond && fb.m.states != nil && cond.field == fb.m.states.Field {
		if !slices.Contains(cond.values, fb.currentState(cond.field)) {
			return ""
		}
		return fb.control(ctx, f, label)
	}
	h := fb.control(ctx, f, label)
	if hasCond && h != "" {
		return fb.wrapConditional(cond, h)
	}
	return h
}

func (fb *formBuilder) showWhenCond(name string) (showWhenCond, bool) {
	sw := fb.m.hint(name).ShowWhen
	if sw == "" {
		return showWhenCond{}, false
	}
	cond, err := parseShowWhen(fb.m, sw)
	return cond, err == nil
}

func (fb *formBuilder) currentState(field string) string {
	if fb.row != nil {
		return fieldtext.Cell(fb.m.rowValue(fb.row, fb.m.states.Field))
	}
	if fb.create {
		state, _ := fb.m.field(field)
		return fieldtext.Cell(state.Default)
	}
	return ""
}

func (fb *formBuilder) wrapConditional(cond showWhenCond, h render.HTML) render.HTML {
	cfg := ui.ConditionalFieldConfig{WhenName: fb.m.inputName(cond.field), Children: []render.HTML{h}}
	if len(cond.values) == 1 {
		cfg.WhenValue = cond.values[0]
	} else {
		cfg.WhenValues = cond.values
	}
	return ui.ConditionalField(cfg)
}

func (fb *formBuilder) control(ctx context.Context, f schema.Field, label string) render.HTML {
	help, id := fb.m.help(ctx, f.Name), "eui-f-"+f.Name
	if fb.locked[f.Name] || (fb.create && fb.m.createLocked(f)) || (!fb.create && fb.m.locked(f)) {
		return fb.readOnly(ctx, f, label)
	}
	if fb.masked[f.Name] && !fb.create {
		return fb.maskedControl(ctx, f, label, help, id)
	}
	if kind, ok := fb.b.ui.kindOf(fb.m, f); ok {
		return fb.kindInput(ctx, f, label, help, id, kind)
	}
	return fb.typedInput(ctx, f, label, help, id)
}

func (fb *formBuilder) readOnly(ctx context.Context, f schema.Field, label string) render.HTML {
	val := fb.readOnlyValue(ctx, f)
	return ui.DetailList(ui.DetailListConfig{Stacked: true, Items: []ui.DetailItem{{Label: label, Value: val}}})
}

func (fb *formBuilder) readOnlyValue(ctx context.Context, f schema.Field) render.HTML {
	if k, ok := fb.b.ui.kindOf(fb.m, f); ok && (k.Detail != nil || k.Cell != nil) {
		return fb.kindReadOnlyValue(ctx, f, k)
	}
	var value render.HTML
	if fb.create {
		if v := fb.value(f); v != "" {
			value = render.Text(v)
		}
	} else if row := fb.activeRow(); row != nil {
		value = fb.display(ctx, f, row)
	}
	return cmp.Or(value, muted())
}

func (fb *formBuilder) kindReadOnlyValue(ctx context.Context, f schema.Field, k Kind) render.HTML {
	row, val := fb.row, fb.value(f)
	if !fb.create && fb.displayRow != nil {
		row, val = fb.displayRow, fieldtext.Form(f, fb.m.rowValue(fb.displayRow, f.Name))
	}
	if f.Type == schema.Relation && val != "" && !fb.relationReadable(ctx, f, val) {
		return muted()
	}
	draw := k.Cell
	if k.Detail != nil {
		draw = k.Detail
	}
	return draw(CellContext{Ctx: asCaller(ctx), Entity: fb.m.name, Field: f, Value: val, Row: row})
}

func boolSelectOptions(ctx context.Context) []ui.SelectOption {
	return []ui.SelectOption{
		{Value: "true", Text: i18nui.EntityYes.Text(ctx)},
		{Value: "false", Text: i18nui.EntityNo.Text(ctx)},
	}
}

func (fb *formBuilder) maskedControl(ctx context.Context, f schema.Field, label, help, id string) render.HTML {
	state := i18nui.EntityNotSet.Text(ctx)
	if fb.value(f) != "" {
		state = i18nui.EntitySet.Text(ctx)
	}
	help = state + " · " + i18nui.EntityKeepValue.Text(ctx)
	switch f.Type {
	case schema.Enum:
		return ui.Select(ui.SelectConfig{
			Ctx: ctx, Name: fb.m.inputName(f.Name), Label: label, ID: id, Help: help,
			Placeholder: i18nui.EntityUnchanged.Text(ctx), Options: enumOptions(ctx, fb.m, f, ""),
		})
	case schema.Bool:
		return ui.Select(ui.SelectConfig{
			Ctx: ctx, Name: fb.m.inputName(f.Name), Label: label, ID: id, Help: help,
			Placeholder: i18nui.EntityUnchanged.Text(ctx), Options: boolSelectOptions(ctx),
		})
	case schema.Relation:
		if !fb.m.hasAPI {
			return fb.readOnly(ctx, f, label)
		}
		formID := fb.replaceFormID(f.Name)
		fb.replace = append(fb.replace, f.Name)
		return ui.Stack(ui.StackConfig{Gap: ui.GapSM, Align: ui.AlignStart},
			fb.relationPicker(ctx, f, label, state+" · "+i18nui.EntityReplaceHint.Text(ctx), id, "", formID),
			replaceButton(ctx, formID))
	default:
		return fb.maskedReplaceControl(ctx, f, label, state+" · "+i18nui.EntityReplaceHint.Text(ctx), id)
	}
}

func (fb *formBuilder) maskedReplaceControl(ctx context.Context, f schema.Field, label, help, id string) render.HTML {
	formID := fb.replaceFormID(f.Name)
	fb.replace = append(fb.replace, f.Name)
	ph, owner := i18nui.EntityNewValue.Text(ctx), html.Attrs{"form": formID}
	var input render.HTML
	if f.Type == schema.Text || f.Type == schema.JSON {
		input = ui.TextArea(ui.TextAreaConfig{
			Ctx: ctx, Name: fb.m.inputName(f.Name), Label: label, ID: id, Rows: 4,
			Help: help, Placeholder: ph, Required: true, ExtraAttrs: owner,
		})
	} else {
		step := ""
		if s := numberStep(f, ""); s > 0 {
			step = bound(&s)
		}
		input = ui.FormField(ui.FormFieldConfig{
			Label: label, For: id, Help: help, Required: true,
			Input: func(c headless.FieldControl) render.HTML {
				return ui.Control(ui.ControlConfig{
					Field: c, Type: inputType(f), Name: fb.m.inputName(f.Name),
					Placeholder: ph, Step: step, ExtraAttrs: owner,
				})
			},
		})
	}
	return ui.Stack(ui.StackConfig{Gap: ui.GapSM, Align: ui.AlignStart}, input, replaceButton(ctx, formID))
}

func replaceButton(ctx context.Context, formID string) render.HTML {
	return ui.Button(ui.ButtonConfig{
		Ctx: ctx, Label: i18nui.EntityReplace.Text(ctx), Type: "submit",
		Variant: ui.ButtonSecondary, Size: ui.ButtonSizeSmall, ExtraAttrs: html.Attrs{"form": formID},
	})
}

func (fb *formBuilder) typedInput(ctx context.Context, f schema.Field, label, help, id string) render.HTML {
	val, ph, required, name := fb.value(f), fb.m.hint(f.Name).Placeholder, f.Required, fb.m.inputName(f.Name)
	switch f.Type {
	case schema.String:
		return ui.TextField(ui.TextFieldConfig{
			Ctx: ctx, Name: name, Label: label, ID: id, Value: val, Placeholder: ph,
			Help: help, Required: required, LabelHidden: fb.compact, ExtraAttrs: patternAttr(f.Pattern),
		})
	case schema.Text:
		return ui.TextArea(ui.TextAreaConfig{
			Ctx: ctx, Name: name, Label: label, ID: id, Value: val, Rows: 4, Placeholder: ph, Help: help, Required: required,
		})
	case schema.JSON:
		return ui.TextArea(ui.TextAreaConfig{
			Name: name, Label: label, ID: id, Value: val, Rows: 6, Placeholder: ph,
			Help: help, Required: required, Monospace: true, JSON: true, Ctx: ctx,
		})
	case schema.Int:
		if fb.compact || !required {
			step := numberStep(f, val)
			return ui.NumberField(ui.NumberFieldConfig{
				Ctx: ctx, Name: name, Label: label, ID: id, Value: val, LabelHidden: fb.compact,
				Help: help, Required: required, Min: f.Min, Max: f.Max, Step: &step,
			})
		}
		return ui.NumberInput(ui.NumberInputConfig{
			Name: name, Label: label, ID: id, Value: intInputValue(val), Ctx: ctx,
			Help: help, Required: required, Min: intBound(f.Min), Max: intBound(f.Max),
		})
	case schema.Float, schema.Decimal:
		step := numberStep(f, val)
		return ui.NumberField(ui.NumberFieldConfig{
			Ctx: ctx, Name: name, Label: label, ID: id, Value: val, Placeholder: ph, LabelHidden: fb.compact,
			Help: help, Required: required, Min: f.Min, Max: f.Max, Step: &step,
		})
	case schema.Bool:
		if !required && !fb.create && val == "" {
			opts := append([]ui.SelectOption{{Value: "", Text: i18nui.EntityNotSet.Text(ctx), Selected: true}}, boolSelectOptions(ctx)...)
			return ui.Select(ui.SelectConfig{Ctx: ctx, Name: name, Label: label, ID: id, Help: help, LabelHidden: fb.compact, Options: opts})
		}
		return render.Join(
			html.Input(html.InputConfig{Type: "hidden", Name: name, Value: "false"}),
			ui.Switch(ui.ToggleConfig{Ctx: ctx, Name: name, Label: label, ID: id, Value: "true", Checked: fieldtext.Truthy(val), Help: help, LabelHidden: fb.compact}),
		)
	case schema.Enum:
		return fb.enumInput(ctx, f, label, help, id, val, required)
	case schema.Date:
		return ui.DateField(ui.DateFieldConfig{
			Ctx: ctx, Name: name, Label: label, ID: id, Value: fieldtext.DateInput(val),
			Help: help, Required: required, LabelHidden: fb.compact,
		})
	case schema.Timestamp:
		v := fieldtext.TimestampInput(val)
		return ui.DateTimeField(ui.DateTimeFieldConfig{
			Ctx: ctx, Name: name, Label: label, ID: id, Value: v, Step: fieldtext.TimestampStep(v),
			Help: help, Required: required,
		})
	case schema.Relation:
		return fb.relationPicker(ctx, f, label, help, id, val, "")
	case schema.Image, schema.File:
		return fb.fileInput(ctx, f, label, help, id, val, ph, required)
	case schema.UUID:
		if fb.create {
			return ui.TextField(ui.TextFieldConfig{Ctx: ctx, Name: name, Label: label, ID: id, Value: val, Placeholder: ph, Help: help})
		}
		return fb.readOnly(ctx, f, label)
	default:
		return ui.FormField(ui.FormFieldConfig{
			Label: label, For: id, Help: help,
			Input: func(c headless.FieldControl) render.HTML {
				return ui.Control(ui.ControlConfig{Field: c, Type: "text", Name: name, Value: val, Placeholder: ph})
			},
		})
	}
}

func (fb *formBuilder) fileInput(ctx context.Context, f schema.Field, label, help, id, val, ph string, required bool) render.HTML {
	if fb.m.uploads() {
		return fb.uploadInput(ctx, f, label, help, id, val, required)
	}
	field := ui.TextField(ui.TextFieldConfig{
		Ctx: ctx, Name: fb.m.inputName(f.Name), Label: label, ID: id, Value: val, Placeholder: ph, Help: help, Required: required,
	})
	if t := fb.b.ui.fileValue(f, label, val, ui.ThumbnailLG); t != "" {
		return ui.Stack(ui.StackConfig{Gap: ui.GapSM}, t, field)
	}
	return field
}

func (fb *formBuilder) enumInput(ctx context.Context, f schema.Field, label, help, id, val string, required bool) render.HTML {
	stale := val != "" && !slices.Contains(f.Values, val)
	if len(f.Values) >= 2 && len(f.Values) <= 4 && required && !fb.compact && !stale {
		return ui.SegmentedControl(ui.SegmentedControlConfig{
			Name: fb.m.inputName(f.Name), ID: id, Label: label, Options: enumSegments(ctx, fb.m, f), Selected: val,
		})
	}
	opts, ph := enumOptions(ctx, fb.m, f, val), ""
	switch {
	case stale:
		ph = i18nui.EntitySelect.Text(ctx)
	case required || len(f.Values) == 0:
	default:
		opts = append([]ui.SelectOption{{Value: "", Text: i18nui.EntitySelect.Text(ctx), Selected: val == ""}}, opts...)
	}
	return ui.Select(ui.SelectConfig{
		Ctx: ctx, Name: fb.m.inputName(f.Name), Label: label, ID: id, Help: help, LabelHidden: fb.compact,
		Placeholder: ph, Options: opts, Required: required,
	})
}

func (fb *formBuilder) relationOpen(ctx context.Context, f schema.Field, cur string) render.HTML {
	if cur == "" {
		return ""
	}
	base, ok := fb.b.ui.relatedBase(ctx, fb.m, f.Name)
	if !ok || !fb.relationReadable(ctx, f, cur) {
		return ""
	}
	_, om, ok := fb.b.ui.targetMeta(f.To)
	if !ok {
		return ""
	}
	if row, err := om.getRow(ctx, cur); err != nil || row == nil {
		return ""
	}
	return ui.LinkButton(ui.LinkButtonConfig{
		Label: i18nui.EntityOpen.Text(ctx, map[string]any{"entity": om.singular(ctx)}),
		Href:  under(base, url.PathEscape(cur)), Variant: ui.ButtonSecondary, Icon: "arrow-up-right", IconOnly: true,
	})
}

func (fb *formBuilder) kindInput(ctx context.Context, f schema.Field, label, help, id string, kind Kind) render.HTML {
	if kind.Input == nil {
		return fb.typedInput(ctx, f, label, help, id)
	}
	val, ph := fb.value(f), fb.m.hint(f.Name).Placeholder
	kctx := i18n.WithTranslator(asCaller(ctx), fb.m.tr)
	return contain(kctx, fb.m.name, "input "+f.Name, func() (render.HTML, error) {
		return kind.Input(InputContext{
			Ctx: kctx, Entity: fb.m.name, Field: f, Name: fb.m.inputName(f.Name), Value: val, Placeholder: ph,
			Label: label, Help: help, Control: headless.FieldControl{ID: id, Required: f.Required},
		}), nil
	})
}

// changedFields names the fields whose stored and hooked reads differ; a
// nil skip keeps every field.
func changedFields(m *meta, raw, hooked map[string]any, skip func(schema.Field) bool) map[string]bool {
	out := map[string]bool{}
	for _, f := range m.fields {
		if (skip == nil || !skip(f)) && fieldtext.Cell(m.rowValue(raw, f.Name)) != fieldtext.Cell(m.rowValue(hooked, f.Name)) {
			out[f.Name] = true
		}
	}
	return out
}

type showWhenCond struct {
	field  string
	values []string
}

func parseShowWhen(m *meta, text string) (showWhenCond, error) {
	fields := slices.Clone(m.fields)
	for i := range fields {
		fields[i].NoQuery = false
	}
	p, err := dsl.ParsePredicate(text, fields)
	if err != nil || p == nil || (p.Op != filter.OpEq && p.Op != filter.OpIn) {
		return showWhenCond{}, fmt.Errorf("entityui: show_when %q is not one term", text)
	}
	values := p.Values
	if p.Op == filter.OpEq {
		values = []string{p.Value}
	}
	if len(values) == 0 {
		return showWhenCond{}, fmt.Errorf("entityui: show_when %q names no values", text)
	}
	return showWhenCond{field: p.Field, values: values}, nil
}

func enumOptions(ctx context.Context, m *meta, f schema.Field, cur string) []ui.SelectOption {
	opts := make([]ui.SelectOption, len(f.Values))
	for i, v := range f.Values {
		opts[i] = ui.SelectOption{Value: v, Text: m.valueLabel(ctx, f.Name, v), Selected: v == cur}
	}
	return opts
}

func enumSegments(ctx context.Context, m *meta, f schema.Field) []ui.SegmentedOption {
	opts := make([]ui.SegmentedOption, len(f.Values))
	for i, v := range f.Values {
		opts[i] = ui.SegmentedOption{Value: v, Label: m.valueLabel(ctx, f.Name, v)}
	}
	return opts
}

func inputType(f schema.Field) string {
	switch f.Type {
	case schema.Int, schema.Float, schema.Decimal:
		return "number"
	case schema.Date:
		return "date"
	case schema.Timestamp:
		return "datetime-local"
	default:
		return "text"
	}
}

func patternAttr(p string) html.Attrs {
	if p == "" || strings.Contains(strings.ReplaceAll(p, "(?:", ""), "(?") {
		return nil
	}
	return html.Attrs{"pattern": `[\s\S]*(?:` + p + `)[\s\S]*`}
}

func numberStep(f schema.Field, val string) float64 {
	switch f.Type {
	case schema.Int:
		return 1
	case schema.Float:
		return math.Pow10(-openScale)
	case schema.Decimal:
		return decimalStep(f, val, columnScale(f, openScale))
	default:
		return 0
	}
}

const (
	openScale     = 9
	maxStepDigits = 300
)

func decimalStep(f schema.Field, val string, digits int) float64 {
	return min(fractionStep(val, digits), fractionStep(bound(f.Min), digits))
}

func fractionStep(val string, digits int) float64 {
	if _, frac, ok := strings.Cut(strings.TrimSpace(val), "."); ok && len(frac) > digits && len(frac) <= 15 {
		if _, err := strconv.ParseUint(frac, 10, 64); err == nil {
			digits = len(frac)
		}
	}
	return math.Pow10(-min(digits, maxStepDigits))
}

func intInputValue(s string) int {
	n, _ := strconv.Atoi(strings.TrimSpace(s))
	return n
}

func intBound(b *float64) int {
	if b == nil || math.IsNaN(*b) {
		return 0
	}
	const limit = 1 << 53
	v := math.Max(-limit, math.Min(math.Trunc(*b), limit))
	if v >= math.MaxInt {
		return math.MaxInt
	}
	if v <= math.MinInt {
		return math.MinInt
	}
	return int(v)
}
