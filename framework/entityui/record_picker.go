package entityui

import (
	"cmp"
	"context"
	"net/http"
	"net/url"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/filter"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/internal/fieldtext"
)

const (
	pickerRows            = 20
	pickerScan            = 500
	pickerBodyLimit int64 = 4 << 10
	maxPickerQuery        = 200
)

func pickerID(field string) string { return "eui-f-" + field }

func (fb *formBuilder) relationPicker(ctx context.Context, f schema.Field, label, help, id, cur, form string) render.HTML {
	if !fb.m.hasAPI {
		return fb.readOnly(ctx, f, label)
	}
	opts, more, refused, err := fb.b.ui.pickerOptions(ctx, f, "")
	if err != nil {
		return slotFailed(ctx)
	}
	plural := f.To
	if _, om, ok := fb.b.ui.targetMeta(f.To); ok {
		plural = strings.ToLower(om.plural(ctx))
	}
	return ui.Picker(ui.PickerConfig{
		Name: fb.m.inputName(f.Name), ID: id, Label: label, Help: help,
		Required:    f.Required && !fb.masked[f.Name],
		Value:       cur,
		ValueLabel:  fb.pickerValueLabel(ctx, f, cur, refused),
		Form:        form,
		Placeholder: i18nui.EntityPickerSearch.Text(ctx, map[string]any{"entities": plural}),
		Options:     opts, More: more,
		Endpoint: fb.m.api + "/_pick?field=" + url.QueryEscape(f.Name),
		Action:   render.Join(fb.relationOpen(ctx, f, cur), fb.relationNew(ctx, f)),
		Ctx:      ctx,
	})
}

func (fb *formBuilder) pickerValueLabel(ctx context.Context, f schema.Field, cur string, refused bool) string {
	if cur == "" {
		return ""
	}
	if refused || !fb.relationReadable(ctx, f, cur) {
		return "—"
	}
	if other, err := fb.b.ui.entityFor(f.To); err == nil {
		if t, ok := fb.b.ui.RecordTitle(ctx, other.GetName(), cur); ok && t != "" {
			return t
		}
	}
	return cur
}

func (fb *formBuilder) relationNew(ctx context.Context, f schema.Field) render.HTML {
	base, ok := fb.b.ui.relatedBase(ctx, fb.m, f.Name)
	if !ok {
		return ""
	}
	other, om, ok := fb.b.ui.targetMeta(f.To)
	if !ok || !canCreate(ctx, om) {
		return ""
	}
	createPath := fb.b.ui.createScreenPath(other, base)
	if createPath == "" {
		return ""
	}
	return ui.LinkButton(ui.LinkButtonConfig{
		Label: i18nui.EntityNew.Text(ctx, map[string]any{"entity": om.singular(ctx)}),
		Href:  createPath, Variant: ui.ButtonSecondary, Icon: "plus", IconOnly: true,
	})
}

func (u *UI) pickerOptions(ctx context.Context, f schema.Field, q string) (opts []ui.PickerOption, more string, refused bool, err error) {
	other, err := u.entityFor(f.To)
	if err != nil {
		return nil, "", true, nil
	}
	om, err := u.meta(other.GetName())
	if err != nil {
		return nil, "", false, err
	}
	if !canReadRelated(ctx, om.ch) {
		return nil, "", true, nil
	}
	list, byTitle, needle := pickerListOptions(om, q)
	rows, err := om.listRows(ctx, list)
	if err != nil {
		return nil, "", false, err
	}
	opts, more = u.collectPickerOptions(ctx, om, rows, byTitle, needle)
	return opts, more, false, nil
}

func pickerListOptions(om *meta, q string) (list crud.ListOptions, byTitle bool, needle string) {
	q = strings.TrimSpace(q)
	if r := []rune(q); len(r) > maxPickerQuery {
		q = string(r[:maxPickerQuery])
	}
	list = crud.ListOptions{Fields: om.readTitleFields(), Limit: pickerRows + 1, Sorts: []filter.ParsedSort{{Field: om.pk}}}
	if tf := om.titleField(); tf != "" {
		if tff, ok := om.field(tf); ok && !tff.NoQuery {
			list.Sorts = []filter.ParsedSort{{Field: tf}, {Field: om.pk}}
		}
	}
	byTitle = q != "" && len(om.e.Config.SearchFields) == 0
	if byTitle {
		list.Limit = pickerScan
	} else if q != "" {
		list.Search = q
	}
	return list, byTitle, strings.ToLower(q)
}

func (u *UI) collectPickerOptions(ctx context.Context, om *meta, rows []map[string]any, byTitle bool, needle string) (opts []ui.PickerOption, more string) {
	for _, r := range rows {
		oid := fieldtext.Cell(om.rowValue(r, om.pk))
		record := om.lookupRecord(ctx, oid, r)
		if record == nil {
			continue
		}
		label := cmp.Or(u.rowTitles(ctx, om, []map[string]any{record}, 0)[0], oid)
		if byTitle && !strings.Contains(strings.ToLower(label), needle) {
			continue
		}
		if len(opts) == pickerRows {
			return opts, i18nui.EntityPickerMore.Text(ctx, map[string]any{"n": pickerRows})
		}
		opts = append(opts, ui.PickerOption{Value: oid, Label: label})
	}
	return opts, ""
}

type pickerBody struct {
	Q string `json:"q"`
}

// PickerHandler serves POST <api>/_pick?field=<field>: a relation
// picker's search, answered with option rows for that field's input. It
// answers 405 to another method, 403 to a cross-site post, 404 for a
// field that is not an editable relation, the entity's read refusal
// (401 or 403), 415, 413 or 400 for a bad body, 403 when the caller may
// not read the related entity, and 500 when the read fails.
func (u *UI) PickerHandler(entityName string) http.Handler {
	return u.fetchPostHandler(func(w http.ResponseWriter, r *http.Request) { u.servePicker(w, r, entityName) })
}

func (u *UI) servePicker(w http.ResponseWriter, r *http.Request, entityName string) {
	m, err := u.meta(entityName)
	if err != nil || !m.hasAPI {
		writeStatusError(w, r, http.StatusNotFound)
		return
	}
	ctx := m.withTranslator(r.Context())
	if !requireRead(w, r, ctx, m) {
		return
	}
	f, ok := u.pickerField(w, r, m)
	if !ok {
		return
	}
	if !handler.IsJSONContentType(r.Header.Get("Content-Type")) {
		writeBulkError(w, r, http.StatusUnsupportedMediaType, i18n.ReasonJSONMediaType)
		return
	}
	var body pickerBody
	if !decodeBody(w, r, pickerBodyLimit, &body) {
		return
	}
	opts, more, refused, err := u.pickerOptions(ctx, f, body.Q)
	if err != nil {
		writeStatusError(w, r, http.StatusInternalServerError)
		return
	}
	if refused {
		writeBulkError(w, r, http.StatusForbidden, reasonAccessDenied)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(ui.PickerRows(pickerID(f.Name), opts, more)))
}

func (u *UI) pickerField(w http.ResponseWriter, r *http.Request, m *meta) (schema.Field, bool) {
	f, ok := m.field(r.URL.Query().Get("field"))
	if !ok || f.Type != schema.Relation || m.system(f) || m.locked(f) || m.omitted(f.Name) {
		writeStatusError(w, r, http.StatusNotFound)
		return schema.Field{}, false
	}
	return f, true
}
