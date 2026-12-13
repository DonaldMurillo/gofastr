package render

import (
	"strings"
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

func TestNodeHelpersAndBufEdgeCases(t *testing.T) {
	if SafeTagName("div") != "div" || SafeTagName("div onclick=1") != "span" || SafeTagName("") != "span" {
		t.Fatalf("SafeTagName unexpected behavior")
	}
	if Render(nil) != "" {
		t.Fatalf("Render(nil) want empty")
	}
	if Render(HTML("<b>hi</b>")) != "<b>hi</b>" {
		t.Fatalf("Render(HTML) fast path failed")
	}
	if Render(IfNode(false, TextNode("no"))) != "" || Render(IfNode(true, TextNode("yes"))) != "yes" {
		t.Fatalf("IfNode failed")
	}
	var nilFn Func
	if Render(Group(nil, nilFn, Func(func(w *Buf) { w.WriteString("ok") }), VoidEl("br", map[string]string{"class": "sep", "bad key": "x"}))) != `ok<br class="sep">` {
		t.Fatalf("Group/Func/VoidEl failed")
	}

	w := AcquireBuf(16)
	w.WriteAttrs(nil)
	w.WriteAttrs(map[string]string{"a": "1"})
	w.WriteAttrs(map[string]string{
		"z": "1", "y": "2", "x": "3", "w": "4", "v": "5",
		"u": "6", "t": "7", "s": "8", "r": "9", "q": "10",
	})
	if !strings.Contains(string(w.HTML()), ` a="1"`) || !strings.Contains(string(w.HTML()), ` q="10"`) {
		t.Fatalf("WriteAttrs missing expected keys: %s", w.HTML())
	}
	ReleaseBuf(w)
	ReleaseBuf(nil)
	big := AcquireBuf(300 << 10)
	ReleaseBuf(big)
}
