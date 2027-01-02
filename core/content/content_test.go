package content_test

import (
	"errors"
	"math/rand/v2"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/content"
	"github.com/DonaldMurillo/gofastr/core/content/internal/contenttest"
	"github.com/DonaldMurillo/gofastr/core/content/lexical"
	"github.com/DonaldMurillo/gofastr/core/content/prosemirror"
	"golang.org/x/net/html"
)

func text(s string, marks ...string) content.Span {
	sp := content.Span{Text: s}
	for _, m := range marks {
		sp.Marks = append(sp.Marks, content.Mark{Type: m})
	}
	return sp
}

func para(spans ...content.Span) content.Block {
	return content.Block{Type: content.Paragraph, Text: spans}
}

func link(s, href string) content.Span {
	return content.Span{Text: s, Marks: []content.Mark{{Type: content.Link, Props: map[string]any{"href": href}}}}
}

func item(blocks ...content.Block) content.Block {
	return content.Block{Type: content.ListItem, Blocks: blocks}
}

func cell(header bool, s string) content.Block {
	return content.Block{Type: content.TableCell, Props: map[string]any{"header": header}, Blocks: []content.Block{para(text(s))}}
}

func props(kv ...any) map[string]any {
	out := map[string]any{}
	for i := 0; i < len(kv); i += 2 {
		out[kv[i].(string)] = kv[i+1]
	}
	return out
}

// article holds one of every standard block and mark, and a block an app wrote.
func article() content.Document {
	return content.Document{Blocks: []content.Block{
		{Type: content.Heading, Props: props("level", 1.0), Text: []content.Span{text("Bread, "), text("slowly", content.Italic)}},
		para(text("Start "), text("the night before", content.Bold), text(" with "), link("rye flour", "/flour?kind=rye&x=1"), text(" & <water>.")),
		{Type: content.Paragraph, Props: props("align", "center"), Text: []content.Span{text("line one\nline two")}},
		para(text("a", content.Underline), text("b", content.Strike), text("c", content.Highlight), text("2", content.Subscript), text("3", content.Superscript), text("x := 1", content.InlineCode)),
		{Type: content.List, Props: props("style", "bullet"), Blocks: []content.Block{
			item(para(text("flour"))),
			item(para(text("water")), content.Block{Type: content.List, Props: props("style", "number", "start", 3.0), Blocks: []content.Block{item(para(text("warm"))), item(para(text("not hot")))}}),
		}},
		{Type: content.List, Props: props("style", "check"), Blocks: []content.Block{
			{Type: content.ListItem, Props: props("checked", true), Blocks: []content.Block{para(text("weigh"))}},
			item(para(text("knead"))),
		}},
		{Type: content.Quote, Blocks: []content.Block{para(text("Time is an ingredient.")), para(text("A baker"))}},
		{Type: content.Code, Props: props("language", "go", "meta", `title="main.go" {2}`), Text: []content.Span{{Text: "func main() {\n\tbake(\"<rye>\")\n}"}}},
		{Type: content.Divider},
		{Type: content.Image, Props: props("src", "/loaf.jpg", "alt", "A loaf", "title", "Loaf", "width", 640.0, "height", 480.0, "href", "/loaf"), Text: []content.Span{text("Day "), text("two", content.Bold)}},
		{Type: content.Table, Blocks: []content.Block{
			{Type: content.TableRow, Blocks: []content.Block{cell(true, "Flour"), {Type: content.TableCell, Props: props("header", true, "align", "right"), Blocks: []content.Block{para(text("Water"))}}}},
			{Type: content.TableRow, Blocks: []content.Block{cell(false, "500 g"), {Type: content.TableCell, Props: props("align", "right"), Blocks: []content.Block{para(text("350 g"))}}}},
		}},
		{Type: content.Callout, Props: props("variant", "warning", "title", "Hot"), Blocks: []content.Block{para(text("Use gloves."))}},
		{Type: content.Toggle, Props: props("summary", "Why rye?"), Blocks: []content.Block{para(text("Flavour."))}},
		{Type: content.Columns, Blocks: []content.Block{{Type: content.Column, Blocks: []content.Block{para(text("left"))}}, {Type: content.Column, Blocks: []content.Block{para(text("right"))}}}},
		{Type: "product_card", Props: props("sku", "RYE-1", "price", 4.5, "tags", []any{"a", "b"})},
	}}
}

