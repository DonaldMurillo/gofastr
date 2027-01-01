package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/ai"
	"github.com/DonaldMurillo/gofastr/battery/ai/chatgpt"
	"github.com/DonaldMurillo/gofastr/battery/desktop"
	"github.com/DonaldMurillo/gofastr/battery/desktop/aivault"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/framework/localapp"
)

var (
	denied       = errors.New("operation unavailable")
	title        = i18n.Define("ticketdesk.title", "Ticket desk")
	pickProvider = i18n.Define("ticketdesk.provider", "Inference provider")
	connectLabel = i18n.Define("ticketdesk.connect", "Connect")
)

type options struct {
	project project
	plan    bool
	api     ai.Provider
}

type assistant struct {
	pending *review
	closed  bool
	options
	mu          sync.Mutex
	stop        context.CancelFunc
	operation   string
	owner       func() string
	emit        func(string) error
	selected    string
	provider    ai.Provider
	planSession *chatgpt.Session
	vault       *aivault.Vault
}

type selection struct {
	Operation string `json:"operation"`
	Tickets   []int  `json:"tickets"`
	Review    string `json:"review"`
	Provider  string `json:"provider"`
	Model     string `json:"model"`
}

type connection struct {
	Problem  string   `json:"problem,omitempty"`
	Models   []string `json:"models"`
	Identity string   `json:"identity"`
}

func (a *assistant) capability() desktop.Capability {
	cap := desktop.Capability{Name: "tickets", Version: 2, Description: "Use the selected provider for Field guide tickets"}
	for _, name := range []string{"connect", "disconnect", "summarize", "draft", "confirm", "cancel", "usage"} {
		permission := "tickets:assist"
		if name == "confirm" {
			permission = "tickets:create"
		}
		if name == "cancel" || name == "disconnect" {
			permission = ""
		}
		cap.Methods = append(cap.Methods, desktop.Method{Name: name, Permission: permission, Handler: func(ctx context.Context, in json.RawMessage) (any, error) {
			user, _ := handler.GetUser(ctx)
			u, ok := user.(*localapp.User)
			if !ok || u == nil || u.GetID() == "" || u.GetID() != a.owner() {
				return nil, denied
			}
			return a.call(ctx, name, in)
		}})
	}
	return cap
}

func (a *assistant) call(ctx context.Context, name string, in json.RawMessage) (result any, err error) {
	if name == "cancel" {
		a.mu.Lock()
		a.cancel(in)
		a.mu.Unlock()
		return nil, nil
	}
	req, err := ai.Decode(string(in), func(s selection) error {
		if s.Provider == "" {
			return denied
		}
		return nil
	})
	if err != nil {
		return nil, denied
	}
	a.mu.Lock()
	if a.stop != nil || a.closed {
		a.mu.Unlock()
		return nil, denied
	}
	ctx, a.stop = context.WithTimeout(ctx, 4*time.Minute)
	if name == "summarize" || name == "connect" || name == "draft" {
		a.operation = req.Operation
	}
	a.mu.Unlock()
	defer func() {
		if a.finish(ctx, name) && (name == "summarize" || name == "draft" || name == "connect" && err != nil) {
			result, err = nil, desktop.ErrCancelled
		}
	}()
	return a.execute(ctx, name, req)
}
func (a *assistant) execute(ctx context.Context, name string, req selection) (any, error) {
	if name != "confirm" && name != "usage" {
		a.pending = nil
	}
	if name == "usage" && a.plan && req.Provider == "plan" {
		return nil, aivault.ManageUsage(ctx)
	}
	if name == "connect" {
		return a.connect(ctx, req.Provider)
	}
	if a.selected != req.Provider {
		return nil, denied
	}
	switch name {
	case "disconnect":
		return a.disconnect(ctx)
	case "confirm":
		return nil, a.confirm(ctx, req.Review)
	case "summarize", "draft":
		text, err := a.generate(ctx, req, name == "draft")
		if err == ai.ErrUnauthorized {
			return connection{Problem: "reconnect"}, nil
		}
		return text, err
	}
	return nil, denied
}

