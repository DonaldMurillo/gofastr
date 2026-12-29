package registry

import (
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	xhtml "golang.org/x/net/html"

	"github.com/DonaldMurillo/gofastr/core/render"
)

func mustInjectMarker(t *testing.T, html, name string, wantSubs ...string) string {
	t.Helper()
	got, err := injectMarker(html, name)
	if err != nil {
		t.Fatalf("injectMarker(%q, %q): %v", html, name, err)
	}
	s := string(got)
	for _, sub := range wantSubs {
		if !strings.Contains(s, sub) {
			t.Errorf("injectMarker(%q, %q) = %q, missing %q", html, name, s, sub)
		}
	}
	return s
}

func TestInjectIntoSimpleDiv(t *testing.T) {
	mustInjectMarker(t, `<div>hi</div>`, "modal", `<div data-cui-comp="modal">`)
}

func TestInjectMarkerEscapesName(t *testing.T) {
	if got := mustInjectMarker(t, `<div>hi</div>`, `modal">`); got != `<div data-cui-comp="modal&#34;&gt;">hi</div>` {
		t.Errorf("got %q", got)
	}
}

func TestInjectIntoDivWithAttrs(t *testing.T) {
	mustInjectMarker(t, `<div class="x" id="y">hi</div>`, "modal", `data-cui-comp="modal"`, `class="x"`)
}

func TestInjectIntoSelfClosingTag(t *testing.T) {
	mustInjectMarker(t, `<img src="a.png" />`, "logo", `data-cui-comp="logo"`, `/>`)
}

func TestInjectIntoSemanticTag(t *testing.T) {
	mustInjectMarker(t, `<section role="banner"><h1>Hi</h1></section>`, "page-header", `<section role="banner" data-cui-comp="page-header">`)
}

func TestInjectIntoFragmentLeadingWhitespace(t *testing.T) {
	mustInjectMarker(t, "\n\t<div>x</div>", "modal", `data-cui-comp="modal"`)
}

func TestInjectSkipsLeadingComment(t *testing.T) {
	mustInjectMarker(t, `<!-- intro --><div>x</div>`, "modal", `data-cui-comp="modal"`)
}

func TestInjectRejectsBareText(t *testing.T) {
	if _, err := injectMarker(`plain text`, "modal"); err == nil || !strings.Contains(err.Error(), "single rooted element") {
		t.Fatalf("err = %v", err)
	}
}

func TestInjectRejectsEmptyName(t *testing.T) {
	if _, err := injectMarker(`<div></div>`, ""); err == nil {
		t.Fatal("expected error on empty name")
	}
}

func TestInjectIdempotentWhenAlreadyMarked(t *testing.T) {
	in := `<div data-cui-comp="modal" class="x">hi</div>`
	if out := mustInjectMarker(t, in, "modal"); out != in || strings.Count(out, `data-cui-comp=`) != 1 {
		t.Errorf("idempotent re-injection failed: %s", out)
	}
}

func TestInjectSelfClosingPreservesSpace(t *testing.T) {
	mustInjectMarker(t, `<br />`, "spacer", " />", `data-cui-comp="spacer"`)
}

func TestInjectAttrWithEmbeddedGreaterThan(t *testing.T) {
	s := mustInjectMarker(t, `<a title="a > b">hi</a>`, "tip", `data-cui-comp="tip"`, `title="a > b"`)
	endOfOpen := strings.Index(s, `">hi</a>`)
	if endOfOpen < 0 || strings.Index(s, `data-cui-comp`) >= endOfOpen {
		t.Fatalf("marker spliced wrongly: %q", s)
	}
}

func TestInjectIgnoresAttrNameInsideQuotedValue(t *testing.T) {
	for _, in := range []string{`<div class="x data-cui-comp x">hi</div>`, `<div title="data-cui-comp inside">hi</div>`, `<div data-foo='data-cui-comp'>hi</div>`} {
		if out := mustInjectMarker(t, in, "modal"); strings.Count(out, `data-cui-comp="modal"`) != 1 {
			t.Errorf("input %q: got %s", in, out)
		}
	}
}

