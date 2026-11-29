// Command desktop-notes is the desktop battery's dogfood app, a
// local-first notes app run in the OS WebView or over HTTP with --serve:
//
//	go run ./internal/testapps/desktop-notes              # opens the window
//	go run ./internal/testapps/desktop-notes --serve :8080
//	gofastr desktop run   --pkg ./internal/testapps/desktop-notes
//	gofastr desktop build --id dev.gofastr.desktop-notes --name Notes --scheme gofastr-notes --pkg ./internal/testapps/desktop-notes
package main

import (
	"context"
	_ "embed"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"strings"

	"github.com/DonaldMurillo/gofastr/battery/desktop"
	"github.com/DonaldMurillo/gofastr/battery/desktop/native"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/filter"
	fwimage "github.com/DonaldMurillo/gofastr/framework/image"
	"github.com/DonaldMurillo/gofastr/framework/isolation"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"github.com/DonaldMurillo/gofastr/internal/fileperm"
)

//go:embed static/desktop-notes.js
var pageJS []byte

const appID = "dev.gofastr.desktop-notes"

var serveFlag = flag.String("serve", "", "serve the same app over HTTP at this address instead of opening a desktop window")

var addrFlag = flag.String("addr", "", "alias of --serve, the flag gofastr dev passes to the app it launches")

func main() {
	flag.Parse()

	app, d, err := buildApp(nil)
	if err != nil {
		log.Fatal(err)
	}

	addr := *serveFlag
	if addr == "" {
		addr = *addrFlag
	}
	if addr == "" {
		addr = os.Getenv("PORT")
	}
	if addr != "" {
		resolved, err := isolation.ListenAddr(".", addr)
		if err != nil {
			log.Fatal(err)
		}
		if err := app.Start(resolved); err != nil {
			log.Fatal(err)
		}
		return
	}
	if err := d.Run(app); err != nil {
		log.Fatal(err)
	}
}

func buildApp(shell desktop.Shell) (*framework.App, *desktop.Battery, error) {
	opts, err := desktop.AppOptions(appID)
	if err != nil {
		return nil, nil, err
	}
	app := framework.NewApp(append(opts,
		framework.WithConfig(framework.AppConfig{Name: "desktop-notes", APIPrefix: "api"}),
	)...)

	registerNotesEntity(app)

	var d *desktop.Battery
	d = native.New(desktop.Config{
		ID:     appID,
		Title:  "Notes",
		Width:  960,
		Height: 680,
		Style: desktop.WindowStyle{
			Chrome:   desktop.ChromeUnified,
			Material: desktop.MaterialWindow,
		},
		Shell:    shell,
		Settings: &desktop.WindowSpec{Path: "/settings", Title: "Settings", Width: 520, Height: 460},
		Preferences: []desktop.Preference{
			{Key: "notify_on_save", Label: prefNotifyOnSave, Kind: desktop.PreferenceBool, Default: true},
			{Key: "export_folder", Label: prefExportFolder, Kind: desktop.PreferenceString, Default: ""},
		},
		DeepLink: &desktop.DeepLinkConfig{Scheme: "gofastr-notes"},
		Tray: &desktop.Tray{
			Title:   "Notes",
			Tooltip: trayTooltip,
			Icon:    appIconPNG(),
			Menu: &desktop.Menu{Items: []desktop.MenuItem{
				{Title: menuShow, Role: desktop.RoleShow},
				{Title: menuNewNote, Navigate: "/notes/create"},
				{Title: menuQuickNote, Handler: func(ctx context.Context) error {
					if _, err := d.OpenWindow(desktop.Widget("/widget", 320, 280)); err != nil {
						return fmt.Errorf("open quick note: %w", err)
					}
					return nil
				}},
				{Title: menuSettings, Role: desktop.RoleSettings},
				{Role: desktop.RoleSeparator},
				{Role: desktop.RoleQuit},
			}},
			CloseHidesWindow: true,
		},
		Menu: &desktop.Menu{Items: []desktop.MenuItem{
			{Title: menuFile, Children: []desktop.MenuItem{
				{Title: menuNewNote, Key: "cmd+n", Navigate: "/notes/create"},
				{Title: menuExportAll, Key: "cmd+e", Handler: func(ctx context.Context) error {
					return exportAll(ctx, app, d)
				}},
				{Title: menuSettings, Role: desktop.RoleSettings},
				{Role: desktop.RoleSeparator},
				{Title: menuCheckUpdates, Handler: func(ctx context.Context) error {
					return checkForUpdates(ctx, d)
				}},
				{Role: desktop.RoleQuit},
			}},
		}},
		Update: updateConfigFromEnv(),
	})

	site, err := buildSite(app, d)
	if err != nil {
		return nil, nil, err
	}
	app.Router().Get("/desktop-notes.js", uihost.ScriptHandler(pageJS))
	app.Mount(uihost.New(site,
		uihost.WithExtraScripts(uihost.ScriptURL("/desktop-notes.js", pageJS)),
		uihost.WithAppIcon(appIconPNG()),
	))

	app.RegisterBattery(d)
	app.RegisterPlugin(systemInfoPlugin{})
	registerNotesHooks(app, d)
	return app, d, nil
}

