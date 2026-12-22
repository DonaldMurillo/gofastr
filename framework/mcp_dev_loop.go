package framework

import (
	"context"
	"os"

	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/internal/devstate"
)

// registerDevLoopTools serves the record gofastr dev keeps of its loop, when that is what started the app. The output
// holds panic text, so it needs the loop's key.
func (a *App) registerDevLoopTools() error {
	dir := os.Getenv(devstate.DirEnv)
	if dir == "" {
		return nil
	}
	var open, keyed []mcpToolSpec
	for _, t := range devstate.Tools(dir) {
		spec := mcpToolSpec{name: t.Name, description: t.Description, schema: t.Schema, handler: t.Handler}
		if t.Name == devstate.OutputTool {
			keyed = append(keyed, spec)
			continue
		}
		spec.handler = func(context.Context, map[string]any) (any, error) { return devstate.OpenStatus(dir), nil }
		open = append(open, spec)
	}
	if err := a.registerBuiltinTools("dev loop tool", open, readOnlyToolHints(), mcp.WithDevImplied()); err != nil {
		return err
	}
	if a.devInspect == nil {
		return nil
	}
	return a.registerBuiltinTools("dev loop tool", keyed, readOnlyToolHints(), mcp.WithDevImplied(), mcp.WithToolGate(a.devInspect.admits))
}
