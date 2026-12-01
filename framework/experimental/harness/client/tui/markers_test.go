package tui

import (
	"strings"
	"testing"
)

func TestEntryMarkersAreOneList(t *testing.T) {
	for _, m := range entryMarkers {
		line := m.glyph + " Glob(src/*.go, *_test.go)"
		if got := bodyLine(line); !strings.HasPrefix(got, bodyLineMarker) {
			t.Errorf("%s: bodyLine did not guard an entry marker: %q", m.glyph, got)
		}
		f := fenceTracker{open: true}
		if f.next(line) || f.open {
			t.Errorf("%s: an entry line did not end the open code fence", m.glyph)
		}
		if m.wholeLine {
			if got := colorizeMarker(line); got != m.color+line+ansiReset {
				t.Errorf("%s: whole-line marker coloured as %q", m.glyph, got)
			}
			continue
		}
		want := m.color + m.glyph + ansiReset + " "
		got := renderMarkdownInline(colorizeMarker(line))
		if !strings.HasPrefix(got, want) {
			t.Errorf("%s: marker not kept out of markdown styling: %q", m.glyph, got)
		}
		if p, _ := splitColoredMarker(colorizeMarker(line)); p != want {
			t.Errorf("%s: splitColoredMarker = %q, want %q", m.glyph, p, want)
		}
	}
}
