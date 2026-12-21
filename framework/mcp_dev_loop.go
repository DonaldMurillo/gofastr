package framework

import (
	"os"

	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/internal/devstate"
)

// registerDevLoopTools serves the record gofastr dev keeps of its loop, when that is what started the app.
func (a *App) registerDevLoopTools() error {
	dir := os.Getenv(devstate.DirEnv)
	if dir == "" {
		return nil
	}
	var specs []mcpToolSpec
	for _, t := range devstate.Tools(dir) {
		specs = append(specs, mcpToolSpec{name: t.Name, description: t.Description, schema: t.Schema, handler: t.Handler})
	}
	return a.registerBuiltinTools("dev loop tool", specs, readOnlyToolHints(), mcp.WithDevImplied())
}
