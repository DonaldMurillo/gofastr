package migrate

import (
	"context"
	"fmt"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/bom"
	"github.com/DonaldMurillo/gofastr/internal/sqllex"
)

func splitStatements(body string) []string {
	return splitStatementsWithCommentNesting(body, true)
}

func splitStatementsWithCommentNesting(body string, nest bool) []string {
	var out []string
	start := 0
	var state statementState
	flush := func(end int) {
		if state.hasCode {
			out = append(out, strings.TrimSpace(body[start:end]))
		}
		start, state = end+1, statementState{}
	}
	for i := 0; i < len(body); {
		if next := skipTrivia(body, i, nest); next != i {
			i = next
			continue
		}
		if body[i] == ';' {
			state.afterBegin = false
			if state.atomic == 0 && state.parens == 0 {
				flush(i)
			}
			i++
			continue
		}
		i = state.consume(body, i)
	}
	flush(len(body))
	return out
}

// SQLite treats a UTF-8 BOM as whitespace and ends a line comment only
// at LF. Postgres also accepts CR and nests block comments.
func skipTrivia(body string, i int, nest bool) int {
	switch {
	case strings.HasPrefix(body[i:], "--"):
		for i < len(body) && body[i] != '\n' && (!nest || body[i] != '\r') {
			i++
		}
	case strings.HasPrefix(body[i:], "/*"):
		return sqllex.SkipBlockComment(body, i, nest)
	case !nest && strings.HasPrefix(body[i:], bom.UTF8):
		return i + len(bom.UTF8)
	case strings.IndexByte(" \t\n\r\f\v", body[i]) >= 0:
		i++
	}
	return i
}

type statementState struct {
	hasCode, afterBegin   bool
	atomic, cases, parens int
}

func (s *statementState) consume(body string, i int) int {
	s.hasCode = true
	c := body[i]
	if identByte(c) && (i == 0 || !identByte(body[i-1])) {
		if c == '$' {
			if tag := sqllex.DollarTag(body[i:]); tag != "" {
				s.afterBegin = false
				return skipDollarBody(body, i, tag)
			}
		}
		j := i + 1
		for j < len(body) && identByte(body[j]) {
			j++
		}
		s.word(strings.ToUpper(body[i:j]))
		return j
	}
	s.afterBegin = false
	switch c {
	case '\'', '"':
		return sqllex.SkipQuoted(body, i, c == '\'' && escapePrefix(body, i))
	case '(':
		s.parens++
	case ')':
		// A stray closer must not hide later boundaries.
		s.parens = max(0, s.parens-1)
	}
	return i + 1
}

func escapePrefix(body string, i int) bool {
	return i > 0 && (body[i-1] == 'E' || body[i-1] == 'e') && (i < 2 || !identByte(body[i-2]))
}

func skipDollarBody(body string, i int, tag string) int {
	end := strings.Index(body[i+len(tag):], tag)
	if end < 0 {
		return len(body)
	}
	return i + 2*len(tag) + end
}

func (s *statementState) word(word string) {
	switch {
	case word == "ATOMIC" && s.afterBegin:
		s.atomic++
	case s.atomic > 0 && word == "CASE":
		s.cases++
	case s.atomic > 0 && word == "END" && s.cases > 0:
		s.cases--
	case s.atomic > 0 && word == "END":
		s.atomic--
	}
	s.afterBegin = word == "BEGIN"
}

func (m *Migrator) execNoTx(ctx context.Context, x connish, body string) error {
	if m.dialect == DialectSQLite {
		return execSQLiteNoTx(ctx, x, body)
	}
	for _, stmt := range splitStatements(body) {
		if _, err := x.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	return nil
}

func execSQLiteNoTx(ctx context.Context, x connish, body string) error {
	undo := []string{"ROLLBACK"}
	for _, setting := range []string{"foreign_keys", "legacy_alter_table"} {
		var on bool
		if err := x.QueryRowContext(ctx, "PRAGMA "+setting).Scan(&on); err != nil {
			return fmt.Errorf("read %s: %w", setting, err)
		}
		undo = append(undo, fmt.Sprintf("PRAGMA %s=%t", setting, on))
	}
	_, err := x.ExecContext(ctx, body)
	if err != nil {
		for _, stmt := range undo {
			_, _ = x.ExecContext(context.WithoutCancel(ctx), stmt) // best-effort: ROLLBACK fails when the body left nothing open, and the body's own error is returned
		}
	}
	return err
}

func identByte(c byte) bool {
	return c == '_' || c == '$' || ('0' <= c && c <= '9') || ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z') || c >= 0x80
}
