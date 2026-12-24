package app

import (
	"strings"
	"testing"
)

// ============================================================================
// htmlToMarkdown: thorough tests
// ============================================================================

func TestHTML2MD_Headings(t *testing.T) {
	tests := []struct {
		name, html, wantSubstring string
	}{
		{"h1", "<h1>Title</h1>", "# Title"},
		{"h2", "<h2>Section</h2>", "## Section"},
		{"h3", "<h3>Sub</h3>", "### Sub"},
		{"h4", "<h4>Deep</h4>", "#### Deep"},
		{"h5", "<h5>Deeper</h5>", "##### Deeper"},
		{"h6", "<h6>Deepest</h6>", "###### Deepest"},
		{"h with attrs", `<h2 class="title">Styled</h2>`, "## Styled"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := htmlToMarkdown(tt.html)
			if !strings.Contains(got, tt.wantSubstring) {
				t.Errorf("htmlToMarkdown(%q) = %q, want substring %q", tt.html, got, tt.wantSubstring)
			}
		})
	}
}

func TestHTML2MD_BoldItalic(t *testing.T) {
	tests := []struct {
		name, html, wantSubstring string
	}{
		{"strong", "<strong>bold</strong>", "**bold**"},
		{"b", "<b>bold</b>", "**bold**"},
		{"em", "<em>italic</em>", "*italic*"},
		{"i", "<i>italic</i>", "*italic*"},
		{"nested", "<strong><em>both</em></strong>", "***both***"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := htmlToMarkdown(tt.html)
			if !strings.Contains(got, tt.wantSubstring) {
				t.Errorf("htmlToMarkdown(%q) = %q, want substring %q", tt.html, got, tt.wantSubstring)
			}
		})
	}
}

func TestHTML2MD_Links(t *testing.T) {
	html := `<a href="https://example.com">Click here</a>`
	got := htmlToMarkdown(html)
	want := "[Click here](https://example.com)"
	if !strings.Contains(got, want) {
		t.Errorf("got %q, want substring %q", got, want)
	}
}