func TestInjectIdempotentAcrossLineBreaks(t *testing.T) {
	for _, in := range []string{
		"<div\ndata-cui-comp=\"modal\"\nclass=\"x\">hi</div>",
		"<div\rdata-cui-comp=\"modal\"\rclass=\"x\">hi</div>",
		"<div\n  data-cui-comp=\"modal\"\n  class=\"x\">hi</div>",
		"<div\r\n  data-cui-comp=\"modal\"\r\n  class=\"x\">hi</div>",
	} {
		if out := mustInjectMarker(t, in, "modal"); strings.Count(out, `data-cui-comp=`) != 1 {
			t.Errorf("input %q: got %s", in, out)
		}
	}
}

func TestInjectSkipsWhenWrappedByDifferentName(t *testing.T) {
	if out, _ := injectMarker(`<div data-cui-comp="inner">hi</div>`, "outer"); strings.Count(string(out), `data-cui-comp=`) != 1 {
		t.Errorf("got %s", out)
	}
}

func TestAttrNameMatchesRender(t *testing.T) {
	for _, tc := range []struct {
		name string
		ok   bool
	}{
		{"data-cui-scope", true}, {"aria-label", true}, {"xlink:href", true}, {"_x", true}, {"9a", true},
		{"", false}, {"onclick", false}, {"OnLoad", false}, {"a.b", false}, {`a"b`, false}, {"a b", false}, {"a=b", false}, {"é", false},
	} {
		_, injectErr := InjectAttribute(`<div></div>`, tc.name, "v")
		_, _, readErr := Attribute(`<div></div>`, tc.name)
		got := []bool{render.Attr(tc.name, "v") != "", injectErr == nil, readErr == nil}
		for i, site := range []string{"render.Attr", "InjectAttribute", "Attribute"} {
			if got[i] != tc.ok {
				t.Errorf("%s(%q) accepted=%v, want %v", site, tc.name, got[i], tc.ok)
			}
		}
	}
}

