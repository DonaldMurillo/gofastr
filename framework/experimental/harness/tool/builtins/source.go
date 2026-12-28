package builtins

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/tool"
	"github.com/DonaldMurillo/gofastr/internal/jsonexact"
)

// Source is the ToolSource of the built-in tools.
type Source struct {
	// EnabledPacks limits the tools to these packs (see PackTools); empty exposes every built-in.
	EnabledPacks []string
}

func (Source) Name() string { return "builtin" }

// Tools returns the built-in tools in the enabled packs, ToolSearch always among them.
func (s Source) Tools(context.Context) ([]tool.Tool, error) {
	all := []tool.Tool{Read{}, Write{}, Edit{}, Bash{}, Grep{}, Glob{}, Ls{}, WebFetch{}, TaskList{}, Agent{}, ToolSearch{}}
	if len(s.EnabledPacks) == 0 {
		return all, nil
	}
	allowed := map[string]bool{"ToolSearch": true}
	for _, p := range s.EnabledPacks {
		for _, name := range packTools[p] {
			allowed[name] = true
		}
	}
	return slices.DeleteFunc(all, func(t tool.Tool) bool { return !allowed[t.Name()] }), nil
}

var (
	errNotRegular = errors.New("not a regular file")
	packTools     = map[string][]string{
		"fs": {"Read", "Write", "Edit", "Glob", "Ls"}, "search": {"Grep", "Glob"},
		"web": {"WebFetch"}, "git": {"Bash"}, "shell": {"Bash"}, "tasks": {"TaskList"},
		"plan": {"TaskList"}, "agents": {"Agent"}, "agent": {"Agent"}, "subagent": {"Agent"},
	}
)

// PackTools returns the tool names in a built-in pack, or nil for an unknown pack.
func PackTools(pack string) []string { return slices.Clone(packTools[pack]) }

func decodeArgs[T any](name string, raw []byte) (T, error) {
	var v T
	if err := jsonexact.Unmarshal(raw, &v); err != nil {
		return v, fmt.Errorf("%s: invalid arguments: %w", name, err)
	}
	return v, nil
}
func textResult(s string) *tool.ToolResult {
	return &tool.ToolResult{Content: []control.ContentBlock{{Type: "text", Text: s}}}
}
func errorResult(s string) *tool.ToolResult {
	return &tool.ToolResult{Content: []control.ContentBlock{{Type: "text", Text: s}}, IsError: true}
}
func textf(format string, a ...any) (*tool.ToolResult, error) {
	return textResult(fmt.Sprintf(format, a...)), nil
}
func errf(format string, a ...any) (*tool.ToolResult, error) {
	return errorResult(fmt.Sprintf(format, a...)), nil
}
func openRegularPath(path string) (*os.File, error) {
	if info, err := os.Stat(path); err != nil {
		return nil, err
	} else if !info.Mode().IsRegular() {
		return nil, errNotRegular
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		_ = f.Close()
		return nil, errNotRegular
	}
	return f, nil
}
func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}