func TestHTML2MDUsesLinkAndImageAttributes(t *testing.T) {
	for input, want := range map[string]string{
		`<a href="/products" data-href="/preview">Products</a>`:             `[Products](/products)`,
		`<a title='Contains href="/preview"' href='/products'>Products</a>`: `[Products](/products)`,
		`<a data-href="/preview">Products</a>`:                              `Products`,
		`<img alt="Logo" src="/logo.png" data-src="/placeholder.png">`:      `![Logo](/logo.png)`,
	} {
		if got := htmlToMarkdown(input); got != want {
			t.Errorf("htmlToMarkdown(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestHTML2MD_Images(t *testing.T) {
	html := `<img alt="Logo" src="/logo.png" />`
	got := htmlToMarkdown(html)
	want := "![Logo](/logo.png)"
	if !strings.Contains(got, want) {
		t.Errorf("got %q, want substring %q", got, want)
	}
}

func TestHTML2MD_Code(t *testing.T) {
	t.Run("inline code", func(t *testing.T) {
		html := `<code>x++</code>`
		got := htmlToMarkdown(html)
		if !strings.Contains(got, "`x++`") {
			t.Errorf("got %q", got)
		}
	})

	t.Run("code block", func(t *testing.T) {
		html := "<pre><code>func main() {\n\tprintln(\"hi\")\n}</code></pre>"
		got := htmlToMarkdown(html)
		if !strings.Contains(got, "```\nfunc main()") {
			t.Errorf("got %q", got)
		}
		if !strings.Contains(got, "```") {
			t.Errorf("expected closing ```")
		}
	})
}

func TestHTML2MD_Lists(t *testing.T) {
	t.Run("unordered", func(t *testing.T) {
		html := "<ul><li>Apple</li><li>Banana</li></ul>"
		got := htmlToMarkdown(html)
		if !strings.Contains(got, "- Apple") {
			t.Errorf("got %q", got)
		}
		if !strings.Contains(got, "- Banana") {
			t.Errorf("got %q", got)
		}
	})

	t.Run("ordered", func(t *testing.T) {
		html := "<ol><li>First</li><li>Second</li></ol>"
		got := htmlToMarkdown(html)
		if !strings.Contains(got, "1. First") {
			t.Errorf("got %q", got)
		}
		if !strings.Contains(got, "1. Second") {
			t.Errorf("got %q", got)
		}
	})
}

func TestHTML2MD_Table(t *testing.T) {
	html := `<table>
		<tr><th>Name</th><th>Age</th></tr>
		<tr><td>Alice</td><td>30</td></tr>
	</table>`
	got := htmlToMarkdown(html)
	if !strings.Contains(got, "| Name | Age |") {
		t.Errorf("got %q", got)
	}
	if !strings.Contains(got, "| --- | --- |") {
		t.Errorf("expected separator row, got %q", got)
	}
	if !strings.Contains(got, "| Alice | 30 |") {
		t.Errorf("expected data row, got %q", got)
	}
}

func TestHTML2MD_HR(t *testing.T) {
	got := htmlToMarkdown("<hr>")
	if !strings.Contains(got, "---") {
		t.Errorf("got %q", got)
	}
}

func TestHTML2MD_Paragraphs(t *testing.T) {
	html := "<p>Hello</p><p>World</p>"
	got := htmlToMarkdown(html)
	if !strings.Contains(got, "Hello") || !strings.Contains(got, "World") {
		t.Errorf("got %q", got)
	}
	// Should have a blank line between paragraphs
	if !strings.Contains(got, "Hello\n\nWorld") {
		t.Errorf("expected blank line between paragraphs, got %q", got)
	}
}

func TestHTML2MD_ScriptStyleStripped(t *testing.T) {
	html := `<script>alert('xss')</script><p>Visible</p><style>.x{color:red}</style>`
	got := htmlToMarkdown(html)
	if strings.Contains(got, "alert") {
		t.Errorf("script content should be stripped, got %q", got)
	}
	if strings.Contains(got, "color") {
		t.Errorf("style content should be stripped, got %q", got)
	}
	if !strings.Contains(got, "Visible") {
		t.Errorf("visible content should remain, got %q", got)
	}
}

func TestHTML2MD_HTMLEntities(t *testing.T) {
	tests := []struct {
		name, html, want string
	}{
		{"amp", "<p>A &amp; B</p>", "A & B"},
		{"ltgt", "<p>1 &lt; 2</p>", "1 < 2"},
		{"quot", "<p>&quot;hello&quot;</p>", `"hello"`},
		{"numeric", "<p>&#39;hi&#39;</p>", "'hi'"},
		{"hex", "<p>&#x27;hey&#x27;</p>", "'hey'"},
		{"nbsp", "<p>hello&nbsp;world</p>", "hello\u00a0world"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := htmlToMarkdown(tt.html)
			if !strings.Contains(got, tt.want) {
				t.Errorf("htmlToMarkdown(%q) = %q, want substring %q", tt.html, got, tt.want)
			}
		})
	}
}

func TestHTML2MD_EmptyInput(t *testing.T) {
	got := htmlToMarkdown("")
	if got != "" {
		t.Errorf("expected empty string, got %q", got)
	}
}

func TestHTML2MD_ComplexPage(t *testing.T) {
	html := `
		<h1>Demo Page</h1>
		<p>This is a <strong>demo</strong> page with <em>formatting</em>.</p>
		<ul>
			<li>Item one</li>
			<li>Item two</li>
		</ul>
		<pre><code>fmt.Println("hello")</code></pre>
		<p>See <a href="/docs">the docs</a> for more.</p>
	`
	got := htmlToMarkdown(html)

	checks := []string{
		"# Demo Page",
		"**demo**",
		"*formatting*",
		"- Item one",
		"- Item two",
		"```",
		`fmt.Println("hello")`,
		"[the docs](/docs)",
	}
	for _, want := range checks {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in output:\n%s", want, got)
		}
	}
}

// ============================================================================
// Regex false-positive: <b> must not match <blockquote>, <body>, etc.
// <i> must not match <img>, <input>, etc.
// ============================================================================

func TestHTML2MD_BoldDoesNotMatchBlockquote(t *testing.T) {
	// The regex <b[^>]*> could match <blockquote> because 'l' is not '>'
	// If the bug exists, <blockquote>text</blockquote> becomes **text**
	html := "<blockquote>This is a quote</blockquote>"
	got := htmlToMarkdown(html)
	if strings.Contains(got, "**This is a quote**") {
		t.Errorf("<blockquote> should NOT be converted to bold, got: %q", got)
	}
	// The text should still be present (stripped)
	if !strings.Contains(got, "This is a quote") {
		t.Errorf("expected quote text to remain, got: %q", got)
	}
}

func TestHTML2MD_ItalicDoesNotMatchImg(t *testing.T) {
	html := `<img src="/photo.jpg" alt="A photo" />`
	got := htmlToMarkdown(html)
	if strings.Contains(got, "*A photo*") {
		t.Errorf("<img> should NOT be converted to italic, got: %q", got)
	}
	// Should be converted to markdown image syntax instead
	if !strings.Contains(got, "![A photo](/photo.jpg)") {
		t.Errorf("expected image markdown, got: %q", got)
	}
}

func TestHTML2MD_BoldDoesNotMatchBody(t *testing.T) {
	// <body>...</body>, the <b[^>]*> matches opening, </b> would NOT match </body>
	// so this is actually safe. But be explicit.
	html := "<body><p>Hello</p></body>"
	got := htmlToMarkdown(html)
	if strings.Contains(got, "**Hello**") {
		t.Errorf("<body> should NOT be converted to bold, got: %q", got)
	}
	if !strings.Contains(got, "Hello") {
		t.Errorf("expected paragraph text, got: %q", got)
	}
}

func TestHTML2MD_BoldDoesNotMatchButton(t *testing.T) {
	html := "<button>Click me</button>"
	got := htmlToMarkdown(html)
	if strings.Contains(got, "**Click me**") {
		t.Errorf("<button> should NOT be converted to bold, got: %q", got)
	}
}

func TestHTML2MD_ItalicDoesNotMatchInput(t *testing.T) {
	html := `<input type="text" value="hello">`
	got := htmlToMarkdown(html)
	if strings.Contains(got, "*hello*") {
		t.Errorf("<input> should NOT be converted to italic, got: %q", got)
	}
}

// A highlighted code block is a <pre> of per-line spans with no <code>
// child (framework/ui's CodeBlock, and every fenced block ui.Markdown
// renders). Its line breaks are the content: flattened like a text node
// the whole program came out as one line of prose.
func TestHTML2MD_PreWithoutCodeKeepsItsLines(t *testing.T) {
	in := `<pre class="fui-code-block__body" tabindex="0"><span class="line"><span class="tk-kw">func</span> main() {
</span><span class="line">	x := a &lt; b <span class="tk-com">// # not a heading</span>
</span><span class="line">}</span></pre>`
	got := htmlToMarkdown(in)
	want := "````\nfunc main() {\n\tx := a < b // # not a heading\n}\n````"
	if got != want {
		t.Errorf("a <pre> without <code> lost its lines:\ngot:  %q\nwant: %q", got, want)
	}
	// One line is flowing text, as before: a diff viewer's per-line
	// <pre> does not become a fence a line.
	if got := htmlToMarkdown(`<div><pre>only line</pre></div>`); got != "only line" {
		t.Errorf("a one-line <pre> should stay text, got %q", got)
	}
}

// A link or an image inside a table cell stays one: the cell escaping
// ran over the already-built markdown and wrote \[Alice\]\(/u/1\).
func TestHTML2MD_TableCellKeepsLinks(t *testing.T) {
	in := `<table><tr><th>Name</th><th>Pic</th></tr>` +
		`<tr><td><a href="/u/1?a=1&amp;b=2|3"><span>Al|ice</span></a> [x](/evil)</td>` +
		`<td><img src="/p.png" alt="P"> one<br>two</td></tr></table>`
	got := htmlToMarkdown(in)
	want := "| Name | Pic |\n| --- | --- |\n" +
		`| [Al\|ice](/u/1?a=1&b=2%7C3) \[x\]\(/evil\) | ![P](/p.png) one two |`
	if got != want {
		t.Errorf("table cell links:\ngot:  %q\nwant: %q", got, want)
	}
}

// A description list's term and description are two elements with
// nothing between them: stripped to text they ran together
// ("NameAlice"), which is what a record's detail page read as.
func TestHTML2MD_DescriptionListSeparatesTermAndValue(t *testing.T) {
	in := `<dl><div><dt class="l">Name</dt><dd class="v">Alice</dd></div><div><dt>Email</dt> <dd>a@b.c</dd></div></dl>`
	got := htmlToMarkdown(in)
	want := "Name: Alice\n\nEmail: a@b.c"
	if got != want {
		t.Errorf("description list:\ngot:  %q\nwant: %q", got, want)
	}
}

// <link> is not a list item.
func TestHTML2MD_LinkTagIsNotAListItem(t *testing.T) {
	if got := htmlToMarkdown(`<p>one</p><link rel="preload" href="/x"><p>two</p>`); got != "one\n\ntwo" {
		t.Errorf("a <link> became a bullet: %q", got)
	}
}

// An image inside a link inside a cell: the link was parked with the
// image's slot in its text, and one restore pass left the slot itself,
// two NUL bytes and an index, in the row: | [\x00a0\x00](/users/7) |.
func TestHTML2MD_TableCellLinkedImage(t *testing.T) {
	in := `<table><tr><th>User</th></tr>` +
		`<tr><td><a href="/users/7"><img alt="avatar" src="/a/7.png"></a></td></tr></table>`
	got := htmlToMarkdown(in)
	want := "| User |\n| --- |\n| [![avatar](/a/7.png)](/users/7) |"
	if got != want {
		t.Errorf("linked image in a cell:\ngot:  %q\nwant: %q", got, want)
	}
	// A NUL in the page is no slot: it cannot name a parked link.
	if got := htmlToMarkdown("<table><tr><td><a href=\"/x\">a\x00a0\x00</a></td></tr></table>"); strings.Contains(got, "\x00") {
		t.Errorf("a NUL in a cell reached the markdown: %q", got)
	}
}

// A line break inside a cell link's text separates its words, as it
// does in the rest of the cell and in a link outside a table: the
// parked text was stripped of the <br> and read "onetwo".
func TestHTML2MD_TableCellLinkBreak(t *testing.T) {
	in := `<table><tr><th>A</th></tr><tr><td><a href="/a">one<br>two</a></td></tr></table>`
	got := htmlToMarkdown(in)
	want := "| A |\n| --- |\n| [one two](/a) |"
	if got != want {
		t.Errorf("break in a cell link:\ngot:  %q\nwant: %q", got, want)
	}
}

// Inline code's angle brackets were parked as \x00lt\x00 and \x00gt\x00,
// which share their NULs with the link and fence slots: code reading
// <a1> in a cell formed a false link slot and came out "\x00ltgt\x00",
// and <f0> next to a fenced block pasted that block a second time.
func TestHTML2MD_CodeBracketsAreNoSlot(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{`<table><tr><td><code>&lt;a1&gt;</code></td></tr></table>`, "| `<a1>` |\n| --- |"},
		{`<table><tr><td><a href="/q">l</a> <code>&lt;a0&gt;</code></td></tr></table>`, "| [l](/q) `<a0>` |\n| --- |"},
		{"<pre><code>x\ny</code></pre><p><code>&lt;f0&gt;</code> <code>&lt;f9&gt;</code></p>", "````\nx\ny\n````\n\n\n`<f0>` `<f9>`"},
	} {
		if got := htmlToMarkdown(tc.in); got != tc.want {
			t.Errorf("%s:\ngot:  %q\nwant: %q", tc.in, got, tc.want)
		}
	}
}

