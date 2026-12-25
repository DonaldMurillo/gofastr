package desktop

import (
	"context"
	"encoding/json"

	"github.com/DonaldMurillo/gofastr/core/textsafe"
)

const maxNotificationPathBytes = maxDeepLinkBytes

func validNotificationPath(p string) bool {
	return p == "" || len(p) <= maxNotificationPathBytes && validNavigatePath(p)
}

// Notify shows an OS notification; a Path a deep link could not open is an invalid_input *Error.
func (b *Battery) Notify(ctx context.Context, n Notification) error {
	if !validNotificationPath(n.Path) {
		return &Error{Code: CodeInvalidInput, Message: "path " + windowPathRequirements + " and at most 2048 bytes"}
	}
	return b.shell.Notifier().Show(ctx, n)
}

func (b *Battery) handleNotificationClick(n Notification) {
	b.queueDelivery(deepLinkDelivery{click: &n})
}

func (b *Battery) deliverNotificationClick(w Window, n Notification) {
	defer func() {
		if v := recover(); v != nil {
			b.logger.Error("desktop: notification click panicked", "panic", textsafe.Recovered(v))
		}
	}()
	path := n.Path
	if decide := b.cfg.OnNotificationClick; decide != nil {
		p, ok := decide(n)
		if !ok {
			return
		}
		path = p
	}
	if err := w.Focus(); err != nil {
		b.logger.Warn("desktop: focusing the main window for a notification click failed", "error", err.Error())
	}
	if path == "" {
		return
	}
	if !validNotificationPath(path) {
		b.logger.Warn("desktop: a clicked notification's path fails the navigate grammar", "path", scrubDeepLink(path))
		return
	}
	b.awaitPageRuntime(w, "the notification's path")
	b.navigatePage(w, path)
}

func (b *Battery) notificationsCapability() Capability {
	return Capability{
		Name:        "notifications",
		Description: "Operating-system user notifications.",
		Version:     1,
		Methods: []Method{
			{
				Name:        "show",
				Description: "Shows a notification with the given title, subtitle, and body; a click opens the app path in the main window.",
				Permission:  "notifications:show",
				Input: json.RawMessage(`{"type":"object","properties":{` +
					`"title":{"type":"string"},"subtitle":{"type":"string"},"body":{"type":"string"},"path":{"type":"string"}},` +
					`"required":["title"]}`),
				Handler: func(ctx context.Context, in json.RawMessage) (any, error) {
					var req struct {
						Title    string `json:"title"`
						Subtitle string `json:"subtitle"`
						Body     string `json:"body"`
						Path     string `json:"path"`
					}
					if err := decodeInput(in, &req); err != nil {
						return nil, err
					}
					if req.Title == "" {
						return nil, &Error{Code: CodeInvalidInput, Message: "title is required"}
					}
					if len(req.Title) > 200 {
						return nil, &Error{Code: CodeInvalidInput, Message: "title must be at most 200 characters"}
					}
					if len(req.Subtitle) > 200 {
						return nil, &Error{Code: CodeInvalidInput, Message: "subtitle must be at most 200 characters"}
					}
					if len(req.Body) > 2000 {
						return nil, &Error{Code: CodeInvalidInput, Message: "body must be at most 2000 characters"}
					}
					if err := b.Notify(ctx, Notification{Title: req.Title, Subtitle: req.Subtitle, Body: req.Body, Path: req.Path}); err != nil {
						return nil, err
					}
					return nil, nil
				},
			},
		},
	}
}
