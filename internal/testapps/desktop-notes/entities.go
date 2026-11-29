package main

import (
	"context"
	"errors"
	"log/slog"

	"github.com/DonaldMurillo/gofastr/battery/desktop"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
)

func registerNotesEntity(app *framework.App) {
	app.Entity("notes", framework.EntityConfig{
		Scope:        &framework.ScopeConfig{OwnerField: "user_id"},
		SearchFields: []string{"title", "body"},
		Display: &framework.DisplayConfig{
			Singular:    "Note",
			Plural:      "Notes",
			TitleFields: []string{"title"},
			Columns:     []string{"title", "updated_at"},
			Fields: map[string]framework.FieldDisplay{
				"user_id": {Omit: true},
			},
		},
		Fields: []schema.Field{
			{Name: "user_id", Type: schema.String},
			{Name: "title", Type: schema.String, Required: true, Max: new(200.0)},
			{Name: "body", Type: schema.Text},
		},
	})
}

type noteRow struct {
	Title string `json:"title"`
}

func registerNotesHooks(app *framework.App, d *desktop.Battery) {
	framework.OnAfterCreate[noteRow](app, "notes", func(ctx context.Context, n *noteRow) error {
		if d == nil {
			return nil
		}
		if !notifyOnSave(d) {
			return nil
		}
		err := d.Notify(ctx, desktop.Notification{Title: "Saved", Subtitle: "Notes", Body: n.Title})
		var de *desktop.Error
		if err == nil || (errors.As(err, &de) && de.Code == desktop.CodeUnsupported) {
			return nil
		}
		slog.Warn("desktop-notes: notification failed", "error", err)
		return nil
	})
}

func notifyOnSave(d *desktop.Battery) bool {
	return d.Preferences().Bool("notify_on_save")
}

type localUser struct{ id string }

func (u localUser) GetID() string      { return u.id }
func (u localUser) GetEmail() string   { return "local@" + u.id }
func (u localUser) GetRoles() []string { return nil }

func localUserCtx(ctx context.Context, d *desktop.Battery) context.Context {
	return handler.SetUser(ctx, localUser{id: d.LocalUserID()})
}