// An image's alt is attribute text, not markup: a <br> written in it is
// literal, as decoded text elsewhere keeps it (&lt;br>). In a cell it
// read "one two", and outside a table the break pass split the alt
// across two lines.
func TestHTML2MD_ImageAltBreakIsText(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{`<table><tr><td><img alt="one&lt;br&gt;two" src="/x.png"></td></tr></table>`, "| ![one&lt;br>two](/x.png) |\n| --- |"},
		{`<p><img alt="one&lt;br&gt;two" src="/x.png"></p>`, "![one&lt;br>two](/x.png)"},
		{`<p><img src="/x.png" alt="a&lt;b&gt;c"></p>`, "![a&lt;b>c](/x.png)"},
	} {
		if got := htmlToMarkdown(tc.in); got != tc.want {
			t.Errorf("%s:\ngot:  %q\nwant: %q", tc.in, got, tc.want)
		}
	}
}

// An alt's control-byte entities decode after the document's control
// scrub ran, so &#2; and &#3; became the parked-bracket markers the final
// pass turns into < and >, and &#1; a slot close. The decoded alt is
// scrubbed too.
func TestHTML2MD_ImageAltControlEntities(t *testing.T) {
	got := htmlToMarkdown(`<p><img src="/x.png" alt="a&#2;script&#3;b&#1;c"></p>`)
	if want := "![ascriptbc](/x.png)"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// A multi-line <pre> in a table cell was parked as a fence slot that
// mdTableCell never saw, and the fence came back, newlines and all, in
// the middle of the pipe row. A cell's code block is one code span now.
func TestHTML2MD_TableCellCodeBlock(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"<table><tr><th>C</th></tr><tr><td><pre>line1\nline2</pre></td></tr></table>",
			"| C |\n| --- |\n| `line1 line2` |"},
		{"<table><tr><th>C</th><th>D</th></tr><tr><td><pre><code>a | b\n&lt;i&gt;x&lt;/i&gt; `y`</code></pre></td><td>z</td></tr></table>",
			"| C | D |\n| --- | --- |\n| `` a \\| b <i>x</i> `y` `` | z |"},
	} {
		if got := htmlToMarkdown(tc.in); got != tc.want {
			t.Errorf("got  %q\nwant %q", got, tc.want)
		}
	}
	// CommonMark strips one space from each end of a span that starts and
	// ends with one, so code with its own boundary spaces is padded.
	for _, tc := range []struct{ in, want string }{
		{"<table><tr><th>C</th></tr><tr><td><pre> a\n b </pre></td></tr></table>",
			"| C |\n| --- |\n| `  a  b  ` |"},
		{"<p><code> x </code></p>", "`  x  `"},
		{"<p><code> x</code></p>", "` x`"},
		{"<p><code>   </code></p>", "`   `"},
	} {
		if got := htmlToMarkdown(tc.in); got != tc.want {
			t.Errorf("got  %q\nwant %q", got, tc.want)
		}
	}
	// Outside a table the block is still a fence.
	if got := htmlToMarkdown("<p>x</p><pre>a\nb</pre>"); !strings.Contains(got, "````\na\nb\n````") {
		t.Errorf("a code block outside a table lost its fence: %q", got)
	}
}

