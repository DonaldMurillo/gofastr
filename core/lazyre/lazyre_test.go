package lazyre

import (
	"bytes"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

func TestPattern(t *testing.T) {
	const expr = `([a-z]+)-([0-9]+)`
	p, want := &Pattern{Expr: expr}, regexp.MustCompile(expr)
	for _, s := range []string{"", "ABC", "abc-123", "x abc-123, de-45; f-6"} {
		b := []byte(s)
		for name, got := range map[string][2]any{
			"Match":                      {p.Match(b), want.Match(b)},
			"MatchString":                {p.MatchString(s), want.MatchString(s)},
			"FindString":                 {p.FindString(s), want.FindString(s)},
			"FindStringIndex":            {p.FindStringIndex(s), want.FindStringIndex(s)},
			"FindStringSubmatch":         {p.FindStringSubmatch(s), want.FindStringSubmatch(s)},
			"FindStringSubmatchIndex":    {p.FindStringSubmatchIndex(s), want.FindStringSubmatchIndex(s)},
			"FindAllString":              {p.FindAllString(s, 2), want.FindAllString(s, 2)},
			"FindAllStringSubmatch":      {p.FindAllStringSubmatch(s, 2), want.FindAllStringSubmatch(s, 2)},
			"FindAllStringSubmatchIndex": {p.FindAllStringSubmatchIndex(s, 2), want.FindAllStringSubmatchIndex(s, 2)},
			"FindSubmatch":               {p.FindSubmatch(b), want.FindSubmatch(b)},
			"ReplaceAllString":           {p.ReplaceAllString(s, "$2"), want.ReplaceAllString(s, "$2")},
			"ReplaceAllLiteralString":    {p.ReplaceAllLiteralString(s, "$2"), want.ReplaceAllLiteralString(s, "$2")},
			"ReplaceAllStringFunc":       {p.ReplaceAllStringFunc(s, strings.ToUpper), want.ReplaceAllStringFunc(s, strings.ToUpper)},
			"ReplaceAllFunc":             {p.ReplaceAllFunc(b, bytes.ToUpper), want.ReplaceAllFunc(b, bytes.ToUpper)},
			"Split":                      {p.Split(s, 2), want.Split(s, 2)},
		} {
			if !reflect.DeepEqual(got[0], got[1]) {
				t.Errorf("%s on %q = %v, regexp gives %v", name, s, got[0], got[1])
			}
		}
	}
	if p.Get() != p.Get() {
		t.Error("Get compiled the expression twice")
	}
}

func TestInvalidExprPanicsOnFirstUse(t *testing.T) {
	p := &Pattern{Expr: `(`}
	defer func() {
		if recover() == nil {
			t.Error("an invalid Expr did not panic on first use")
		}
	}()
	p.MatchString("x")
}

func TestCompileCache(t *testing.T) {
	const expr = `^[a-z]+-[0-9]+$`
	re1, err := Compile(expr)
	if err != nil {
		t.Fatal(err)
	}
	re2, err := Compile(expr)
	if err != nil {
		t.Fatal(err)
	}
	if re1 != re2 {
		t.Fatal("Compile returned a different *regexp.Regexp for the same expression")
	}
	if !re1.MatchString("abc-123") || re1.MatchString("ABC") {
		t.Fatal("cached regexp produced wrong match result")
	}
	if re, err := Compile(`(`); err == nil || re != nil {
		t.Fatalf("invalid expr returned (%v, %v), want error", re, err)
	}
}

func TestCompileWithAFullCache(t *testing.T) {
	const kept, extra = `^kept-[0-9]+$`, `^extra-[0-9]+$`
	first, err := Compile(kept)
	if err != nil {
		t.Fatal(err)
	}
	size := compileCacheSize.Swap(compileCacheMax)
	t.Cleanup(func() { compileCacheSize.Store(size) })
	re, err := Compile(extra)
	if err != nil || !re.MatchString("extra-1") || re.MatchString("kept-1") {
		t.Fatalf("a full cache gave (%v, %v) for a new expression", re, err)
	}
	if _, ok := compileCache.Load(extra); ok || compileCacheSize.Load() != compileCacheMax {
		t.Errorf("a full cache grew: new expression kept %v, size %d of %d", ok, compileCacheSize.Load(), compileCacheMax)
	}
	if again, err := Compile(kept); err != nil || again != first {
		t.Errorf("a full cache stopped reusing what it holds: (%v, %v)", again, err)
	}
}
