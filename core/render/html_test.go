package render

import (
	"context"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strings"
	"testing"

	"golang.org/x/net/html"
)

func TestEscape(t *testing.T) {
	for _, tt := range []struct{ in, want string }{
		{`<script>alert(1)</script>`, "&lt;script&gt;alert(1)&lt;/script&gt;"},
		{`Tom & Jerry`, "Tom &amp; Jerry"}, {`"quoted"`, "&quot;quoted&quot;"},
		{`it's`, "it&#39;s"}, {`a < b > c`, "a &lt; b &gt; c"}, {`plain`, "plain"},
	} {
		if got := Escape(tt.in); got != tt.want {
			t.Errorf("Escape(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestTextAutoEscapes(t *testing.T) {
	if got, want := Text("<script>alert('xss')</script>").String(), "&lt;script&gt;alert(&#39;xss&#39;)&lt;/script&gt;"; got != want || strings.Contains(got, "<script>") {
		t.Errorf("Text(XSS) = %q, want %q", got, want)
	}
}

func TestRawPassesThrough(t *testing.T) {
	if in := "<em>bold</em>"; Raw(in).String() != in {
		t.Errorf("Raw altered %q", in)
	}
}

func TestTagBasic(t *testing.T) {
	if got := Tag("div", nil, Text("hello")).String(); got != "<div>hello</div>" {
		t.Errorf("Tag(div) = %q", got)
	}
}

func TestTagWithAttrs(t *testing.T) {
	got := Tag("a", map[string]string{"href": "/", "class": "link"}, Text("home")).String()
	if !strings.Contains(got, `href="/"`) || !strings.Contains(got, `class="link"`) || !strings.HasPrefix(got, "<a ") || !strings.HasSuffix(got, "</a>") {
		t.Errorf("Tag(a) = %s", got)
	}
}

func TestTagNoChildren(t *testing.T) {
	if got := Tag("span", nil).String(); got != "<span></span>" {
		t.Errorf("got %q", got)
	}
}

func TestNestedTags(t *testing.T) {
	if got := Tag("p", nil, Text("hello "), Tag("em", nil, Text("world"))).String(); got != "<p>hello <em>world</em></p>" {
		t.Errorf("got %q", got)
	}
}

func TestVoidTag(t *testing.T) {
	got := VoidTag("img", map[string]string{"src": "pic.jpg", "alt": "photo"}).String()
	if !strings.HasPrefix(got, "<img ") || strings.Contains(got, "</img>") || !strings.Contains(got, `src="pic.jpg"`) || !strings.Contains(got, `alt="photo"`) {
		t.Errorf("VoidTag(img) = %s", got)
	}
}

func TestVoidTagBr(t *testing.T) {
	if got := VoidTag("br", nil).String(); got != "<br>" {
		t.Errorf("got %q", got)
	}
}

func TestJoin(t *testing.T) {
	if got := Join(Text("a"), Text("b"), Text("c")).String(); got != "abc" {
		t.Errorf("got %q", got)
	}
}

func TestAttr(t *testing.T) {
	if got := Attr("href", "/search?q=a&b"); got != `href="/search?q=a&amp;b"` {
		t.Errorf("got %q", got)
	}
}

func TestIf(t *testing.T) {
	if If(true, Text("yes")).String() != "yes" || If(false, Text("yes")).String() != "" {
		t.Error("If mismatch")
	}
}

func TestWhenLazy(t *testing.T) {
	calls := 0
	fn := func() HTML { calls++; return Text("yes") }
	When(false, fn)
	if calls != 0 {
		t.Errorf("When(false) called fn %d times", calls)
	}
	When(true, fn)
	if calls != 1 {
		t.Errorf("When(true) calls = %d", calls)
	}
}

func TestClasses(t *testing.T) {
	for _, tt := range []struct {
		in   []string
		want string
	}{
		{[]string{"a", "b", "c"}, "a b c"}, {[]string{"a", "", "c"}, "a c"},
		{[]string{"", "", ""}, ""}, {[]string{"only"}, "only"}, {nil, ""},
	} {
		if got := Classes(tt.in...); got != tt.want {
			t.Errorf("Classes(%v) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestClassIf(t *testing.T) {
	if ClassIf(true, "active") != "active" || ClassIf(false, "active") != "" {
		t.Error("ClassIf mismatch")
	}
}

func TestClassesWithClassIf(t *testing.T) {
	if got := Classes("base", ClassIf(true, "active"), ClassIf(false, "error")); got != "base active" {
		t.Errorf("got %q", got)
	}
}

type GreetingData struct{ Name string }

func GreetingComponent(d GreetingData) HTML {
	return Tag("span", map[string]string{"class": "greeting"}, Text("Hello, "+d.Name+"!"))
}

func TestComponentRenders(t *testing.T) {
	RegisterComponent("greeting", GreetingComponent)
	fn, ok := GetComponent("greeting")
	if !ok {
		t.Fatal("missing greeting component")
	}
	greeting, ok := fn.(func(GreetingData) HTML)
	if !ok || greeting(GreetingData{Name: "World"}).String() != `<span class="greeting">Hello, World!</span>` {
		t.Fatal("component output mismatch")
	}
}

func TestLayoutWraps(t *testing.T) {
	RegisterLayout("default", func(title string, content HTML) HTML {
		return Join(Tag("head", nil, Tag("title", nil, Text(title))), Tag("body", nil, content))
	})
	got := RenderWithLayout("default", "Home", Tag("h1", nil, Text("Welcome"))).String()
	for _, sub := range []string{"<title>Home</title>", "<h1>Welcome</h1>", "<body>", "</body>"} {
		if !strings.Contains(got, sub) {
			t.Errorf("layout missing %q: %s", sub, got)
		}
	}
}

func TestComposeLayoutPlusComponent(t *testing.T) {
	nav := func() HTML { return Tag("nav", nil, Tag("a", map[string]string{"href": "/"}, Text("Home"))) }
	RegisterLayout("app", func(title string, content HTML) HTML {
		return Join(Tag("head", nil, Tag("title", nil, Text(title))), Tag("body", nil, nav(), content))
	})
	RegisterComponent("hi", func(d GreetingData) HTML { return Tag("h1", nil, Text("Hi, "+d.Name)) })
	fn, _ := GetComponent("hi")
	got := RenderWithLayout("app", "Greet", fn.(func(GreetingData) HTML)(GreetingData{Name: "Alice"})).String()
	for _, sub := range []string{"<nav>", "<h1>Hi, Alice</h1>", "<title>Greet</title>"} {
		if !strings.Contains(got, sub) {
			t.Errorf("compose missing %q: %s", sub, got)
		}
	}
}

func TestRespondHTML(t *testing.T) {
	rec := httptest.NewRecorder()
	RespondHTML(rec, Tag("h1", nil, Text("ok")))
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "text/html; charset=utf-8" || rec.Body.String() != "<h1>ok</h1>" {
		t.Fatalf("code=%d ct=%q body=%q", rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
	}
}

func TestHTMLHandler(t *testing.T) {
	rec := httptest.NewRecorder()
	HTMLHandler(func(*http.Request) HTML { return Tag("p", nil, Text("handler")) }).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "<p>handler</p>" {
		t.Fatalf("code=%d body=%q", rec.Code, rec.Body.String())
	}
}

func TestFuncMapTruncate(t *testing.T) {
	if got := FuncMap["Truncate"].(func(string, int) string)("hello world", 5); got != "hello…" {
		t.Errorf("Truncate = %q", got)
	}
}

func TestRegisterFunc(t *testing.T) {
	RegisterFunc("double", func(s string) string { return s + s })
	if FuncMap["double"].(func(string) string)("x") != "xx" {
		t.Error("custom func failed")
	}
}

func TestTemplateTruncateNegativeCap(t *testing.T) {
	if got := FuncMap["Truncate"].(func(string, int) string)("abc", -1); got != "" {
		t.Fatal(got)
	}
}

func TestRegisterFuncReplaces(t *testing.T) {
	const name = "scope-duplicate"
	defer func() { funcMu.Lock(); delete(FuncMap, name); funcMu.Unlock() }()
	RegisterFunc(name, func() string { return "old" })
	RegisterFunc(name, func() string { return "new" })
	funcMu.RLock()
	fn := FuncMap[name].(func() string)
	funcMu.RUnlock()
	if got := fn(); got != "new" {
		t.Fatalf("got %q, want new", got)
	}
}

func TestTemplateTruncateZeroKeepsMarker(t *testing.T) {
	if got := FuncMap["Truncate"].(func(string, int) string)("abc", 0); got != "…" {
		t.Fatal(got)
	}
}

func TestNodeRenderMatchesTagAndEscapes(t *testing.T) {
	node := El("div", map[string]string{"id": "card-1", "class": "box", "onclick": "alert(1)", "bad key": "x"},
		TextNode(`<script>&'"</script>`), IntNode(42),
		VoidEl("br", map[string]string{"data-ok": "1", "ONLOAD": "evil()"}), HTML("<em>trusted</em>"),
		Group(IfNode(false, TextNode("no")), IfNode(true, TextNode("yes"))),
		WhenNode(true, func() Node { return TextNode("!") }), Func(func(w *Buf) { w.WriteString("<b>fast</b>") }),
	)
	if got, want := Render(node), HTML(`<div class="box" id="card-1">&lt;script&gt;&amp;&#39;&quot;&lt;/script&gt;42<br data-ok="1"><em>trusted</em>yes!<b>fast</b></div>`); got != want {
		t.Fatalf("Render(node) = %q, want %q", got, want)
	}
}

func TestNodeUnsafeTagDegradesToSpan(t *testing.T) {
	if Render(El("bad tag", nil, TextNode("hi"))) != "<span>hi</span>" || Render(VoidEl("", nil)) != "<span>" {
		t.Fatal("unsafe tag did not degrade to span")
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
	if got := WhenNode(false, func() Node { called = true; return TextNode("x") }); called || got != nil {
		t.Fatalf("called=%v got=%v", called, got)
	}
}

func TestNodeHelpersAndBufEdgeCases(t *testing.T) {
	if SafeTagName("div") != "div" || SafeTagName("div onclick=1") != "span" || SafeTagName("") != "span" {
		t.Fatal("SafeTagName failed")
	}
	if Render(nil) != "" || Render(HTML("<b>hi</b>")) != "<b>hi</b>" || Render(IfNode(false, TextNode("no"))) != "" || Render(IfNode(true, TextNode("yes"))) != "yes" {
		t.Fatal("Render helper failed")
	}
	var nilFn Func
	if Render(Group(nil, nilFn, Func(func(w *Buf) { w.WriteString("ok") }), VoidEl("br", map[string]string{"class": "sep", "bad key": "x"}))) != `ok<br class="sep">` {
		t.Fatal("Group/Func/VoidEl failed")
	}
	w := AcquireBuf(16)
	w.WriteAttrs(nil)
	w.WriteAttrs(map[string]string{"a": "1"})
	w.WriteAttrs(map[string]string{"z": "1", "y": "2", "x": "3", "w": "4", "v": "5", "u": "6", "t": "7", "s": "8", "r": "9", "q": "10"})
	if !strings.Contains(string(w.HTML()), ` a="1"`) || !strings.Contains(string(w.HTML()), ` q="10"`) {
		t.Fatalf("WriteAttrs: %s", w.HTML())
	}
	ReleaseBuf(w)
	ReleaseBuf(nil)
	ReleaseBuf(AcquireBuf(300 << 10))
}

func TestAttr_RejectsWhitespaceInAttributeName(t *testing.T) {
	if got := Attr(`src onerror`, `alert(1)`); strings.Contains(got, ` onerror=`) || strings.HasPrefix(got, `src onerror=`) {
		t.Fatalf("SECURITY: [render-attrs] %q", got)
	}
}

func TestAttr_RejectsEventHandlerAttributeName(t *testing.T) {
	if got := Attr(`onload`, `alert(1)`); strings.HasPrefix(got, `onload=`) {
		t.Fatalf("SECURITY: [render-attrs] %q", got)
	}
}

func TestTag_DropsWhitespaceBearingAttributeName(t *testing.T) {
	if got := string(Tag("img", map[string]string{"src": "/ok.png", "src onerror": "alert(1)"})); strings.Contains(got, ` onerror=`) || strings.Contains(got, `src onerror=`) {
		t.Fatalf("SECURITY: [render-attrs] %q", got)
	}
}

func TestTag_DropsEventHandlerAttributeName(t *testing.T) {
	if got := string(Tag("div", map[string]string{"onmouseover": "alert(1)"}, Text("safe"))); strings.Contains(got, `onmouseover=`) {
		t.Fatalf("SECURITY: [render-attrs] %q", got)
	}
}

func TestVoidTag_DropsEventHandlerAttributeName(t *testing.T) {
	if got := string(VoidTag("img", map[string]string{"src": "/ok.png", "onerror": "alert(1)"})); strings.Contains(got, `onerror=`) {
		t.Fatalf("SECURITY: [render-attrs] %q", got)
	}
}

func TestAttrKeyDropsBreakoutShapes(t *testing.T) {
	for name, key := range map[string]string{
		"case-variant handler": `ONERROR`, "quote in name": `src"x=1`,
		"slash in name": `src/onerror`, "nul in name": "src\x00onerror", "angle brackets": `a><script`,
	} {
		t.Run(name, func(t *testing.T) {
			if got := Attr(key, "alert(1)"); got != "" {
				t.Errorf("SECURITY: [render-attrs] Attr(%q) = %q", key, got)
			}
			for _, got := range []string{string(Tag("img", map[string]string{"src": "/ok.png", key: "alert(1)"})), string(VoidTag("img", map[string]string{"src": "/ok.png", key: "alert(1)"}))} {
				if strings.Contains(got, "alert(1)") || !strings.Contains(got, `src="/ok.png"`) {
					t.Errorf("SECURITY: [render-attrs] leaked %q: %q", key, got)
				}
			}
		})
	}
}

func TestAttrKeyAllowsLegitimateNames(t *testing.T) {
	for _, key := range []string{"data-config", "aria-label", "xml:lang", "data_x", "colspan2", "HX-Push"} {
		if Attr(key, "v") == "" {
			t.Errorf("Attr(%q) dropped legitimate name", key)
		}
	}
}

func TestEscape_AllFiveSpecialChars(t *testing.T) {
	got := Escape(`& < > " '`)
	for _, ent := range []string{"&amp;", "&lt;", "&gt;", "&quot;", "&#39;"} {
		if !strings.Contains(got, ent) {
			t.Errorf("SECURITY: [xss] missing %s in %q", ent, got)
		}
	}
}

func TestEscape_AmpersandFirst(t *testing.T) {
	if got := Escape("&lt;script&gt;"); got != "&amp;lt;script&amp;gt;" {
		t.Fatalf("got %q", got)
	}
}

func TestTag_EmptyNameHandled(t *testing.T) {
	for _, name := range []string{"", " ", "div onclick=alert(1)"} {
		if got := string(Tag(name, nil, Text("content"))); got != "<span>content</span>" {
			t.Errorf("Tag(%q) = %q", name, got)
		}
	}
}

func TestTag_SpecialCharsInAttributes(t *testing.T) {
	got := string(Tag("div", map[string]string{"class": `"><script>alert(1)</script>`, "data-x": "' onfocus='alert(1)"}, Text("safe")))
	if strings.Contains(got, "<script>") || strings.Count(got, "<") != 2 || strings.Count(got, ">") != 2 {
		t.Errorf("SECURITY: [xss] %q", got)
	}
}

func TestXSS_TextEscapesDoubleQuotes(t *testing.T) {
	if got := string(Text(`" onmouseover="alert(1)`)); strings.Contains(got, `" on`) {
		t.Errorf("SECURITY: [xss] %q", got)
	}
}

func TestXSS_TextEscapesSingleQuotes(t *testing.T) {
	if got := string(Text(`' onfocus='alert(1)`)); !strings.Contains(got, "&#39;") {
		t.Errorf("SECURITY: [xss] %q", got)
	}
}

func TestXSS_TextEscapesAmpersand(t *testing.T) {
	if got := string(Text(`&<script>`)); !strings.HasPrefix(got, "&amp;") {
		t.Errorf("SECURITY: [xss] %q", got)
	}
}

func TestXSS_AttrEscapesValue(t *testing.T) {
	if got := Attr("class", `" onclick="alert(1)`); strings.Contains(got, `" onclick=`) {
		t.Errorf("SECURITY: [xss] %q", got)
	}
}

func TestXSS_TagSanitizesUserContent(t *testing.T) {
	if got := string(Tag("div", nil, Text(`<img src=x onerror=alert(1)>`))); strings.Contains(got, "<img ") {
		t.Errorf("SECURITY: [xss] %q", got)
	}
}

func TestXSS_TagNameInjection(t *testing.T) {
	if got := string(Tag(`div onclick="alert(1)"`, nil, Text("hello"))); strings.Contains(got, `onclick="alert(1)"`) {
		t.Errorf("SECURITY: [xss] %q", got)
	}
}

func TestXSS_RawBypassesEscaping(t *testing.T) {
	if in := `<script>alert(1)</script>`; string(Raw(in)) != in {
		t.Error("Raw should not escape")
	}
}

func TestXSS_VoidTagNameInjection(t *testing.T) {
	if got := string(VoidTag(`img onerror="alert(1)"`, map[string]string{"src": "x"})); strings.Contains(got, `onerror="alert(1)"`) {
		t.Errorf("SECURITY: [xss] %q", got)
	}
}

func TestWrittenIDsAfterLiteralLessThan(t *testing.T) {
	if got := writtenIDs(`<p>2 < 3 <b id="price">price</b></p>`); !slices.Equal(got, []string{"price"}) {
		t.Fatalf("IDs = %v", got)
	}
}

func TestWrittenIDsUsesFirstAttribute(t *testing.T) {
	if got := writtenIDs(`<p ID="first" id="ignored"></p><p id="" id="alsoIgnored"></p>`); !slices.Equal(got, []string{"first"}) {
		t.Fatalf("IDs = %v", got)
	}
}

func TestWrittenIDsIgnoresUnfinishedTag(t *testing.T) {
	if got := writtenIDs(`<p id="unfinished"`); len(got) != 0 {
		t.Fatalf("IDs = %v", got)
	}
}

func TestRegionSnapshotsIDFamily(t *testing.T) {
	ctx := WithIDScope(t.Context())
	batch := NewRegionBatch(ctx, 1)
	children := []string{"-label"}
	id := UniqueID(batch.Context(0), "card", children...)
	children[0] = "-wrong"
	batch.Settle(0)(HTML(id))
	if got := UniqueID(ctx, "card-label"); got != "card-label-2" {
		t.Fatalf("ID = %q", got)
	}
}

func TestSweepRenderAttrsSortedNoDanglingSpace(t *testing.T) {
	for range 20 {
		if got := Tag("i", map[string]string{"f": "6", "onclick": "x", "e": "5", "d": "4", "c": "3", "b": "2", "a": "1"}).String(); got != `<i a="1" b="2" c="3" d="4" e="5" f="6"></i>` {
			t.Fatalf("Tag = %s", got)
		}
	}
	if Tag("i", map[string]string{"onclick": "x"}).String() != "<i></i>" || VoidTag("br", map[string]string{"x y": "1"}).String() != "<br>" {
		t.Error("dangling space on dropped attr")
	}
}

func TestSweepRenderRegistriesRefuseNil(t *testing.T) {
	var comp Component[string]
	var tf func() string
	for name, f := range map[string]func(){
		"component": func() { RegisterComponent("sweep-nil", nil) }, "typed component": func() { RegisterComponent("sweep-nil", comp) },
		"layout": func() { RegisterLayout("sweep-nil", nil) }, "func": func() { RegisterFunc("sweep-nil", nil) },
		"typed func": func() { RegisterFunc("sweep-nil", tf) }, "unknown layout": func() { RenderWithLayout("sweep-missing", "t", "") },
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s: no panic", name)
				}
			}()
			f()
		}()
	}
}

func TestSweepRenderNamespaceReservesInOuterScope(t *testing.T) {
	page := WithIDScope(context.Background())
	ns := WithIDNamespace(page, "cart")
	if got := UniqueID(ns, "x"); got != "cart--x" {
		t.Fatalf("namespaced id = %q", got)
	}
	ReserveID(ns, "plans")
	if UniqueID(page, "cart--x") != "cart--x-2" || UniqueID(page, "plans") != "plans-2" {
		t.Error("outer scope did not reserve namespaced ids")
	}
}

func TestSweepRenderRegionIDKeepsItsEscaperBytes(t *testing.T) {
	ctx := WithIDScope(context.Background())
	b := NewRegionBatch(ctx, 1)
	h := HTML("#" + strings.ReplaceAll(UniqueID(b.Context(0), "cart.view"), ".", `\.`))
	if got := b.Settle(0)(h); got != `#cart\.view` {
		t.Errorf("settled = %q", got)
	}
}

func TestUniqueIDSuffixesRepeats(t *testing.T) {
	ctx := WithIDScope(context.Background())
	ReserveID(ctx, "plans")
	got := []string{
		UniqueID(ctx, "features"),
		UniqueID(ctx, "features"),
		UniqueID(ctx, "features-3"),
		UniqueID(ctx, "features"),
		UniqueID(ctx, "plans"),
	}
	want := []string{"features", "features-2", "features-3", "features-4", "plans-2"}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("call %d = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestUniqueIDWithoutScopeKeepsID(t *testing.T) {
	ctx := context.Background()
	if a, b := UniqueID(ctx, "x"), UniqueID(ctx, "x"); a != "x" || b != "x" {
		t.Errorf("no scope: %q, %q", a, b)
	}
	var none context.Context // a component config whose Ctx is unset
	if got := UniqueID(none, "x"); got != "x" {
		t.Errorf("nil ctx: %q", got)
	}
}

func TestRegionBatchSettlesInOrder(t *testing.T) {
	ctx := WithIDScope(context.Background())
	UniqueID(ctx, "a") // the screen took "a" before the regions
	render := func(rctx context.Context) HTML {
		x, y := UniqueID(rctx, "a"), UniqueID(rctx, "b")
		ReserveID(rctx, "keep")
		return HTML(`<h2 id="` + x + `"></h2><p aria-labelledby="` + x + `-title" id="` + y + `"></p>`)
	}
	b := NewRegionBatch(ctx, 2)
	// Region 1 renders first, region 0 second: Settle order decides.
	h1 := render(b.Context(1))
	h0 := render(b.Context(0))
	got := []HTML{b.Settle(0)(h0), b.Settle(1)(h1)}
	want := []HTML{
		`<h2 id="a-2"></h2><p aria-labelledby="a-2-title" id="b"></p>`,
		`<h2 id="a-3"></h2><p aria-labelledby="a-3-title" id="b-2"></p>`,
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("region %d = %s, want %s", i, got[i], want[i])
		}
	}
	if got := UniqueID(ctx, "keep"); got != "keep-2" {
		t.Errorf("a region's explicit id is not taken on the page: %q", got)
	}
}

func TestRegionBatchNestsInARegion(t *testing.T) {
	ctx := WithIDScope(context.Background())
	outer := NewRegionBatch(ctx, 1)
	octx := outer.Context(0)
	inner := NewRegionBatch(octx, 2)
	h0, h1 := HTML(UniqueID(inner.Context(0), "a")), HTML(UniqueID(inner.Context(1), "a"))
	h := inner.Settle(0)(h0) + " " + inner.Settle(1)(h1)
	if got := outer.Settle(0)(h); got != "a a-2" {
		t.Errorf("nested = %q, want %q", got, "a a-2")
	}
}

func TestRegionBatchOwnsChildSuffixes(t *testing.T) {
	ctx := WithIDScope(context.Background())
	b := NewRegionBatch(ctx, 2)
	children := []string{"-title"}
	UniqueID(b.Context(0), "card", children...)
	UniqueID(b.Context(0), "card.tab", children...)
	ReserveID(b.Context(0), "panel", children...)
	children[0] = "-label"

	var ids []string
	for _, id := range []string{"card", "card.tab", "panel"} {
		ids = append(ids, UniqueID(b.Context(1), id+"-title"), UniqueID(b.Context(1), id+"-label"))
	}
	b.Settle(0)
	want := HTML("card-title-2 card-label card.tab-title-2 card.tab-label panel-title-2 panel-label")
	if got := b.Settle(1)(HTML(strings.Join(ids, " "))); got != want {
		t.Errorf("settled ids = %q, want %q", got, want)
	}
}

func TestRegionBatchUnsafeIDKeepsBytes(t *testing.T) {
	ctx := WithIDScope(context.Background())
	b := NewRegionBatch(ctx, 1)
	rctx := b.Context(0)
	h := HTML(UniqueID(rctx, "a.b") + " " + UniqueID(rctx, "a.b"))
	if got := b.Settle(0)(h); got != "a.b a.b-2" {
		t.Errorf("unsafe ids = %q", got)
	}
}

func TestRegionBatchWithoutScope(t *testing.T) {
	b := NewRegionBatch(context.Background(), 2)
	if got := UniqueID(b.Context(1), "a"); got != "a" {
		t.Errorf("no scope: %q", got)
	}
	if got := b.Settle(1)("x"); got != "x" {
		t.Errorf("settle: %q", got)
	}
}

func TestUniqueIDTakesTheFamily(t *testing.T) {
	ctx := WithIDScope(context.Background())
	got := []string{
		UniqueID(ctx, "features", "-title"),
		UniqueID(ctx, "features-title", "-title"),
		UniqueID(ctx, "features"),
	}
	want := []string{"features", "features-title-2", "features-2"}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("call %d = %q, want %q", i, got[i], want[i])
		}
	}
	ReserveID(ctx, "plans", "-title")
	if got := UniqueID(ctx, "plans-title"); got != "plans-title-2" {
		t.Errorf("an explicit id's family is taken: %q", got)
	}
}

func TestRegionExplicitIDWins(t *testing.T) {
	ctx := WithIDScope(context.Background())
	b := NewRegionBatch(ctx, 2)
	// Region 0 derives "features" before region 1 (and region 0 itself)
	// names it explicitly.
	h0 := HTML(UniqueID(b.Context(0), "features", "-title"))
	ReserveID(b.Context(0), "plans")
	ReserveID(b.Context(1), "features")
	h1 := HTML(UniqueID(b.Context(1), "plans"))
	got := []HTML{b.Settle(0)(h0), b.Settle(1)(h1)}
	if got[0] != "features-2" || got[1] != "plans-2" {
		t.Errorf("derived ids = %v, want [features-2 plans-2]", got)
	}
}

func TestUnsafeIDsSettleAcrossRegions(t *testing.T) {
	ctx := WithIDScope(context.Background())
	b := NewRegionBatch(ctx, 3)
	// Region 1 renders first; both derive a tab strip named "cart.view".
	h1 := HTML(UniqueID(b.Context(1), "cart.view", "-tab-0") + "-tab-0")
	h0 := HTML(UniqueID(b.Context(0), "cart.view", "-tab-0") + "-tab-0")
	// Region 2 names "x.y" explicitly after region 0 derived it.
	h2 := HTML(UniqueID(b.Context(0), "x.y"))
	ReserveID(b.Context(2), "x.y")
	got := []HTML{b.Settle(0)(h0 + " " + h2), b.Settle(1)(h1)}
	want := []HTML{"cart.view-tab-0 x.y-2", "cart.view-2-tab-0"}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("region %d = %q, want %q", i, got[i], want[i])
		}
	}
	// A region nested in a region settles through the outer one.
	ob := NewRegionBatch(ctx, 1)
	ib := NewRegionBatch(ob.Context(0), 1)
	ih := HTML(UniqueID(ib.Context(0), "cart.view"))
	ih = ib.Settle(0)(ih)
	if got := ob.Settle(0)(ih); got != "cart.view-3" {
		t.Errorf("nested unsafe id = %q, want cart.view-3", got)
	}
	// In a namespace the unsafe id takes the namespace as well.
	nb := NewRegionBatch(WithIDNamespace(ctx, "cart"), 1)
	h := HTML(UniqueID(nb.Context(0), "a.b"))
	if got := nb.Settle(0)(h); got != "cart--a.b" {
		t.Errorf("namespaced unsafe id = %q, want cart--a.b", got)
	}
}

func TestNamespaceBoundaryIsUnambiguous(t *testing.T) {
	page := WithIDScope(context.Background())
	a := UniqueID(WithIDNamespace(page, "a"), "b--c", "-tab-0")
	ab := UniqueID(WithIDNamespace(page, "a--b"), "c", "-tab-0")
	if a == ab {
		t.Errorf("islands a and a--b both derived %q", a)
	}
	for _, ns := range []string{"a-", "-a", "a_b", "A"} {
		got := UniqueID(WithIDNamespace(page, ns), "x")
		if strings.Contains(strings.TrimSuffix(got, "--x"), "--") || strings.HasSuffix(strings.TrimSuffix(got, "--x"), "-") {
			t.Errorf("namespace %q gives %q: the boundary is not the first --", ns, got)
		}
	}
	if got := UniqueID(WithIDNamespace(page, "my-cart"), "features"); got != "my-cart--features" {
		t.Errorf("a plain namespace reads %q, want my-cart--features", got)
	}
}

func TestNamespaceIsTokenSafe(t *testing.T) {
	ns := `x" onmouseover="alert(1)" data-x="`
	page := WithIDScope(context.Background())
	if got := UniqueID(WithIDNamespace(page, ns), "f"); !tokenSafe(got, nil) {
		t.Errorf("namespaced id %q carries unsafe bytes", got)
	}
	b := NewRegionBatch(WithIDNamespace(page, ns), 1)
	h := HTML(`<h2 id="` + UniqueID(b.Context(0), "features") + `">`)
	got := string(b.Settle(0)(h))
	id := strings.TrimSuffix(strings.TrimPrefix(got, `<h2 id="`), `">`)
	if !tokenSafe(id, nil) {
		t.Errorf("settled id %q carries unsafe bytes: %s", id, got)
	}
}

func TestSettleIDsFollowsNestedRegions(t *testing.T) {
	ctx := WithIDScope(context.Background())
	UniqueID(ctx, "a")
	outer := NewRegionBatch(ctx, 1)
	inner := NewRegionBatch(WithIDNamespace(outer.Context(0), "cart"), 1)
	plain := NewRegionBatch(outer.Context(0), 1)
	kept := UniqueID(inner.Context(0), "b") + " " + UniqueID(outer.Context(0), "a") + " " +
		UniqueID(inner.Context(0), "c.d") + " " + UniqueID(plain.Context(0), "a")
	if got := SettleIDs(ctx, kept); got != kept {
		t.Errorf("before any settle: %q", got)
	}
	inner.Settle(0)("")
	plain.Settle(0)("")
	outer.Settle(0)("")
	if want := "cart--b a-2 cart--c.d a-3"; SettleIDs(ctx, kept) != want {
		t.Errorf("settled = %q, want %q", SettleIDs(ctx, kept), want)
	}
}

// An id a component writes without ReserveID still wins over a derived
// one once the region's output is read for its id attributes.
func TestRegionReservesRenderedIDs(t *testing.T) {
	ctx := WithIDScope(context.Background())
	b := NewRegionBatch(ctx, 2)
	h0 := HTML(`<b id="` + UniqueID(b.Context(0), "counter") + `"></b>`)
	h1 := HTML(`<i id="counter"></i><i data-id="plans" id="a&amp;b"></i>`)
	b.ReserveRendered(0, h0)
	b.ReserveRendered(1, h1)
	got := string(b.Settle(0)(h0))
	if got != `<b id="counter-2"></b>` {
		t.Errorf("derived id = %s, want counter-2 beside the written counter", got)
	}
	// The written ids are reserved as the page spells them, unescaped;
	// data-id is no id.
	if UniqueID(ctx, "a&b") != "a&b-2" || UniqueID(ctx, "plans") != "plans" {
		t.Error("ReserveRendered read the wrong attributes")
	}
}

// An explicit id that only starts like a placeholder is reserved like
// any other; a real placeholder is not.
func TestReserveIDTakesTokenLookalike(t *testing.T) {
	ctx := WithIDScope(context.Background())
	ReserveID(ctx, "gofastr-idref-guide")
	if got := UniqueID(ctx, "gofastr-idref-guide"); got != "gofastr-idref-guide-2" {
		t.Errorf("derived id = %q, want the explicit lookalike reserved", got)
	}
	b := NewRegionBatch(ctx, 1)
	tok := UniqueID(b.Context(0), "plans")
	ReserveID(ctx, tok)
	if got := b.Settle(0)(HTML(tok)); got != "plans" {
		t.Errorf("a placeholder was reserved as an id: %q", got)
	}
}

// Only an element's own id attribute is read: a comment, another
// attribute's value and script text are not.
func TestWrittenIDsReadElementsOnly(t *testing.T) {
	h := `<!-- a > b <i id="a"> --><p title=' id="b" ' data-x=" id=&quot;c&quot;"></p>` +
		`<script>x = '<i id="d">'</script><style>/* <i id="e"> */</style>` +
		`<textarea></textareax><b id="i"></b></textarea><iframe><b id="j"></b></iframe>` +
		`<i class=x id="f"></i><input id=g><br ID='h'/>`
	got := strings.Join(writtenIDs(h), " ")
	if got != "f g h" {
		t.Errorf("writtenIDs = %q, want \"f g h\"", got)
	}
}

// An attribute decodes character references by the attribute rules: a
// legacy entity with no semicolon stays literal before a letter, a
// digit or "=". Text rules turned id="a&notit;" into a¬it; and left the
// real id unreserved.
func TestWrittenIDsAttributeEntities(t *testing.T) {
	cases := map[string]string{
		`<i id="a&notit;">`:       "a&notit;",
		`<i id="a&not=1">`:        "a&not=1",
		`<i id="a&amp1">`:         "a&amp1",
		`<i id="a&not;b">`:        "a¬b",
		`<i id="a&not b">`:        "a¬ b",
		`<i id="a&notin;b">`:      "a∉b",
		`<i id="a&#65;&#x42;">`:   "aAB",
		`<i id="a&amp;&lt">`:      "a&<",
		`<i id="a&bogus;">`:       "a&bogus;",
		`<i id="&semi;x">`:        ";x",
		`<i id=a&notit;>`:         "a&notit;",
		`<i id="a&#65x">`:         "aAx",
		`<i id="&AMP">`:           "&",
		`<i id="&ampx;">`:         "&ampx;",
		`<i id="a&#x;">`:          "a&#x;",
		`<i id="a&#;">`:           "a&#;",
		`<i id="a&#0">`:           "a\uFFFD",
		`<i id="a&#4294967361;">`: "a\uFFFD",
		`<i id="a&#xD800;">`:      "a\uFFFD",
		`<i id="a&#128;">`:        "a€",
		`<i id="a&#x1F600;">`:     "a😀",
	}
	for in, want := range cases {
		if got := writtenIDs(in); len(got) != 1 || got[0] != want {
			t.Errorf("writtenIDs(%s) = %q, want %q", in, got, want)
		}
	}
}

// A kind namespace never meets a plain one: island "_l-a" encodes its
// underscore, outlet "a" of kind l does not. A kind outside g-z or an
// empty namespace panics.
func TestIDNamespaceKindIsApart(t *testing.T) {
	ctx := WithIDScope(context.Background())
	outlet := UniqueID(WithIDNamespaceKind(ctx, 'l', "a"), "x")
	island := UniqueID(WithIDNamespace(ctx, "_l-a"), "x")
	if outlet != "_l-a--x" || island == outlet {
		t.Errorf("outlet id %q, island id %q: want _l-a--x and another", outlet, island)
	}
	for name, f := range map[string]func(){
		"kind a":   func() { WithIDNamespaceKind(ctx, 'a', "x") },
		"kind {":   func() { WithIDNamespaceKind(ctx, '{', "x") },
		"empty ns": func() { WithIDNamespaceKind(ctx, 'l', "") },
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s: no panic", name)
				}
			}()
			f()
		}()
	}
}