// A chart's per-bar <title> tooltip repeats the value and label it draws as
// <text>; keeping both and stripping the tags read "Open: 4" + "4" + "Open"
// as "Open: 44Open", a value ten times too large.
func TestHTML2MDChartTitlesDropped(t *testing.T) {
	chart := `<figure><svg viewBox="0 0 10 10">` +
		`<rect><title>Open: 4</title></rect><text>4</text><text><tspan>Open</tspan></text>` +
		`<rect><title>In progress: 2</title></rect><text>2</text><text><tspan>In</tspan><tspan>progress</tspan></text>` +
		`</svg></figure>`
	got := htmlToMarkdown(chart)
	if got != "4 Open 2 In progress" {
		t.Errorf("chart markdown = %q, want %q", got, "4 Open 2 In progress")
	}
	// Chart and icon in the same document: dropChartTitles must inspect each
	// <svg> on its own rather than stripping every <title> once <text> appears.
	mixed := htmlToMarkdown(chart + `<p>Close<svg><title>Close dialog</title><path d="M0 0"/></svg></p>`)
	if !strings.Contains(mixed, "Close dialog") {
		t.Errorf("icon <title> dropped when a chart <svg> with <text> shares the page: %q", mixed)
	}
	if strings.Contains(mixed, "Open: 4") {
		t.Errorf("chart <title> leaked alongside icon <svg>: %q", mixed)
	}
}

