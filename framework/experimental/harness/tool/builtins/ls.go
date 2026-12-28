package builtins

import (
	"cmp"
	"context"
	"os"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/tool"
)

// Ls lists a directory's entries, sorted, with a trailing slash on each subdirectory.
type Ls struct{}

func (Ls) Name() string        { return "Ls" }
func (Ls) Description() string { return "List files and subdirectories in a directory." }
func (Ls) Mutating() bool      { return false }
func (Ls) InputSchema() []byte {
	return []byte(`{"type":"object","properties":{"path":{"type":"string","description":"Directory path (default: working dir)"}},"additionalProperties":false}`)
}
func (Ls) Run(_ context.Context, call tool.ToolCall, _ tool.EventSink) (*tool.ToolResult, error) {
	var args struct{ Path string }
	if len(call.Input) > 0 {
		var err error
		if args, err = decodeArgs[struct{ Path string }]("Ls", call.Input); err != nil {
			return nil, err
		}
	}
	entries, err := os.ReadDir(cmp.Or(args.Path, "."))
	if err != nil {
		return errf("Ls: %v", err)
	}
	names := make([]string, len(entries))
	for i, e := range entries {
		names[i] = e.Name()
		if e.IsDir() {
			names[i] += "/"
		}
	}
	slices.Sort(names)
	return textResult(cmp.Or(strings.Join(names, "\n"), "(empty directory)")), nil
}
