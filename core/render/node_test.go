package render

import (
	"testing"
)

func TestNodeRenderMatchesTagAndEscapes(t *testing.T) {
	node := El("div", map[string]string{
		"id":      "card-1",
		"class":   "box",
		"onclick": "alert(1)",
		"bad key": "x",
	},
		TextNode(`<script>&'"</script>`),
		IntNode(42),
		VoidEl("br", map[string]string{"data-ok": "1", "ONLOAD": "evil()"}),
		HTML("<em>trusted</em>"),
		Group(IfNode(false, TextNode("no")), IfNode(true, TextNode("yes"))),
		WhenNode(true, func() Node { return TextNode("!") }),
		Func(func(w *Buf) { w.WriteString("<b>fast</b>") }),
	)
	got := Render(node)
	want := HTML(`<div class="box" id="card-1">&lt;script&gt;&amp;&#39;&quot;&lt;/script&gt;42<br data-ok="1"><em>trusted</em>yes!<b>fast</b></div>`)
	if got != want {
		t.Fatalf("Render(node) = %q, want %q", got, want)
	}
}

func TestNodeUnsafeTagDegradesToSpan(t *testing.T) {
	if got := Render(El("bad tag", nil, TextNode("hi"))); got != "<span>hi</span>" {
		t.Fatalf("El unsafe tag = %q, want <span>hi</span>", got)
	}
	if got := Render(VoidEl("", nil)); got != "<span>" {
		t.Fatalf("VoidEl empty tag = %q, want <span>", got)
	}
}

func TestBufTruncateRollsBackPartialWrites(t *testing.T) {
	w := AcquireBuf(64)
	defer ReleaseBuf(w)
	w.WriteString("<main>")
	mark := w.Len()
	w.WriteString("<div>partial")
	w.Truncate(mark)
	w.WriteString("<p>fallback</p></main>")
	if got := w.HTML(); got != "<main><p>fallback</p></main>" {
		t.Fatalf("after Truncate = %q", got)
	}
}

func TestWhenNodeIsLazy(t *testing.T) {
	called := false
	got := WhenNode(false, func() Node {
		called = true
		return TextNode("x")
	})
	if called || got != nil {
		t.Fatalf("WhenNode(false) called=%v got=%v", called, got)
	}
}