func TestHasIDScope(t *testing.T) {
	var none context.Context // scopeOf reads a nil context as no scope
	if HasIDScope(context.Background()) || HasIDScope(none) {
		t.Error("a context with no scope reports one")
	}
	if !HasIDScope(WithIDScope(context.Background())) {
		t.Error("WithIDScope's context reports none")
	}
}

// With no scope a batch reserves nothing; after the first Settle,
// ReserveRendered reserves in the parent scope at once.
func TestReserveRenderedEdges(t *testing.T) {
	NewRegionBatch(context.Background(), 1).ReserveRendered(0, `<i id="x">`)
	ctx := WithIDScope(context.Background())
	b := NewRegionBatch(ctx, 1)
	h := HTML(`<b id="` + UniqueID(b.Context(0), "y") + `"></b>`)
	b.Settle(0)(h)
	b.ReserveRendered(0, `<i id="late">`)
	if got := UniqueID(ctx, "late"); got != "late-2" {
		t.Errorf("UniqueID after a late ReserveRendered = %q, want late-2", got)
	}
}

func TestRequestPathContext(t *testing.T) {
	var nilCtx context.Context
	if got := RequestPath(nilCtx); got != "" {
		t.Errorf("RequestPath(nil) = %q, want empty", got)
	}
	if got := RequestPath(context.Background()); got != "" {
		t.Errorf("RequestPath(empty) = %q, want empty", got)
	}
	ctx := WithRequestPath(nilCtx, "/components/slider")
	if got := RequestPath(ctx); got != "/components/slider" {
		t.Errorf("RequestPath = %q, want /components/slider", got)
	}
}

