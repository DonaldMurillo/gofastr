package query

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/DonaldMurillo/gofastr/core/lazyre"
	"github.com/DonaldMurillo/gofastr/internal/asciicase"
)

var (
	identRe       = lazyre.Pattern{Expr: `^[a-zA-Z_][a-zA-Z0-9_]*(\.[a-zA-Z_][a-zA-Z0-9_]*)*$`}
	singleIdentRe = lazyre.Pattern{Expr: `^[A-Za-z_][A-Za-z0-9_]*$`}
)

// IsSafeSingleIdent reports whether s is a single dotless ASCII SQL identifier
// matching [A-Za-z_][A-Za-z0-9_]*.
func IsSafeSingleIdent(s string) bool {
	return singleIdentRe.MatchString(s)
}

// SafeIdent returns s unchanged when it is dot-separated parts of [A-Za-z_][A-Za-z0-9_]*, and an error otherwise.
func SafeIdent(s string) (string, error) {
	if s == "" {
		return "", fmt.Errorf("query: empty SQL identifier")
	}
	if !identRe.MatchString(s) {
		return "", fmt.Errorf("query: unsafe SQL identifier %q", s)
	}
	return s, nil
}

// SafeColumns validates each column through SafeIdent and wraps the first
// error as `invalid <label> "<name>": <why>`.
func SafeColumns(cols []string, label string) ([]string, error) {
	out := make([]string, len(cols))
	for i, c := range cols {
		s, err := SafeIdent(c)
		if err != nil {
			return nil, fmt.Errorf("invalid %s %q: %w", label, c, err)
		}
		out[i] = s
	}
	return out, nil
}

// MaxIdentBytes is the longest identifier Postgres keeps (NAMEDATALEN-1).
const MaxIdentBytes = 63

// FitIdent returns name when it fits MaxIdentBytes, else its first 54 bytes, "_" and 8 hex digits of the SHA-256 of the folded whole.
func FitIdent(name string) string {
	if len(name) <= MaxIdentBytes {
		return name
	}
	return name[:MaxIdentBytes-9] + "_" + identHash(name)
}

func identHash(name string) string {
	sum := sha256.Sum256([]byte(asciicase.Lower(name)))
	return hex.EncodeToString(sum[:4])
}

// ObjectName is the name Postgres gives an object it names itself, name1_name2_label, trimming the longer part until it fits MaxIdentBytes.
func ObjectName(name1, name2, label string) string {
	label = clipNamePart(label, MaxIdentBytes-2)
	avail := MaxIdentBytes - len(label) - 2
	n1, n2 := len(name1), len(name2)
	for n1+n2 > avail {
		if n1 > n2 {
			n1--
		} else {
			n2--
		}
	}
	return clipNamePart(name1, n1) + "_" + clipNamePart(name2, n2) + "_" + label
}

// Like PostgreSQL, allocate bytes first, then back up to a character boundary.
func clipNamePart(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	for limit > 0 && !utf8.RuneStart(s[limit]) {
		limit--
	}
	return s[:limit]
}

// FitObjectName is ObjectName for an object this code creates, with a hash of the length-prefixed parts before the label when the name is too long.
func FitObjectName(name1, name2, label string) string {
	whole := name1 + "_" + name2 + "_" + label
	if len(whole) <= MaxIdentBytes {
		return whole
	}
	parts := fmt.Sprintf("%d:%s|%d:%s|%d:%s", len(name1), name1, len(name2), name2, len(label), label)
	return ObjectName(name1, name2, identHash(parts)+"_"+label)
}

// MustIdent is SafeIdent that panics on an invalid identifier.
func MustIdent(s string) string {
	ident, err := SafeIdent(s)
	if err != nil {
		panic(err)
	}
	return ident
}

// QuoteIdent wraps an identifier in double quotes, doubling any quote inside; validate it first.
//
//	QuoteIdent("users")       → "users"
//	QuoteIdent(`weird"name`)  → "weird""name"
func QuoteIdent(s string) string {
	return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
}

// QuoteFolded lowercases ASCII letters and quotes each dot-separated part, naming what unquoted DDL created.
//
//	QuoteFolded("Widgets")        → "widgets"
//	QuoteFolded("app.UserEvents") → "app"."userevents"
func QuoteFolded(s string) string {
	parts := strings.Split(s, ".")
	for i, part := range parts {
		parts[i] = QuoteIdent(asciicase.Lower(part))
	}
	return strings.Join(parts, ".")
}

// QuoteIndexName keeps the part after the last dot, fits it with FitIdent and quotes it with QuoteFolded.
//
//	QuoteIndexName("app.UserEvents_idx") → "userevents_idx"
func QuoteIndexName(s string) string {
	if i := strings.LastIndexByte(s, '.'); i >= 0 {
		s = s[i+1:]
	}
	return QuoteFolded(FitIdent(s))
}

