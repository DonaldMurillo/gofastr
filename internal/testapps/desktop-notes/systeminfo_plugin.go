package main

import (
	"context"
	"encoding/json"
	"runtime"

	"github.com/DonaldMurillo/gofastr/battery/desktop"
	"github.com/DonaldMurillo/gofastr/framework"
)

type systemInfoPlugin struct{}

func (systemInfoPlugin) Name() string { return "systeminfo" }

func (systemInfoPlugin) Init(app *framework.App) error {
	d, err := desktop.FromApp(app)
	if err != nil {
		app.Logger().Warn("desktop-notes: systeminfo plugin found no desktop battery", "error", err)
		return nil
	}
	return d.Register(desktop.Capability{
		Name:        "systeminfo",
		Description: "Machine facts the notes app demonstrates plugin capabilities with.",
		Version:     1,
		Methods: []desktop.Method{
			{
				Name:        "cpuCount",
				Description: "Returns the number of logical CPUs.",
				Output:      json.RawMessage(`{"type":"object","properties":{"count":{"type":"integer"}}}`),
				Handler: func(ctx context.Context, in json.RawMessage) (any, error) {
					return map[string]any{"count": runtime.NumCPU()}, nil
				},
			},
		},
	})
}