func TestRequestOriginContext(t *testing.T) {
	var nilCtx context.Context
	if got := RequestOrigin(nilCtx); got != "" {
		t.Errorf("RequestOrigin(nil) = %q, want empty", got)
	}
	if got := RequestOrigin(context.Background()); got != "" {
		t.Errorf("RequestOrigin(empty) = %q, want empty", got)
	}
	ctx := WithRequestOrigin(nilCtx, "https://example.com")
	if got := RequestOrigin(ctx); got != "https://example.com" {
		t.Errorf("RequestOrigin = %q, want https://example.com", got)
	}
}

func TestRequestURIJoinsPathAndQuery(t *testing.T) {
	var nilCtx context.Context
	if got := RequestURI(nilCtx); got != "" {
		t.Errorf("RequestURI(nil) = %q, want empty", got)
	}
	ctx := WithRequestPath(nilCtx, "/orders")
	if got := RequestURI(ctx); got != "/orders" {
		t.Errorf("RequestURI with no query = %q, want /orders", got)
	}
	ctx = WithRequestQuery(ctx, "status=open")
	if got := RequestQuery(ctx); got != "status=open" {
		t.Errorf("RequestQuery = %q, want status=open", got)
	}
	if got := RequestURI(ctx); got != "/orders?status=open" {
		t.Errorf("RequestURI = %q, want /orders?status=open", got)
	}
	if got := RequestURI(WithRequestQuery(context.Background(), "page=2")); got != "" {
		t.Errorf("RequestURI with a query and no path = %q, want empty", got)
	}
}