// Options, key caps and buttons sit side by side with no whitespace in
// their markup; their text must not run together once the tags go.
func TestHTML2MDSeparatesAdjacentRuns(t *testing.T) {
	for input, want := range map[string]string{
		`<select><option>All groups</option><option>Buttons</option></select>`: "All groups Buttons",
		`<kbd>⌘ K</kbd><span>9</span>`:                                         "⌘ K 9",
		`<button>Save</button><button>Cancel</button>`:                         "Save Cancel",
		`<kbd>Ctrl</kbd>+<kbd>K</kbd>`:                                         `Ctrl\+K`, // the converter escapes a text node that opens with +
		`<p>Press <kbd>Esc</kbd>.</p>`:                                         "Press Esc.",
		`<span>Mark</span><span>down</span>`:                                   "Markdown",
		`<button>Go</button><a href="/next">Next</a>`:                          "Go [Next](/next)",
		`<a href="/a">A</a><a href="/b">B</a>`:                                 "[A](/a) [B](/b)",
		`<a href="/x">link</a>s`:                                               "[link](/x)s",
		`<div><button>Go</button></div><p>Next</p>`:                            "Go\n\nNext",
	} {
		if got := htmlToMarkdown(input); got != want {
			t.Errorf("htmlToMarkdown(%q) = %q, want %q", input, got, want)
		}
	}
}

