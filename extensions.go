package main

import (
	"context"
	"fmt"

	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/entityui"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

var visitTitle = i18n.Define("fieldops.visit", "Visit")

// entityExtensions adds the customer and address panel to the job screen, so
// a technician sees where to go without editing rights over the job.
func entityExtensions(fw *framework.App) entityui.Extensions {
	return entityui.Extensions{FilesURL: filesURL, Entities: map[string]entityui.Extension{
		"jobs": {Side: []entityui.SidePanel{{Key: "visit", Title: visitTitle, Build: func(rc entityui.RecordContext) (component.Component, error) {
			return visitPanel{fw: fw, id: rc.Record.ID}, nil
		}}}},
	}}
}

type visitPanel struct {
	component.ContextOnly
	fw *framework.App
	id string
}

func (p visitPanel) RenderCtx(ctx context.Context) render.HTML {
	jobs, err := p.fw.Reader(ctx, "jobs")
	if err != nil {
		return ""
	}
	job, err := jobs.Get(p.id, "customer", "site", "technician")
	if err != nil {
		return ""
	}
	return ui.DetailList(ui.DetailListConfig{Spread: true, Items: []ui.DetailItem{
		{Label: "Customer", Value: related(job, "customer", "name")},
		{Label: "Phone", Value: related(job, "customer", "phone")},
		{Label: "Site", Value: related(job, "site", "name")},
		{Label: "Address", Value: related(job, "site", "address")},
		{Label: "Technician", Value: related(job, "technician", "name")},
	}})
}

// relatedText reads one field of an included record, "" when there is none.
func relatedText(row map[string]any, relation, field string) string {
	rec, ok := row[relation].(map[string]any)
	if !ok || rec[field] == nil {
		return ""
	}
	return fmt.Sprint(rec[field])
}

func related(row map[string]any, relation, field string) render.HTML {
	return render.Text(relatedText(row, relation, field))
}
