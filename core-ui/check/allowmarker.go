package check

import (
	"go/ast"
	"go/token"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/names"
)

type markerComment struct {
	text      string
	line, end int // 1-based lines of its first and last byte
	next      int // 1-based line of the next line with any text after it, or 0
	alone     bool
}

func allowedLines(comments []markerComment, name string) map[int]bool {
	out := map[int]bool{}
	for _, c := range comments {
		m, ok := names.ParseMarker(c.text)
		if !ok || !m.LineScoped() || m.Reason == "" || !slices.Contains(m.Rules, name) {
			continue
		}
		out[c.line] = true
		if c.alone && c.next > 0 {
			out[c.next] = true
		}
	}
	return out
}

func jsComments(f jsSource) []markerComment {
	var out []markerComment
	for i := 0; i < len(f.Src) && i < len(f.Code); i++ {
		if f.Src[i] == f.Code[i] {
			continue
		}
		end := len(f.Src)
		if strings.HasPrefix(f.Src[i:], "/*") {
			if j := strings.Index(f.Src[i+2:], "*/"); j >= 0 {
				end = i + 2 + j + 2
			}
		} else if j := strings.IndexByte(f.Src[i:], '\n'); j >= 0 {
			end = i + j
		}
		out = append(out, markerComment{
			text:  f.Src[i:end],
			line:  f.lineOf(i),
			end:   f.lineOf(end),
			next:  nextTextLine(f.Src, end, f.lineOf(end)),
			alone: names.MarkerAlone(f.Src, i, end),
		})
		i = end
	}
	return out
}

func goComments(fset *token.FileSet, file *ast.File, src []byte) []markerComment {
	var out []markerComment
	for _, cg := range file.Comments {
		for _, c := range cg.List {
			pos, end := fset.Position(c.Pos()), fset.Position(c.End())
			out = append(out, markerComment{
				text:  c.Text,
				line:  pos.Line,
				end:   end.Line,
				next:  nextTextLine(string(src), end.Offset, end.Line),
				alone: names.MarkerAlone(string(src), pos.Offset, end.Offset),
			})
		}
	}
	return out
}

func nextTextLine(src string, end, line int) int {
	off, ok := names.NextTextLine(src, end)
	if !ok {
		return 0
	}
	return line + strings.Count(src[end:off], "\n")
}
