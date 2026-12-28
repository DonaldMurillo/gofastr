package sitesearch

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	minTermRunes   = 2
	minPrefixRunes = 3
)

type token struct {
	word       string
	start, end int
}

func isWordRune(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }

func scan(text string) []token {
	var out []token
	pos, start := 0, -1
	var b strings.Builder
	flush := func(end int) {
		if start >= 0 {
			out = append(out, token{word: strings.ToLower(b.String()), start: start, end: end})
			b.Reset()
			start = -1
		}
	}
	for _, r := range text {
		if isWordRune(r) {
			if start < 0 {
				start = pos
			}
			b.WriteRune(r)
		} else {
			flush(pos)
		}
		pos++
	}
	flush(pos)
	return out
}

func queryTerms(q string) []string {
	seen := map[string]bool{}
	var out []string
	for _, t := range scan(q) {
		if utf8.RuneCountInString(t.word) < minTermRunes || seen[t.word] {
			continue
		}
		seen[t.word] = true
		out = append(out, t.word)
	}
	return out
}

func indexTerms(word string) []string {
	lower := strings.ToLower(word)
	parts := camelParts(word)
	out := make([]string, 0, 1+len(parts))
	if utf8.RuneCountInString(lower) >= minTermRunes {
		out = append(out, lower)
	}
	if len(parts) > 1 {
		for _, p := range parts {
			p = strings.ToLower(p)
			//gofastr:allow(asciifold) dedup of one word's own parts against its whole; nothing is looked up, and search folds the query the same way
			if utf8.RuneCountInString(p) >= minTermRunes && p != lower {
				out = append(out, p)
			}
		}
	}
	return out
}

func camelParts(word string) []string {
	rs := []rune(word)
	var parts []string
	start := 0
	for i := 1; i < len(rs); i++ {
		prev, cur := rs[i-1], rs[i]
		split := false
		switch {
		case unicode.IsLower(prev) && unicode.IsUpper(cur):
			split = true
		case unicode.IsDigit(prev) != unicode.IsDigit(cur):
			split = true
		case unicode.IsUpper(prev) && unicode.IsUpper(cur) && i+1 < len(rs) && unicode.IsLower(rs[i+1]):
			split = true
		}
		if split {
			parts = append(parts, string(rs[start:i]))
			start = i
		}
	}
	return append(parts, string(rs[start:]))
}

func sourceWords(text string) []string {
	return strings.FieldsFunc(text, func(r rune) bool { return !isWordRune(r) })
}

func isASCIIWord(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
}

func forEachSourceWord(text string, fn func(string)) {
	for i := 0; i < len(text); {
		i = skipNonWord(text, i)
		if i >= len(text) {
			return
		}
		end := scanWordEnd(text, i)
		fn(text[i:end])
		i = end
	}
}

func skipNonWord(text string, i int) int {
	for i < len(text) {
		c := text[i]
		if c < utf8.RuneSelf {
			if isASCIIWord(c) {
				return i
			}
			i++
			continue
		}
		r, sz := utf8.DecodeRuneInString(text[i:])
		if isWordRune(r) {
			return i
		}
		i += sz
	}
	return i
}

func scanWordEnd(text string, i int) int {
	for i < len(text) {
		c := text[i]
		if c < utf8.RuneSelf {
			if !isASCIIWord(c) {
				return i
			}
			i++
			continue
		}
		r, sz := utf8.DecodeRuneInString(text[i:])
		if !isWordRune(r) {
			return i
		}
		i += sz
	}
	return i
}

func asciiWordClass(word string) (isASCII, simpleLower bool) {
	simpleLower = true
	for i := range len(word) {
		c := word[i]
		if c >= utf8.RuneSelf {
			return false, false
		}
		if c < 'a' || c > 'z' {
			simpleLower = false
		}
	}
	return true, simpleLower
}

func asciiLowerInto(buf []byte, s string) []byte {
	buf = buf[:0]
	for i := range len(s) {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		buf = append(buf, c)
	}
	return buf
}

func isASCIILower(c byte) bool { return c >= 'a' && c <= 'z' }
func isASCIIUpper(c byte) bool { return c >= 'A' && c <= 'Z' }
func isASCIIDigit(c byte) bool { return c >= '0' && c <= '9' }

func countASCIICamelParts(word string, fn func(part string)) {
	start := 0
	for i := 1; i < len(word); i++ {
		prev, cur := word[i-1], word[i]
		split := (isASCIILower(prev) && isASCIIUpper(cur)) ||
			(isASCIIDigit(prev) != isASCIIDigit(cur)) ||
			(isASCIIUpper(prev) && isASCIIUpper(cur) && i+1 < len(word) && isASCIILower(word[i+1]))
		if split {
			fn(word[start:i])
			start = i
		}
	}
	fn(word[start:])
}

func recordASCIITerm(tf map[string]int, seen map[string]bool, raw []byte, multi bool) {
	if len(raw) < minTermRunes {
		return
	}
	if multi && seen[string(raw)] {
		return
	}
	if c, ok := tf[string(raw)]; ok {
		tf[string(raw)] = c + 1
		if multi {
			seen[string(raw)] = true
		}
		return
	}
	s := string(raw)
	tf[s] = 1
	if multi {
		seen[s] = true
	}
}

func addASCIIWordTerms(tf map[string]int, seen map[string]bool, word string) {
	var stack [64]byte
	lower := asciiLowerInto(stack[:0], word)
	var partsBuf [8]string
	parts := partsBuf[:0]
	countASCIICamelParts(word, func(p string) {
		parts = append(parts, p)
	})
	if len(parts) <= 1 {
		recordASCIITerm(tf, seen, lower, false)
		return
	}
	clear(seen)
	recordASCIITerm(tf, seen, lower, true)
	var pStack [64]byte
	for _, p := range parts {
		if len(p) < minTermRunes {
			continue
		}
		pl := asciiLowerInto(pStack[:0], p)
		recordASCIITerm(tf, seen, pl, true)
	}
}
