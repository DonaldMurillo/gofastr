package analyzers

import (
	"fmt"
	"go/ast"
	"go/token"
	"path"
	"regexp"
	"strings"

	"github.com/DonaldMurillo/gofastr/framework/contracts"
)

// GOFASTR1417: a status UPDATE that skips the stamps its siblings write.

func ruleSettleStamp(p *contracts.Pass, rel string, _ *ast.File) []contracts.Diagnostic {
	dir := path.Dir(rel)
	ups := memoVal(p, "settlestamp.package:"+dir, func() []*ssUpdate { return settleStampPackage(p, dir) })
	var out []contracts.Diagnostic
	for _, u := range ups {
		if u.rel != rel || u.stamped() {
			continue
		}
		names, nSib := ssSiblingStamps(u, ups)
		if len(names) == 0 {
			continue
		}
		out = append(out, diag(p, contracts.RuleSettleStamp, rel, u.pos, fmt.Sprintf(
			"this UPDATE of %s sets status and writes no stamp column, while each of its %d sibling status UPDATEs on that table writes one (%s): the row keeps an earlier transition's timestamp and error, so a reader cannot tell which path moved it — write the same stamps with a reason of its own, or annotate //gofastr:allow(GOFASTR1417) <why>",
			u.display, nSib, strings.Join(names, ", "))))
	}
	return out
}

func ssSiblingStamps(u *ssUpdate, ups []*ssUpdate) ([]string, int) {
	stamps := map[string]bool{}
	n := 0
	for _, o := range ups {
		if o == u || !ecCovered(u.refs, [][]ecRef{o.refs}) {
			continue
		}
		if !o.stamped() {
			return nil, 0
		}
		n++
		for c := range o.cols {
			if ssStampColumns[c] {
				stamps[c] = true
			}
		}
	}
	if n < 2 {
		return nil, 0
	}
	return sortedKeys(stamps), n
}

var ssStampColumns = map[string]bool{
	"updated_at": true, "modified_at": true, "changed_at": true,
	"last_updated": true, "last_error": true, "error": true,
	"error_message": true, "finished_at": true, "completed_at": true,
	"failed_at": true, "done_at": true, "settled_at": true,
	"ended_at": true, "processed_at": true, "canceled_at": true,
	"cancelled_at": true, "status_changed_at": true,
}

type ssUpdate struct {
	rel     string
	pos     token.Pos
	display string
	refs    []ecRef
	cols    map[string]bool
}

func (u *ssUpdate) stamped() bool {
	for c := range u.cols {
		if ssStampColumns[c] {
			return true
		}
	}
	return false
}

var (
	reUpdateSet = regexp.MustCompile(`(?is)\bUPDATE\s+(?:ONLY\s+)?`)
	reSetAlias  = regexp.MustCompile(`(?is)^\s*(?:(?:AS\s+)?[a-z_]\w*\s+)?SET\b`)
)

func settleStampPackage(p *contracts.Pass, dir string) []*ssUpdate {
	pk := memoVal(p, "erasecover.package:"+dir, func() *ecPkg { return eraseCoverPackage(p, dir) })
	if pk == nil {
		return nil
	}
	var out []*ssUpdate
	for _, pf := range pkgAppFiles(p, dir) {
		for _, d := range pf.file.Decls {
			fn, _ := d.(*ast.FuncDecl)
			ecEachSQLString(d, func(root ast.Expr, text string, holes, args []ast.Expr) {
				out = append(out, ssScanUpdates(pk, pf.rel, root, text, holes, args, fn)...)
			})
		}
	}
	return out
}