// IndexOn renders "<index> ON <table>" for CREATE INDEX, moving table's schema onto the index name when sqlite is true.
//
//	IndexOn(false, `"x_idx"`, `"main"."events"`) → "x_idx" ON "main"."events"
//	IndexOn(true, `"x_idx"`, `"main"."events"`)  → "main"."x_idx" ON "events"
func IndexOn(sqlite bool, name, table string) string {
	if i := strings.LastIndexByte(table, '.'); i >= 0 && sqlite {
		return table[:i] + "." + name + " ON " + table[i+1:]
	}
	return name + " ON " + table
}

// SQLitePragma renders PRAGMA fn(table) with table's schema moved onto the pragma.
//
//	SQLitePragma("table_info", `"main"."events"`) → PRAGMA "main".table_info("events")
func SQLitePragma(fn, table string) string {
	if i := strings.LastIndexByte(table, '.'); i >= 0 {
		return "PRAGMA " + table[:i] + "." + fn + "(" + table[i+1:] + ")"
	}
	return "PRAGMA " + fn + "(" + table + ")"
}

// SafeQuote validates and quotes a SQL identifier in one step.
func SafeQuote(s string) (string, error) {
	if _, err := SafeIdent(s); err != nil {
		return "", err
	}
	parts := strings.Split(s, ".")
	for i, part := range parts {
		parts[i] = QuoteIdent(part)
	}
	return strings.Join(parts, "."), nil
}

var reservedSQLIdents = map[string]struct{}{
	"select": {}, "insert": {}, "update": {}, "delete": {},
	"drop": {}, "create": {}, "table": {}, "from": {}, "where": {},
	"users": {}, "user": {}, "migrations": {}, "sessions": {}, "accounts": {},
}

// ReservedIdent reports whether name, ASCII case-insensitively, is a SQL keyword or common system-table name refused as a store's table.
func ReservedIdent(name string) bool {
	_, bad := reservedSQLIdents[asciicase.Lower(name)]
	return bad
}

// SafeTableName reports whether name is a dotless SafeIdent of at most MaxIdentBytes (63) bytes that is not ReservedIdent.
func SafeTableName(name string) bool {
	if name == "" || len(name) > MaxIdentBytes || strings.Contains(name, ".") {
		return false
	}
	if _, err := SafeIdent(name); err != nil {
		return false
	}
	return !ReservedIdent(name)
}

var dangerousSeqs = []string{";", "--", "/*", "*/"}

func sanitizeFragment(s string) string {
	if fragmentIsClean(s) {
		return s
	}
	return scrubFragment(s)
}

func scrubFragment(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < 0x20 || c == 0x7f {
			continue
		}
		b.WriteByte(c)
	}
	out := b.String()
	out = parenReplacer.Replace(out)
	for _, seq := range dangerousSeqs {
		out = strings.ReplaceAll(out, seq, " ")
	}
	return out
}

var parenReplacer = strings.NewReplacer("(", " ", ")", " ")

func fragmentIsClean(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < 0x20 || c == 0x7f || c == '(' || c == ')' || c == ';' {
			return false
		}
		if i+1 < len(s) {
			switch next := s[i+1]; {
			case c == '-' && next == '-', c == '/' && next == '*', c == '*' && next == '/':
				return false
			}
		}
	}
	return true
}

// refusedIdent stands in for a malformed name: neither SQLite nor Postgres parses it there, so the statement fails.
const refusedIdent = "!"

func sanitizeColumn(s string) string {
	if parsed, ok := parseSelectColumn(s); ok {
		return parsed
	}
	return refusedIdent
}

func parseSelectColumn(s string) (string, bool) {
	if s == "*" || isPositiveIntLiteral(s) {
		return s, true
	}
	if prefix, ok := strings.CutSuffix(s, ".*"); ok {
		return parseSuffixedSelectIdent(s, prefix, ".*")
	}
	if prefix, ok := strings.CutSuffix(s, "||''"); ok {
		return parseSuffixedSelectIdent(s, prefix, "||''")
	}
	return parseOrderIdent(s, false)
}

func parseSuffixedSelectIdent(raw, prefix, suffix string) (string, bool) {
	parsed, ok := parseOrderIdent(prefix, false)
	if !ok {
		return "", false
	}
	if parsed == prefix {
		return raw, true
	}
	return parsed + suffix, true
}

func isPositiveIntLiteral(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		if !isASCIIDigit(s[i]) {
			return false
		}
	}
	return true
}

func sanitizeSingleIdent(s string) string {
	if part, end, _, ok := parseOrderPart(s, 0, false); ok && end == len(s) {
		return part
	}
	return refusedIdent
}

