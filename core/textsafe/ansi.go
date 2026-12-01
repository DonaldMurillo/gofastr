package textsafe

import (
	"strings"
	"unicode/utf8"
)

// StripANSI removes whole escape sequences (CSI, OSC, DCS, SOS, PM, APC and
// two-byte escapes, 7-bit and 8-bit) from s, parameters included. An 8-bit
// introducer counts in its UTF-8 encoding and as a raw byte 0x80-0x9F that
// is not part of a valid UTF-8 rune; every other byte is kept as it is.
func StripANSI(s string) string {
	if !hasIntroducer(s) {
		return s
	}
	rs, raw := units(s)
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(rs); i++ {
		switch rs[i] {
		case 0x1b:
			if i+1 >= len(rs) {
				continue
			}
			i = skipEscaped(rs, i+1)
		case 0x9b:
			i = skipToFinal(rs, i+1)
		case 0x90, 0x98, 0x9d, 0x9e, 0x9f:
			i = skipToStringEnd(rs, i+1)
		default:
			b.WriteString(raw[i])
		}
	}
	return b.String()
}

// hasIntroducer reports whether s holds ESC or any byte 0x80-0x9F, which
// covers both forms of every 8-bit introducer.
func hasIntroducer(s string) bool {
	for i := 0; i < len(s); i++ {
		if c := s[i]; c == 0x1b || c >= 0x80 && c <= 0x9f {
			return true
		}
	}
	return false
}

// units splits s into runes, each with its own bytes; a byte that does not
// start a valid UTF-8 rune is one unit whose rune is the byte's value, so a
// raw C1 byte classifies as its control and anything else as no control.
func units(s string) ([]rune, []string) {
	rs := make([]rune, 0, len(s))
	raw := make([]string, 0, len(s))
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && n == 1 {
			r = rune(s[i])
		}
		rs = append(rs, r)
		raw = append(raw, s[i:i+n])
		i += n
	}
	return rs, raw
}

func skipEscaped(rs []rune, j int) int {
	switch rs[j] {
	case '[':
		return skipToFinal(rs, j+1)
	case ']', 'P', 'X', '^', '_':
		return skipToStringEnd(rs, j+1)
	default:
		k := j
		for k < len(rs) && rs[k] >= 0x20 && rs[k] <= 0x2f {
			k++
		}
		if k < len(rs) {
			k++
		}
		return k - 1
	}
}

func skipToFinal(rs []rune, j int) int {
	for k := j; k < len(rs); k++ {
		if rs[k] >= 0x40 && rs[k] <= 0x7e {
			return k
		}
	}
	return len(rs) - 1
}

func skipToStringEnd(rs []rune, j int) int {
	for k := j; k < len(rs); k++ {
		switch rs[k] {
		case 0x07, 0x9c:
			return k
		case 0x1b:
			if k+1 < len(rs) && rs[k+1] == '\\' {
				return k + 1
			}
			return k - 1
		}
	}
	return len(rs) - 1
}