func ssScanUpdates(pk *ecPkg, rel string, root ast.Expr, text string, holes, args []ast.Expr, fn *ast.FuncDecl) []*ssUpdate {
	var out []*ssUpdate
	for _, m := range reUpdateSet.FindAllStringIndex(text, -1) {
		if strings.EqualFold(strings.TrimSpace(text[max(0, m[0]-3):m[0]]), "DO") {
			continue
		}
		display, refs, at, ok := pk.tableNameAt(text, m[1], holes, args, fn)
		if !ok || len(refs) == 0 || strings.EqualFold(display, "set") {
			continue
		}
		head := reSetAlias.FindStringIndex(text[at:])
		if head == nil {
			continue
		}
		set := ssStatement(text[at+head[1]:])
		cols := ssSetColumns(set)
		if cols["status"] && !ssStatusUnchanged(set) {
			out = append(out, &ssUpdate{rel: rel, pos: ecPosIn(root, m[0]), display: display, refs: refs, cols: cols})
		}
	}
	return out
}

func ssRecordLHS(cols map[string]bool, item string) {
	eq := strings.IndexByte(item, '=')
	if eq < 0 {
		return
	}
	lhs := reQuotedIdent.ReplaceAllString(strings.ToLower(strings.TrimSpace(item[:eq])), "")
	if i := strings.LastIndexByte(lhs, '.'); i >= 0 {
		lhs = lhs[i+1:]
	}
	if lhs != "" {
		cols[lhs] = true
	}
}

func ssSetEnd(rest string) string {
	depth := 0
	for i := 0; i < len(rest); i++ {
		switch rest[i] {
		case '\'', '"':
			i = skipSQLQuote(rest, i)
		case '(':
			depth++
		case ')':
			depth--
		case ';':
			if depth == 0 {
				return rest[:i]
			}
		default:
			if depth == 0 && (matchWordAt(rest, i, "where") || matchWordAt(rest, i, "from") || matchWordAt(rest, i, "returning")) {
				return rest[:i]
			}
		}
	}
	return rest
}

// ssSetColumns returns the columns a SET list assigns, up to the first top-level WHERE, FROM or RETURNING.
func ssSetColumns(rest string) map[string]bool {
	cols := map[string]bool{}
	for _, item := range sqlSplitTop(ssSetEnd(rest)) {
		ssRecordLHS(cols, item)
	}
	return cols
}

var (
	reWhereWord      = regexp.MustCompile(`(?i)\bwhere\b`)
	reSetStatusLit   = regexp.MustCompile(`(?i)(?:^|[\s,])status\s*=\s*'([^']*)'`)
	reWhereStatusLit = regexp.MustCompile(`(?is)\bwhere\b.*?\bstatus\s*=\s*'([^']*)'`)
	reNextStatement  = regexp.MustCompile(`(?i)\b(?:UPDATE|INSERT|DELETE|SELECT|CREATE|ALTER)\s`)
)

func ssStatement(rest string) string {
	rest = cutSemicolon(rest)
	depth := 0
	for i := 0; i < len(rest); i++ {
		switch rest[i] {
		case '(':
			depth++
		case ')':
			depth--
		}
		if depth == 0 && (i == 0 || !ecIdentByte(rest[i-1])) && reNextStatement.MatchString(rest[i:min(len(rest), i+8)]) {
			return rest[:i]
		}
	}
	return rest
}

func ssStatusUnchanged(set string) bool {
	set = cutSemicolon(set)
	head := set
	if loc := reWhereWord.FindStringIndex(set); loc != nil {
		head = set[:loc[0]]
	}
	s, w := reSetStatusLit.FindStringSubmatch(head), reWhereStatusLit.FindStringSubmatch(set)
	return s != nil && w != nil && strings.EqualFold(s[1], w[1])
}

func matchWordAt(s string, at int, w string) bool {
	if at+len(w) > len(s) || !strings.EqualFold(s[at:at+len(w)], w) {
		return false
	}
	return (at == 0 || !ecIdentByte(s[at-1])) && (at+len(w) == len(s) || !ecIdentByte(s[at+len(w)]))
}

func ecPosIn(root ast.Expr, off int) token.Pos {
	if lit, ok := root.(*ast.BasicLit); ok && strings.HasPrefix(lit.Value, "`") {
		return lit.Pos() + 1 + token.Pos(off)
	}
	return root.Pos()
}