func sanitizeTableRef(s string) string {
	if parsed, ok := parseTableRef(s); ok {
		return parsed
	}
	return refusedIdent
}

func parseTableRef(s string) (string, bool) {
	table, end, tableChanged, ok := parseIdentPrefix(s)
	if !ok {
		return "", false
	}
	if end == len(s) {
		return table, true
	}
	pos := skipSpaces(s, end)
	if pos == end || pos == len(s) {
		return "", false
	}
	aliasStart, explicitAS := consumeASKeyword(s, pos)
	alias, aliasEnd, aliasChanged, ok := parseOrderPart(s, aliasStart, false)
	if !ok || aliasEnd != len(s) {
		return "", false
	}
	if !explicitAS && s[aliasStart] != '"' && IsKeyword(s[aliasStart:aliasEnd]) {
		return "", false
	}
	if !tableChanged && !aliasChanged {
		return s, true
	}
	if explicitAS {
		return table + " AS " + alias, true
	}
	return table + " " + alias, true
}

func parseIdentPrefix(s string) (string, int, bool, bool) {
	if s == "" {
		return "", 0, false, false
	}
	var out strings.Builder
	i, last := 0, 0
	for {
		part, end, changed, ok := parseOrderPart(s, i, false)
		if !ok {
			return "", 0, false, false
		}
		if changed {
			out.WriteString(s[last:i])
			out.WriteString(part)
			last = end
		}
		if end == len(s) || s[end] != '.' {
			if last == 0 {
				return s[:end], end, false, true
			}
			out.WriteString(s[last:end])
			return out.String(), end, true, true
		}
		i = end + 1
	}
}

func skipSpaces(s string, i int) int {
	for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
		i++
	}
	return i
}

func consumeASKeyword(s string, pos int) (int, bool) {
	if pos+2 >= len(s) {
		return pos, false
	}
	if (s[pos] != 'a' && s[pos] != 'A') || (s[pos+1] != 's' && s[pos+1] != 'S') {
		return pos, false
	}
	next := skipSpaces(s, pos+2)
	if next == pos+2 || next == len(s) {
		return pos, false
	}
	return next, true
}

func sanitizeOrderIdent(s string) string {
	if parsed, ok := parseOrderIdent(s, false); ok {
		return parsed
	}
	return refusedIdent
}

func parseOrderIdent(s string, quoteAll bool) (string, bool) {
	if s == "" {
		return "", false
	}
	var out strings.Builder
	i, last := 0, 0
	for {
		part, end, changed, ok := parseOrderPart(s, i, quoteAll)
		if !ok {
			return "", false
		}
		if changed {
			out.WriteString(s[last:i])
			out.WriteString(part)
			last = end
		}
		if end == len(s) {
			return finishOrderIdent(s, &out, last), true
		}
		if s[end] != '.' {
			return "", false
		}
		i = end + 1
	}
}

func finishOrderIdent(s string, out *strings.Builder, last int) string {
	if last == 0 {
		return s
	}
	out.WriteString(s[last:])
	return out.String()
}

func parseOrderPart(s string, start int, quoteAll bool) (part string, end int, changed, ok bool) {
	if start >= len(s) {
		return "", 0, false, false
	}
	if s[start] == '"' {
		end, ok = scanQuotedIdent(s, start)
		if !ok {
			return "", 0, false, false
		}
		return s[start:end], end, false, true
	}
	end, ok = scanBareIdent(s, start)
	if !ok {
		return "", 0, false, false
	}
	raw := s[start:end]
	if quoteAll || IsKeyword(raw) {
		return QuoteFolded(raw), end, true, true
	}
	return raw, end, false, true
}

func scanQuotedIdent(s string, start int) (int, bool) {
	i := start + 1
	hasChar := false
	for i < len(s) {
		c := s[i]
		if c < 0x20 || c == 0x7f {
			return 0, false
		}
		if c == '"' {
			if i+1 < len(s) && s[i+1] == '"' {
				hasChar = true
				i += 2
				continue
			}
			return i + 1, hasChar
		}
		hasChar = true
		i++
	}
	return 0, false
}

func scanBareIdent(s string, start int) (int, bool) {
	if start >= len(s) || !isIdentStart(s[start]) {
		return 0, false
	}
	i := start + 1
	for i < len(s) && isIdentByte(s[i]) {
		i++
	}
	return i, true
}

func isIdentStart(b byte) bool {
	return b == '_' || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func sanitizeDirection(s string) string {
	switch asciicase.Lower(strings.TrimSpace(s)) {
	case "asc":
		return "ASC"
	case "desc":
		return "DESC"
	default:
		return ""
	}
}