// A one-line ui.CodeBlock is still a code sample: its single
// fui-code-block__line span is fenced, decoded once, not left as prose
// whose escaped tags read &lt;button ...
func TestHTML2MD_OneLineCodeBlockIsFenced(t *testing.T) {
	for _, in := range []string{
		`<pre class="fui-code-block__body" tabindex="0"><span class="fui-code-block__line">&lt;button type=&quot;button&quot;&gt;Save changes&lt;/button&gt;</span></pre>`,
		`<figure><pre tabindex="0"><span class="fui-code-block__line fui-code-block__line--highlight"><span class="tk-tag">&lt;button type=&quot;button&quot;&gt;</span>Save changes&lt;/button&gt;</span></pre></figure>`,
	} {
		got := htmlToMarkdown(in)
		want := "````\n<button type=\"button\">Save changes</button>\n````"
		if got != want {
			t.Errorf("one-line code block not fenced:\nin:   %s\ngot:  %q\nwant: %q", in, got, want)
		}
	}
}

// A decoded &lt; that opens no tag once read as one, swallowing the page to the next >.
func TestHTML2MD_DecodedLTKeepsRestOfPage(t *testing.T) {
	tests := []struct {
		name, html, want string
	}{
		{"lt space", "<p>or indeterminate (<code>Value</code> &lt; 0)</p><h3>Next section</h3><p>Body</p>",
			"or indeterminate (`Value` < 0)\n\n### Next section\n\nBody"},
		{"lt eq", "<p>when &lt;= 0, and Value &gt;= 0 is clamped</p><p>After</p>",
			"when <= 0, and Value >= 0 is clamped\n\nAfter"},
		{"lt digit", "<p>&lt;0-based index&gt; and &lt;1..Max&gt;</p><h2>Tail</h2>",
			"<0-based index> and <1..Max>\n\n## Tail"},
		{"numeric refs", "<p>a &#60; b &#x3e; c</p><p><em>kept</em></p>",
			"a < b > c\n\n*kept*"},
		{"tags mixed", "<div><p>x &lt; <strong>y</strong> &gt; z</p><span>&lt;b&gt;w</span></div>",
			"x < **y** \\> z\n&lt;b>w"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := htmlToMarkdown(tt.html); got != tt.want {
				t.Errorf("htmlToMarkdown(%q)\n got %q\nwant %q", tt.html, got, tt.want)
			}
		})
	}
}

// A hidden element whose end tag HTML5 implies (option, p, li, dt, dd,
// tr, td) once swallowed the rest of the page, and an upper-case
// HIDDEN or ARIA-HIDDEN slipped past the fast path.
func TestHTML2MDHiddenImpliedEndTags(t *testing.T) {
	for _, tc := range []struct{ in, want, leak string }{
		{`<select><option hidden value="">Choose…<option value="a">Alpha</select><p>After</p>`, "Alpha\n\nAfter", "Choose"},
		{`<p hidden>Draft<p>Published</p>`, "Published", "Draft"},
		{`<ul><li hidden>Gone<li>Kept</ul><p>After</p>`, "- Kept\n\nAfter", "Gone"},
		{`<dl><dt hidden>Term<dd>Value</dl><p>After</p>`, "Value", "Term"},
		{`<table><tr hidden><td>Gone<tr><td>Kept</table><p>After</p>`, "| Kept |", "Gone"},
		{`<table><tr><td hidden>Gone<td>Kept</table><p>After</p>`, "| Kept |", "Gone"},
		{`<div HIDDEN>secret</div><p>After</p>`, "After", "secret"},
		{`<p>Seen<span ARIA-HIDDEN="true">secret</span> text</p>`, "Seen text", "secret"},
	} {
		got := htmlToMarkdown(tc.in)
		if !strings.Contains(got, tc.want) || strings.Contains(got, tc.leak) {
			t.Errorf("htmlToMarkdown(%q) = %q; want %q without %q", tc.in, got, tc.want, tc.leak)
		}
		if strings.Contains(tc.in, "After") && !strings.Contains(got, "After") {
			t.Errorf("htmlToMarkdown(%q) = %q lost the rest of the page", tc.in, got)
		}
	}
}

func checkMarkdown(t *testing.T, pages map[string]string) {
	t.Helper()
	for input, want := range pages {
		if got := htmlToMarkdown(input); got != want {
			t.Errorf("htmlToMarkdown(%q)\n got %q\nwant %q", input, got, want)
		}
	}
}

