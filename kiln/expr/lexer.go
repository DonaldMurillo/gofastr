package expr

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

type tokenKind int

const (
	tokEOF tokenKind = iota
	tokIdent
	tokNumber
	tokString
	tokPunct
)

type token struct {
	kind  tokenKind
	value string
	pos   int
}

func lex(src string) ([]token, error) {
	var out []token
	for i := 0; i < len(src); {
		r, size := utf8.DecodeRuneInString(src[i:])
		if unicode.IsSpace(r) {
			i += size
			continue
		}
		tok, next, err := lexToken(src, i)
		if err != nil {
			return nil, err
		}
		out = append(out, tok)
		i = next
	}
	out = append(out, token{kind: tokEOF, pos: len(src)})
	return out, nil
}

func lexToken(src string, i int) (token, int, error) {
	c := src[i]
	switch {
	case isDigit(c) || (c == '.' && i+1 < len(src) && isDigit(src[i+1])):
		tok, next := lexNumber(src, i)
		return tok, next, nil
	case c == '"' || c == '\'':
		return lexString(src, i)
	case isIdentStart(c):
		tok, next := lexIdent(src, i)
		return tok, next, nil
	default:
		return lexPunct(src, i)
	}
}

func lexNumber(src string, start int) (token, int) {
	i := start
	seenDot := false
	for i < len(src) && (isDigit(src[i]) || (!seenDot && src[i] == '.')) {
		if src[i] == '.' {
			seenDot = true
		}
		i++
	}
	return token{kind: tokNumber, value: src[start:i], pos: start}, i
}

func lexString(src string, start int) (token, int, error) {
	quote := src[start]
	i := start + 1
	var b strings.Builder
	for i < len(src) && src[i] != quote {
		if src[i] == '\\' && i+1 < len(src) {
			b.WriteByte(unescapeByte(src[i+1]))
			i += 2
			continue
		}
		b.WriteByte(src[i])
		i++
	}
	if i >= len(src) {
		return token{}, 0, fmt.Errorf("expr: unterminated string at %d", start)
	}
	return token{kind: tokString, value: b.String(), pos: start}, i + 1, nil
}

func unescapeByte(c byte) byte {
	switch c {
	case 'n':
		return '\n'
	case 't':
		return '\t'
	case 'r':
		return '\r'
	case '\\', '"', '\'':
		return c
	default:
		return c
	}
}

func lexIdent(src string, start int) (token, int) {
	i := start
	for i < len(src) && isIdentCont(src[i]) {
		i++
	}
	return token{kind: tokIdent, value: src[start:i], pos: start}, i
}

func lexPunct(src string, i int) (token, int, error) {
	c := src[i]
	matched := matchMultiPunct(src[i:])
	if matched == "" && strings.ContainsRune("+-*/%<>!().[],?:", rune(c)) {
		matched = string(c)
	}
	if matched == "" {
		return token{}, 0, fmt.Errorf("expr: unexpected character %q at %d", c, i)
	}
	if matched == "." && i+1 < len(src) && src[i+1] == '.' {
		return token{}, 0, fmt.Errorf("expr: unexpected %q at %d", "..", i)
	}
	return token{kind: tokPunct, value: matched, pos: i}, i + len(matched), nil
}

func matchMultiPunct(s string) string {
	for _, p := range []string{"==", "!=", "<=", ">=", "&&", "||"} {
		if strings.HasPrefix(s, p) {
			return p
		}
	}
	return ""
}

func isDigit(c byte) bool      { return c >= '0' && c <= '9' }
func isIdentStart(c byte) bool { return c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') }
func isIdentCont(c byte) bool  { return isIdentStart(c) || isDigit(c) }

func parseNumber(s string) (any, error) {
	if !strings.Contains(s, ".") {
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return nil, err
		}
		return n, nil
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return nil, err
	}
	return f, nil
}