func mustOpen(t *testing.T, f content.Format, d content.Document) string {
	t.Helper()
	data, err := content.Open(f, d)
	if err != nil {
		t.Fatalf("%s: %v", f.Name(), err)
	}
	return string(data)
}

func TestArticleSurvivesEveryFormatHere(t *testing.T) {
	for _, f := range []content.Format{content.JSON{}, content.HTML{}, content.Markdown{}} {
		mustOpen(t, f, article())
	}
}

func TestMarkdownIsPlainWhereItCanBe(t *testing.T) {
	got := mustOpen(t, content.Markdown{}, article())
	for _, want := range []string{
		"# Bread, *slowly*\n", "Start **the night before** with [rye flour](/flour?kind=rye&x=1)", "- flour\n- water\n  3. warm\n  4. not hot\n",
		"> Time is an ingredient.\n> \n> A baker\n", "```go title=\"main.go\" {2}\nfunc main() {", "| Flour | Water |\n",
		"```content-block\n{\"type\":\"product_card\"",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("Markdown lacks %q:\n%s", want, got)
		}
	}
}

func TestSameContentIsTheSameBytes(t *testing.T) {
	a := content.Document{Blocks: []content.Block{para(text("one "), text(" two", content.Italic, content.Bold), text(" "), text("three")), para(text("  "))}}
	b := content.Document{Blocks: []content.Block{{Type: content.Paragraph, Props: props("align", "left"), Text: []content.Span{text("one"), text(" two ", content.Bold, content.Italic), text("three ")}}}}
	x, _ := a.Marshal()
	y, _ := b.Marshal()
	if string(x) != string(y) {
		t.Fatalf("%s\n%s", x, y)
	}
	if want := `{"version":1,"blocks":[{"type":"paragraph","text":[{"text":"one "},{"text":"two","marks":[{"type":"bold"},{"type":"italic"}]},{"text":" three"}]}]}`; string(x) != want {
		t.Fatalf("got  %s\nwant %s", x, want)
	}
}

func TestEmptyCalloutDroppedOnNormalize(t *testing.T) {
	keep := para(text("Keep"))
	for name, b := range map[string]content.Block{
		"bare":              {Type: content.Callout},
		"blank title":       {Type: content.Callout, Props: props("title", "  \t ")},
		"variant and blank": {Type: content.Callout, Props: props("variant", "warning", "title", "")},
		"empty paragraphs":  {Type: content.Callout, Blocks: []content.Block{para(text("   ")), {Type: content.Paragraph}}},
		"nested empty":      {Type: content.Callout, Blocks: []content.Block{{Type: content.Callout, Props: props("title", " "), Blocks: []content.Block{para()}}}},
		"unknown nil":       {Type: content.Callout, Props: map[string]any{"extra": nil}},
		"whitespace text":   {Type: content.Callout, Text: []content.Span{text("  ")}},
	} {
		t.Run("drop/"+name, func(t *testing.T) {
			if !(content.Document{Blocks: []content.Block{b}}).Empty() {
				t.Errorf("empty callout was not empty")
			}
			got := (content.Document{Blocks: []content.Block{keep, b}}).Normalize()
			if len(got.Blocks) != 1 || got.Blocks[0].Type != content.Paragraph {
				t.Errorf("got %+v, want only paragraph", got.Blocks)
			}
		})
	}
	for name, b := range map[string]content.Block{
		"title":         {Type: content.Callout, Props: props("title", "Heads up")},
		"text child":    {Type: content.Callout, Blocks: []content.Block{para(text("Body"))}},
		"image child":   {Type: content.Callout, Blocks: []content.Block{{Type: content.Image, Props: props("src", "/a.png")}}},
		"divider":       {Type: content.Callout, Blocks: []content.Block{{Type: content.Divider}}},
		"bad variant":   {Type: content.Callout, Props: props("variant", "bogus")},
		"unknown prop":  {Type: content.Callout, Props: props("extra", "x")},
		"numeric title": {Type: content.Callout, Props: props("title", 42.0)},
		"direct text":   {Type: content.Callout, Text: []content.Span{text("hi")}},
	} {
		t.Run("keep/"+name, func(t *testing.T) {
			got := (content.Document{Blocks: []content.Block{b}}).Normalize()
			if len(got.Blocks) != 1 || got.Blocks[0].Type != content.Callout {
				t.Errorf("callout was dropped: %+v", got.Blocks)
			}
		})
	}
}

