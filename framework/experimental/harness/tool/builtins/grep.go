package builtins

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/tool"
)

// Grep returns the lines matching a Go regexp in a file or in the regular files under a directory.
type Grep struct{}

const (
	maxGrepFileBytes = 8 << 20
	maxGrepMatches   = 1000
)

func (Grep) Name() string        { return "Grep" }
func (Grep) Description() string { return "Search files for lines matching a regular expression." }
func (Grep) Mutating() bool      { return false }
func (Grep) InputSchema() []byte {
	return []byte(`{"type":"object","properties":{"pattern":{"type":"string","description":"Go regexp pattern"},"path":{"type":"string","description":"File or directory to search (default: working dir)"},"glob":{"type":"string","description":"Optional filename glob filter (e.g. *.go)"}},"required":["pattern"],"additionalProperties":false}`)
}
func (Grep) Run(ctx context.Context, call tool.ToolCall, _ tool.EventSink) (*tool.ToolResult, error) {
	args, err := decodeArgs[struct{ Pattern, Path, Glob string }]("Grep", call.Input)
	if err != nil {
		return nil, err
	}
	if args.Pattern == "" {
		return nil, errors.New("Grep: pattern is required")
	}
	re, err := regexp.Compile(args.Pattern)
	if err != nil {
		return errf("Grep: invalid regexp: %v", err)
	}
	root := cmp.Or(args.Path, ".")
	info, err := os.Stat(root)
	if err != nil {
		return errf("Grep: stat %s: %v", root, err)
	}
	s := &grepSearcher{ctx: ctx, re: re, glob: args.Glob}
	switch {
	case info.IsDir():
		if resolved, err := filepath.EvalSymlinks(root); err == nil {
			root = resolved
		}
		_ = filepath.WalkDir(root, s.walk)
	case info.Mode().IsRegular():
		_ = s.walk(root, fs.FileInfoToDirEntry(info), nil)
	default:
		return errf("Grep: %s is not a regular file or directory", root)
	}
	if ctx.Err() != nil {
		return errf("Grep: cancelled.\nPartial output:\n%s", s.out.String())
	}
	if s.capped {
		fmt.Fprintf(&s.out, "results truncated: stopped at %d matches; narrow the pattern or the path\n", maxGrepMatches)
	}
	return textResult(cmp.Or(s.out.String(), "(no matches)")), nil
}

type grepSearcher struct {
	ctx     context.Context
	re      *regexp.Regexp
	glob    string
	out     strings.Builder
	matched int
	capped  bool
}

func (s *grepSearcher) walk(path string, d fs.DirEntry, walkErr error) error {
	if s.ctx.Err() != nil {
		return s.ctx.Err()
	}
	if ok, _ := filepath.Match(s.glob, filepath.Base(path)); walkErr != nil || d.IsDir() || (s.glob != "" && !ok) {
		return nil
	}
	return s.scanFile(path)
}
func (s *grepSearcher) scanFile(path string) error {
	f, err := openRegularPath(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	limited := &io.LimitedReader{R: f, N: maxGrepFileBytes}
	sc := bufio.NewScanner(limited)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	defer s.noteTruncation(path, f, limited, sc)
	for lineNo := 1; sc.Scan(); lineNo++ {
		if s.ctx.Err() != nil {
			return s.ctx.Err()
		}
		if s.re.MatchString(sc.Text()) {
			fmt.Fprintf(&s.out, "%s:%d: %s\n", path, lineNo, sc.Text())
			if s.matched++; s.matched >= maxGrepMatches {
				s.capped = true
				return fs.SkipAll
			}
		}
	}
	return nil
}
func (s *grepSearcher) noteTruncation(path string, f *os.File, limited *io.LimitedReader, sc *bufio.Scanner) {
	if s.capped {
		return
	}
	if err := sc.Err(); err != nil {
		fmt.Fprintf(&s.out, "%s: results truncated: %v\n", path, err)
	} else if limited.N == 0 {
		if n, err := f.Read(make([]byte, 1)); err == nil && n > 0 {
			fmt.Fprintf(&s.out, "%s: results truncated: read the first %d bytes\n", path, int64(maxGrepFileBytes))
		}
	}
}
