package tui

import "strings"

const (
	ansiReset = "\x1b[0m"

	ansiDim = "\x1b[2m"

	ansiBold = "\x1b[1m"

	ansiBlue   = "\x1b[34m"
	ansiCyan   = "\x1b[36m"
	ansiYellow = "\x1b[33m"
	ansiGreen  = "\x1b[32m"
	ansiRed    = "\x1b[31m"

	ansiReverse = "\x1b[7m"
)

const gutterWidth = 4

func gutter() string {
	return "    "
}

type entryMarker struct {
	glyph     string
	color     string
	wholeLine bool
}

var entryMarkers = []entryMarker{
	{glyph: "←", color: ansiCyan},
	{glyph: "→", color: ansiBlue},
	{glyph: "●", color: ansiYellow},
	{glyph: "✓", color: ansiGreen},
	{glyph: "✗", color: ansiRed},
	{glyph: "…", color: ansiDim, wholeLine: true},
	{glyph: "──", color: ansiDim, wholeLine: true},
}

func entryMarkerOf(line string) (entryMarker, bool) {
	for _, m := range entryMarkers {
		if strings.HasPrefix(line, m.glyph+" ") {
			return m, true
		}
	}
	return entryMarker{}, false
}

func colorizeMarker(line string) string {
	if m, ok := entryMarkerOf(line); ok {
		if m.wholeLine {
			return m.color + line + ansiReset
		}
		return m.color + m.glyph + ansiReset + line[len(m.glyph):]
	}
	switch {
	case startsWithASCII(line, "  ⎿ ✗"):
		rest := line[len("  ⎿ ✗"):]
		return "  " + ansiDim + "⎿" + ansiReset + " " + ansiRed + "✗" + ansiReset + rest
	case strings.HasPrefix(line, "  ⎿"):
		return "  " + ansiDim + "⎿" + ansiReset + line[len("  ⎿"):]
	case strings.Contains(line, "… (+") && strings.HasSuffix(strings.TrimRight(line, " "), ")"):
		return ansiDim + line + ansiReset
	case startsWithASCII(line, "[error]"):
		return ansiRed + line + ansiReset
	case startsWithASCII(line, "[permission]"):
		return ansiYellow + line + ansiReset
	}
	return line
}

func startsWithASCII(s, prefix string) bool {
	return len(s) >= len(prefix) && s[:len(prefix)] == prefix
}
