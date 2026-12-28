package analyzers

import (
	"fmt"
	"go/ast"
	"go/token"
	"path"
	"regexp"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/framework/contracts"
	"github.com/DonaldMurillo/gofastr/internal/asciicase"
)

// GOFASTR1408: absolute retry-counter writes in UPDATE SET.

func ruleAbsoluteAttempts(p *contracts.Pass, rel string, file *ast.File) []contracts.Diagnostic {
	var out []contracts.Diagnostic
	for _, stmt := range sqlStatements(file) {
		if stmt.verb != "update" {
			continue
		}
		out = append(out, absoluteAttemptFindings(p, rel, stmt)...)
	}
	return out
}

func absoluteAttemptFindings(p *contracts.Pass, rel string, stmt sqlStmt) []contracts.Diagnostic {
	var out []contracts.Diagnostic
	for _, m := range reCounterAssign.FindAllStringSubmatchIndex(stmt.set, -1) {
		lo, hi := m[2], m[3]
		if lo < 0 {
			lo, hi = m[4], m[5]
		}
		col := stmt.set[lo:hi]
		rhs := sqlSplitTop(stmt.set[m[1]:])[0]
		if (!reHostValue.MatchString(rhs) && !(stmt.formatted && formattedHostValue(rhs))) || selfReference(rhs, col) {
			continue
		}
		out = append(out, diag(p, contracts.RuleAbsoluteAttempts, rel, stmt.at(stmt.setOff+m[0]),
			fmt.Sprintf("UPDATE SET writes the retry counter from a host value (%s), not the relative form: overlapping claimants each write back their own snapshot and under-count — increment in SQL (attempts = attempts + 1, the battery/queue claim spelling) or move the count out of the settle write",
				strings.TrimSpace(stmt.set[m[0]:m[1]+len(rhs)]))))
	}
	return out
}

var (
	reCounterAssign = regexp.MustCompile(`(?i)(?:"(attempts|retries|tries|failures)"|\b(attempts|retries|tries|failures)\b)\s*=`)
	reHostValue     = regexp.MustCompile(`\$\d+|\?`)
	reFormatValue   = regexp.MustCompile(`%%|%(?:\[\d+\])?[#0-9.]*[vTtbcdoOxXUeEfFgGspq]`)
)

func formattedHostValue(value string) bool {
	for _, verb := range reFormatValue.FindAllString(value, -1) {
		if verb != "%%" {
			return true
		}
	}
	return false
}

// selfReference reports whether a SET value reads the column it assigns, as a whole word.
func selfReference(value, col string) bool {
	value, col = asciicase.Lower(value), asciicase.Lower(col)
	for from := 0; ; {
		i := strings.Index(value[from:], col)
		if i < 0 {
			return false
		}
		if matchWordAt(value, from+i, col) {
			return true
		}
		from += i + len(col)
	}
}

// GOFASTR1409: unfenced claim-state writes on a token-fenced table.

func ruleUnfencedClaim(p *contracts.Pass, rel string, file *ast.File) []contracts.Diagnostic {
	dir := path.Dir(rel)
	if !memoVal(p, "unfencedclaim.package:"+dir, func() bool { return unfencedClaimArmed(p, dir) }) {
		return nil
	}
	var out []contracts.Diagnostic
	for _, stmt := range sqlStatements(file) {
		if isFencedOrNonClaim(stmt) {
			continue
		}
		out = append(out, diag(p, contracts.RuleUnfencedClaim, rel, stmt.at(stmt.verbOff),
			fmt.Sprintf("%s touches claim state with no fence of its own (no token predicate, no claimed_at staleness bound, no terminal status guard): a stale claimant can mutate the re-claimant's live row — fence it on the claim token the way Ack/Nack do (battery/queue db.go)",
				strings.ToUpper(stmt.verb[:1])+stmt.verb[1:])))
	}
	return out
}

func isFencedOrNonClaim(stmt sqlStmt) bool {
	if stmt.upsert || reTokenFence.MatchString(stmt.where) || reTokenUnowned.MatchString(stmt.where) ||
		reTokenMint.MatchString(stmt.set) || reStaleClaimAt.MatchString(stmt.where) ||
		reStaleClaimAtRev.MatchString(stmt.where) || reTerminalStatus.MatchString(stmt.where) {
		return true
	}
	return !reClaimVocab.MatchString(stmt.set) && !reClaimVocab.MatchString(stmt.where) && !reClaimedStatus.MatchString(stmt.where)
}

func unfencedClaimArmed(p *contracts.Pass, dir string) bool {
	for _, pf := range pkgAppFiles(p, dir) {
		for _, stmt := range sqlStatements(pf.file) {
			if reTokenFence.MatchString(stmt.where) {
				return true
			}
		}
	}
	return false
}

var (
	reTokenFence      = regexp.MustCompile(`(?i)\b(?:claim|lease|owner)_token\s*(?:=|IS\s+NOT\s+DISTINCT\s+FROM)\s*(?:\$\d+|\?|%[sdv])`)
	reTokenUnowned    = regexp.MustCompile(`(?i)\b(?:claim|lease|owner)_token\s+IS\s+NULL\b`)
	reTokenMint       = regexp.MustCompile(`(?i)\b(?:claim|lease|owner)_token\s*=\s*(?:\$\d+|\?|%[sdv])`)
	reStaleClaimAt    = regexp.MustCompile(`(?i)\b(?:claimed_at|claimed_until|lease_until|lease_expires_at)\s*(?:<=|<)`)
	reStaleClaimAtRev = regexp.MustCompile(`(?i)(?:>=|>)\s*(?:claimed_at|claimed_until|lease_until|lease_expires_at)\b`)
	reTerminalStatus  = regexp.MustCompile(`(?i)\bstatus\b[^;]*'(?:failed|dead|abandoned|dispatched|completed|done|succeeded|cancelled|canceled|expired)'`)
	reClaimedStatus   = regexp.MustCompile(`(?i)\bstatus\b[^;]*'claimed'`)
	reClaimVocab      = regexp.MustCompile(`(?i)\b(?:claimed_at|claimed_until|claim_token|lease_token|owner_token|lease_until|lease_expires_at|max_attempts|attempts)\b`)
)

