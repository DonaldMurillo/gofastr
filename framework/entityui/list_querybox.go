package entityui

import (
	"context"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/framework/dsl"
	"github.com/DonaldMurillo/gofastr/framework/filter"

	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func (b *ListBuilder) queryField(ctx context.Context, s *listState) render.HTML {
	if !b.queryBox {
		return ""
	}
	m := s.m
	queryable := make([]schema.Field, 0, len(m.fields))
	names := make([]string, 0, len(m.fields))
	for _, f := range m.fields {
		if f.NoQuery || s.refusedRel[f.Name] {
			continue
		}
		queryable = append(queryable, f)
		names = append(names, f.Name)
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
		ui.TextField(ui.TextFieldConfig{Ctx: ctx,
			Name:        s.p.filter,
			ID:          "eui-" + listIDSafe(s.key, m.name) + "-filter",
			Label:       i18nui.EntityQueryBoxField.Text(ctx),
			Value:       box,
			Placeholder: example,
			Help:        i18nui.EntityQueryBoxHelp.Text(ctx),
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

const maxFilterRows = 10

const maxFilterRowValue = 200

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
		if !rowValue(v) || !slices.ContainsFunc(allOps, func(o queryRowOp) bool {
			return o.op == ops[i]
		}) {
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
	texts := make([]string, 0, len(rest))
	for _, t := range rest {
		texts = append(texts, termText(t))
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
	terms := make([]string, 0, len(rows)+1)
	for _, r := range rows {
		terms = append(terms, r.Field+" "+r.Op+" "+dsl.Quote(r.Value))
	}
	_, err := dsl.ParsePredicate(composeFilter(terms, box), queryable)
	return err == nil
}

func andTerms(p *filter.Predicate) []*filter.Predicate {
	if len(p.Children) == 0 || p.Or {
		return []*filter.Predicate{p}
	}
	terms := make([]*filter.Predicate, 0, len(p.Children))
	for i := range p.Children {
		terms = append(terms, &p.Children[i])
	}
	return terms
}

func rowOp(p *filter.Predicate) (string, bool) {
	if len(p.Children) > 0 {
		return "", false
	}
	op, ok := map[filter.FilterOp]string{
		filter.OpEq: "=", filter.OpNe: "!=", filter.OpLike: "contains",
		filter.OpGt: ">", filter.OpLt: "<", filter.OpGte: ">=", filter.OpLte: "<=",
	}[p.Op]
	return op, ok
}

func filterRowsField(ctx context.Context, s *listState, queryable []schema.Field, rows []ui.FilterRow) render.HTML {
	fields := make([]ui.SelectOption, 0, len(queryable))
	var system []ui.SelectOption
	for _, f := range queryable {
		o := ui.SelectOption{Value: f.Name, Text: s.m.label(ctx, f.Name)}
		if s.m.system(f) {
			system = append(system, o)
			continue
		}
		fields = append(fields, o)
	}
	fields = append(fields, system...)
	allOps := rowOps()
	ops := make([]ui.SelectOption, 0, len(allOps))
	for _, o := range allOps {
		ops = append(ops, ui.SelectOption{Value: o.op, Text: o.key.Text(ctx)})
	}
	return ui.FilterRows(ui.FilterRowsConfig{
		ID:         "eui-" + listIDSafe(s.key, s.m.name) + "-rows",
		FieldName:  s.p.rowF,
		OpName:     s.p.rowO,
		ValueName:  s.p.rowV,
		Fields:     fields,
		Operators:  ops,
		Rows:       rows,
		Legend:     i18nui.EntityFilterRows.Text(ctx),
		FieldLabel: i18nui.EntityFilterRowField.Text(ctx),
		OpLabel:    i18nui.EntityFilterRowOp.Text(ctx),
		ValueLabel: i18nui.EntityFilterRowValue.Text(ctx),
		Ctx:        ctx,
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
	var enum, number, text, flag string
	for _, f := range fields {
		switch {
		case f.Name == "id":
		case f.Type == schema.Enum:
			if enum == "" && len(f.Values) > 0 && !strings.ContainsAny(f.Values[0], `"\`) {
				enum = f.Name + ` = "` + f.Values[0] + `"`
			}
		case f.Type == schema.Int, f.Type == schema.Float, f.Type == schema.Decimal:
			if number == "" {
				number = f.Name + " > 100"
			}
		case f.Type == schema.String, f.Type == schema.Text:
			if text == "" {
				text = f.Name + ` contains "a"`
			}
		case f.Type == schema.Bool:
			if flag == "" {
				flag = f.Name + " = true"
			}
		}
	}
	parts := make([]string, 0, 2)
	for _, p := range []string{enum, number, text, flag} {
		if p != "" && len(parts) < 2 {
			parts = append(parts, p)
		}
	}
	return strings.Join(parts, " and ")
}
