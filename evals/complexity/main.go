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

// funcs scores each function of one file the way the gate's command line
// (gocognit v1.3.0 given file paths) does: one file at a time, through
// ComplexityStats, which counts recursion found anywhere in the file and
// leaves out //gocognit:ignore functions.
func funcs(src []byte) []fn {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "x.go", src, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return nil
	}
	score := map[token.Position]int{}
	for _, st := range gocognit.ComplexityStats(f, fset, nil) {
		score[st.Pos] = st.Complexity
	}
	var out []fn
	for _, d := range f.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok || fd.Body == nil {
			continue
		}
		sc, ok := score[fset.Position(fd.Pos())]
		if !ok {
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
			score: sc,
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
	path    string
	lines   map[int]int // old-side line -> changed weight
	inserts []int       // pure insertions, each after this old-side line
}

// changed is how many of fd's changed lines fall in f. An insertion after
// old line a sits between lines a and a+1, so it counts only when both are
// in f; one that falls between two functions counts for neither.
func (fd *fileDiff) changed(f fn) int {
	ch := 0
	for l, wt := range fd.lines {
		if l >= f.start && l <= f.end {
			ch += wt
		}
	}
	for _, a := range fd.inserts {
		if a >= f.start && a < f.end {
			ch++
		}
	}
	return ch
}

// diffPath returns the path in a "--- " or "+++ " header line, without its
// "a/" or "b/" prefix, or "" for /dev/null.
func diffPath(p, prefix string) string {
	p = strings.TrimSuffix(p, "\t") // git adds a tab after a path with a space
	if strings.HasPrefix(p, `"`) {
		u, err := strconv.Unquote(p)
		if err != nil {
			return ""
		}
		p = u
	}
	if p == "/dev/null" || !strings.HasPrefix(p, prefix) {
		return ""
	}
	return strings.TrimPrefix(p, prefix)
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "cogstudy:", err)
	os.Exit(1)
}

func main() {
	if len(os.Args) < 2 || len(os.Args) > 3 {
		fail(fmt.Errorf("usage: cogstudy REPO [REV]"))
	}
	repo, rev := os.Args[1], "HEAD"
	if len(os.Args) == 3 {
		rev = os.Args[2]
	}
	blobs := newBlobReader(repo)
	w := csv.NewWriter(os.Stdout)
	w.Write([]string{"commit", "nfiles", "path", "test", "func", "score", "loc", "stmts", "changed"})

	// Every option that a user's git config could change in the output is
	// set here: path quoting, a/ and b/ prefixes, colour, external diff
	// tools, signatures, the diff algorithm and rename detection.
	cmd := exec.Command("git", "-C", repo, "-c", "core.quotePath=false", "log", "--no-merges",
		"-p", "-U0", "--no-color", "--no-ext-diff", "--src-prefix=a/", "--dst-prefix=b/",
		"--no-show-signature", "--diff-algorithm=myers", "-M", "--format=COMMIT %H %P", rev, "--", "*.go")
	out, err := cmd.StdoutPipe()
	if err != nil {
		fail(err)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		fail(err)
	}
	rd := bufio.NewReaderSize(out, 1<<20)

	var commit, parent string
	var files []*fileDiff // the commit's pre-existing, non-excluded Go files
	var ngo int           // every Go file the commit touches
	var cur *fileDiff
	inHeader := false // between a "diff --git" line and its first hunk
	flush := func() {
		if commit == "" || parent == "" {
			return
		}
		n := strconv.Itoa(ngo)
		for _, fd := range files {
			if len(fd.lines) == 0 && len(fd.inserts) == 0 {
				continue
			}
			src := blobs.read(parent, fd.path)
			if src == nil {
				continue
			}
			test := strconv.FormatBool(strings.HasSuffix(fd.path, "_test.go"))
			for _, f := range funcs(src) {
				ch := fd.changed(f)
				if ch == 0 {
					continue
				}
				w.Write([]string{commit, n, fd.path, test, f.name, strconv.Itoa(f.score),
					strconv.Itoa(f.end - f.start + 1), strconv.Itoa(f.stmts), strconv.Itoa(ch)})
			}
		}
	}
	for {
		line, rerr := rd.ReadString('\n')
		if rerr != nil && rerr != io.EOF {
			io.Copy(io.Discard, out) // let git finish writing before Wait
			cmd.Wait()
			fail(rerr)
		}
		line = strings.TrimSuffix(line, "\n")
		switch {
		case strings.HasPrefix(line, "COMMIT "):
			flush()
			f := strings.Fields(line)
			commit, parent = f[1], ""
			if len(f) > 2 {
				parent = f[2]
			}
			files, cur, ngo, inHeader = nil, nil, 0, false
		case strings.HasPrefix(line, "diff --git "):
			ngo++
			cur, inHeader = nil, true
		case inHeader && strings.HasPrefix(line, "--- "):
			p := diffPath(strings.TrimPrefix(line, "--- "), "a/")
			if p == "" || !strings.HasSuffix(p, ".go") || excluded.MatchString(p) {
				continue
			}
			cur = &fileDiff{path: p, lines: map[int]int{}}
			files = append(files, cur)
		case strings.HasPrefix(line, "@@ "):
			inHeader = false
			if cur == nil {
				continue
			}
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
				cur.inserts = append(cur.inserts, a)
				continue
			}
			for l := a; l < a+b; l++ {
				cur.lines[l] += 1
			}
		}
		if rerr == io.EOF {
			break
		}
	}
	flush()
	w.Flush()
	if err := w.Error(); err != nil {
		fail(err)
	}
	if err := cmd.Wait(); err != nil {
		fail(err)
	}
}