// Only div and p broke the line, so the texts of two other blocks read as
// one word: "ShippingStreet", "One sectionTwo".
func TestHTML2MDBlocksBreakTheLine(t *testing.T) {
	checkMarkdown(t, map[string]string{
		`<fieldset><legend>Shipping</legend><label>Street</label></fieldset>`:                               "Shipping\nStreet",
		`<section>One</section><section>Two</section>`:                                                      "One\n\nTwo",
		`<header>Top</header><main>Body</main><footer>End</footer>`:                                         "Top\n\nBody\n\nEnd",
		`<figure><blockquote>Fast</blockquote><figcaption>Ann</figcaption></figure>`:                        "Fast\n\nAnn",
		`<blockquote>Fast and small<cite>Ann</cite></blockquote><p>Read <cite>Dune</cite>, twice.</p>`:      "Fast and small Ann\n\nRead Dune, twice.",
		`<ul><li>One</li></ul><span>After</span>`:                                                           "- One\nAfter",
		`<section>        # Deep</section>`:                                                                 `\# Deep`,
		`<h1>Plain Go<br>on disk</h1><p>Body</p>`:                                                           "# Plain Go on disk\n\nBody",
		`<table><tr><td><p>a</p><p>b</p></td><td><ul><li>c</li><li>d</li></ul></td></tr></table>`:           "| a b | c d |\n| --- | --- |",
		`<a href="/a"><h3>Auth</h3><p>Sessions</p></a><a href="/b"><article>Deploy<br>by SSH</article></a>`: "[Auth Sessions](/a)\n\n[Deploy by SSH](/b)",
	})
}

// The pattern for p also took path, picture and progress, and split the
// paragraph they stand in; the one for em took embed.
func TestHTML2MDReadsWholeTagNames(t *testing.T) {
	checkMarkdown(t, map[string]string{
		`<p>Save<svg><path d="M0 0"></path></svg> now</p>`:                             "Save now",
		`<p>Done <progress value="3" max="4">75%</progress> of it</p>`:                 "Done 75% of it",
		`<p>See <picture><img src="/a.png" alt="A"></picture> here</p>`:                "See ![A](/a.png) here",
		`<p><embed src="/x"> plain <em>loud</em></p>`:                                  "plain *loud*",
		`<table-of-contents>Top</table-of-contents><table><tr><td>a</td></tr></table>`: "Top\n| a |\n| --- |",
	})
}

// An item takes the marker of its own list, under the item that list is
// in. A bullet list inside a numbered one was numbered.
func TestHTML2MDNestedLists(t *testing.T) {
	checkMarkdown(t, map[string]string{
		`<ol><li>First<ul><li>a</li><li>b</li></ul></li><li>Second</li></ol>`:             "1. First\n   - a\n   - b\n1. Second",
		`<ul><li>First<ol><li>a</li></ol>tail</li><li>Second</li></ul>`:                   "- First\n  1. a\ntail\n- Second",
		`<ol><li>First<ol><li>a<ul><li>deep</li></ul></li></ol></li><li>Second</li></ol>`: "1. First\n   1. a\n      - deep\n1. Second",
		`<ol><li><p>First</p></li><li><div><p>Second</p></div></li></ol>`:                 "1. First\n\n1. Second",
		`<ul><li>&lt;ol&gt; is text</li></ul><li>loose</li>`:                              "- &lt;ol> is text\n- loose",
	})
}

// List indentation has a cap, so the markdown of deeply nested lists grows with the input and not with its square.
func TestHTML2MDDeepListsStaySmall(t *testing.T) {
	const depth = 4000
	h := strings.Repeat("<ul><li>x", depth) + strings.Repeat("</li></ul>", depth)
	got := htmlToMarkdown(h)
	if items := strings.Count(got, "- x"); items != depth || len(got) > 5*len(h) {
		t.Errorf("%d nested lists of %d bytes gave %d items in %d bytes", depth, len(h), items, len(got))
	}
}

// A table's caption was dropped with every other text outside its cells.
func TestHTML2MDTableCaption(t *testing.T) {
	const table, md = `<tr><th>M</th></tr><tr><td>1</td></tr></table>`, "\n\n| M |\n| --- |\n| 1 |"
	checkMarkdown(t, map[string]string{
		`<table><caption class="c">Sales <b>by month</b></caption>` + table: "Sales **by month**" + md,
		`<table><caption>| # forged</caption>` + table:                      `\| # forged` + md,
	})
}