// RequestURI spells the path as the browser sent it, so an escaped ?
// or / in a path stays apart from the query and the separator.
func TestRequestURIKeepsEscapedPath(t *testing.T) {
	for _, tc := range []struct{ decoded, escaped, query, want string }{
		{"/orders?status=open", "/orders%3Fstatus=open", "", "/orders%3Fstatus=open"},
		{"/docs/a/b", "/docs/a%2Fb", "", "/docs/a%2Fb"},
		{"/café", "/caf%C3%A9", "x=1", "/caf%C3%A9?x=1"},
		// A path set after the escaped one wins: the escaped one is
		// another path's.
		{"/other", "/orders%3Fstatus=open", "", "/other"},
		{"/orders", "", "page=2", "/orders?page=2"},
	} {
		ctx := WithRequestEscapedPath(context.Background(), tc.escaped)
		ctx = WithRequestQuery(WithRequestPath(ctx, tc.decoded), tc.query)
		if got := RequestURI(ctx); got != tc.want {
			t.Errorf("RequestURI(%q, %q) = %q, want %q", tc.decoded, tc.escaped, got, tc.want)
		}
		if got := RequestPath(ctx); got != tc.decoded {
			t.Errorf("RequestPath = %q, want the decoded %q", got, tc.decoded)
		}
	}
	var nilCtx context.Context
	if got := RequestURI(WithRequestEscapedPath(nilCtx, "/a%2Fb")); got != "" {
		t.Errorf("RequestURI with only an escaped path = %q, want empty", got)
	}
}

