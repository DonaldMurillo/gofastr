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

// rendered adapts finished markup to a component.
type rendered render.HTML

func (h rendered) Render() render.HTML { return render.HTML(h) }

// visitPanel tells whoever opens a job where to go and whom to call. A
// technician's form has no such fields, since technicians cannot change them.
func visitPanel(fw *framework.App) entityui.SidePanel {
	return entityui.SidePanel{
		Key: "visit", Title: i18n.Define("fieldops.visit", "Visit"),
		Build: func(rc entityui.RecordContext) (component.Component, error) {
			job, err := one(rc.Ctx, fw, "jobs", rc.Record.ID, "customer", "site", "technician")
			if err != nil {
				return nil, err
			}
			var items []ui.DetailItem
			add := func(label string, from any, field string) {
				row, _ := from.(map[string]any)
				if v, ok := row[field].(string); ok && v != "" {
					items = append(items, ui.DetailItem{Label: label, Value: render.Text(v)})
				}
			}
			add("Customer", job["customer"], "name")
			add("Phone", job["customer"], "phone")
			add("Site", job["site"], "name")
			add("Address", job["site"], "address")
			add("Technician", job["technician"], "name")
			if day, ok := job["scheduledFor"].(string); ok && day != "" {
				items = append(items, ui.DetailItem{Label: "Scheduled for", Value: render.Text(day)})
			}
			return rendered(ui.DetailList(ui.DetailListConfig{Items: items, Inline: true})), nil
		},
	}
}

// one reads a record exactly as the caller could over GET.
func one(ctx context.Context, fw *framework.App, entity, id string, includes ...string) (map[string]any, error) {
	reader, err := fw.Reader(ctx, entity)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", entity, err)
	}
	return reader.Get(id, includes...)
}
