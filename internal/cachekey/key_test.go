package cachekey

import (
	"strings"
	"testing"
)

type pointerCache struct{ n int }

func TestScopeGroupsOnePointerAndKeepsEverythingElseApart(t *testing.T) {
	a, b := &pointerCache{}, &pointerCache{}
	if Scope(a) != Scope(a) || Scope(a) == Scope(b) || !strings.HasPrefix(Scope(a), "*cachekey.pointerCache:") {
		t.Errorf("pointer scopes: %q, %q and %q", Scope(a), Scope(a), Scope(b))
	}
	var unset *pointerCache
	for name, c := range map[string]any{"a value": pointerCache{}, "a nil pointer": unset, "nothing": nil} {
		first, second := Scope(c), Scope(c)
		if first == second || !strings.HasPrefix(first, "alone:") || !strings.HasSuffix(first, ":") {
			t.Errorf("%s: scopes %q then %q, want a fresh alone scope each call", name, first, second)
		}
	}
}