// sqlStmt is one UPDATE or DELETE inside a string literal, with its clauses and source geometry.
type sqlStmt struct {
	verb, text, set, where string
	verbOff, setOff        int
	upsert                 bool
	valOff                 int
	lit                    *ast.BasicLit
	raw, formatted         bool
}

func (s sqlStmt) at(off int) token.Pos {
	base := min(off, len(s.text))
	if s.raw {
		base += s.valOff
	}
	return s.lit.Pos() + 1 + token.Pos(base)
}

var (
	reUpsertArm = regexp.MustCompile(`(?i)\bDO\s+$`)
	reSQLVerb   = regexp.MustCompile(`(?i)\b(UPDATE|DELETE)\b`)
	reSQLSet    = regexp.MustCompile(`(?i)\bSET\b`)
	reSQLWhre   = regexp.MustCompile(`(?i)\bWHERE\b`)
)

func collectStringBindings(file *ast.File) map[string][]ast.Expr {
	bound := map[string][]ast.Expr{}
	ast.Inspect(file, func(node ast.Node) bool {
		switch decl := node.(type) {
		case *ast.GenDecl:
			bindGenDecl(decl, bound)
		case *ast.AssignStmt:
			if len(decl.Lhs) == len(decl.Rhs) {
				for i, left := range decl.Lhs {
					if name, ok := left.(*ast.Ident); ok {
						bound[name.Name] = append(bound[name.Name], decl.Rhs[i])
					}
				}
			}
		}
		return true
	})
	return bound
}

func bindGenDecl(decl *ast.GenDecl, bound map[string][]ast.Expr) {
	var last []ast.Expr
	for _, spec := range decl.Specs {
		value, ok := spec.(*ast.ValueSpec)
		if !ok {
			continue
		}
		values := value.Values
		if decl.Tok == token.CONST && len(values) == 0 && value.Type == nil {
			values = last
		}
		last = values
		for i, name := range value.Names {
			if i < len(values) {
				bound[name.Name] = append(bound[name.Name], values[i])
			}
		}
	}
}

func markSprintfFormats(file *ast.File, bound map[string][]ast.Expr) map[*ast.BasicLit]bool {
	formatted := map[*ast.BasicLit]bool{}
	aliases := importAliases(file)
	var mark func(ast.Expr, map[string]bool)
	mark = func(expr ast.Expr, seen map[string]bool) {
		ast.Inspect(expr, func(n ast.Node) bool {
			if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING {
				formatted[lit] = true
			} else if id, ok := n.(*ast.Ident); ok && !seen[id.Name] {
				seen[id.Name] = true
				for _, v := range bound[id.Name] {
					mark(v, seen)
				}
			}
			return true
		})
	}
	ast.Inspect(file, func(n ast.Node) bool {
		if call, ok := qualifiedCall(n, aliases, "fmt", "Sprintf"); ok && len(call.Args) > 0 {
			mark(call.Args[0], map[string]bool{})
		}
		return true
	})
	return formatted
}

// sqlStatements returns every UPDATE/DELETE in the file's string literals, split on ';'.
func sqlStatements(file *ast.File) []sqlStmt {
	formatted := markSprintfFormats(file, collectStringBindings(file))
	var out []sqlStmt
	ast.Inspect(file, func(n ast.Node) bool {
		lit, ok := n.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return true
		}
		value, err := strconv.Unquote(lit.Value)
		if err != nil || !reSQLVerb.MatchString(value) {
			return true
		}
		out = append(out, splitLiteralSQLStmts(lit, value, formatted[lit])...)
		return true
	})
	return out
}

func splitLiteralSQLStmts(lit *ast.BasicLit, value string, formatted bool) []sqlStmt {
	raw := strings.HasPrefix(lit.Value, "`")
	var out []sqlStmt
	valOff := 0
	for _, chunk := range strings.Split(value, ";") {
		if m := reSQLVerb.FindStringSubmatchIndex(chunk); m != nil {
			stmt := sqlStmt{
				verb: strings.ToLower(chunk[m[2]:m[3]]), verbOff: m[2],
				text: chunk, valOff: valOff, lit: lit, raw: raw, formatted: formatted,
			}
			stmt.upsert = stmt.verb == "update" && reUpsertArm.MatchString(chunk[:m[2]])
			stmt.set, stmt.setOff = clause(chunk, reSQLSet, reSQLWhre)
			stmt.where, _ = clause(chunk, reSQLWhre, nil)
			out = append(out, stmt)
		}
		valOff += len(chunk) + 1
	}
	return out
}

func clause(text string, start, end *regexp.Regexp) (string, int) {
	loc := start.FindStringIndex(text)
	if loc == nil {
		return "", 0
	}
	if end != nil {
		if e := end.FindStringIndex(text[loc[1]:]); e != nil {
			return text[loc[0] : loc[1]+e[0]], loc[0]
		}
	}
	return text[loc[0]:], loc[0]
}
