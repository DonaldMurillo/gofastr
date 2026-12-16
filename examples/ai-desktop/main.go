// Command ai-desktop runs a single-owner ticket assistant inside GoFastr Desktop.
package main

import (
	"context"
	_ "embed"
	"flag"
	"log"
	"os"
	"runtime"

	"github.com/DonaldMurillo/gofastr/battery/ai"
	"github.com/DonaldMurillo/gofastr/battery/ai/openai"
	"github.com/DonaldMurillo/gofastr/battery/desktop"
	"github.com/DonaldMurillo/gofastr/battery/desktop/native"
	desktopui "github.com/DonaldMurillo/gofastr/battery/desktop/ui"
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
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

type screen struct {
	providers []ui.SelectOption
	project   project
}

func (screen) ScreenTitle(context.Context) string       { return "Ticket desk" }
func (screen) ScreenDescription(context.Context) string { return "Review project tickets locally" }
func (s screen) Render() render.HTML                    { return s.RenderCtx(context.Background()) }
func (s screen) RenderCtx(ctx context.Context) render.HTML {
	return ui.Container(ui.ContainerConfig{Width: ui.ContainerNarrow, Pad: ui.ContainerPadPage},
		ui.Stack(ui.StackConfig{},
			ui.PageHeader(ui.PageHeaderConfig{Title: title.Text(ctx), Subtitle: "Field guide · Selected tickets will be sent to the provider you choose."}),
			ui.Card(ui.CardConfig{},
				s.ticketList(ctx)),
			ui.Select(ui.SelectConfig{Name: "provider", Label: pickProvider.Text(ctx), Options: s.providers}),
			ui.Button(ui.ButtonConfig{ID: "connect", Label: connectLabel.Text(ctx)}),
			html.Div(html.DivConfig{ID: "identity", Role: "status"}),
			ui.Button(ui.ButtonConfig{ID: "usage", Label: "Manage ChatGPT usage", Variant: ui.ButtonSecondary}),
			ui.Select(ui.SelectConfig{Name: "model", Label: "Model", Placeholder: "Connect to list models", Disabled: true}),
			ui.Cluster(ui.ClusterConfig{}, ui.Button(ui.ButtonConfig{ID: "run", Label: "Summarize tickets", Disabled: true}), ui.Button(ui.ButtonConfig{ID: "draft", Label: "Draft follow-up", Variant: ui.ButtonSecondary, Disabled: true}), ui.Button(ui.ButtonConfig{ID: "cancel", Label: "Cancel", Variant: ui.ButtonSecondary, Disabled: true}), ui.Button(ui.ButtonConfig{ID: "disconnect", Label: "Disconnect", Variant: ui.ButtonSecondary, Disabled: true})),
			html.Div(html.DivConfig{ID: "status", Role: "status"}, render.Text("Disconnected")),
			html.Div(html.DivConfig{ID: "answer", Role: "region", AriaLabel: "Result"}),
			ui.Button(ui.ButtonConfig{ID: "confirm", Label: "Create reviewed ticket", Disabled: true}),
		))
}

func setup(d *desktop.Battery) *framework.App { return configure(d, options{}) }
func configure(d *desktop.Battery, cfg options) *framework.App {
	opts, err := desktop.AppOptions(appID)
	if err != nil {
		log.Fatal(err)
	}
	site := app.NewApp("Ticket desk")
	site.WithTheme(desktopui.ThemeFor(runtime.GOOS))
	choices := []ui.SelectOption{{Value: "demo", Text: "Simulator · Offline"}}
	if cfg.plan {
		choices = append(choices, ui.SelectOption{Value: "plan", Text: "ChatGPT · Use subscription"})
	}
	if cfg.api != nil {
		choices = append(choices, ui.SelectOption{Value: "api", Text: "OpenAI API · Billed separately"})
	}
	local := &localProject{}
	if cfg.project == nil {
		cfg.project = local
	}
	site.Register("/", screen{choices, cfg.project}, nil)
	url := uihost.ScriptURL("/panel.js", panel)
	web := framework.NewUIHostApp(uihost.New(site, uihost.WithExtraScripts(url)), opts...)
	if cfg.project == local {
		dir, err := desktop.DataDir(appID)
		if err != nil {
			log.Fatal("Project storage unavailable")
		}
		u, err := localapp.LoadOrMint(dir)
		if err != nil {
			log.Fatal("Local identity unavailable")
		}
		local.db, local.owner = web.DB, u.GetID()
		if initProject(context.Background(), *local) != nil {
			log.Fatal("Project setup failed")
		}
	}
	web.Router().Get("/panel.js", uihost.ScriptHandler(panel))

	a := &assistant{options: cfg, owner: d.LocalUserID}
	a.emit = func(text string) error {
		return d.EmitTo("main", "ticket_delta", delta{Operation: a.operation, Text: text})
	}
	d.MustRegister(a.capability())
	web.RegisterBattery(d)
	web.OnStop(a.shutdown)
	return web
}
func main() {
	plan := flag.Bool("chatgpt", false, "enable experimental local ChatGPT plan authorization after reviewing eligibility")
	model := flag.String("api-model", "", "allow a separately billed Responses model using TICKET_DESK_API_KEY")
	serve := flag.Bool("serve", false, "run the separate project service on loopback")
	shared := flag.Bool("shared", false, "use the separate project service")
	flag.Parse()
	cfg := options{plan: *plan}
	key := os.Getenv("TICKET_DESK_SESSION")
	os.Unsetenv("TICKET_DESK_SESSION")
	if (*serve || *shared) && len(key) < 32 {
		log.Fatal("Set a separate random TICKET_DESK_SESSION of at least 32 bytes")
	}
	if *serve {
		os.Unsetenv("TICKET_DESK_API_KEY")
		if *shared || *plan || *model != "" {
			log.Fatal("Run the project service alone")
		}
		log.Fatal(serveProject(key))
	}
	if *shared {
		cfg.project = sharedProject{key: key}
	}
	if *model != "" {
		p, err := openai.New(os.Getenv("TICKET_DESK_API_KEY"), ai.Model{ID: *model})
		if err != nil {
			log.Fatal("Provide a separate TICKET_DESK_API_KEY")
		}
		cfg.api = p
	}
	os.Unsetenv("TICKET_DESK_API_KEY")

	d := native.New(desktop.Config{ID: appID, Title: "Ticket desk"})
	if err := d.Run(configure(d, cfg)); err != nil {
		log.Fatal(err)
	}
}
