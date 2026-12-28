package builtins

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"io"
	"strings"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/tool"
)

// Read returns a regular file's text, from an optional byte offset and up to an optional line count.
type Read struct {
	// MaxBytes caps the bytes read; 0 means 1 MiB.
	MaxBytes int64
}

func (Read) Name() string   { return "Read" }
func (Read) Mutating() bool { return false }
func (Read) Description() string {
	return "Read a file from the local filesystem and return its content as text."
}
func (Read) InputSchema() []byte {
	return []byte(`{"type":"object","properties":{"path":{"type":"string","description":"Absolute or working-directory-relative path"},"offset":{"type":"integer","minimum":0,"description":"Byte offset to start reading from"},"limit":{"type":"integer","minimum":1,"description":"Maximum number of lines to return"}},"required":["path"],"additionalProperties":false}`)
}
func (r Read) Run(_ context.Context, call tool.ToolCall, _ tool.EventSink) (*tool.ToolResult, error) {
	args, err := decodeArgs[struct {
		Path   string
		Offset int64
		Limit  int
	}]("Read", call.Input)
	if err != nil {
		return nil, err
	}
	if args.Path == "" {
		return nil, errors.New("Read: path is required")
	}
	f, err := openRegularPath(args.Path)
	if err != nil {
		return errf("Read: open %s: %v", args.Path, err)
	}
	defer f.Close()
	if args.Offset > 0 {
		if _, err := f.Seek(args.Offset, io.SeekStart); err != nil {
			return errf("Read: seek %d: %v", args.Offset, err)
		}
	}
	limited := io.LimitReader(f, cmp.Or(max(r.MaxBytes, 0), int64(1<<20)))
	if args.Limit > 0 {
		var b strings.Builder
		sc := bufio.NewScanner(limited)
		sc.Buffer(make([]byte, 1<<20), 16<<20)
		for n := 0; n < args.Limit && sc.Scan(); n++ {
			b.WriteString(sc.Text() + "\n")
		}
		if err := sc.Err(); err != nil {
			return errf("Read: scan: %v", err)
		}
		return textResult(b.String()), nil
	}
	data, err := io.ReadAll(limited)
	if err != nil {
		return errf("Read: %v", err)
	}
	return textResult(string(data)), nil
}
