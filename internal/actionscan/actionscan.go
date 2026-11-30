// Package actionscan reports whether a component's ClientJS reads
// G.serverAction, read as code.
package actionscan

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

const name = "serverAction"

// ServerActionCall reports whether clientJS reads the serverAction member
// of G, to call it or otherwise, outside comments, strings, template text
// and regular-expression literals.
func ServerActionCall(clientJS string) bool {
	found, _ := scanCode(clientJS, 0, false)
	return found
}

var regexKeywords = map[string]bool{
	"return": true, "typeof": true, "instanceof": true, "in": true, "of": true,
	"new": true, "delete": true, "void": true, "throw": true, "case": true,
	"do": true, "else": true, "yield": true, "await": true,
}

func scanCode(src string, i int, inInterpolation bool) (bool, int) {
	var braceIsObject []bool
	var prev byte
	word := ""
	var parenCtrl []bool
	for i < len(src) {
		if size := spaceLen(src[i:]); size > 0 {
			i += size
			continue
		}
		c := src[i]
		switch {
		case c == '/' && i+1 < len(src) && src[i+1] == '/':
			i = skipLineComment(src, i+2)
		case c == '/' && i+1 < len(src) && src[i+1] == '*':
			i = skipBlockComment(src, i+2)
		case c == '/' && regexAllowed(prev, word):
			if end, ok := skipRegex(src, i+1); ok {
				i, prev, word = end, ')', ""
				continue
			}
			i, prev, word = i+1, c, ""
		case c == '`':
			found, end := scanTemplate(src, i+1)
			if found {
				return true, end
			}
			i, prev, word = end, '`', ""
		case c == '\'' || c == '"':
			i, prev, word = skipString(src, i+1, c), c, ""
		case c == '(':
			ctrl := controlHeader(word)
			if regexAllowed(prev, word) || prev == ')' || ctrl {
				if receiverEnd, ok := parenthesizedReceiverEnd(src, i); ok {
					if after, read := serverActionMember(src, receiverEnd); read {
						return true, after
					}
				}
			}
			parenCtrl = append(parenCtrl, ctrl)
			i, prev, word = i+1, c, ""
		case c == '{':
			braceIsObject = append(braceIsObject, objectLiteralAhead(src, i, prev, word, inInterpolation))
			i, prev, word = i+1, c, ""
		case c == '}':
			n := len(braceIsObject)
			if n == 0 && inInterpolation {
				return false, i + 1
			}
			object := n > 0 && braceIsObject[n-1]
			if n > 0 {
				braceIsObject = braceIsObject[:n-1]
			}
			if object {
				i, prev, word = i+1, valueEnd, ""
				continue
			}
			i, prev, word = i+1, c, ""
		case (c == '+' || c == '-') && i+1 < len(src) && src[i+1] == c:
			i, prev, word = i+2, valueEnd, ""
		case c == '=' && i+1 < len(src) && src[i+1] == '>':
			i, prev, word = i+2, statementStart, ""
		case c == 'G' && (i == 0 || !isIdentByte(src[i-1])):
			if after, ok := serverActionMember(src, i+1); ok {
				return true, after
			}
			i, prev, word = i+1, c, "G"
		case isIdentByte(c) || c == '#' && i+1 < len(src) && isIdentByte(src[i+1]):
			j := i + 1
			for j < len(src) && isIdentByte(src[j]) {
				j++
			}
			word = src[i:j]
			if prev == '.' && controlHeader(word) {
				word = ""
			}
			i, prev = j, src[j-1]
		case c == ')':
			ctrl := false
			if n := len(parenCtrl); n > 0 {
				ctrl, parenCtrl = parenCtrl[n-1], parenCtrl[:n-1]
			}
			if ctrl {
				i, prev, word = i+1, statementStart, ""
				continue
			}
			i, prev, word = i+1, c, ""
		default:
			i, prev, word = i+1, c, ""
		}
	}
	return false, i
}