func TestEmptyCalloutOpensEditableAcrossFormats(t *testing.T) {
	legacy := content.Document{Blocks: []content.Block{
		para(text("Keep")),
		{Type: content.Callout, Props: props("variant", "info", "title", "  "), Blocks: []content.Block{para(text(" "))}},
	}}
	for _, f := range []content.Format{
		content.JSON{},
		content.HTML{},
		content.Markdown{},
		prosemirror.Tiptap().Format(),
		prosemirror.Tiptap().With("callout").Format(),
		lexical.New(lexical.Options{}),
		lexical.New(lexical.Options{Blocks: []string{"callout"}}),
	} {
		raw, err := content.Open(f, legacy)
		if err != nil {
			t.Errorf("%s: Open failed: %v", f.Name(), err)
			continue
		}
		back, err := f.Decode(raw)
		if err != nil || len(back.Blocks) != 1 || back.Blocks[0].Type != content.Paragraph {
			t.Errorf("%s: decoded %+v (%v)", f.Name(), back.Blocks, err)
		}
	}
}

func TestNormalizeIsStable(t *testing.T) {
	for seed := range uint64(300) {
		once := contenttest.Document(rand.New(rand.NewPCG(seed, 1))).Normalize()
		a, _ := once.MarshalJSON()
		b, _ := once.Normalize().MarshalJSON()
		if string(a) != string(b) {
			t.Fatalf("seed %d:\n%.900s\n%.900s", seed, a, b)
		}
	}
	for name, b := range map[string]content.Block{
		"unknown nil prop":         {Type: content.Callout, Props: map[string]any{"extra": nil}},
		"whitespace direct text":   {Type: content.Callout, Text: []content.Span{text("  \t\n ")}},
		"nested unknown nil prop":  {Type: content.Callout, Blocks: []content.Block{{Type: content.Callout, Props: map[string]any{"extra": nil}}}},
		"nested whitespace text":   {Type: content.Callout, Blocks: []content.Block{{Type: content.Callout, Text: []content.Span{text("   ")}}}},
		"nested bad variant":       {Type: content.Callout, Blocks: []content.Block{{Type: content.Callout, Props: props("variant", "bogus")}}},
		"nested real unknown prop": {Type: content.Callout, Blocks: []content.Block{{Type: content.Callout, Props: props("extra", "x")}}},
		"nested real direct text":  {Type: content.Callout, Blocks: []content.Block{{Type: content.Callout, Text: []content.Span{text("hi")}}}},
		"nested numeric title":     {Type: content.Callout, Blocks: []content.Block{{Type: content.Callout, Props: props("title", 42.0)}}},
		"nested invalid child":     {Type: content.Callout, Blocks: []content.Block{{Type: content.Callout, Blocks: []content.Block{{Type: "product_card"}}}}},
	} {
		d := content.Document{Blocks: []content.Block{b}}
		once := d.Normalize()
		a, _ := once.MarshalJSON()
		twice, _ := once.Normalize().MarshalJSON()
		if string(a) != string(twice) || !d.Equal(once) {
			t.Errorf("%s: not stable:\n once: %s\ntwice: %s", name, a, twice)
		}
	}
}

