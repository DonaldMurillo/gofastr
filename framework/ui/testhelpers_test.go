package ui

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
)

var tokClassAttrRe = regexp.MustCompile(`class="([^"]*)"`)

func classTokenPresent(h, tok string) bool {
	for _, m := range tokClassAttrRe.FindAllStringSubmatch(h, -1) {
		if slices.Contains(strings.Fields(m[1]), tok) {
			return true
		}
	}
	return false
}

func classTokenIndex(h, tok string) int {
	for _, m := range tokClassAttrRe.FindAllStringSubmatchIndex(h, -1) {
		if slices.Contains(strings.Fields(h[m[2]:m[3]]), tok) {
			return m[0]
		}
	}
	return -1
}

func classTokenCount(h, tok string) int {
	n := 0
	for _, m := range tokClassAttrRe.FindAllStringSubmatch(h, -1) {
		for _, t := range strings.Fields(m[1]) {
			if t == tok {
				n++
			}
		}
	}
	return n
}

func classTokenPrefixPresent(h, prefix string) bool {
	for _, m := range tokClassAttrRe.FindAllStringSubmatch(h, -1) {
		for _, tok := range strings.Fields(m[1]) {
			if strings.HasPrefix(tok, prefix) {
				return true
			}
		}
	}
	return false
}

func sheetCSS(s *registry.Style) string { return s.Entry().CSSFor(style.DefaultTheme()) }
func flatCSS(s string) string {
	for {
		i := strings.Index(s, "/*")
		if i < 0 {
			break
		}
		j := strings.Index(s[i+2:], "*/")
		if j < 0 {
			break
		}
		s = s[:i] + " " + s[i+2+j+2:]
	}
	return strings.Join(strings.Fields(s), " ")
}

func mustContain(t *testing.T, h render.HTML, subs ...string) {
	t.Helper()
	mustContainS(t, string(h), subs...)
}

func mustNotContain(t *testing.T, h render.HTML, subs ...string) {
	t.Helper()
	mustNotContainS(t, string(h), subs...)
}

func mustContainS(t *testing.T, s string, subs ...string) {
	t.Helper()
	for _, sub := range subs {
		if !strings.Contains(s, sub) {
			t.Errorf("missing %q in:\n%s", sub, s)
		}
	}
}

func mustNotContainS(t *testing.T, s string, subs ...string) {
	t.Helper()
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			t.Errorf("unexpected %q in:\n%s", sub, s)
		}
	}
}

func mustClass(t *testing.T, h string, toks ...string) {
	t.Helper()
	for _, tok := range toks {
		if !classTokenPresent(h, tok) {
			t.Errorf("missing class %q in:\n%s", tok, h)
		}
	}
}

func mustNotClass(t *testing.T, h string, toks ...string) {
	t.Helper()
	for _, tok := range toks {
		if classTokenPresent(h, tok) {
			t.Errorf("unexpected class %q in:\n%s", tok, h)
		}
	}
}

func mustNotAttrBreakout(t *testing.T, h, inj string) {
	t.Helper()
	if strings.Contains(h, `" `+inj) || strings.Contains(h, `"`+inj+` `) {
		t.Errorf("SECURITY: attribute breakout detected for %q in:\n%s", inj, h)
	}
}

func mustPanic(t *testing.T, fn func()) {
	t.Helper()
	mustPanicSub(t, "", fn)
}

func mustPanicSub(t *testing.T, sub string, fn func()) {
	t.Helper()
	defer func() {
		r := recover()
		if r == nil {
			t.Fatalf("expected panic (%q), got none", sub)
		}
		if sub != "" && !strings.Contains(fmt.Sprint(r), sub) {
			t.Fatalf("panic %v does not contain %q", r, sub)
		}
	}()
	fn()
}

func mustNoErr(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func mustTrue(t *testing.T, cond bool, format string, args ...any) {
	t.Helper()
	if !cond {
		t.Errorf(format, args...)
	}
}

func failIf(t *testing.T, cond bool, format string, args ...any) {
	t.Helper()
	if cond {
		t.Errorf(format, args...)
	}
}

func fatalIf(t *testing.T, cond bool, format string, args ...any) {
	t.Helper()
	if cond {
		t.Fatalf(format, args...)
	}
}

func mustCount(t *testing.T, s, sub string, want int) {
	t.Helper()
	if got := strings.Count(s, sub); got != want {
		t.Errorf("count(%q) = %d, want %d in:\n%s", sub, got, want, s)
	}
}

func mustEq[T comparable](t *testing.T, got, want T) {
	t.Helper()
	if got != want {
		t.Errorf("got %v, want %v", got, want)
	}
}
