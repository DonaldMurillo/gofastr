package ui_test

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/render"
)

var tokClassAttrRe = regexp.MustCompile(`class="([^"]*)"`)

func classTokenPresent(h, tok string) bool {
	return classTokenIndex(h, tok) >= 0
}

func classTokenIndex(h, tok string) int {
	for _, m := range tokClassAttrRe.FindAllStringSubmatchIndex(h, -1) {
		if slices.Contains(strings.Fields(h[m[2]:m[3]]), tok) {
			return m[0]
		}
	}
	return -1
}

func mustContainS(t *testing.T, s string, subs ...string) {
	t.Helper()
	for _, sub := range subs {
		if !strings.Contains(s, sub) {
			t.Errorf("expected output to contain %q\ngot: %s", sub, truncate(s, 400))
		}
	}
}

func mustNotContainS(t *testing.T, s string, subs ...string) {
	t.Helper()
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			t.Errorf("unexpected substring %q\nHTML: %s", sub, truncate(s, 400))
		}
	}
}

func mustContain(t *testing.T, h render.HTML, subs ...string) {
	t.Helper()
	mustContainS(t, string(h), subs...)
}

func mustNotContain(t *testing.T, h render.HTML, subs ...string) {
	t.Helper()
	mustNotContainS(t, string(h), subs...)
}

func mustClass(t *testing.T, h string, toks ...string) {
	t.Helper()
	for _, tok := range toks {
		if !classTokenPresent(h, tok) {
			t.Errorf("expected class %q\ngot: %s", tok, truncate(h, 400))
		}
	}
}

func mustNotClass(t *testing.T, h string, toks ...string) {
	t.Helper()
	for _, tok := range toks {
		if classTokenPresent(h, tok) {
			t.Errorf("unexpected class %q\ngot: %s", tok, truncate(h, 400))
		}
	}
}

func mustPanic(t *testing.T, msg string, fn func()) {
	t.Helper()
	defer func() {
		if r := recover(); r == nil {
			t.Errorf("SECURITY: expected panic: %s", msg)
		}
	}()
	fn()
}

func mustPanicSub(t *testing.T, sub string, fn func()) {
	t.Helper()
	defer func() {
		r := recover()
		if r == nil {
			t.Fatalf("expected panic containing %q, got none", sub)
		}
		if sub != "" && !strings.Contains(fmt.Sprint(r), sub) {
			t.Fatalf("panic %v does not contain %q", r, sub)
		}
	}()
	fn()
}

func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "…"
}

func extractAttr(htmlStr, attrName string) string {
	target := attrName + `="`
	idx := strings.Index(htmlStr, target)
	if idx < 0 {
		return ""
	}
	rest := htmlStr[idx+len(target):]
	end := strings.IndexByte(rest, '"')
	if end < 0 {
		return rest
	}
	return rest[:end]
}

func mustNoErr(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func mustTrue(t *testing.T, ok bool, format string, args ...any) {
	t.Helper()
	if !ok {
		t.Errorf("assertion failed: "+format, args...)
	}
}

func failIf(t *testing.T, bad bool, format string, args ...any) {
	t.Helper()
	if bad {
		t.Errorf("check failed: "+format, args...)
	}
}

func fatalIf(t *testing.T, bad bool, format string, args ...any) {
	t.Helper()
	if bad {
		t.Fatalf("fatal check failed: "+format, args...)
	}
}

func mustCount(t *testing.T, s, sub string, want int) {
	t.Helper()
	if n := strings.Count(s, sub); n != want {
		t.Errorf("count(%q) = %d, want %d\ngot: %s", sub, n, want, truncate(s, 400))
	}
}

func mustEq[T comparable](t *testing.T, got, want T) {
	t.Helper()
	if got != want {
		t.Errorf("mismatch: got %#v, want %#v", got, want)
	}
}
