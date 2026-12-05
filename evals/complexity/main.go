// Command cogstudy writes one CSV row per (commit, function changed): the
// function's cognitive complexity and size in the commit's parent, the
// lines the commit changed in it, and whether the commit is a fix.
package main

import (
	"bufio"
	"encoding/csv"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"

	"github.com/uudashr/gocognit"
)

type fn struct {
	name       string
	start, end int
	score      int
	stmts      int
}

type blobReader struct {
	in  io.WriteCloser
	out *bufio.Reader
}

func newBlobReader(repo string) *blobReader {
	cmd := exec.Command("git", "-C", repo, "cat-file", "--batch")
	in, _ := cmd.StdinPipe()
	out, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		panic(err)
	}
	return &blobReader{in: in, out: bufio.NewReaderSize(out, 1<<20)}
}

func (b *blobReader) read(rev, path string) []byte {
	fmt.Fprintf(b.in, "%s:%s\n", rev, path)
	hdr, err := b.out.ReadString('\n')
	if err != nil {
		panic(err)
	}
	f := strings.Fields(hdr)
	if len(f) < 3 || f[1] != "blob" {
		return nil
	}
	n, _ := strconv.Atoi(f[2])
	buf := make([]byte, n+1)
	if _, err := io.ReadFull(b.out, buf); err != nil {
		panic(err)
	}
	return buf[:n]
}

func funcs(src []byte) []fn {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "x.go", src, parser.SkipObjectResolution)
	if err != nil {
		return nil
	}
	var out []fn
	for _, d := range f.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok || fd.Body == nil {
			continue
		}
		name := fd.Name.Name
		if fd.Recv != nil && len(fd.Recv.List) > 0 {
			t := fd.Recv.List[0].Type
			if s, ok := t.(*ast.StarExpr); ok {
				t = s.X
			}
			switch x := t.(type) {
			case *ast.Ident:
				name = x.Name + "." + name
			case *ast.IndexExpr:
				if id, ok := x.X.(*ast.Ident); ok {
					name = id.Name + "." + name
				}
			case *ast.IndexListExpr:
				if id, ok := x.X.(*ast.Ident); ok {
					name = id.Name + "." + name
				}
			}
		}
		stmts := 0
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			if _, ok := n.(ast.Stmt); ok {
				stmts++
			}
			return true
		})
		out = append(out, fn{
			name:  name,
			start: fset.Position(fd.Pos()).Line,
			end:   fset.Position(fd.End()).Line,
			score: gocognit.Complexity(fd),
			stmts: stmts,
		})
	}
	return out
}

var (
	excluded = regexp.MustCompile(`^(examples|evals|dist|vendor|\.claude)/|(^|/)testdata/|\.gen\.go$`)
	hunkRe   = regexp.MustCompile(`^@@ -(\d+)(?:,(\d+))? \+\d+(?:,\d+)? @@`)
)

type fileDiff struct {
	path  string
	lines map[int]int // old-side line -> changed weight
}

func main() {
	repo := os.Args[1]
	blobs := newBlobReader(repo)
	w := csv.NewWriter(os.Stdout)
	w.Write([]string{"commit", "nfiles", "path", "test", "func", "score", "loc", "stmts", "changed"})

	cmd := exec.Command("git", "-C", repo, "log", "--no-merges", "-p", "-U0", "--no-color",
		"--no-ext-diff", "--format=COMMIT %H %P", "--", "*.go")
	out, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		panic(err)
	}
	sc := bufio.NewScanner(out)
	sc.Buffer(make([]byte, 1<<20), 1<<26)

	var commit, parent string
	var files []*fileDiff
	var cur *fileDiff
	flush := func() {
		if commit == "" || parent == "" {
			return
		}
		n := strconv.Itoa(len(files))
		for _, fd := range files {
			if len(fd.lines) == 0 {
				continue
			}
			src := blobs.read(parent, fd.path)
			if src == nil {
				continue
			}
			test := strconv.FormatBool(strings.HasSuffix(fd.path, "_test.go"))
			for _, f := range funcs(src) {
				ch := 0
				for l, wt := range fd.lines {
					if l >= f.start && l <= f.end {
						ch += wt
					}
				}
				if ch == 0 {
					continue
				}
				w.Write([]string{commit, n, fd.path, test, f.name, strconv.Itoa(f.score),
					strconv.Itoa(f.end - f.start + 1), strconv.Itoa(f.stmts), strconv.Itoa(ch)})
			}
		}
	}
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "COMMIT "):
			flush()
			f := strings.Fields(line)
			commit, parent = f[1], ""
			if len(f) > 2 {
				parent = f[2]
			}
			files, cur = nil, nil
		case strings.HasPrefix(line, "--- "):
			p := strings.TrimPrefix(line, "--- ")
			cur = nil
			if p == "/dev/null" || !strings.HasPrefix(p, "a/") {
				continue
			}
			p = strings.TrimPrefix(p, "a/")
			if !strings.HasSuffix(p, ".go") || excluded.MatchString(p) {
				continue
			}
			cur = &fileDiff{path: p, lines: map[int]int{}}
			files = append(files, cur)
		case strings.HasPrefix(line, "@@ ") && cur != nil:
			m := hunkRe.FindStringSubmatch(line)
			if m == nil {
				continue
			}
			a, _ := strconv.Atoi(m[1])
			b := 1
			if m[2] != "" {
				b, _ = strconv.Atoi(m[2])
			}
			if b == 0 {
				// Pure insertion after old line a: it lands in the function
				// holding line a, or the next line if a closes nothing.
				cur.lines[a] += 1
				continue
			}
			for l := a; l < a+b; l++ {
				cur.lines[l] += 1
			}
		}
	}
	flush()
	w.Flush()
	if err := cmd.Wait(); err != nil {
		panic(err)
	}
}