func TestNamespacedRegionIsIsolatedFromOuterExplicitID(t *testing.T) {
	ctx := WithIDScope(context.Background())
	ReserveID(ctx, "_l-shell-aside--features")
	ns := WithIDNamespaceKind(ctx, 'l', "shell-aside")
	b := NewRegionBatch(ns, 1)
	h := HTML(`<section id="` + UniqueID(b.Context(0), "features") + `"></section>`)
	b.ReserveRendered(0, h)
	if got := string(b.Settle(0)(h)); got != `<section id="_l-shell-aside--features"></section>` {
		t.Errorf("namespaced region = %s, want _l-shell-aside--features (namespace-per-island)", got)
	}

	// Explicit ID inside the namespace itself still wins.
	ns2 := WithIDNamespaceKind(ctx, 'k', "l:shell")
	b2 := NewRegionBatch(ns2, 1)
	h2 := HTML(`<header id="` + UniqueID(b2.Context(0), "shared") + `"></header><span id="_k-l_3ashell--shared"></span>`)
	b2.ReserveRendered(0, h2)
	want2 := `<header id="_k-l_3ashell--shared-2"></header><span id="_k-l_3ashell--shared"></span>`
	if got := string(b2.Settle(0)(h2)); got != want2 {
		t.Errorf("namespaced explicit collision:\ngot:  %s\nwant: %s", got, want2)
	}
}