func TestParseRefuses(t *testing.T) {
	deep := strings.Repeat(`{"type":"quote","blocks":[`, content.MaxDepth+1) + strings.Repeat(`]}`, content.MaxDepth+1)
	for name, in := range map[string]string{
		"a lone high surrogate": `{"blocks":[{"type":"x","props":{"a":"\ud800"}}]}`,
		"a lone low surrogate":  `{"blocks":[{"type":"x","props":{"a":"\udc00"}}]}`,
		"invalid UTF-8":         "{\"blocks\":[{\"type\":\"x\",\"props\":{\"a\":\"\xff\"}}]}",
		"a newer version":       `{"version":2,"blocks":[]}`,
		"a misspelled key":      `{"blocks":[{"type":"paragraph","txt":[]}]}`,
		"a missing type":        `{"blocks":[{"text":[{"text":"x"}]}]}`,
		"a type with markup":    `{"blocks":[{"type":"a b"}]}`,
		"a property name":       `{"blocks":[{"type":"x","props":{"a\"b":1}}]}`,
		"a mark with markup":    `{"blocks":[{"type":"paragraph","text":[{"text":"x","marks":[{"type":"<b>"}]}]}]}`,
		"a NUL byte":            `{"blocks":[{"type":"paragraph","text":[{"text":"a\u0000b"}]}]}`,
		"blocks nested 49":      `{"blocks":[` + deep + `]}`,
		"something after it":    `{"blocks":[]} {}`,
		"an editor's own JSON":  `{"type":"doc","content":[]}`,
	} {
		if _, err := content.Parse([]byte(in)); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	for _, in := range []string{"", " null ", `{"blocks":[]}`} {
		if d, err := content.Parse([]byte(in)); err != nil || !d.Empty() {
			t.Errorf("Parse(%q) = %v, %v", in, d, err)
		}
	}
}

func TestHTMLNeverWritesTheAuthorsMarkup(t *testing.T) {
	d := content.Document{Blocks: []content.Block{
		para(text(`<script>alert(1)</script>`), link("x", "javascript:alert(1)"), link("y", `/a"onclick="b`)),
		{Type: content.Heading, Props: props("level", 2.0), Text: []content.Span{text(`"><img src=x onerror=1>`)}},
		{Type: content.Image, Props: props("src", "javascript:alert(1)")},
		{Type: content.Image, Props: props("src", "/a.png", "alt", `"><script>`, "href", "data:text/html,x")},
		{Type: content.Code, Props: props("language", `x"><script>`, "meta", `"><b>`), Text: []content.Span{{Text: "</code><script>"}}},
		{Type: content.Toggle, Props: props("summary", "<script>")},
		{Type: content.Callout, Props: props("variant", `"><script>`, "title", "<script>")},
		{Type: "own", Props: props("a", `"><script>alert(1)</script>`)},
	}}
	out := string(d.HTML(content.HTMLOptions{}))
	root, err := html.Parse(strings.NewReader(out))
	if err != nil {
		t.Fatal(err)
	}
	for n := range root.Descendants() {
		if n.Type != html.ElementNode {
			continue
		}
		if n.Data == "script" || n.Data == "b" {
			t.Errorf("a <%s> got through: %s", n.Data, out)
		}
		for _, a := range n.Attr {
			if strings.HasPrefix(a.Key, "on") || (a.Key == "href" || a.Key == "src") && !strings.HasPrefix(a.Val, "/") {
				t.Errorf("<%s %s=%q> got through", n.Data, a.Key, a.Val)
			}
		}
	}
}

func TestHeadingsMatchTheHTML(t *testing.T) {
	h := func(level float64, s string) content.Block {
		return content.Block{Type: content.Heading, Props: props("level", level), Text: []content.Span{text(s)}}
	}
	d := content.Document{Blocks: []content.Block{h(1, "One"), h(2, "  "), h(2, "Same"), {Type: content.Quote, Blocks: []content.Block{h(2, "Same")}}, h(3, "!!!"), h(6, "日本")}}
	out := string(d.HTML(content.HTMLOptions{TopLevel: 2, IDPrefix: "a-"}))
	for i, want := range []string{`<h2 id="a-one">`, `<h3 id="a-same">`, `<h3 id="a-same-2">`, `<h4 id="a-section">`, `<h6 id="a-日本">`} {
		if !strings.Contains(out, want) {
			t.Errorf("no %s in %s", want, out)
		}
		if ref := d.Headings("a-")[i]; !strings.Contains(want, `"`+ref.ID+`"`) || ref.Level != []int{1, 2, 2, 3, 6}[i] {
			t.Errorf("Headings()[%d] = %+v, the element is %s", i, ref, want)
		}
	}
}

func TestReadsWhatEditorsAndPagesWrite(t *testing.T) {
	for name, c := range map[string]struct{ in, want string }{
		"loose text and divs":         {`hello <div>there <b>you</b></div>`, "hello\n\nthere **you**"},
		"Google Docs' normal bold":    {`<b style="font-weight:normal"><p><span style="font-weight:700">x</span> y</p></b>`, "**x** y"},
		"highlighted code":            {`<pre><code class="language-go"><span class="k">func</span> main()</code></pre>`, "```go\nfunc main()\n```"},
		"highlighted pre":             {`<pre><span class="line"><span class="k">a</span> &lt; b</span></pre>`, "```\na < b\n```"},
		"indented code":               {"<pre>\n  <code class=\"language-go\">x</code>\n</pre>", "```go\nx\n```"},
		"newline after code":          {"<pre><code>x</code>\n</pre>", "```\nx\n```"},
		"comments beside code":        {`<pre><!--a--> <code class="language-go" data-meta="file.go">  x</code><!--b--></pre>`, "```go file.go\n  x\n```"},
		"code within text":            {`<pre>a<code>b</code>c</pre>`, "```\nabc\n```"},
		"two code elements":           {`<pre><code>a</code> <code>b</code></pre>`, "```\na b\n```"},
		"an image in a paragraph":     {`<p>a <img src="/i.png" alt="i"> b</p>`, "a\n\n![i](/i.png)\n\nb"},
		"a list inside a list":        {`<ul><li>a</li><ul><li>b</li></ul></ul>`, "- a\n  - b"},
		"spaces a page does not show": {"<p>\n  a\n  b  </p>\n\n<p>&nbsp;</p>", "a b"},
		"scripts and comments":        {`<!-- x --><script>1</script><style>p{}</style><p class="c" onclick="x">a</p>`, "a"},
		"a table's caption":           {`<table><caption>C</caption><tr><th>h</th></tr><tr><td>d</td></tr></table>`, "C\n\n| h |\n| --- |\n| d |"},
	} {
		d, err := content.HTML{}.Decode([]byte(c.in))
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if got, _ := (content.Markdown{}).Encode(d); string(got) != c.want {
			t.Errorf("%s:\ngot  %q\nwant %q", name, got, c.want)
		}
	}
}

func TestRepeatedInlineMarks(t *testing.T) {
	src := strings.Repeat("<sub>", 80) + "x"
	d, err := (content.HTML{}).Decode([]byte(src))
	if err != nil || !d.Equal(content.Document{Blocks: []content.Block{para(text("x", content.Subscript))}}) {
		t.Errorf("%+v %v", d, err)
	}
}

func TestDecoderDepthLimits(t *testing.T) {
	for _, tag := range []string{"div", "span", "sub", "sup", "mark"} {
		src := strings.Repeat("<"+tag+">", 200) + "x"
		if _, err := (content.HTML{}).Decode([]byte(src)); err == nil || !strings.Contains(err.Error(), "nests") {
			t.Errorf("nested %s: %v", tag, err)
		}
	}
	src := "<ul><li>" + strings.Repeat("<span>", 200) + `<input type="checkbox">x`
	if _, err := (content.HTML{}).Decode([]byte(src)); err == nil {
		t.Error("deep checkbox accepted")
	}
	for _, marker := range []string{"> ", "- "} {
		if _, err := (content.Markdown{}).Decode([]byte(strings.Repeat(marker, 100) + "x")); err == nil || !strings.Contains(err.Error(), "deep") {
			t.Errorf("nested %s: %v", marker, err)
		}
	}
}

func TestBlankParentKeepsChildrenForValidation(t *testing.T) {
	d := content.Document{Blocks: []content.Block{{Type: content.Paragraph, Blocks: []content.Block{para(text("child"))}}}}
	if got := d.Normalize().Text(); got != "child" {
		t.Errorf("normalized text = %q", got)
	}
}

func TestHTMLFormatRefusesLossyPresentation(t *testing.T) {
	for _, b := range []content.Block{para(text("x", "term")), {Type: content.Paragraph, Props: props("extra", true), Text: []content.Span{text("x")}}} {
		d := content.Document{Blocks: []content.Block{b}}
		if _, err := (content.HTML{}).Encode(d); !errors.Is(err, content.ErrUnsupported) {
			t.Errorf("%v: %v", b, err)
		}
		if !strings.Contains(string(d.HTML(content.HTMLOptions{})), "x") {
			t.Error("lost presentation text")
		}
	}
}

func TestEditorIntegers(t *testing.T) {
	for _, f := range []content.Format{lexical.New(lexical.Options{Blocks: []string{"own"}}), prosemirror.Basic().With("own").Format()} {
		for _, sign := range []int64{-1, 1} {
			d := content.Document{Blocks: []content.Block{{Type: "own", Props: props("id", sign*(1<<53-1))}}}
			mustOpen(t, f, d)
			for _, v := range []any{sign << 53, []any{props("nested", sign*(1<<53+1))}} {
				d.Blocks[0].Props["id"] = v
				if _, err := f.Encode(d); !errors.Is(err, content.ErrUnsupported) {
					t.Errorf("%s accepted %v: %v", f.Name(), v, err)
				}
			}
		}
	}
}

func TestReadingHTMLRefusesWhatItWouldLose(t *testing.T) {
	for _, in := range []string{
		`<pre><img src="/x"></pre>`, `<pre><code><a href="/x">x</a></code></pre>`,
		`<pre>before<img src="/diagram.png">after</pre>`, `<pre><span class="k"><img src="/x"></span></pre>`,
		`<pre><span style="font-weight:bold">x</span></pre>`, `<pre><span href="/x">x</span></pre>`,
		`<pre><span data-content-block="{}">x</span></pre>`, `<details><summary><span class="k">x</span></summary></details>`,
		`<pre><code data-content-block="{}">x</code></pre>`, `<pre>a<code style="font-weight:bold">b</code></pre>`,
		`<pre>a<code href="/x">b</code></pre>`, `<pre>a<code><img src="/x"></code>b</pre>`,
		`<pre>a<code data-meta="file.go">b</code></pre>`, `<pre><code class="language-go">a</code>b</pre>`,
		`<details><summary><code>x</code></summary></details>`,
		`<details><summary><img src="/x"></summary></details>`, `<details><summary><a href="/x">x</a></summary></details>`,
		`<div data-columns="2">lost<div>ok</div></div>`, `<div data-columns="1"><img src="/x"></div>`,
		`<p>a</p><iframe src="https://example.com"></iframe>`, `<video src="/a.mp4"></video>`, `<svg><text>x</text></svg>`,
		`<p><input value="x"></p>`, `<button>Buy</button>`, `<figure><img src="/a.png"><figcaption><ul><li>x</li></ul></figcaption></figure>`,
	} {
		if d, err := (content.HTML{}).Decode([]byte(in)); !errors.Is(err, content.ErrUnsupported) {
			t.Errorf("%s = %+v, %v", in, d, err)
		}
	}
	for _, tag := range []string{"<blockquote>", "<ul>", "<ul><li>", "<details>"} {
		if _, err := (content.HTML{}).Decode([]byte(strings.Repeat(tag, 200) + "x")); err == nil || !strings.Contains(err.Error(), "the HTML nests more than") {
			t.Errorf("200 nested %s: %v, want the reader to stop on the way down", tag, err)
		}
		if _, err := (content.HTML{}).Decode([]byte(strings.Repeat(tag, 100000) + "x")); err == nil {
			t.Errorf("100000 nested %s were accepted", tag)
		}
	}
	if _, err := (content.Markdown{}).Decode([]byte("---\ntitle: x\n---\nbody")); !errors.Is(err, content.ErrUnsupported) {
		t.Errorf("frontmatter: %v", err)
	}
}

type lossy struct{ content.JSON }

func (lossy) Decode(data []byte) (content.Document, error) {
	d, err := content.Parse(data)
	if len(d.Blocks) > 0 {
		d.Blocks = d.Blocks[1:]
	}
	return d, err
}

func TestOpenRefusesAFormatThatLosesContent(t *testing.T) {
	if _, err := content.Open(lossy{}, article()); !errors.Is(err, content.ErrUnsupported) {
		t.Fatalf("err = %v", err)
	}
}

func TestExcerptAndText(t *testing.T) {
	d := article()
	if got := d.Excerpt(40); got != "Start the night before with rye flour &…" {
		t.Errorf("Excerpt = %q", got)
	}
	if got := (content.Document{Blocks: []content.Block{para(text("short"))}}).Excerpt(40); got != "short" {
		t.Errorf("Excerpt = %q", got)
	}
	for _, want := range []string{"Bread, slowly", "Why rye?", "350 g", "Hot"} {
		if !strings.Contains(d.Text(), want) {
			t.Errorf("Text lacks %q", want)
		}
	}
}

func TestRandomDocumentsSurviveEveryFormatHere(t *testing.T) {
	for _, f := range []content.Format{content.JSON{}, content.HTML{}, content.Markdown{}} {
		contenttest.Random(t, f, 4000)
	}
}

// A reader takes what anyone may post, so ten times the text must not take a
// hundred times as long.
func TestReadingTimeGrowsWithTheText(t *testing.T) {
	d := content.Document{Blocks: []content.Block{para(link("x", "/a"))}}
	d.Blocks[0].Text[0].Text = strings.Repeat("word ", 400_000)
	start := time.Now()
	d.Normalize()
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("2 MB of text took %v", took)
	}
}

