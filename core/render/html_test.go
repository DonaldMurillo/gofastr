package render

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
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