func TestInjectAttribute(t *testing.T) {
	for _, tc := range []struct{ name, html, attr, value, want, wantErr string }{
		{"basic", `<div class="x">body</div>`, "data-cui-scope", "board", `<div class="x" data-cui-scope="board">body</div>`, ""},
		{"no attributes yet", `<main></main>`, "data-cui-comp", "issuecard", `<main data-cui-comp="issuecard"></main>`, ""},
		{"self-closing keeps spacing", `<br />`, "data-cui-comp", "i", `<br data-cui-comp="i" />`, ""},
		{"self-closing tight", `<br/>`, "data-cui-comp", "i", `<br data-cui-comp="i"/>`, ""},
		{"leading comment skipped", `<!-- c --><div>x</div>`, "data-cui-scope", "b", `<!-- c --><div data-cui-scope="b">x</div>`, ""},
		{"value escaped", `<div></div>`, "title", `a"b<c>&`, `<div title="a&#34;b&lt;c&gt;&amp;"></div>`, ""},
		{"idempotent", `<div data-cui-scope="b" class="x"></div>`, "data-cui-scope", "other", `<div data-cui-scope="b" class="x"></div>`, ""},
		{"quoted mentions do not count as present", `<div class="x data-cui-scope x"></div>`, "data-cui-scope", "b", `<div class="x data-cui-scope x" data-cui-scope="b"></div>`, ""},
		{"fragment", `hello`, "data-cui-scope", "b", "", "must begin with an element open tag"},
		{"closing tag", `</div>`, "data-cui-scope", "b", "", "must begin with an element open tag"},
		{"unterminated", `<div class="x`, "data-cui-scope", "b", "", "unterminated open tag"},
		{"a name after title= is title's value", `<div title= data-cui-scope>x</div>`, "data-cui-scope", "b", `<div title= data-cui-scope data-cui-scope="b">x</div>`, ""},
		{"an empty comment before the root", `<!--><div>x</div>`, "data-cui-scope", "b", `<!--><div data-cui-scope="b">x</div>`, ""},
		{"a dash-only comment before the root", `<!---><div>x</div>`, "data-cui-scope", "b", `<!---><div data-cui-scope="b">x</div>`, ""},
		{"bad attribute name", `<div></div>`, `a"b`, "x", "", "not a valid attribute name"},
		{"unterminated comment", `<!-- never closed <div>x</div>`, "data-cui-scope", "b", "", "unterminated <!-- comment"},
		{"long fragment is cut in the error", strings.Repeat("h", 40), "data-cui-scope", "b", "", `got "` + strings.Repeat("h", 32) + `…"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := InjectAttribute(render.HTML(tc.html), tc.attr, tc.value)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("want error %q, got %v", tc.wantErr, err)
				}
				return
			}
			if err != nil || string(got) != tc.want {
				t.Fatalf("got (%q, %v), want %q", got, err, tc.want)
			}
		})
	}
}

func TestAttribute(t *testing.T) {
	for _, tc := range []struct {
		name, html, attr, wantVal string
		wantOK                    bool
		wantErr                   string
	}{
		{"double quoted", `<div data-cui-scope="board" class="x"></div>`, "data-cui-scope", "board", true, ""},
		{"single quoted", `<div data-cui-scope='board'></div>`, "data-cui-scope", "board", true, ""},
		{"unquoted", `<div data-cui-scope=board></div>`, "data-cui-scope", "board", true, ""},
		{"absent", `<div class="x"></div>`, "data-cui-scope", "", false, ""},
		{"mention in value only", `<div class="data-cui-scope" data-x="1"></div>`, "data-cui-scope", "", false, ""},
		{"prefix collision", `<div data-cui-scopey="1"></div>`, "data-cui-scope", "", false, ""},
		{"suffix collision", `<div x-data-cui-scope="1"></div>`, "data-cui-scope", "", false, ""},
		{"valueless", `<div data-cui-scope></div>`, "data-cui-scope", "", true, ""},
		{"spaces around the equals sign", `<div data-cui-scope = "board"></div>`, "data-cui-scope", "board", true, ""},
		{"form feeds around the equals sign", "<div data-cui-scope\f=\f\"board\"></div>", "data-cui-scope", "board", true, ""},
		{"upper-case name", `<div DATA-CUI-SCOPE="board"></div>`, "data-cui-scope", "board", true, ""},
		{"a long s does not fold to s", `<div data-cui-ſcope="board"></div>`, "data-cui-scope", "", false, ""},
		{"mixed-case name", `<div Data-Cui-Scope=board></div>`, "data-cui-scope", "board", true, ""},
		{"a name after title= is title's value", `<button title= aria-describedby=x></button>`, "aria-describedby", "", false, ""},
		{"after a slash", `<div/data-cui-scope="b"></div>`, "data-cui-scope", "b", true, ""},
		{"straight after a closing quote", `<div class="y"data-cui-scope="b"></div>`, "data-cui-scope", "b", true, ""},
		{"quotes inside an unquoted value", `<div data-cui-scope=a"b"></div>`, "data-cui-scope", `a"b"`, true, ""},
		{"valueless before another attribute", `<div data-cui-scope class="x"></div>`, "data-cui-scope", "", true, ""},
		{"after leading comment", `<!-- c --><div data-cui-scope="b"></div>`, "data-cui-scope", "b", true, ""},
		{"fragment", `hello`, "data-cui-scope", "", false, "must begin with an element open tag"},
		{"unterminated", `<div class="x`, "data-cui-scope", "", false, "unterminated open tag"},
		{"bad name", `<div></div>`, `a"b`, "", false, "not a valid attribute name"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v, ok, err := Attribute(render.HTML(tc.html), tc.attr)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("want error %q, got %v", tc.wantErr, err)
				}
				return
			}
			if err != nil || ok != tc.wantOK || v != tc.wantVal {
				t.Fatalf("got (%q, %t, %v), want (%q, %t)", v, ok, err, tc.wantVal, tc.wantOK)
			}
		})
	}
}

