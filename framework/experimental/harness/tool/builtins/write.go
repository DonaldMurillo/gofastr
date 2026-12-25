package builtins

import (
	"cmp"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/tool"
)

type (
	writeImpl struct{}
	editImpl  struct{}
)

func (writeImpl) Name() string        { return "Write" }
func (writeImpl) Description() string { return "Create or overwrite a file with the given content." }
func (writeImpl) Mutating() bool      { return true }
func (writeImpl) InputSchema() []byte {
	return []byte(`{"type":"object","properties":{"path":{"type":"string","description":"Absolute or working-directory-relative path"},"content":{"type":"string","description":"Full file content"},"mode":{"type":"integer","description":"POSIX file mode (default 0o644)"}},"required":["path","content"],"additionalProperties":false}`)
}
func (writeImpl) Run(_ context.Context, call tool.ToolCall, _ tool.EventSink) (*tool.ToolResult, error) {
	args, err := decodeArgs[struct {
		Path, Content string
		Mode          int
	}]("Write", call.Input)
	if err != nil {
		return nil, err
	}
	if args.Path == "" {
		return nil, errors.New("Write: path is required")
	}
	if err := os.MkdirAll(filepath.Dir(args.Path), 0o755); err != nil {
		return errf("Write: mkdir parent: %v", err)
	}
	if err := os.WriteFile(args.Path, []byte(args.Content), cmp.Or(os.FileMode(args.Mode), os.FileMode(0o644))); err != nil {
		return errf("Write: %v", err)
	}
	return textf("Wrote %d bytes to %s", len(args.Content), args.Path)
}

func (editImpl) Name() string        { return "Edit" }
func (editImpl) Description() string { return "Apply an exact-string replacement to a file." }
func (editImpl) Mutating() bool      { return true }
func (editImpl) InputSchema() []byte {
	return []byte(`{"type":"object","properties":{"path":{"type":"string"},"old_string":{"type":"string"},"new_string":{"type":"string"},"replace_all":{"type":"boolean"}},"required":["path","old_string","new_string"],"additionalProperties":false}`)
}
func (editImpl) Run(_ context.Context, call tool.ToolCall, _ tool.EventSink) (*tool.ToolResult, error) {
	args, err := decodeArgs[struct {
		Path       string
		OldString  string `json:"old_string"`
		NewString  string `json:"new_string"`
		ReplaceAll bool   `json:"replace_all"`
	}]("Edit", call.Input)
	if err != nil {
		return nil, err
	}
	if args.Path == "" || args.OldString == "" {
		return nil, errors.New("Edit: path and old_string are required")
	}
	if args.OldString == args.NewString {
		return errorResult("Edit: old_string and new_string are identical"), nil
	}
	f, err := openRegularPath(args.Path)
	if err != nil {
		return errf("Edit: read: %v", err)
	}
	data, err := io.ReadAll(f)
	_ = f.Close()
	if err != nil {
		return errf("Edit: read: %v", err)
	}
	content := string(data)
	count := strings.Count(content, args.OldString)
	if count == 0 {
		return errf("Edit: old_string not found in %s", args.Path)
	}
	if count > 1 && !args.ReplaceAll {
		return errf("Edit: old_string appears %d times in %s. Provide a longer unique substring or set replace_all=true.", count, args.Path)
	}
	n := 1
	if args.ReplaceAll {
		n = -1
	}
	//gofastr:allow(worldreadable) Edit rewrites a file it just read, which keeps its own mode; 0o644 applies only if the file vanished in between, and an agent's working-tree source file is not a secret
	if err := os.WriteFile(args.Path, []byte(strings.Replace(content, args.OldString, args.NewString, n)), 0o644); err != nil {
		return errf("Edit: write: %v", err)
	}
	return textf("Replaced %d occurrence(s) in %s", count, args.Path)
}
