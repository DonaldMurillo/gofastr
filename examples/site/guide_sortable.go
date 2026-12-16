package main

import (
	"context"
	"errors"
	"mime"
	"net/http"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func priorities(items []ui.SortableItem) render.HTML {
	return ui.SortableList(ui.SortableListConfig{
		ID: "priorities", Label: "Release priorities",
		Name: "priorities", Items: items,
	})
}

func priorityForm(ctx context.Context, items []ui.SortableItem) render.HTML {
	const path = "/__site/sortable/move?list=priorities"
	save := interactive.Post(path).OnSuccess(interactive.SetSignal("priority-list")).OnSuccessToast("Order saved")
	return ui.Form(ui.FormConfig{Ctx: ctx, Action: path, HideSubmit: true, ExtraAttrs: save.Attrs()},
		interactive.BindHTML(ui.Box(ui.BoxConfig{}, priorities(items)), "priority-list"),
		ui.Cluster(ui.ClusterConfig{Align: ui.AlignCenter},
			ui.Button(ui.ButtonConfig{Type: "submit", Label: "Save order", Variant: ui.ButtonPrimary}),
			ui.Button(ui.ButtonConfig{Type: "reset", Label: "Reset", Variant: ui.ButtonSecondary}),
		),
	)
}

func localAgenda() render.HTML {
	return ui.SortableList(ui.SortableListConfig{
		Label: "Meeting agenda",
		Items: []ui.SortableItem{
			{Key: "demo", Label: "Show the new checkout"},
			{Key: "feedback", Label: "Review customer feedback"},
			{Key: "plan", Label: "Pick the next release date"},
		},
	})
}

func ticket(key, title, owner, kind string, tone ui.StatusVariant) ui.SortableItem {
	return ui.SortableItem{
		Key: key, Label: title,
		Preview: ui.Stack(ui.StackConfig{},
			html.Strong(html.TextConfig{}, render.Text(title)),
			ui.Cluster(ui.ClusterConfig{Align: ui.AlignCenter},
				ui.Avatar(ui.AvatarConfig{Name: owner, Size: ui.AvatarSm}),
				ui.Muted(render.Text(owner)),
				ui.StatusBadge(ui.StatusBadgeConfig{Label: kind, Variant: tone, Dot: true}),
			),
		),
	}
}

func priorityItems(keys []string) []ui.SortableItem {
	items := []ui.SortableItem{
		ticket("retry", "Fix checkout retries", "Maya Chen", "Bug", ui.StatusDanger),
		ticket("export", "Export invoices", "Leo Ruiz", "Feature", ui.StatusInfo),
		ticket("search", "Add order search", "Sam Patel", "Feature", ui.StatusInfo),
	}
	if keys == nil {
		return items
	}
	if len(keys) != len(items) {
		return nil
	}
	byKey := make(map[string]ui.SortableItem, len(items))
	for _, item := range items {
		byKey[item.Key] = item
	}
	var sorted []ui.SortableItem
	for _, key := range keys {
		item, found := byKey[key]
		if !found {
			return nil
		}
		sorted = append(sorted, item)
		delete(byKey, key)
	}
	return sorted
}

func guidePriorities(ctx context.Context) render.HTML {
	var items []ui.SortableItem
	if req := app.RequestFromContext(ctx); req != nil {
		if cookie, err := req.Cookie("priorities"); err == nil {
			items = priorityItems(strings.Split(cookie.Value, ","))
		}
	}
	if items == nil {
		items = priorityItems(nil)
	}
	return priorityForm(ctx, items)
}

func savePriorities(writer http.ResponseWriter, req *http.Request) {
	keys := req.PostForm["priorities"]
	media, _, _ := mime.ParseMediaType(req.Header.Get("Content-Type"))
	if media == "application/json" {
		var body struct {
			Priorities []string `json:"priorities"`
			CSRF       string   `json:"_csrf"`
		}
		if err := handler.DecodeStrict(req.Body, &body); err != nil {
			if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
				http.Error(writer, "request body too large", http.StatusRequestEntityTooLarge)
				return
			}
			http.Error(writer, "Invalid order", http.StatusBadRequest)
			return
		}
		keys = body.Priorities
	}
	items := priorityItems(keys)
	if len(keys) == 0 || items == nil {
		http.Error(writer, "Expected each priority once", http.StatusBadRequest)
		return
	}
	writer.Header().Set("Cache-Control", "no-store")
	http.SetCookie(writer, &http.Cookie{
		Name: "priorities", Value: strings.Join(keys, ","), Path: "/components/sortablelist",
		HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: req.TLS != nil,
	})
	if media != "application/json" {
		http.Redirect(writer, req, "/components/sortablelist", http.StatusSeeOther)
		return
	}
	writer.Header().Set("Content-Type", "text/html; charset=utf-8")
	writer.Write([]byte(priorities(items)))
}
