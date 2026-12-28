// Package sqlredact turns a SQL statement into its shape for logs and
// spans: literals replaced by ?, comments dropped, whitespace collapsed.
package sqlredact

import (
	"strings"

	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/internal/asciicase"
	"github.com/DonaldMurillo/gofastr/internal/sqllex"
)

// Dialect is the engine whose quoting rules decide where a literal ends.
type Dialect int

const (
	// Unknown masks under every rule below at once.
	Unknown Dialect = iota
	// Postgres: "double-quoted" text is an identifier, a backslash escapes
	// only inside E'...', block comments nest, and $tag$...$tag$ is a string.
	Postgres
	// SQLite: "double-quoted" text is masked as a string.
	SQLite
	// MySQL and MariaDB: "double-quoted" text is a string, a backslash
	// escapes in every string, and # opens a line comment.
	MySQL
)

// ForSystem maps an OpenTelemetry db.system.name or a database/sql driver
// name to its Dialect, Unknown for a name it does not know.
func ForSystem(system string) Dialect {
	switch asciicase.Lower(strings.TrimSpace(system)) {
	case "postgresql", "postgres", "pgx", "pgx/v5":
		return Postgres
	case "sqlite", "sqlite3":
		return SQLite
	case "mysql", "mariadb":
		return MySQL
	}
	return Unknown
}

type rules struct {
	dqString     bool
	backslash    bool
	hashComment  bool
	nestComments bool
	ambiguous    bool
}

func rulesFor(d Dialect) rules {
	switch d {
	case Postgres:
		return rules{nestComments: true}
	case SQLite:
		return rules{dqString: true}
	case MySQL:
		return rules{dqString: true, backslash: true, hashComment: true}
	}
	return rules{dqString: true, hashComment: true, nestComments: true, ambiguous: true}
}

// Text is query with its literals replaced by ?, comments dropped and
// whitespace collapsed, read under d's rules. Control bytes print escaped.
func Text(query string, d Dialect) string {
	r := rulesFor(d)
	var b strings.Builder
	b.Grow(len(query))
	space := false
	emit := func(s string) {
		if space && b.Len() > 0 {
			b.WriteByte(' ')
		}
		space = false
		b.WriteString(s)
	}
	for i := 0; i < len(query); {
		c := query[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' || c == '\v':
			space = true
			i++
		case (c == '-' && i+1 < len(query) && query[i+1] == '-') || (r.hashComment && c == '#'):
			j := strings.IndexByte(query[i:], '\n')
			if j < 0 {
				i = len(query)
			} else {
				i += j
			}
			space = true
		case c == '/' && i+1 < len(query) && query[i+1] == '*':
			i = sqllex.SkipBlockComment(query, i, r.nestComments)
			space = true
		case c == '\'' || (r.dqString && c == '"'):
			eString := i > 0 && query[i-1]|0x20 == 'e' && (i == 1 || !continuesName(query[i-2]))
			switch {
			case r.ambiguous:
				plain, escaped := sqllex.SkipQuoted(query, i, false), sqllex.SkipQuoted(query, i, true)
				if plain != escaped {
					i = len(query)
				} else {
					i = plain
				}
			default:
				i = sqllex.SkipQuoted(query, i, r.backslash || eString)
			}
			emit("?")
		case c == '"' || c == '`':
			j := i + 1
			for j < len(query) && query[j] != c {
				j++
			}
			if j < len(query) {
				j++
			}
			emit(query[i:j])
			i = j
		case c == '$' && sqllex.DollarTag(query[i:]) != "":
			tag := sqllex.DollarTag(query[i:])
			j := strings.Index(query[i+len(tag):], tag)
			if j < 0 {
				i = len(query)
			} else {
				i += len(tag) + j + len(tag)
			}
			emit("?")
		case isDigit(c) && (i == 0 || !continuesName(query[i-1])):
			j := i
			for j < len(query) && (isDigit(query[j]) || isASCIILetter(query[j]) || query[j] == '.' ||
				((query[j] == '+' || query[j] == '-') && (query[j-1] == 'e' || query[j-1] == 'E'))) {
				j++
			}
			emit("?")
			i = j
		default:
			j := i + 1
			for continuesName(c) && j < len(query) && continuesName(query[j]) {
				j++
			}
			emit(query[i:j])
			i = j
		}
	}
	return textsafe.ScrubControlBytes(b.String())
}

func isDigit(c byte) bool       { return c >= '0' && c <= '9' }
func isASCIILetter(c byte) bool { return c|0x20 >= 'a' && c|0x20 <= 'z' }

func continuesName(c byte) bool {
	return isASCIILetter(c) || isDigit(c) || c == '_' || c == '$' || c == '?' || c == ':' || c == '@' || c >= 0x80
}