// The run separator read entity text and pre content as words, and
// upper-case end tags skipped it.
func TestHTML2MDRunSeparatorEdges(t *testing.T) {
	for input, want := range map[string]string{
		`<select><option>Caf&eacute;</option><option>Tea</option></select>`:   "Café Tea",
		`<select><option>Tea</option><option>&Eacute;clair</option></select>`: "Tea Éclair",
		`<SELECT><OPTION>One</OPTION><OPTION>Two</OPTION></SELECT>`:           "One Two",
		`<pre><code><a href="#f">foo</a><a href="#b">bar</a></code></pre>`:    "````\nfoobar\n````",
		`<pre><code><kbd>a</kbd><kbd>b</kbd></code></pre>`:                    "````\nab\n````",
	} {
		if got := htmlToMarkdown(input); got != want {
			t.Errorf("htmlToMarkdown(%q) = %q, want %q", input, got, want)
		}
	}
}

// Decoded text must not open a processing instruction, double-encoded
// text stays encoded, and a bare < in prose eats nothing after it.
func TestHTML2MDTextNodeEdges(t *testing.T) {
	for input, want := range map[string]string{
		`<p>&lt;?xml version="1.0"?&gt;</p>`: `&lt;?xml version="1.0"?>`,
		`<p>&amp;lt;b&amp;gt; stays</p>`:     `&amp;lt;b&amp;gt; stays`,
		`<p>&amp;#124; pipe</p>`:             `&amp;#124; pipe`,
		`<p>A &amp; B</p>`:                   `A & B`,
		`<p>a < b</p><p>c > d</p>`:           "a < b\n\nc > d",
		`<p>x <3 y</p><p>Tail</p>`:           "x <3 y\n\nTail",
		`<p>a < b > c</p>`:                   "a < b > c",
		`<p><a href="/x">a < b > c</a></p>`:  "[a < b > c](/x)",
	} {
		if got := htmlToMarkdown(input); got != want {
			t.Errorf("htmlToMarkdown(%q) = %q, want %q", input, got, want)
		}
	}
}

// A raw > inside a quoted attribute does not end the tag, so the rest of
// the tag is not read as text, with or without hidden chrome on the page.
func TestHTML2MDQuotedGTInAttribute(t *testing.T) {
	for in, want := range map[string]string{
		`<p><a title="x>y" href="/p">link</a> after</p>`:                                    "[link](/p) after",
		`<p><a title="x>y" href="/p">link</a> after<span hidden>secret</span></p>`:          "[link](/p) after",
		`<p><span title="x>y">hello</span> after</p>`:                                       "hello after",
		`<p><span title="x>y">hello</span> after<span hidden>secret</span></p>`:             "hello after",
		`<h2 title="x>y">Section</h2>`:                                                      "## Section",
		`<table><tr><th>H</th></tr><tr><td><span title="x>y">cell</span></td></tr></table>`: "| H |\n| --- |\n| cell |",
		`<p><code data-x="a>b">x</code></p>`:                                                "`x`",
		`<p><img alt="a>b" src="/x.png"></p>`:                                               "![a>b](/x.png)",
		"<span title=\"a>\n# Forged\">ok</span>":                                            "ok",
	} {
		if got := htmlToMarkdown(in); got != want {
			t.Errorf("htmlToMarkdown(%q) = %q, want %q", in, got, want)
		}
	}
}

// The newline HTML drops after <pre> is dropped whether or not the page
// carries hidden chrome, which re-renders the markup.
func TestHTML2MDPreLeadingNewline(t *testing.T) {
	const want = "````\nline1\nline2\n````"
	for _, in := range []string{
		"<pre>\nline1\nline2</pre>",
		"<pre>\nline1\nline2</pre><span hidden>secret</span>",
		"<pre><code>\nline1\nline2</code></pre>",
		"<pre><code>\nline1\nline2</code></pre><span hidden>secret</span>",
	} {
		if got := htmlToMarkdown(in); got != want {
			t.Errorf("htmlToMarkdown(%q) = %q, want %q", in, got, want)
		}
	}
	for _, in := range []string{"<pre>\nonly line</pre>", "<pre>\nonly line</pre><span hidden>secret</span>"} {
		if got := htmlToMarkdown(in); got != "only line" {
			t.Errorf("htmlToMarkdown(%q) = %q, want the one line as text", in, got)
		}
	}
}
