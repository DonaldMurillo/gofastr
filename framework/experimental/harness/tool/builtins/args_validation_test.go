package builtins

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/tool"
)

const validationContent = "hello\nworld\n"

// validationFixture makes a directory holding x.txt, a sub directory with a
// deeper one below it, an empty directory, and returns their paths with the
// path of a file that does not exist and of one no write can create.
func validationFixture(t *testing.T) (dir, file, sub, empty, missing, blocked string) {
	t.Helper()
	dir = t.TempDir()
	file = filepath.Join(dir, "x.txt")
	if err := os.WriteFile(file, []byte(validationContent), 0o600); err != nil {
		t.Fatal(err)
	}
	sub = filepath.Join(dir, "sub")
	if err := os.MkdirAll(filepath.Join(sub, "deep"), 0o700); err != nil {
		t.Fatal(err)
	}
	empty = filepath.Join(dir, "empty")
	if err := os.Mkdir(empty, 0o700); err != nil {
		t.Fatal(err)
	}
	missing = filepath.Join(dir, "missing")
	// Its parent is a regular file.
	blocked = filepath.Join(file, "child.txt")
	return dir, file, sub, empty, missing, blocked
}

// wantRefusal fails the test unless the call came back as the one refusal
// named: an error the tool returns, or an error result, each carrying its text.
func wantRefusal(t *testing.T, name string, res *tool.ToolResult, err error, goErr, refuse string) {
	t.Helper()
	switch {
	case goErr != "":
		if err == nil || !strings.Contains(err.Error(), goErr) {
			t.Errorf("%s: error %v, want one containing %q", name, err, goErr)
		}
	case refuse != "":
		if res == nil || !res.IsError || !strings.Contains(res.Content[0].Text, refuse) {
			t.Errorf("%s: result %+v, error %v, want an error result containing %q", name, res, err, refuse)
		}
	}
}

// Property: a tool answers input that is not its schema, or a path it
// cannot use, with an error, and changes nothing. The model chooses the
// arguments, so a wrong type, a missing field or a directory where a file
// belongs must stop the tool before it reads or writes anything.
func TestBuiltinToolsRefuseBadArgumentsAndUnusablePaths(t *testing.T) {
	dir, file, _, _, missing, blocked := validationFixture(t)

	for _, tc := range []struct {
		name   string
		tool   tool.Tool
		args   map[string]any
		goErr  string // the returned error contains this
		refuse string // the error result contains this
	}{
		{"Glob without a pattern", Glob{}, map[string]any{}, "Glob: pattern is required", ""},
		{"Glob with a number for a pattern", Glob{}, map[string]any{"pattern": 5}, "Glob: invalid arguments", ""},
		{"Read without a path", Read{}, map[string]any{}, "Read: path is required", ""},
		{"Read with a number for a path", Read{}, map[string]any{"path": 5}, "Read: invalid arguments", ""},
		{"Read a directory", Read{}, map[string]any{"path": dir}, "", "not a regular file"},
		{"Edit without an old string", Edit{}, map[string]any{"path": file}, "Edit: path and old_string are required", ""},
		{"Edit with identical strings", Edit{}, map[string]any{"path": file, "old_string": "a", "new_string": "a"}, "", "identical"},
		{"Edit a directory", Edit{}, map[string]any{"path": dir, "old_string": "a", "new_string": "b"}, "", "Edit: read:"},
		{"Write without a path", Write{}, map[string]any{"content": "x"}, "Write: path is required", ""},
		{"Write with a number for a path", Write{}, map[string]any{"path": 5, "content": "x"}, "Write: invalid arguments", ""},
		{"Write under a regular file", Write{}, map[string]any{"path": blocked, "content": "x"}, "", "Write: mkdir parent"},
		{"Ls with a number for a path", Ls{}, map[string]any{"path": 5}, "Ls: invalid arguments", ""},
		{"Ls a missing directory", Ls{}, map[string]any{"path": missing}, "", "Ls:"},
		{"Grep without a pattern", Grep{}, map[string]any{}, "Grep: pattern is required", ""},
		{"Grep with an invalid regexp", Grep{}, map[string]any{"pattern": "("}, "", "Grep: invalid regexp"},
		{"Grep a missing path", Grep{}, map[string]any{"pattern": "x", "path": missing}, "", "Grep: stat"},
		{"ToolSearch with a blank query", ToolSearch{}, map[string]any{"query": "  "}, "", "ToolSearch: query is required"},
		{"Agent without a prompt", Agent{}, map[string]any{"prompt": ""}, "", "Agent: prompt is required"},
	} {
		res, err := tc.tool.Run(context.Background(), mustCall(t, tc.args), nil)
		wantRefusal(t, tc.name, res, err, tc.goErr, tc.refuse)
	}

	if got, _ := os.ReadFile(file); string(got) != validationContent {
		t.Errorf("x.txt now reads %q, want %q: a refused call wrote", got, validationContent)
	}
	if _, err := os.Stat(blocked); !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) {
		t.Errorf("expected no child under the regular file %s, got stat error %v", file, err)
	}
}

func TestBuiltinToolsAnswerPlainRequests(t *testing.T) {
	_, file, sub, empty, _, _ := validationFixture(t)

	for _, tc := range []struct {
		name string
		tool tool.Tool
		args map[string]any
		text string
	}{
		{"Read from an offset", Read{}, map[string]any{"path": file, "offset": 6}, "world\n"},
		{"Ls an empty directory", Ls{}, map[string]any{"path": empty}, "(empty directory)"},
		{"Glob a pattern ending in **", Glob{}, map[string]any{"pattern": "sub/**", "root": filepath.Dir(sub)}, sub + "\n" + filepath.Join(sub, "deep")},
	} {
		res, err := tc.tool.Run(context.Background(), mustCall(t, tc.args), nil)
		if err != nil || res.IsError || res.Content[0].Text != tc.text {
			t.Errorf("%s: result %+v, error %v, want the text %q", tc.name, res, err, tc.text)
		}
	}
}
