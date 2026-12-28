package builtins

import (
	"cmp"
	"context"
	"errors"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/tool"
)

// Glob returns the sorted paths under a root that match a pattern, where a ** segment matches any number of directories.
type Glob struct{}

func (Glob) Name() string { return "Glob" }
func (Glob) Description() string {
	return "Find files matching a glob pattern (supports ** for any depth)."
}
func (Glob) Mutating() bool { return false }
func (Glob) InputSchema() []byte {
	return []byte(`{"type":"object","properties":{"pattern":{"type":"string","description":"Glob pattern (supports ** for any depth)"},"root":{"type":"string","description":"Directory to search from (default: working dir)"}},"required":["pattern"],"additionalProperties":false}`)
}
func (Glob) Run(_ context.Context, call tool.ToolCall, _ tool.EventSink) (*tool.ToolResult, error) {
	args, err := decodeArgs[struct{ Pattern, Root string }]("Glob", call.Input)
	if err != nil {
		return nil, err
	}
	if args.Pattern == "" {
		return nil, errors.New("Glob: pattern is required")
	}
	root, patSegs := cmp.Or(args.Root, "."), strings.Split(filepath.ToSlash(args.Pattern), "/")
	var matches []string
	err = filepath.WalkDir(root, func(path string, _ fs.DirEntry, walkErr error) error {
		if walkErr == nil {
			if rel, _ := filepath.Rel(root, path); doublestarRec(patSegs, strings.Split(filepath.ToSlash(rel), "/")) {
				matches = append(matches, path)
			}
		}
		return nil
	})
	if err != nil {
		return errf("Glob: %v", err)
	}
	slices.Sort(matches)
	return textResult(strings.Join(matches, "\n")), nil
}
func doublestarRec(pat, p []string) bool {
	for len(pat) > 0 {
		if pat[0] == "**" {
			return matchDoublestar(pat[1:], p)
		}
		if len(p) == 0 {
			return false
		}
		if ok, _ := filepath.Match(pat[0], p[0]); !ok {
			return false
		}
		pat, p = pat[1:], p[1:]
	}
	return len(p) == 0
}
func matchDoublestar(rest, p []string) bool {
	if len(rest) == 0 {
		return true
	}
	for i := range len(p) + 1 {
		if doublestarRec(rest, p[i:]) {
			return true
		}
	}
	return false
}
