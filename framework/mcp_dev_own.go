package framework

import (
	"context"
	"fmt"
	"runtime/debug"

	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/internal/devstate"
	"github.com/DonaldMurillo/gofastr/internal/panicstack"
)

// DevTool is a tool the app gives the coding agent that works on it through gofastr dev mcp.
type DevTool struct {
	Name        string
	Description string
	// Input are the arguments. Run gets them checked against it, under their wire names.
	Input []schema.Field
	// ReadOnly says that Run changes nothing, so a client need not ask before it calls.
	ReadOnly bool
	// Run answers with text, a value to encode as JSON, or an mcp.ToolResult. The agent sees its error, its panic and
	// what it printed.
	Run func(ctx context.Context, args map[string]any) (any, error)
}

// AddDevTool gives the agent t, in place of GoFastr's own tool of that name if there is one. Call it before the app
// starts. Outside gofastr dev it does nothing.
func (a *App) AddDevTool(t DevTool) {
	d := a.devInspect
	if d == nil {
		return
	}
	switch {
	case t.Name == "" || t.Description == "" || t.Run == nil:
		panic(fmt.Sprintf("framework: AddDevTool %q: a DevTool needs a Name, a Description and a Run", t.Name))
	case devstate.Reserved(t.Name):
		panic(fmt.Sprintf("framework: AddDevTool %q: gofastr dev mcp answers that name itself; choose another", t.Name))
	case d.adds(t.Name):
		panic(fmt.Sprintf("framework: AddDevTool %q: the app already adds a tool of that name", t.Name))
	case d.served:
		panic(fmt.Sprintf("framework: AddDevTool %q: the app has started; add it before", t.Name))
	}
	d.added = append(d.added, t)
}

// adds reports whether the app brings its own tool called name.
func (d *devInspector) adds(name string) bool {
	if d == nil {
		return false
	}
	for _, t := range d.added {
		if t.Name == name {
			return true
		}
	}
	return false
}

func (a *App) registerAddedDevTools() error {
	d := a.devInspect
	if d == nil {
		return nil
	}
	d.served = true
	for _, t := range d.added {
		hints := actingToolHints(true)
		if t.ReadOnly {
			hints = readOnlyToolHints()
		}
		err := a.MCP.RegisterTool(t.Name, t.Description, schema.JSONSchema(t.Input), d.handler(t), hints, mcp.WithDevImplied(), mcp.WithToolGate(d.admits))
		if err != nil {
			return fmt.Errorf("framework: AddDevTool: %w", err)
		}
	}
	return nil
}

func (d *devInspector) handler(t DevTool) mcp.ToolHandler {
	return func(ctx context.Context, args map[string]any) (any, error) {
		ctx, cancel := context.WithTimeout(ctx, devToolBudget)
		defer cancel()
		mark := devstate.MarkOutput(d.dir)
		out := runDevTool(ctx, t, args)
		if printed := printedSince(ctx, d.dir, mark, out.IsError); printed != "" {
			out.Content = append(out.Content, mcp.TextContent("printed:\n"+printed))
		}
		return out, nil
	}
}

func runDevTool(ctx context.Context, t DevTool, args map[string]any) (out mcp.ToolResult) {
	defer func() {
		if v := recover(); v != nil {
			out = devstate.Refused("panic: " + textsafe.Recovered(v) + "\n" + topFrames(panicstack.Origin(string(debug.Stack()))))
		}
	}()
	value, err := t.Run(ctx, args)
	if err == nil {
		out, err = devToolResult(value)
	}
	if err != nil {
		return devstate.Refused(err.Error())
	}
	return out
}

func devToolResult(value any) (mcp.ToolResult, error) {
	switch v := value.(type) {
	case nil:
		return mcp.ToolResult{Content: []mcp.Content{mcp.TextContent("done")}}, nil
	case string:
		return mcp.ToolResult{Content: []mcp.Content{mcp.TextContent(v)}}, nil
	case mcp.ToolResult:
		return v, nil
	}
	return devstate.Answer(value)
}
