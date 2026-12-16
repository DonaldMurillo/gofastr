// Command ai-desktop runs a single-owner ticket assistant inside GoFastr Desktop.
package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"log"
	"runtime"
	"sync"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/desktop"
	"github.com/DonaldMurillo/gofastr/battery/desktop/native"
	desktopui "github.com/DonaldMurillo/gofastr/battery/desktop/ui"
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/localapp"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

const appID = "dev.gofastr.ticketdesk"

//go:embed panel.js
var panel []byte

type screen struct{}

func (screen) ScreenTitle(context.Context) string       { return "Ticket desk" }
func (screen) ScreenDescription(context.Context) string { return "Review project tickets locally" }
func (screen) Render() render.HTML {
	return ui.Container(ui.ContainerConfig{Width: ui.ContainerNarrow, Pad: ui.ContainerPadPage},
		ui.Stack(ui.StackConfig{},
			ui.PageHeader(ui.PageHeaderConfig{Title: "Ticket desk", Subtitle: "Simulation · No account or network required"}),
			ui.Card(ui.CardConfig{},
				render.Text("T-14 · Offline maps lose pins on restart. T-21 · Importing the same map twice duplicates its pins.")),
			ui.Button(ui.ButtonConfig{ID: "connect", Label: "Connect simulator"}),
			ui.Select(ui.SelectConfig{Name: "model", Label: "Model", Placeholder: "Connect to list models", Disabled: true}),
			ui.Cluster(ui.ClusterConfig{}, ui.Button(ui.ButtonConfig{ID: "run", Label: "Summarize tickets", Disabled: true}), ui.Button(ui.ButtonConfig{ID: "cancel", Label: "Cancel", Variant: ui.ButtonSecondary, Disabled: true}), ui.Button(ui.ButtonConfig{ID: "disconnect", Label: "Disconnect", Variant: ui.ButtonSecondary, Disabled: true})),
			html.Div(html.DivConfig{ID: "status", Role: "status"}, render.Text("Disconnected")),
			html.Div(html.DivConfig{ID: "answer", Role: "region", AriaLabel: "Summary"}),
		))
}

type assistant struct {
	mu        sync.Mutex
	connected bool
	stop      context.CancelFunc
	operation string
	owner     func() string
	emit      func(string) error
}

var denied = errors.New("operation unavailable")

func (a *assistant) capability() desktop.Capability {
	cap := desktop.Capability{Name: "tickets", Version: 1, Description: "Summarize the Field guide tickets"}
	for _, name := range []string{"connect", "disconnect", "summarize", "cancel"} {
		cap.Methods = append(cap.Methods, desktop.Method{Name: name, Permission: "tickets:assist", Handler: func(ctx context.Context, in json.RawMessage) (any, error) {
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
	a.mu.Lock()
	defer a.mu.Unlock()
	if name == "cancel" {
		a.cancel(in)
		return nil, nil
	}
	if name == "disconnect" {
		a.connected = false
		if a.stop != nil {
			a.stop()
		}
		return nil, nil
	}
	if a.stop != nil {
		return nil, denied
	}
	switch name {
	case "connect":
		a.connected = true
		return []string{"demo"}, nil
	case "summarize":
		var req struct {
			Model     string `json:"model"`
			Operation string `json:"operation"`
		}
		if !a.connected || json.Unmarshal(in, &req) != nil || req.Model != "demo" {
			return nil, denied
		}
		a.operation = req.Operation
		ctx, a.stop = context.WithTimeout(ctx, time.Minute)
		a.mu.Unlock()
		defer func() {
			a.mu.Lock()
			if ctx.Err() != nil {
				result, err = nil, desktop.ErrCancelled
			}
			a.stop()
			a.stop = nil
			a.operation = ""
		}()
		return a.simulate(ctx)
	}
	return nil, denied
}

func (a *assistant) simulate(ctx context.Context) (string, error) {
	var result string
	for _, word := range []string{"Map pins ", "need two fixes. ", "Keep them after restart ", "and prevent duplicates ", "on repeated imports."} {
		select {
		case <-ctx.Done():
			return "", denied
		case <-time.After(180 * time.Millisecond):
		}
		result += word
		if a.emit(result) != nil {
			return "", denied
		}
	}
	return result, nil
}

func setup(d *desktop.Battery) *framework.App {
	opts, err := desktop.AppOptions(appID)
	if err != nil {
		log.Fatal(err)
	}
	site := app.NewApp("Ticket desk")
	site.WithTheme(desktopui.ThemeFor(runtime.GOOS))
	site.Register("/", screen{}, nil)
	url := uihost.ScriptURL("/panel.js", panel)
	web := framework.NewUIHostApp(uihost.New(site, uihost.WithExtraScripts(url)), opts...)
	web.Router().Get("/panel.js", uihost.ScriptHandler(panel))

	a := &assistant{owner: d.LocalUserID}
	a.emit = func(text string) error {
		return d.EmitTo("main", "ticket_delta", delta{Operation: a.operation, Text: text})
	}
	d.MustRegister(a.capability())
	web.RegisterBattery(d)
	return web
}
func main() {
	d := native.New(desktop.Config{ID: appID, Title: "Ticket desk"})
	if err := d.Run(setup(d)); err != nil {
		log.Fatal(err)
	}
}