func TestAddAttributeToken(t *testing.T) {
	for _, c := range []struct{ name, html, token, want, wantErr string }{
		{"no attribute yet", `<button type="button">Save</button>`, "tip", `<button type="button" aria-describedby="tip">Save</button>`, ""},
		{"appends to an existing list", `<button aria-describedby="help">Save</button>`, "tip", `<button aria-describedby="help tip">Save</button>`, ""},
		{"single quotes and extra spaces", `<input aria-describedby=' help  err ' />`, "tip", `<input aria-describedby=' help  err tip' />`, ""},
		{"spaces around the equals sign", `<button aria-describedby = "help">Save</button>`, "tip", `<button aria-describedby = "help tip">Save</button>`, ""},
		{"a line break before an unquoted value", "<button aria-describedby=\n help>Save</button>", "tip", `<button aria-describedby="help tip">Save</button>`, ""},
		{"form feeds around the equals sign", "<button aria-describedby\f=\f\"help\">Save</button>", "tip", "<button aria-describedby\f=\f\"help tip\">Save</button>", ""},
		{"a form feed before the name", "<button\faria-describedby=\"help\">Save</button>", "tip", "<button\faria-describedby=\"help tip\">Save</button>", ""},
		{"a non-breaking space inside an id", `<button aria-describedby="help&#160;details">Save</button>`, "tip", `<button aria-describedby="help&#160;details tip">Save</button>`, ""},
		{"an id an HTML text decoder would rewrite", `<button aria-describedby="help&copy=details">Save</button>`, "tip", `<button aria-describedby="help&copy=details tip">Save</button>`, ""},
		{"a token equal to the undecoded bytes is not listed", `<button aria-describedby="t&#105;p">Save</button>`, "t&#105;p", `<button aria-describedby="t&#105;p t&amp;#105;p">Save</button>`, ""},
		{"a semicolonless reference stays literal for the duplicate check", `<button aria-describedby="help&copy=x">Save</button>`, "help&copy=x", `<button aria-describedby="help&copy=x">Save</button>`, ""},
		{"a semicolonless reference is not decoded as text", `<button aria-describedby="help&copy=x">Save</button>`, "help\u00a9=x", "<button aria-describedby=\"help&copy=x help\u00a9=x\">Save</button>", ""},
		{"already listed as character references", `<button aria-describedby="help t&#105;p">Save</button>`, "tip", `<button aria-describedby="help t&#105;p">Save</button>`, ""},
		{"quotes inside an unquoted value stay inside it", `<button aria-describedby=a"onfocus=alert(1)//"x>Save</button>`, "tip", `<button aria-describedby="a&quot;onfocus=alert(1)//&quot;x tip">Save</button>`, ""},
		{"an unquoted value ending in a quote", `<button aria-describedby=a"b">Save</button>`, "tip", `<button aria-describedby="a&quot;b&quot; tip">Save</button>`, ""},
		{"a name after title= is title's value", `<button title= aria-describedby>Save</button>`, "tip", `<button title= aria-describedby aria-describedby="tip">Save</button>`, ""},
		{"an attribute after a slash", `<button/aria-describedby="x">Save</button>`, "tip", `<button/aria-describedby="x tip">Save</button>`, ""},
		{"an attribute straight after a closing quote", `<button class="y"aria-describedby="x">Save</button>`, "tip", `<button class="y"aria-describedby="x tip">Save</button>`, ""},
		{"a slash ending an unquoted value is not a self-close", `<input class=x/>`, "tip", `<input class=x/ aria-describedby="tip">`, ""},
		{"a dangling equals sign keeps its empty value", `<button title=>Save</button>`, "tip", `<button title="" aria-describedby="tip">Save</button>`, ""},
		{"a double quote inside a single-quoted value", `<button aria-describedby='a"b'>Save</button>`, "a", `<button aria-describedby='a"b a'>Save</button>`, ""},
		{"a non-breaking space does not split an id", `<button aria-describedby="help&#160;details">Save</button>`, "help", `<button aria-describedby="help&#160;details help">Save</button>`, ""},
		{"a token that needs escaping, unquoted", `<button aria-describedby=help>Save</button>`, `a&b`, `<button aria-describedby="help a&amp;b">Save</button>`, ""},
		{"a tag name holding a quote", `<button">">Save</button>`, "tip", `<button" aria-describedby="tip">">Save</button>`, ""},
		{"a token with a form feed", "<button>x</button>", "a\fb", "", "single token"},
		{"a token with a NUL, which a browser reads as U+FFFD", "<button>x</button>", "a\x00b", "", "single token"},
		{"a long s does not fold to s", `<button aria-deſcribedby="help">Save</button>`, "tip", `<button aria-deſcribedby="help" aria-describedby="tip">Save</button>`, ""},
		{"an upper-case name", `<button ARIA-DESCRIBEDBY="help">Save</button>`, "tip", `<button ARIA-DESCRIBEDBY="help tip">Save</button>`, ""},
		{"a mixed-case name", `<button Aria-DescribedBy='help'>Save</button>`, "tip", `<button Aria-DescribedBy='help tip'>Save</button>`, ""},
		{"a bare attribute before another", `<button aria-describedby class="x">Save</button>`, "tip", `<button aria-describedby="tip" class="x">Save</button>`, ""},
		{"unquoted value", `<input aria-describedby=help class="x">`, "tip", `<input aria-describedby="help tip" class="x">`, ""},
		{"already listed", `<button aria-describedby="tip help">Save</button>`, "tip", `<button aria-describedby="tip help">Save</button>`, ""},
		{"empty value", `<button aria-describedby="">Save</button>`, "tip", `<button aria-describedby="tip">Save</button>`, ""},
		{"no value", `<button aria-describedby>Save</button>`, "tip", `<button aria-describedby="tip">Save</button>`, ""},
		{"a lookalike inside a quoted value is not the attribute", `<button title='aria-describedby="x"'>Save</button>`, "tip", `<button title='aria-describedby="x"' aria-describedby="tip">Save</button>`, ""},
		{"only the root tag", `<span><b aria-describedby="x">a</b></span>`, "tip", `<span aria-describedby="tip"><b aria-describedby="x">a</b></span>`, ""},
		{"escapes what it writes", `<button aria-describedby="a&amp;b">x</button>`, "tip", `<button aria-describedby="a&amp;b tip">x</button>`, ""},
		{"a token with a space", `<button>x</button>`, "a b", "", "single token"},
		{"text only", `Save`, "tip", "", "element open tag"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := AddAttributeToken(render.HTML(c.html), "aria-describedby", c.token)
			if c.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), c.wantErr) || string(got) != c.html {
					t.Fatalf("got (%q, %v), want input + err %q", got, err, c.wantErr)
				}
				return
			}
			if err != nil || string(got) != c.want {
				t.Fatalf("got (%q, %v), want %q", got, err, c.want)
			}
		})
	}
}

