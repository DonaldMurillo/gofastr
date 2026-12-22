package framework

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/core/schema"
)

func answerWith(value any, err error) func(context.Context, map[string]any) (any, error) {
	return func(context.Context, map[string]any) (any, error) { return value, err }
}

func TestAppAddsItsOwnDevTools(t *testing.T) {
	a := devApp(t, func(a *App) {
		a.AddDevTool(DevTool{
			Name: "seed_notes", Description: "Fill the database.", Input: []schema.Field{
				{Name: "count", Type: schema.Int, Required: true, Min: new(1.0), Max: new(9.0)}, {Name: "note_kind", WireName: "kind", Type: schema.String, Pattern: "^[a-z]+$"},
			},
			Run: func(_ context.Context, args map[string]any) (any, error) {
				return map[string]any{"made": args["count"]}, nil
			},
		})
		a.AddDevTool(DevTool{Name: "app_routes", Description: "Ours.", ReadOnly: true, Run: answerWith("our routes", nil)})
		a.AddDevTool(DevTool{Name: "dev_db_query", Description: "Ours.", Run: answerWith(mcp.ToolResult{Content: []mcp.Content{mcp.TextContent("our rows")}}, nil)})
		a.AddDevTool(DevTool{Name: "fails", Description: "Fails.", Run: answerWith(nil, errors.New("no disk"))})
		a.AddDevTool(DevTool{Name: "odd", Description: "Answers what JSON cannot hold.", Run: answerWith(func() {}, nil)})
		a.AddDevTool(DevTool{Name: "panics", Description: "Panics.", Run: func(context.Context, map[string]any) (any, error) { explode(); return nil, nil }})
		a.AddDevTool(DevTool{Name: "quiet", Description: "Says nothing.", Run: answerWith(nil, nil)})
	})
	for _, tc := range []struct {
		tool, want string
		args       map[string]any
		isError    bool
	}{
		{"seed_notes", `{"made":3}`, map[string]any{"count": 3}, false},
		{"seed_notes", "count: ", map[string]any{"count": 10}, true},
		{"seed_notes", "kind: ", map[string]any{"count": 1, "kind": "A"}, true},
		{"seed_notes", `{"made":9}`, map[string]any{"count": 9, "kind": "a"}, false},
		{"app_routes", "our routes", nil, false},
		{"dev_db_query", "our rows", nil, false},
		{"fails", "no disk", nil, true},
		{"odd", "unsupported type", nil, true},
		{"panics", "panic: kaput\ngithub.com/DonaldMurillo/gofastr/framework.explode", nil, true},
		{"quiet", "done", nil, false},
	} {
		out := callDev(t, a, tc.tool, tc.args, nil)
		if out.IsError != tc.isError || !strings.Contains(out.Content[0].Text, tc.want) {
			t.Errorf("%s = %+v, want %q", tc.tool, out, tc.want)
		}
	}
	if got := listDev(t, a, a.devInspect.key); !containsAll(got, []string{"app_plugins", "app_unmounted", "dev_db_schema", "dev_requests"}) {
		t.Errorf("replacing a tool lost others: %v", got)
	}
	var refused devAnswer
	if err := askMCP(t, a, a.devInspect.key, "tools/call", map[string]any{"name": "seed_notes", "arguments": map[string]any{"count": "three"}}, &refused); err == nil && !refused.IsError {
		t.Errorf("a wrong argument reached the tool: %+v", refused)
	}
	if open := listDev(t, a, ""); slices.Contains(open, "seed_notes") || slices.Contains(open, "app_routes") {
		t.Errorf("a client without the key sees the app's tools: %v", open)
	}
	a.guardDevMCPBind("0.0.0.0:8080", "tcp")
	if a.MCP.HasTool("seed_notes") {
		t.Error("the app's tool stays on an exposed address")
	}
}

func TestAddDevToolShowsWhatItPrinted(t *testing.T) {
	a := devApp(t, func(a *App) {
		a.AddDevTool(DevTool{Name: "chatty", Description: "Prints.", Run: func(context.Context, map[string]any) (any, error) {
			f, err := os.OpenFile(a.devInspect.dir+"/output.log", os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
			if err != nil {
				return nil, err
			}
			_, err = fmt.Fprintln(f, "made 3 notes")
			return "ok", errors.Join(err, f.Close())
		}})
	})
	out := callDev(t, a, "chatty", nil, nil)
	if len(out.Content) != 2 || out.Content[1].Text != "printed:\nmade 3 notes" {
		t.Errorf("answer = %+v", out)
	}
}

func TestAddDevToolRefusesAToolNobodyCouldCall(t *testing.T) {
	run := answerWith(nil, nil)
	a := devApp(t, func(a *App) { a.AddDevTool(DevTool{Name: "mine", Description: "d", Run: run}) })
	late := a.devInspect
	a.devInspect = &devInspector{added: late.added}
	for want, tool := range map[string]DevTool{
		"needs a Name":           {Description: "d", Run: run},
		"a Description":          {Name: "x", Run: run},
		"and a Run":              {Name: "x", Description: "d"},
		"answers that name":      {Name: "browser_open", Description: "d", Run: run},
		"already adds a tool of": {Name: "mine", Description: "d", Run: run},
	} {
		checkAddPanics(t, a, tool, want)
	}
	a.devInspect = late
	checkAddPanics(t, a, DevTool{Name: "x", Description: "d", Run: run}, "has started")

	a.devInspect = nil
	a.AddDevTool(DevTool{})
	if a.DevPeople() != nil {
		t.Error("accounts outside gofastr dev")
	}
}

func checkAddPanics(t *testing.T, a *App, tool DevTool, want string) {
	t.Helper()
	defer func() {
		if v := fmt.Sprint(recover()); !strings.Contains(v, want) {
			t.Errorf("%+v: %s, want %q", tool.Name, v, want)
		}
	}()
	a.AddDevTool(tool)
}