func (a *assistant) openPlan(ctx context.Context) (string, error) {
	if !a.plan {
		return "", denied
	}
	if a.planSession == nil {
		v, err := aivault.Open(appID, a.owner(), "field-guide")
		if err != nil {
			slog.WarnContext(ctx, "ChatGPT plan storage", "error", err)
			return "", denied
		}
		session, err := chatgpt.New("Ticket desk", v)
		if err != nil {
			// The window says only that storage failed; the log says what to install or unlock.
			slog.WarnContext(ctx, "ChatGPT plan storage", "error", err)
			v.Close()
			return "", denied
		}
		a.vault, a.planSession = v, session
	}
	status, err := a.planSession.Status(ctx)
	if err != nil {
		return "", denied
	}
	if !status.Connected {
		if err = a.planSession.Connect(ctx); err != nil {
			return "", err
		}
		status, err = a.planSession.Status(ctx)
	}
	if err != nil || !status.Connected {
		return "", denied
	}
	return "ChatGPT plan authorized · " + status.Email, nil
}

// A failed vault write blocks Status until Disconnect clears the slot.
// Select the plan for cleanup only, without authorizing inference.
func (a *assistant) planFailure(ctx context.Context, cause error) (connection, error) {
	if a.planSession != nil {
		if _, err := a.planSession.Status(context.WithoutCancel(ctx)); err == ai.ErrUnavailable {
			a.selected, a.provider = "plan", nil
			return connection{Problem: "storage"}, nil
		}
	}
	return connection{}, cause
}

func (a *assistant) connect(ctx context.Context, id string) (connection, error) {
	var c connection
	if a.selected != "" && a.selected != id {
		return c, denied
	}
	var p ai.Provider
	switch id {
	case "demo":
		p = ai.Fake{Model: ai.Model{ID: "demo"}, Chunks: []string{"Map pins ", "need two fixes. ", "Keep them after restart ", "and prevent duplicates ", "on repeated imports."}}
		c.Identity = "Simulator connected"
	case "api":
		p = a.api
		c.Identity = "OpenAI API · Separate charges apply"
	case "plan":
		label, err := a.openPlan(ctx)
		if err != nil {
			return a.planFailure(ctx, err)
		}
		p = a.planSession
		c.Identity = label
	default:
		return c, denied
	}
	if p == nil {
		return c, denied
	}
	a.selected, a.provider = id, p
	models, err := p.Models(ctx)
	if err != nil && id == "plan" {
		c.Identity = ""
		c.Problem = "catalog"
		if err == ai.ErrUnauthorized {
			c.Problem = "reconnect"
		}
		return c, nil
	}
	if err != nil {
		a.selected = ""
		a.provider = nil
		return connection{}, err
	}
	for _, m := range models {
		c.Models = append(c.Models, m.ID)
	}
	return c, nil
}

func (a *assistant) shutdown() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.closed = true
	if a.stop != nil {
		a.stop()
		return nil
	}
	if a.vault != nil {
		return a.vault.Close()
	}
	return nil
}

func (a *assistant) finish(ctx context.Context, name string) bool {
	a.mu.Lock()
	cancelled := ctx.Err() != nil
	if cancelled && name == "draft" {
		a.pending = nil
	}
	a.operation = ""
	a.stop()
	a.stop = nil
	if a.closed && a.vault != nil {
		a.vault.Close()
	}
	a.mu.Unlock()
	return cancelled
}

func (a *assistant) disconnect(ctx context.Context) (connection, error) {
	var result connection
	if a.selected == "plan" {
		if err := a.planSession.Disconnect(ctx); err != nil {
			status, statusErr := a.planSession.Status(ctx)
			if statusErr != nil || status.Connected {
				return result, denied
			}
			result.Problem = "revocation"
		}
	}
	a.selected = ""
	a.provider = nil
	return result, nil
}
