package analyzers

import (
	"fmt"
	"go/ast"
	"go/types"
	"regexp"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/framework/contracts"
)

// GOFASTR1418: a hand-written primary key that does not say NOT NULL.
func ruleNullableKey(p *contracts.Pass, rel string, file *ast.File) []contracts.Diagnostic {
	var out []contracts.Diagnostic
	for _, d := range file.Decls {
		ecEachSQLString(d, func(root ast.Expr, text string, holes, args []ast.Expr) {
			out = append(out, nkScanSQL(p, rel, root, text, holes, args)...)
		})
	}
	return out
}

func nkScanSQL(p *contracts.Pass, rel string, root ast.Expr, text string, holes, args []ast.Expr) []contracts.Diagnostic {
	var out []contracts.Diagnostic
	for _, m := range reCreateTableINE.FindAllStringIndex(text, -1) {
		name, open, ok := nkTableName(text, m[1])
		if !ok {
			continue
		}
		body, ok := ecColumnList(text, open)
		if !ok || reNotNullableTable.MatchString(text[open+len(body)+2:]) {
			continue
		}
		if bad := nkNullableKeys(text, open+1, body, holes, args); len(bad) > 0 {
			out = append(out, diag(p, contracts.RuleNullableKey, rel, ecPosIn(root, m[0]), fmt.Sprintf(
				"table %s declares primary key column %s without NOT NULL: SQLite stores a NULL there, any number of times, where Postgres refuses the row — write NOT NULL on every key column, or annotate //gofastr:allow(GOFASTR1418) <why>",
				name, strings.Join(bad, ", "))))
		}
	}
	return out
}

var (
	reInlineKey        = regexp.MustCompile(`(?i)\bPRIMARY\s+KEY\b`)
	reDescendingKey    = regexp.MustCompile(`(?i)^\s+DESC\b`)
	reTableKey         = regexp.MustCompile(`(?is)^(?:CONSTRAINT\s+\S+\s+)?PRIMARY\s+KEY\s*\(([^)]*)\)`)
	reNotNull          = regexp.MustCompile(`(?i)\bNOT\s+NULL\b`)
	reNotNullableTable = regexp.MustCompile(`(?i)^\s*(?:WITHOUT\s+ROWID|STRICT)\s*(?:[,;]|$)`)
	reColumnConstraint = regexp.MustCompile(`(?i)\s+(?:CONSTRAINT|PRIMARY|NOT|NULL|UNIQUE|CHECK|DEFAULT|COLLATE|REFERENCES|GENERATED|AS)\b`)
)

func nkColumnType(def string) string {
	if m := reColumnConstraint.FindStringIndex(def); m != nil {
		def = def[:m[0]]
	}
	return strings.ToUpper(strings.Trim(strings.TrimSpace(def), "\"'`[]"))
}

func nkTableName(text string, at int) (string, int, bool) {
	open := strings.IndexByte(text[at:], '(')
	if open < 0 {
		return "", 0, false
	}
	open += at
	name := strings.TrimSpace(text[at:open])
	if name == "" || len(strings.Fields(name)) != 1 {
		return "", 0, false
	}
	if strings.ContainsAny(name, "%"+ecHole) {
		name = "(a table named at run time)"
	}
	return name, open, true
}

func nkInlineKeyNullable(def string) bool {
	m := reInlineKey.FindStringIndex(def)
	if m == nil || reNotNull.MatchString(def) {
		return false
	}
	switch nkColumnType(def) {
	case "INTEGER":
		return reDescendingKey.MatchString(def[m[1]:])
	case "SERIAL", "SMALLSERIAL", "BIGSERIAL":
		return false
	}
	return true
}

type nkColDef struct{ shown, def string }

// nkNullableKeys names the key columns of a column list that lack NOT NULL; base is the list's offset in text.
func nkNullableKeys(text string, base int, body string, holes, args []ast.Expr) []string {
	defs := map[string]nkColDef{}
	var tableKey, bad []string
	start := 0
	for _, raw := range sqlSplitTop(body) {
		at := base + start + len(raw) - len(strings.TrimLeft(raw, " \t\r\n"))
		start += len(raw) + 1
		item := strings.TrimSpace(raw)
		if sm := reTableKey.FindStringSubmatchIndex(item); sm != nil {
			for _, c := range nkSplitOffsets(item[sm[2]:sm[3]]) {
				id, _ := nkIdent(text, at+sm[2]+c.off, c.tok, holes, args)
				tableKey = append(tableKey, id)
			}
			continue
		}
		fs := strings.Fields(item)
		if len(fs) == 0 || isSQLTableConstraint(fs[0]) {
			continue
		}
		id, shown := nkIdent(text, at, fs[0], holes, args)
		def := item[len(fs[0]):]
		defs[id] = nkColDef{shown, def}
		if nkInlineKeyNullable(def) {
			bad = append(bad, shown)
		}
	}
	return append(bad, nkCheckTableKeys(tableKey, defs)...)
}

func nkCheckTableKeys(tableKey []string, defs map[string]nkColDef) []string {
	var bad []string
	for _, id := range tableKey {
		c, ok := defs[id]
		if !ok {
			bad = append(bad, strings.TrimPrefix(id, "name:")+" (no column of that name is declared in the statement)")
		} else if !(len(tableKey) == 1 && nkColumnType(c.def) == "INTEGER") && !reNotNull.MatchString(c.def) {
			bad = append(bad, c.shown)
		}
	}
	return bad
}

type nkTok struct {
	tok string
	off int
}

func nkSplitOffsets(list string) []nkTok {
	var out []nkTok
	off := 0
	for _, it := range strings.Split(list, ",") {
		if f := strings.Fields(it); len(f) > 0 {
			out = append(out, nkTok{f[0], off + strings.Index(it, f[0])})
		}
		off += len(it) + 1
	}
	return out
}

func nkIdent(text string, at int, tok string, holes, args []ast.Expr) (id, shown string) {
	switch {
	case strings.HasPrefix(tok, "%"):
		if idx, _ := ecVerbIndex(text, at); idx >= 0 && idx < len(args) {
			src := types.ExprString(args[idx])
			return "expr:" + src, src
		}
	case strings.HasPrefix(tok, ecHole):
		if n, _, ok := ecHoleIndex(tok); ok && n < len(holes) {
			src := types.ExprString(holes[n])
			return "expr:" + src, src
		}
	default:
		name := strings.ToLower(strings.Trim(tok, "\"`[]"))
		return "name:" + name, name
	}
	return "slot:" + strconv.Itoa(at), "a column named at run time"
}