func exportAll(ctx context.Context, app *framework.App, d *desktop.Battery) error {
	if d == nil {
		return nil
	}
	path, err := d.Shell().Dialogs().SaveFile(ctx, desktop.SaveOptions{DefaultName: "notes.md"})
	if err == desktop.ErrCancelled {
		return nil
	}
	if err != nil {
		return fmt.Errorf("save dialog: %w", err)
	}
	if path == "" {
		return nil
	}
	var b strings.Builder
	const pageSize = 1000
	ownerCtx := localUserCtx(ctx, d)
	for offset := 0; ; offset += pageSize {
		rows, err := app.MustCrudHandler("notes").ListAll(ownerCtx, crud.ListOptions{
			Limit: pageSize, Offset: offset,
			Sorts: []filter.ParsedSort{{Field: "updated_at", Desc: true}},
		})
		if err != nil {
			return fmt.Errorf("load notes: %w", err)
		}
		for _, row := range rows {
			title, _ := row["title"].(string)
			body, _ := row["body"].(string)
			b.WriteString("# " + title + "\n\n")
			if body != "" {
				b.WriteString(body + "\n\n")
			}
		}
		if len(rows) < pageSize {
			break
		}
	}
	if err := fileperm.WriteOwnerOnly(path, []byte(b.String())); err != nil {
		return fmt.Errorf("write export: %w", err)
	}
	return d.Emit("notes_exported", map[string]any{"path": path})
}

func updateConfigFromEnv() *desktop.UpdateConfig {
	feed, key := os.Getenv("NOTES_UPDATE_FEED"), os.Getenv("NOTES_UPDATE_KEY")
	if feed == "" || key == "" {
		return nil
	}
	return &desktop.UpdateConfig{FeedURL: feed, PublicKey: key}
}

func checkForUpdates(ctx context.Context, d *desktop.Battery) error {
	if d == nil {
		return nil
	}
	res, err := d.CheckForUpdates(ctx)
	var de *desktop.Error
	switch {
	case err == nil && res.Available:
		return d.Emit("update_available", map[string]string{"version": res.Version, "notes": res.Notes})
	case err == nil:
		return d.Emit("update_none", map[string]string{"version": res.Version})
	case errors.As(err, &de) && de.Code == desktop.CodeUnsupported:
		return d.Emit("update_none", map[string]string{"version": ""})
	default:
		return fmt.Errorf("check for updates: %w", err)
	}
}

func appIconPNG() []byte {
	img, err := fwimage.NewGradient(512, 512, "#0E7C86", "#4338CA")
	if err != nil {
		return nil
	}
	b, err := img.PNG().Bytes()
	if err != nil {
		return nil
	}
	return b
}