func parenthesizedReceiverEnd(src string, start int) (int, bool) {
	position, depth := start, 0
	for position < len(src) && src[position] == '(' {
		depth++
		position = skipTrivia(src, position+1)
	}
	if position >= len(src) || src[position] != 'G' {
		return 0, false
	}
	position = skipTrivia(src, position+1)
	for range depth {
		if position >= len(src) || src[position] != ')' {
			return 0, false
		}
		position = skipTrivia(src, position+1)
	}
	return position, true
}

func serverActionMember(src string, start int) (int, bool) {
	member := skipTrivia(src, start)
	if strings.HasPrefix(src[member:], "?.") {
		member += 2
	} else if strings.HasPrefix(src[member:], ".") {
		member++
	} else {
		return 0, false
	}
	member = skipTrivia(src, member)
	after := member + len(name)
	return after, strings.HasPrefix(src[member:], name) && (after == len(src) || !isIdentByte(src[after]))
}

// valueEnd stands for a token after which a / divides: a postfix ++ or
// --, or the closing brace of an object literal.
const valueEnd = ']'

// statementStart stands for a token after which a / starts a regex and a
// { opens a block: a control header's ) or an arrow's =>.
const statementStart = ';'

func objectLiteralAhead(src string, i int, prev byte, word string, inInterpolation bool) bool {
	if word != "" {
		return word != "do" && word != "else" && regexKeywords[word]
	}
	if prev == 0 {
		return inInterpolation
	}
	return strings.IndexByte("(,=:[!&|?+-*%<>~^", prev) >= 0
}

func controlHeader(word string) bool {
	switch word {
	case "if", "while", "for", "with":
		return true
	}
	return false
}

func regexAllowed(prev byte, word string) bool {
	if prev == 0 {
		return true
	}
	if word != "" {
		return regexKeywords[word]
	}
	return strings.IndexByte("(,=:[!&|?{};+-*%<>~^", prev) >= 0
}

func skipRegex(src string, i int) (int, bool) {
	inClass := false
	for i < len(src) {
		switch c := src[i]; {
		case c == '\\' && i+1 < len(src):
			i += 2
			continue
		case c == '\n' || c == '\r':
			return i, false
		case c == '[':
			inClass = true
		case c == ']':
			inClass = false
		case c == '/' && !inClass:
			i++
			for i < len(src) && isIdentByte(src[i]) {
				i++
			}
			return i, true
		}
		i++
	}
	return i, false
}

func scanTemplate(src string, i int) (bool, int) {
	for i < len(src) {
		switch {
		case src[i] == '\\' && i+1 < len(src):
			i += 2
		case src[i] == '`':
			return false, i + 1
		case src[i] == '$' && i+1 < len(src) && src[i+1] == '{':
			found, end := scanCode(src, i+2, true)
			if found {
				return true, end
			}
			i = end
		default:
			i++
		}
	}
	return false, i
}

func skipTrivia(src string, i int) int {
	for i < len(src) {
		if size := spaceLen(src[i:]); size > 0 {
			i += size
			continue
		}
		switch {
		case src[i] == '/' && i+1 < len(src) && src[i+1] == '/':
			i = skipLineComment(src, i+2)
		case src[i] == '/' && i+1 < len(src) && src[i+1] == '*':
			i = skipBlockComment(src, i+2)
		default:
			return i
		}
	}
	return i
}

func skipLineComment(src string, i int) int {
	for i < len(src) && src[i] != '\n' && src[i] != '\r' {
		i++
	}
	return i
}

func skipBlockComment(src string, i int) int {
	for i+1 < len(src) {
		if src[i] == '*' && src[i+1] == '/' {
			return i + 2
		}
		i++
	}
	return len(src)
}

func skipString(src string, i int, quote byte) int {
	for i < len(src) {
		if src[i] == '\\' && i+1 < len(src) {
			i += 2
			continue
		}
		if src[i] == quote {
			return i + 1
		}
		i++
	}
	return len(src)
}

func spaceLen(src string) int {
	r, size := utf8.DecodeRuneInString(src)
	if unicode.IsSpace(r) {
		return size
	}
	return 0
}

func isIdentByte(c byte) bool {
	return c == '_' || c == '$' ||
		c >= 'a' && c <= 'z' ||
		c >= 'A' && c <= 'Z' ||
		c >= '0' && c <= '9'
}