func TestRegionBatchSettlesNestedDerivedIDs(t *testing.T) {
	ctx := WithIDScope(context.Background())
	ns := WithIDNamespaceKind(ctx, 'k', "l:site")
	b := NewRegionBatch(ns, 1)
	rctx := b.Context(0)
	id := UniqueID(rctx, "nav")
	child := UniqueID(rctx, id+"-help")
	grand := UniqueID(rctx, child+"-btn")
	unsafe := UniqueID(rctx, id+"&tip")
	ReserveID(rctx, "_k-l_3asite--nav&tip")
	raw := HTML(`<a id="` + id + `"></a><b id="` + child + `"></b><c id="` + grand + `"></c><d id="` + Escape(unsafe) + `"></d>`)
	settled := string(b.Settle(0)(raw))
	if strings.Contains(settled, tokenPrefix) {
		t.Fatalf("nested derived IDs leaked placeholder: %s", settled)
	}
	if !strings.Contains(settled, `<a id="_k-l_3asite--nav"></a>`) ||
		!strings.Contains(settled, `<b id="_k-l_3asite--_k-l_3asite--nav-help"></b>`) ||
		!strings.Contains(settled, `<c id="_k-l_3asite--_k-l_3asite--_k-l_3asite--nav-help-btn"></c>`) ||
		!strings.Contains(settled, `<d id="_k-l_3asite--_k-l_3asite--nav&amp;tip"></d>`) {
		t.Errorf("unexpected settled nested IDs: %s", settled)
	}
	if seed := SettleIDs(ctx, child); strings.Contains(seed, tokenPrefix) || seed != "_k-l_3asite--_k-l_3asite--nav-help" {
		t.Errorf("SettleIDs(child) = %q, want _k-l_3asite--_k-l_3asite--nav-help", seed)
	}
}

