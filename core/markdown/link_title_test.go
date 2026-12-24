package markdown

import (
	"strings"
	"testing"
	"time"
)

// A title after a link or image address is no part of the address. It was
// left in the href, so every link with one was broken.
func TestLinkTitleStaysOutOfTheAddress(t *testing.T) {
	for in, want := range map[string]string{
		`[a](https://x.y "title")`:      `<a href="https://x.y" title="title">a</a>`,
		`[a](https://x.y 'title') b`:    `<a href="https://x.y" title="title">a</a> b`,
		`[a](https://x.y (title))`:      `<a href="https://x.y" title="title">a</a>`,
		`![a](/i.png "title")`:          `<img src="/i.png" alt="a" title="title">`,
		`[![a](/i.png "in")](/l "out")`: `<a href="/l" title="out"><img src="/i.png" alt="a" title="in"></a>`,
		"[a]( /x\n  \"two\nlines\" )":   "<a href=\"/x\" title=\"two\nlines\">a</a>",
		`[a](/x_(y) "t (z)")`:           `<a href="/x_(y)" title="t (z)">a</a>`,
		`*[a](/x "2 * 3*") b*`:          `<em><a href="/x" title="2 * 3*">a</a> b</em>`,
		`[a](/x "say \"hi\" \n")`:       `<a href="/x" title="say &quot;hi&quot; \n">a</a>`,
		`[a](/x "it's <b> & c")`:        `<a href="/x" title="it&#39;s &lt;b&gt; &amp; c">a</a>`,
		`[a](my file.png "t")`:          `<a href="my file.png" title="t">a</a>`,
		`[a](/x "")`:                    `<a href="/x">a</a>`,
	} {
		if got := string(RenderHTML(in)); got != "<p>"+want+"</p>\n" {
			t.Errorf("RenderHTML(%q) = %q, want %q", in, got, want)
		}
	}
}

// What is not a complete title after an address stays in the address.
func TestLinkWithoutATitleKeepsItsAddress(t *testing.T) {
	for in, want := range map[string]string{
		`[a](/x"t")`:           `<a href="/x&quot;t&quot;">a</a>`,
		`[a](/x "a) b")`:       `<a href="/x &quot;a">a</a> b&quot;)`,
		`[a]("t")`:             `<a href="&quot;t&quot;">a</a>`,
		`[a](/x "t)`:           `<a href="/x &quot;t">a</a>`,
		`[a](/x "t" y)`:        `<a href="/x &quot;t&quot; y">a</a>`,
		`[a](/x (t(u)))`:       `<a href="/x (t(u))">a</a>`,
		`[a](my file (1))`:     `<a href="my file (1)">a</a>`,
		`[a](b) and "c" (d)`:   `<a href="b">a</a> and &quot;c&quot; (d)`,
		`[[a](/x "t](b) c")`:   `<a href="b">[a](/x &quot;t</a> c&quot;)`,
		`[[a](/x "t)](/o "u")`: `<a href="/o" title="u"><a href="/x &quot;t">a</a></a>`,
	} {
		if got := string(RenderHTML(in)); got != "<p>"+want+"</p>\n" {
			t.Errorf("RenderHTML(%q) = %q, want %q", in, got, want)
		}
	}
}

// A title does not carry a refused address past the URL policy, and cannot
// leave its attribute.
func TestMarkdown_LinkTitleKeepsTheURLPolicy(t *testing.T) {
	for in, want := range map[string]string{
		`[a](javascript:alert(1) "t")`:           `<a href="#" title="t">a</a>`,
		"[a](java\tscript:alert(1) 't')":         `<a href="#" title="t">a</a>`,
		`[a](javascript:alert(1) (t))`:           `<a href="#" title="t">a</a>`,
		`![a](javascript:alert(1) "t")`:          `<img src="#" alt="a" title="t">`,
		`![a](data:text/html,x "t")`:             `<img src="#" alt="a" title="t">`,
		`[a](/x '" onmouseover="alert(1)')`:      `<a href="/x" title="&quot; onmouseover=&quot;alert(1)">a</a>`,
		`[a](/x "\"><script>alert(1)</script>")`: `<a href="/x" title="&quot;&gt;&lt;script&gt;alert(1)&lt;/script&gt;">a</a>`,
	} {
		got := string(RenderHTML(in))
		if got != "<p>"+want+"</p>\n" {
			t.Errorf("RenderHTML(%q) = %q, want %q", in, got, want)
		}
		checkRenderedSafe(t, in, got)
	}
}

func TestMarkdown_LinkTitleScanIsLinear(t *testing.T) {
	const n = 100000
	for name, attack := range map[string]string{
		"unclosed double-quoted titles": strings.Repeat(`[a](u ")`, n),
		"unclosed titles, no paren":     strings.Repeat(`[a](u "`, n),
		"escaped quotes":                strings.Repeat(`[a](u "\"\")`, n),
		"alternating quotes":            strings.Repeat(`[a](u ")[b](u ')`, n),
		"paren titles":                  strings.Repeat(`[a](u (`, n) + strings.Repeat(")", n),
		"title then no paren":           strings.Repeat(`[a](u "t" `, n) + ")",
		"words in the address":          "[a](" + strings.Repeat("x ( ", n) + ")",
		"long blank run":                strings.Repeat(`[a](u "t"`+strings.Repeat(" ", 100)+")", n/10),
	} {
		renderWithin(t, name, attack, 5*time.Second)
	}
}
