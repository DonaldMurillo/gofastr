package framework

import (
	"context"
	"crypto/subtle"
	"errors"
	"os"

	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/framework/dev"
	"github.com/DonaldMurillo/gofastr/internal/devstate"
)

// devInspector holds what the keyed dev tools read. It exists only under gofastr dev with MCP on.
type devInspector struct {
	dir string
	// key is the proof that a caller holds the loop's key, made for this process.
	key      string
	requests devRequestLog
	people   DevPeople
	added    []DevTool
	served   bool
}

func newDevInspector() *devInspector {
	dir := os.Getenv(devstate.DirEnv)
	if dir == "" || !dev.DevMCPEnabled() {
		return nil
	}
	key := devstate.Proof(dir, os.Getpid())
	if key == "" {
		return nil
	}
	return &devInspector{dir: dir, key: key}
}

var errDevKey = errors.New("this tool answers only gofastr dev mcp")

// admits passes a caller that holds the loop's key.
func (d *devInspector) admits(ctx context.Context) error {
	r, ok := mcp.RequestFromContext(ctx)
	if !ok || subtle.ConstantTimeCompare([]byte(r.Header.Get(devstate.KeyHeader)), []byte(d.key)) != 1 {
		return errDevKey
	}
	return nil
}

// registerDevInspectTools serves the tools that read data or act as a user, to callers that hold the loop's key.
func (a *App) registerDevInspectTools() error {
	d := a.devInspect
	if d == nil {
		return nil
	}
	tools := a.devRequestTools()
	if a.DB != nil && a.devDBToolsFn != nil {
		tools = append(tools, a.devDBToolsFn()...)
	}
	if d.people != nil && a.devPeopleToolsFn != nil {
		tools = append(tools, a.devPeopleToolsFn()...)
	}
	if len(a.crons) > 0 && a.devCronToolsFn != nil {
		tools = append(tools, a.devCronToolsFn()...)
	}
	for i := range tools {
		tools[i].handler = devstate.Explained(tools[i].handler)
	}
	return a.registerBuiltinTools("dev inspection tool", tools, mcp.WithDevImplied(), mcp.WithToolGate(d.admits))
}

func actingToolHints(destructive bool) mcp.ToolOption {
	return mcp.WithAnnotations(mcp.Annotations{
		ReadOnlyHint: mcp.Bool(false), DestructiveHint: mcp.Bool(destructive), IdempotentHint: mcp.Bool(false), OpenWorldHint: mcp.Bool(false),
	})
}

// within reads a count a client sent for a tool, which may ignore the bounds in the tool's schema.
func within(n float64, low, high int) int { return int(min(max(n, float64(low)), float64(high))) }

func toolSchema(required []string, props map[string]any) map[string]any {
	s := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

func prop(kind, description string) map[string]any {
	return map[string]any{"type": kind, "description": description}
}