func TestWithIDScopeFromPreservesValuesAndCancellation(t *testing.T) {
	type key struct{}
	page := WithIDScope(context.Background())
	cancelCtx, cancel := context.WithCancel(WithIDNamespaceKind(page, 'k', "l:site"))
	valCtx := context.WithValue(cancelCtx, key{}, "keep")
	rebound := WithIDScopeFrom(valCtx, page)
	if rebound.Value(key{}) != "keep" {
		t.Fatalf("WithIDScopeFrom dropped value: %v", rebound.Value(key{}))
	}
	if got := UniqueID(rebound, "panel"); got != "panel" {
		t.Errorf("UniqueID(rebound, panel) = %q, want panel", got)
	}
	unscoped := WithIDScopeFrom(valCtx, context.Background())
	if HasIDScope(unscoped) {
		t.Errorf("WithIDScopeFrom(valCtx, Background) kept an ID scope")
	}
	cancel()
	if rebound.Err() != context.Canceled {
		t.Errorf("WithIDScopeFrom dropped cancellation: %v", rebound.Err())
	}
}

func writtenIDsReference(s string) []string {
	var out []string
	z := html.NewTokenizer(strings.NewReader(s))
	for {
		switch z.Next() {
		case html.ErrorToken:
			return out
		case html.StartTagToken, html.SelfClosingTagToken:
			if id := referenceTagID(z); id != "" && !containsToken(id) {
				out = append(out, id)
			}
		}
	}
}

func referenceTagID(z *html.Tokenizer) string {
	_, more := z.TagName()
	for more {
		var k, v []byte
		k, v, more = z.TagAttr()
		if string(k) == "id" {
			return string(v)
		}
	}
	return ""
}