func TestAddAttributeTokenRefusesABadName(t *testing.T) {
	src := render.HTML(`<button>x</button>`)
	if got, err := AddAttributeToken(src, `a"b`, "tip"); err == nil || !strings.Contains(err.Error(), "not a valid attribute name") || got != src {
		t.Fatalf("got (%s, %v)", got, err)
	}
}

func browserAttrs(s string) (map[string]string, []string, bool) {
	z := xhtml.NewTokenizer(strings.NewReader(s))
	for {
		switch z.Next() {
		case xhtml.CommentToken:
			continue
		case xhtml.TextToken:
			if strings.TrimLeft(string(z.Raw()), " \t\n\r\f") == "" {
				continue
			}
			return nil, nil, false
		case xhtml.StartTagToken, xhtml.SelfClosingTagToken:
			m := map[string]string{}
			var order []string
			for _, a := range z.Token().Attr {
				if _, seen := m[a.Key]; !seen {
					m[a.Key], order = a.Val, append(order, a.Key)
				}
			}
			return m, order, true
		default:
			return nil, nil, false
		}
	}
}

func htmlFields(v string) []string { return strings.FieldsFunc(v, isHTMLSpaceRune) }

var spliceSeeds = []string{
	`<button>Save</button>`, `<button aria-describedby="help">Save</button>`,
	`<button aria-describedby=a"onfocus=alert(1)//"x>Save</button>`, `<button aria-describedby=a"b">Save</button>`,
	`<button title= aria-describedby>Save</button>`, `<button title= aria-describedby=x>Save</button>`,
	`<button/aria-describedby="x">Save</button>`, `<button class="y"aria-describedby="x">Save</button>`,
	`<input class=x/>`, `<button title=>Save</button>`, `<button title= >Save</button>`, `<br />`, `<br/>`,
	`<!--><div title="a>b" ARIA-DESCRIBEDBY='t&#105;p'>x</div>`, "<button aria-describedby\f=\f\"help\">Save</button>",
	`<button aria-describedby="help&copy=x">Save</button>`, `<button aria-describedby='a"b'>Save</button>`,
	`<button">">Save</button>`, `<a =x b>y</a>`, `<button aria-deſcribedby="help">Save</button>`,
	`<button ARIA-DESCRIBEDBY="help" aria-describedby="x">Save</button>`,
}

