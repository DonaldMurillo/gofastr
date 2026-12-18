package store

import (
	"context"
	"strings"
	"testing"
)

// A computed slice that reads a fed slice, directly or through another
// computed, carries a value other people wrote: BindHTML panics on it
// whether the claim comes first or second, while a computed that reads
// no fed slice still binds as HTML on that page.
func TestComputedOverClaimedSliceRefusesBindHTML(t *testing.T) {
	ns := New("cfeed")
	note := ns.String("note", "<b>x</b>")
	_ = ns.String("plain", "")
	mid := Computed[string](ns, "mid", "r", "cfeed.note")
	top := Computed[string](ns, "top", "r", "cfeed.plain", "cfeed.mid")
	free := Computed[string](ns, "free", "r", "cfeed.plain")

	ctx := WithValues(context.Background())
	if !claim(ctx, note.Name(), "doc/1") {
		t.Fatal("the first claim was refused")
	}
	mustPanicNaming(t, note.Name(), "BindHTML of a computed over the fed slice", func() { _ = mid.BindHTML(ctx, "div", nil) })
	mustPanicNaming(t, note.Name(), "BindHTML of a computed two steps from the fed slice", func() { _ = top.BindHTML(ctx, "div", nil) })
	if got := string(free.BindHTML(ctx, "div", nil)); !strings.Contains(got, `data-cui-signal-mode="html"`) {
		t.Errorf("a computed over no fed slice = %s, want an html binding", got)
	}

	other := WithValues(context.Background())
	_ = top.BindHTML(other, "div", nil)
	mustPanicNaming(t, top.Name(), "a claim after BindHTML rendered a computed over the slice", func() { claim(other, note.Name(), "doc/1") })
}

// The dependency walk stops at a cycle a hand-built registry holds,
// which Computed itself refuses to declare.
func TestFedWalkStopsOnCycles(t *testing.T) {
	regMu.Lock()
	declRegistry["fcyc.a"] = &decl{name: "fcyc.a", computed: true, deps: []string{"fcyc.b"}}
	declRegistry["fcyc.b"] = &decl{name: "fcyc.b", computed: true, deps: []string{"fcyc.a", "fcyc.fed"}}
	regMu.Unlock()
	t.Cleanup(func() {
		regMu.Lock()
		delete(declRegistry, "fcyc.a")
		delete(declRegistry, "fcyc.b")
		regMu.Unlock()
	})
	sl := &Slice[string]{name: "fcyc.c", comp: &computedCfg{reducer: "r", deps: []string{"fcyc.a"}}}
	ctx := WithValues(context.Background())
	claim(ctx, "fcyc.fed", "doc/1")
	mustPanicNaming(t, "fcyc.fed", "BindHTML of a computed whose dependencies cycle", func() { _ = sl.BindHTML(ctx, "div", nil) })
}