func TestWrittenIDsMatchesHTMLTokenizer(t *testing.T) {
	cases := []string{
		`<div id="a"></div>`,
		`<DIV ID='b' id="c"></DIV>`,
		`<span id=unquoted></span><br id=self/>`,
		`<!-- <div id="commented"> --> <p id="after-comment"></p>`,
		`<script>var s = '<div id="in-script">';</script><div id="after-script"></div>`,
		`<style>#x { content: "<b id='in-style'>"; }</style><i id="after-style"></i>`,
		`<textarea><b id="in-ta"></b></textarea><b id="after-ta"></b>`,
		`<title><b id="in-title"></b></title><b id="after-title"></b>`,
		`<xmp><b id="in-xmp"></b></xmp><b id="after-xmp"></b>`,
		`<a id="a&amp;b"></a><a id="a&copy=1"></a><a id="&#x41;&#66;"></a>`,
		`<A id=&">`,
		`<a id='&amp;"'></a>`,
		`<div id="a` + "\r\n" + `b"></div>`,
		`<div a/id="after-slash"></div>`,
		"<div a\fid=\"after-form-feed\"></div>",
		`<div data-x=">" id="quoted-gt"></div>`,
		`<div data-x='>' id="single-quoted-gt"></div>`,
		`a < b <div id="after-lt"></div>`,
		`<div id="unfinished"`,
		`<div id=""></div><div id></div>`,
		`<input disabled id="after-bool" checked><svg><g id="in-svg"/></svg>`,
		`<?xml id="pi"?><!DOCTYPE html><!bogus id="bogus"><p id="ok"></p>`,
		`<a id="a" data-id="b" xid="c" id="dup"></a>`,
		`<script><!--<script></script><textarea>--></script><p id=real>`,
		`<script><!--<script><p id="fake"></script>--></script><p id="after-escaped">`,
		`</div title="><i id=ghost>"><p id=real>`,
		`</div title="><script>"><p id=real>`,
		`<script></script title="><script>"><p id=real>`,
		`<style></style data-x=">"><p id=real>`,
		`<script>` + strings.Repeat(`</x>`, 2000) + `</script><p id="after-many-end">`,
	}
	for _, tc := range cases {
		got := writtenIDs(tc)
		want := writtenIDsReference(tc)
		if !slices.Equal(got, want) {
			t.Errorf("writtenIDs(%q) = %#v, want %#v", tc, got, want)
		}
	}
}

func FuzzWrittenIDsMatchesHTMLTokenizer(f *testing.F) {
	seeds := []string{
		`<div id="a"><span id='b'></span></div>`,
		`<!-- <i id="c"> --><script><i id="d"></script><i id="e">`,
		`<a id="x&amp;y" id="z">`,
		`<div data=">" id=foo/bar><p id="unclosed"`,
		`<textarea><div id="in"></textarea><div id="out">`,
		`<!><!---><b id="after-short-comment">`,
		`<p id = "spaced" >`,
		`<script><!--<script></script><textarea>--></script><p id=real>`,
		`</div title="><i id=ghost>"><p id=real>`,
		`</div title="><script>"><p id=real>`,
	}
	for _, s := range seeds {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		got := writtenIDs(s)
		want := writtenIDsReference(s)
		if !slices.Equal(got, want) {
			t.Fatalf("writtenIDs(%q) = %#v, want %#v", s, got, want)
		}
	})
}

// A streamed page settles its ids in the buffer that holds it. The bytes
// have to be the ones the string path gives: the ids settled in order,
// what was written before the region untouched, and a token-like text
// that names no id left alone.
func TestSettleBufMatchesSettle(t *testing.T) {
	render := func(settle func(b *RegionBatch, i int, h string) string) string {
		b := NewRegionBatch(WithIDScope(context.Background()), 2)
		tag := func(i int, ids ...string) string {
			var h strings.Builder
			for _, id := range ids {
				h.WriteString(`<p id="` + UniqueID(b.Context(i), id, "-title") + `">x</p>`)
			}
			return h.String()
		}
		h1 := tag(1, "a", "b c", "a")
		// Text that starts like one of this region's placeholders names no id.
		own := strings.TrimSuffix(UniqueID(b.Context(0), "a"), "0z")
		h0 := tag(0, "a", "a.b") + own + "99z " + own + "0q " + own
		b.ReserveRendered(0, `<i id="a-2"></i>`)
		// Each batch numbers its placeholders, so name this one's @.
		return strings.ReplaceAll(settle(b, 0, h0)+"|"+settle(b, 1, h1), own, "@")
	}
	want := render(func(b *RegionBatch, i int, h string) string {
		return string(b.Settle(i)(HTML(h)))
	})
	got := render(func(b *RegionBatch, i int, h string) string {
		// What stands before the region holds a placeholder settling would replace.
		before := h[:strings.Index(h, "z")+1]
		w := AcquireBuf(0)
		defer ReleaseBuf(w)
		w.WriteString(before + h)
		rest := b.SettleBuf(i, w, len(before))
		if again := string(rest(HTML(h))); before+again != string(w.HTML()) {
			t.Errorf("region %d: the returned replacer gives %q and the buffer holds %q", i, again, w.HTML())
		}
		left, ok := strings.CutPrefix(string(w.HTML()), before)
		if !ok {
			t.Errorf("region %d: the bytes before start changed: %q", i, w.HTML())
		}
		return left
	})
	if got != want {
		t.Errorf("in the buffer: %s\nas a string:  %s", got, want)
	}
	if !strings.Contains(want, `id="a-3"`) || !strings.Contains(want, "@99z @0q @|") {
		t.Errorf("the case settles nothing worth comparing: %s", want)
	}
}

// The pool drops a buffer over its cap, so a region that large is settled
// into the string it returns, not into a buffer and then copied.
func TestSettleCopiesALargeRegionOnce(t *testing.T) {
	b := NewRegionBatch(WithIDScope(context.Background()), 1)
	fill := strings.Repeat("<p>row</p>", maxPooledBufCap/10)
	h := HTML(`<p id="` + UniqueID(b.Context(0), "a") + `">` + fill + `<p id="` + UniqueID(b.Context(0), "a") + `">`)
	settle := b.Settle(0)
	if got, want := settle(h), HTML(`<p id="a">`+fill+`<p id="a-2">`); got != want {
		t.Errorf("settled to %.30s...%s", got, got[len(got)-20:])
	}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	settle(h)
	runtime.ReadMemStats(&after)
	if n := int(after.TotalAlloc - before.TotalAlloc); n > len(h)*3/2 {
		t.Errorf("settling %d bytes allocated %d", len(h), n)
	}
}

// ReserveRenderedBytes reads a pooled buffer that the next page
// overwrites, so an id it reserved must not change along with it.
func TestReserveRenderedBytesKeepsNoBuffer(t *testing.T) {
	ctx := WithIDScope(context.Background())
	b := NewRegionBatch(ctx, 1)
	h := HTML(UniqueID(b.Context(0), "plans"))
	seg := []byte(`<i id="plans"></i>`)
	b.ReserveRenderedBytes(0, seg)
	copy(seg, `<i id="other"></i>`)
	if got := b.Settle(0)(h); got != "plans-2" {
		t.Errorf("derived id = %q, want plans-2 beside the written plans", got)
	}
}
