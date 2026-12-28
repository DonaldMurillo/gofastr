package entityui

import (
	"context"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/dsl"
	"github.com/DonaldMurillo/gofastr/framework/filter"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func (b *ListBuilder) queryField(ctx context.Context, s *listState) render.HTML {
	if !b.queryBox {
		return ""
	}
	m := s.m
	queryable, names := make([]schema.Field, 0, len(m.fields)), make([]string, 0, len(m.fields))
	for _, f := range m.fields {
		if !f.NoQuery && !s.refusedRel[f.Name] {
			queryable, names = append(queryable, f), append(names, f.Name)
		}
	}
	example := queryExample(queryable)
	var ref []ui.DetailItem
	if example != "" {
		ref = append(ref, ui.DetailItem{Label: i18nui.EntityQueryBoxExample.Text(ctx), Value: ui.InlineCode(example)})
	}
	ref = append(ref,
		ui.DetailItem{Label: i18nui.EntityQueryBoxOperators.Text(ctx), Value: codeRun(queryOperators...)},
		ui.DetailItem{Label: i18nui.EntityQueryBoxJoin.Text(ctx), Value: codeRun("and", "or", "( )")},
		ui.DetailItem{Label: i18nui.EntityQueryBoxFields.Text(ctx), Value: codeRun(names...)},
	)
	rows, box := filterRowsOf(s, queryable)
	return render.Join(
		filterRowsField(ctx, s, queryable, rows),
		ui.TextField(ui.TextFieldConfig{
			Ctx: ctx, Name: s.p.filter, ID: "eui-" + listIDSafe(s.key, m.name) + "-filter",
			Label: i18nui.EntityQueryBoxField.Text(ctx), Value: box, Placeholder: example, Help: i18nui.EntityQueryBoxHelp.Text(ctx),
		}),
		ui.DetailList(ui.DetailListConfig{Items: ref}),
	)
}

type queryRowOp struct {
	op  string
	key i18n.Phrase
}

func rowOps() []queryRowOp {
	return []queryRowOp{
		{"=", i18nui.EntityFilterOpEq},
		{"!=", i18nui.EntityFilterOpNe},
		{"contains", i18nui.EntityFilterOpLike},
		{">", i18nui.EntityFilterOpGt},
		{"<", i18nui.EntityFilterOpLt},
		{">=", i18nui.EntityFilterOpGte},
		{"<=", i18nui.EntityFilterOpLte},
	}
}

const (
	maxFilterRows     = 10
	maxFilterRowValue = 200
)

func rowValue(v string) bool {
	return v != "" && v == strings.TrimSpace(v) && len([]rune(v)) <= maxFilterRowValue
}

func rowTerms(m *meta, fields, ops, values []string) []string {
	return rowTermsFor(m, nil, fields, ops, values)
}

func rowTermsFor(m *meta, refused map[string]bool, fields, ops, values []string) []string {
	var out []string
	allOps := rowOps()
	for i := 0; i < len(fields) && i < maxFilterRows; i++ {
		f, ok := m.field(fields[i])
		if !ok || f.NoQuery || refused[f.Name] || i >= len(ops) || i >= len(values) {
			continue
		}
		v := strings.TrimSpace(values[i])
		if !rowValue(v) || !slices.ContainsFunc(allOps, func(o queryRowOp) bool { return o.op == ops[i] }) {
			continue
		}
		out = append(out, f.Name+" "+ops[i]+" "+dsl.Quote(v))
	}
	return out
}

func composeFilter(terms []string, box string) string {
	if box != "" {
		if len(terms) > 0 {
			box = "(" + box + ")"
		}
		terms = append(terms, box)
	}
	return strings.Join(terms, " and ")
}

func filterRowsOf(s *listState, queryable []schema.Field) (rows []ui.FilterRow, box string) {
	if s.filterPred == nil {
		return nil, s.filterText
	}
	const drawn = maxFilterRows - 1 // ui.FilterRows adds a blank row
	var rest []*filter.Predicate
	for _, t := range andTerms(s.filterPred) {
		if op, ok := rowOp(t); ok && rowValue(t.Value) && len(rows) < drawn {
			rows = append(rows, ui.FilterRow{Field: t.Field, Op: op, Value: t.Value})
			continue
		}
		rest = append(rest, andTerms(t)...)
	}
	if len(rest) == 1 {
		return rows, predicateText(rest[0])
	}
	texts := make([]string, len(rest))
	for i, t := range rest {
		texts[i] = termText(t)
	}
	box = strings.Join(texts, " and ")
	if !submits(rows, box, queryable) {
		return nil, predicateText(s.filterPred)
	}
	return rows, box
}

// submits reports whether the parser takes the filter these rows and box
// post: the box's own group can put one at its limit past it.
func submits(rows []ui.FilterRow, box string, queryable []schema.Field) bool {
	terms := make([]string, len(rows))
	for i, r := range rows {
		terms[i] = r.Field + " " + r.Op + " " + dsl.Quote(r.Value)
	}
	_, err := dsl.ParsePredicate(composeFilter(terms, box), queryable)
	return err == nil
}

func andTerms(p *filter.Predicate) []*filter.Predicate {
	if len(p.Children) == 0 || p.Or {
		return []*filter.Predicate{p}
	}
	terms := make([]*filter.Predicate, len(p.Children))
	for i := range p.Children {
		terms[i] = &p.Children[i]
	}
	return terms
}

func rowOp(p *filter.Predicate) (string, bool) {
	if len(p.Children) > 0 {
		return "", false
	}
	op, ok := filterOpSymbols[p.Op]
	return op, ok
}

func filterRowsField(ctx context.Context, s *listState, queryable []schema.Field, rows []ui.FilterRow) render.HTML {
	fields := make([]ui.SelectOption, 0, len(queryable))
	var system []ui.SelectOption
	for _, f := range queryable {
		o := ui.SelectOption{Value: f.Name, Text: s.m.label(ctx, f.Name)}
		if s.m.system(f) {
			system = append(system, o)
		} else {
			fields = append(fields, o)
		}
	}
	allOps := rowOps()
	ops := make([]ui.SelectOption, len(allOps))
	for i, o := range allOps {
		ops[i] = ui.SelectOption{Value: o.op, Text: o.key.Text(ctx)}
	}
	return ui.FilterRows(ui.FilterRowsConfig{
		ID:        "eui-" + listIDSafe(s.key, s.m.name) + "-rows",
		FieldName: s.p.rowF, OpName: s.p.rowO, ValueName: s.p.rowV,
		Fields: append(fields, system...), Operators: ops, Rows: rows,
		Legend: i18nui.EntityFilterRows.Text(ctx), FieldLabel: i18nui.EntityFilterRowField.Text(ctx),
		OpLabel: i18nui.EntityFilterRowOp.Text(ctx), ValueLabel: i18nui.EntityFilterRowValue.Text(ctx), Ctx: ctx,
	})
}

var queryOperators = []string{"=", "!=", "<", ">", "<=", ">=", "contains", "in [a, b]"}

func codeRun(texts ...string) render.HTML {
	parts := make([]render.HTML, 0, 2*len(texts))
	for i, t := range texts {
		if i > 0 {
			parts = append(parts, render.Text(" "))
		}
		parts = append(parts, ui.InlineCode(t))
	}
	return render.Join(parts...)
}

func queryExample(fields []schema.Field) string {
	var slots [4]string // enum, number, text, flag
	for _, f := range fields {
		if idx, ex := fieldExample(f); idx >= 0 && slots[idx] == "" {
			slots[idx] = ex
		}
	}
	parts := make([]string, 0, 2)
	for _, p := range slots {
		if p != "" && len(parts) < 2 {
			parts = append(parts, p)
		}
	}
	return strings.Join(parts, " and ")
}

func fieldExample(f schema.Field) (int, string) {
	if f.Name == "id" {
		return -1, ""
	}
	switch f.Type {
	case schema.Enum:
		if len(f.Values) > 0 && !strings.ContainsAny(f.Values[0], `"\`) {
			return 0, f.Name + ` = "` + f.Values[0] + `"`
		}
	case schema.Int, schema.Float, schema.Decimal:
		return 1, f.Name + " > 100"
	case schema.String, schema.Text:
		return 2, f.Name + ` contains "a"`
	case schema.Bool:
		return 3, f.Name + " = true"
	default:
		return -1, ""
	}
	return -1, ""
}
