package tui

import "strings"

const (
	toolCallPrefix = "● "
	bodyLineMarker = "\x00\x02"
)

func renderMarkdownInline(line string) string {
	marker, rest := splitColoredMarker(line)
	return marker + applyInline(applyHeadings(rest))
}

func splitColoredMarker(line string) (string, string) {
	for _, m := range entryMarkers {
		if m.wholeLine {
			continue
		}
		for _, p := range [2]string{m.color + m.glyph + ansiReset + " ", m.glyph + " "} {
			if rest, ok := strings.CutPrefix(line, p); ok {
				return p, rest
			}
		}
	}
	return "", line
}

func applyHeadings(s string) string {
	trimmed := strings.TrimLeft(s, "#")
	if level := len(s) - len(trimmed); level > 0 && level <= 6 && strings.HasPrefix(trimmed, " ") {
		if level >= 3 {
			return ansiBold + ansiDim + trimmed[1:] + ansiReset
		}
		return ansiBold + trimmed[1:] + ansiReset
	}
	return s
}

func applyInline(s string) string {
	var b strings.Builder
	for len(s) > 0 {
		if rest, ok := strings.CutPrefix(s, "**"); ok {
			if inner, after, ok := strings.Cut(rest, "**"); ok {
				b.WriteString(ansiBold + inner + ansiReset)
				s = after
				continue
			}
		} else if s[0] == '`' {
			if inner, after, ok := strings.Cut(s[1:], "`"); ok {
				b.WriteString(ansiDim + "`" + inner + "`" + ansiReset)
				s = after
				continue
			}
		}
		b.WriteByte(s[0])
		s = s[1:]
	}
	return b.String()
}

type (
	toolCallTracker struct{ open bool }
	fenceTracker    struct{ open bool }
)

func (c *toolCallTracker) next(line string) bool {
	c.open = strings.HasPrefix(line, toolCallPrefix) || (c.open && strings.HasPrefix(line, "  ") && !strings.HasPrefix(line, "  ⎿"))
	return c.open
}

func bodyLine(s string) string {
	if _, ok := entryMarkerOf(s); ok && !strings.HasPrefix(s, bodyLineMarker) {
		return bodyLineMarker + s
	}
	return s
}

func (f *fenceTracker) next(line string) bool {
	content, body := strings.CutPrefix(line, bodyLineMarker)
	if m, ok := entryMarkerOf(content); ok && !body {
		f.open, content = false, content[len(m.glyph)+1:]
	}
	if strings.HasPrefix(strings.TrimLeft(content, " "), "```") {
		f.open = !f.open
		return true
	}
	return f.open
}
