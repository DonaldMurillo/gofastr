package ui

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
)

func TestShortcutHintModK(t *testing.T) {
	t.Parallel()
	out := string(ShortcutHint(ShortcutHintConfig{Chord: "Mod+K"}))
	wants := []string{
		`<kbd `,
		`fui-shortcut-hint__key--mod`,
		`fui-shortcut-hint__mod-mac`,
		`fui-shortcut-hint__mod-other`,
		`>⌘<`,
		`>Ctrl<`,
		`>K<`,
		`aria-hidden="true"`,
		`Shortcut: Mod-K`,
	}
	for _, w := range wants {
		if !strings.Contains(out, w) {
			t.Errorf("ShortcutHint missing %q\nout: %s", w, out)
		}
	}
}

func TestShortcutHintSlashAndEsc(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"/":     `>/<`,
		"Esc":   `>Esc<`,
		"Enter": `>↵<`,
		"Tab":   `>Tab<`,
		"Up":    `>↑<`,
	}
	for chord, want := range cases {
		out := string(ShortcutHint(ShortcutHintConfig{Chord: chord}))
		if !strings.Contains(out, want) {
			t.Errorf("Chord %q: expected %q in output, got: %s", chord, want, out)
		}
	}
}

func TestShortcutHintShiftAlt(t *testing.T) {
	t.Parallel()
	out := string(ShortcutHint(ShortcutHintConfig{Chord: "Mod+Shift+Alt+P"}))
	for _, w := range []string{`>⇧<`, `fui-shortcut-hint__key--alt`, `>⌥<`, `>Alt<`, `>P<`} {
		if !strings.Contains(out, w) {
			t.Errorf("missing %q in: %s", w, out)
		}
	}
	if !strings.Contains(out, "Shortcut: Mod-Shift-Alt-P") {
		t.Errorf("missing SR label, got: %s", out)
	}
}

func TestShortcutHintCustomSRLabel(t *testing.T) {
	t.Parallel()
	out := string(ShortcutHint(ShortcutHintConfig{
		Chord:       "Mod+K",
		SROnlyLabel: "Open command palette",
	}))
	if !strings.Contains(out, "Shortcut: Open command palette") {
		t.Errorf("expected custom SR label, got: %s", out)
	}
}

func TestShortcutHintPanicsOnEmptyChord(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Error("expected panic on empty Chord")
		}
	}()
	ShortcutHint(ShortcutHintConfig{})
}

func TestShortcutHintExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := ShortcutHint(ShortcutHintConfig{Chord: "Mod+K", ExtraAttrs: map[string]string{"data-test": "hook"}})
	wantRootHook(t, string(h), "ShortcutHint root")
}

func TestShortcutHintAlwaysShow(t *testing.T) {
	t.Parallel()
	out := string(ShortcutHint(ShortcutHintConfig{Chord: "Alt+R", AlwaysShow: true}))
	if !strings.Contains(out, `fui-shortcut-hint--always`) {
		t.Errorf("AlwaysShow should add fui-shortcut-hint--always: %s", out)
	}
	if !strings.Contains(shortcutHintCSS(style.Theme{}), `:not(.fui-shortcut-hint--always)`) {
		t.Error("coarse-pointer hide rule must exempt .fui-shortcut-hint--always")
	}
}