// The .json files are what Tiptap 3.35.3, prosemirror-model 1.26.0 with the
// basic, list and table schemas, and Lexical 0.54.0 gave in Chromium for
// article.html.
func TestTheSameArticleFromEveryEditorIsTheSamePage(t *testing.T) {
	var want, from string
	for file, f := range map[string]content.Format{
		"article.html":             content.HTML{},
		"article.markdown":         content.Markdown{},
		"article.tiptap.json":      prosemirror.Tiptap().Format(),
		"article.prosemirror.json": prosemirror.Basic().Format(),
		"article.lexical.json":     lexical.New(lexical.Options{}),
	} {
		data, err := os.ReadFile("testdata/" + file)
		if err != nil {
			t.Fatal(err)
		}
		d, err := f.Decode(data)
		if err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		page := string(d.HTML(content.HTMLOptions{}))
		if want == "" {
			want, from = page, file
		}
		if page != want {
			t.Errorf("%s and %s render differently:\n%s\n\n%s", file, from, page, want)
		}
		if _, err := content.Open(f, d); err != nil {
			t.Errorf("%s: %v", file, err)
		}
	}
	t.Log(want)
}

// FuzzDecode feeds every reader the same bytes. Whatever a reader accepts is
// a document that can be saved, parsed and shown.
func FuzzDecode(f *testing.F) {
	formats := []content.Format{content.JSON{}, content.HTML{}, content.Markdown{}, prosemirror.Tiptap().Format(), prosemirror.Basic().Format(), lexical.New(lexical.Options{Image: "image"})}
	entries, err := os.ReadDir("testdata")
	if err != nil {
		f.Fatal(err)
	}
	for _, e := range entries {
		if data, err := os.ReadFile("testdata/" + e.Name()); err == nil {
			f.Add(data)
		}
	}
	f.Add([]byte(`{"type":"doc","content":[{"type":"details","content":[{"type":"detailsSummary"},{"type":"image","attrs":{"src":1}}]},{"type":"heading","attrs":{"level":"x"}}]}`))
	f.Add([]byte(`{"root":{"type":"root","children":[{"type":"image"},{"type":"list","children":[{"type":"listitem","children":[{"type":"list"}]}]},{"type":"heading","tag":"h99"},{"type":"table","children":[1]}]}}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		for _, format := range formats {
			if d, err := format.Decode(data); err == nil {
				checkUsable(t, format.Name(), d)
			}
		}
	})
}

func checkUsable(t *testing.T, format string, d content.Document) {
	raw, err := d.Marshal()
	if err != nil {
		t.Fatalf("%s: Marshal: %v", format, err)
	}
	back, err := content.Parse(raw)
	if err != nil || !back.Equal(d) {
		t.Fatalf("%s: %s does not read back: %v", format, raw, err)
	}
	_, _, _ = d.HTML(content.HTMLOptions{}), d.Excerpt(80), d.Headings("")
	if _, err := content.Open(content.HTML{}, d); err != nil && !errors.Is(err, content.ErrUnsupported) {
		t.Fatalf("%s: %s: %v", format, raw, err)
	}
}