func assertUnchangedBrowserAttrs(t *testing.T, src, name string, out render.HTML, before, after map[string]string, order []string) {
	t.Helper()
	for _, k := range order {
		if k != name && after[k] != before[k] {
			t.Fatalf("AddAttributeToken(%q) = %q changed %s from %q to %q", src, out, k, before[k], after[k])
		}
	}
	for k := range after {
		if _, had := before[k]; !had && k != name {
			t.Fatalf("AddAttributeToken(%q) = %q added attribute %q", src, out, k)
		}
	}
}

func checkSpliceMatchesABrowser(t *testing.T, src, token string) {
	t.Helper()
	const name = "aria-describedby"
	if !utf8.ValidString(src) || !utf8.ValidString(token) {
		return
	}
	before, order, ok := browserAttrs(src)
	if !ok {
		return
	}
	if v, has, err := Attribute(render.HTML(src), name); err == nil {
		want, wantHas := before[name]
		if has != wantHas || (has && attrDecode(v) != want) {
			t.Fatalf("Attribute(%q) = (%q, %v), browser reads (%q, %v)", src, v, has, want, wantHas)
		}
	}
	out, err := AddAttributeToken(render.HTML(src), name, token)
	if err != nil {
		return
	}
	after, _, ok := browserAttrs(string(out))
	if !ok {
		t.Fatalf("AddAttributeToken(%q) = %q not a start tag", src, out)
	}
	assertUnchangedBrowserAttrs(t, src, name, out, before, after, order)
	want := htmlFields(before[name])
	if !slices.Contains(want, token) {
		want = append(want, token)
	}
	if got := htmlFields(after[name]); !slices.Equal(got, want) {
		t.Fatalf("AddAttributeToken(%q, %q) = %q: got %q, want %q", src, token, out, got, want)
	}
}

func TestAttributeSpliceMatchesABrowser(t *testing.T) {
	for _, src := range spliceSeeds {
		for _, token := range []string{"tip", `a&b"<`} {
			checkSpliceMatchesABrowser(t, src, token)
		}
	}
}

func FuzzAttributeSpliceMatchesABrowser(f *testing.F) {
	for _, seed := range spliceSeeds {
		f.Add(seed, "tip")
		f.Add(seed, `a&b"<`)
	}
	f.Add("<A>", "\x00")
	f.Fuzz(checkSpliceMatchesABrowser)
}

func TestAppendAttributes(t *testing.T) {
	two := map[string]string{"data-b": "2", "aria-label": `a"b`}
	for _, tc := range []struct {
		name, html string
		attrs      map[string]string
		want       string
	}{
		{"sorted and escaped", `<div class="x">b</div>`, two, `<div class="x" aria-label="a&quot;b" data-b="2">b</div>`},
		{"no attributes yet", `<main></main>`, map[string]string{"data-b": "2"}, `<main data-b="2"></main>`},
		{"self-closing keeps spacing", `<br />`, two, `<br aria-label="a&quot;b" data-b="2" />`},
		{"self-closing tight", `<br/>`, map[string]string{"data-b": "2"}, `<br data-b="2"/>`},
		{"a bare = gets an empty value first", `<div title=>x</div>`, map[string]string{"data-b": "2"}, `<div title="" data-b="2">x</div>`},
		{"nothing to add", `<div></div>`, nil, `<div></div>`},
		{"refused names add nothing", `<div></div>`, map[string]string{"onclick": "x", `a"b`: "y"}, `<div></div>`},
		{"a refused name beside a good one", `<div></div>`, map[string]string{"onclick": "x", "data-b": "2"}, `<div data-b="2"></div>`},
		{"no root element", `hello`, two, `hello`},
	} {
		if got := AppendAttributes(render.HTML(tc.html), tc.attrs); string(got) != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}
