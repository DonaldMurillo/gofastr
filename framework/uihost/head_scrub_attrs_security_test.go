package uihost

import "testing"

// The head scrub read a link's rel and href with a regex that also
// matched text inside another attribute's quoted value, so a fake
// `rel=icon href=''` hidden in data-* hid the real rel or href. And it
// stripped handlers and autofocus only after a space or a slash, while a
// browser also starts a new attribute right after a closing quote.

var headScrubAttrBypass = []struct {
	name, payload, forbidden string
}{
	{"preload-hidden-behind-fake-rel", `<link data-note=" rel=icon href='' " rel="preload" as="image" href="/hero.jpg">`, `rel="preload"`},
	{"preload-hidden-single-quotes", `<link data-note=' rel=icon ' rel='preload' href='/a.js'>`, `rel='preload'`},
	{"modulepreload-uppercase", `<link data-x=" rel=icon " REL="ModulePreload" href="/m.js">`, `modulepreload`},
	{"unsafe-href-behind-fake-href", `<link data-n=" href='' " rel="stylesheet" href="javascript:alert(1)">`, `javascript:`},
	{"handler-after-closing-quote", `<link rel="stylesheet"onload="alert(1)" href="/a.css">`, `onload=`},
	{"handler-after-single-quote", `<meta name='x'onfocus='alert(1)'>`, `onfocus=`},
	{"autofocus-after-closing-quote", `<meta name="x"autofocus>`, `autofocus`},
	{"unclosed-script-src", `<script src="/evil.js">`, `/evil.js`},
	{"unclosed-script-inline", `<script>alert(1)`, `alert(1)`},
	{"script-closing-tag-attrs", `<script>alert(1)</script x>`, `alert(1)`},
	{"quoted-gt-in-link-preload", `<link data-x=">" rel="preload" as="script" href="https://evil.example/x.js">`, `evil.example`},
	{"quoted-gt-in-meta-refresh", `<meta data-x=">" http-equiv="refresh" content="0;url=https://evil.example">`, `evil.example`},
	{"charref-meta-refresh-dec", `<meta http-equiv="&#114;efresh" content="0;url=https://evil.example">`, `evil.example`},
	{"charref-meta-refresh-hex", `<meta http-equiv="&#x72;efresh" content="0;url=https://evil.example">`, `evil.example`},
	{"meta-csp-blocked", `<meta http-equiv="Content-Security-Policy" content="default-src *">`, `content-security-policy`},
	{"meta-set-cookie-blocked", `<meta http-equiv="&#115;et-cookie" content="a=1">`, `set-cookie`},
	{"self-closing-template", `<template/><link rel="stylesheet" href="https://evil.example/x.css">`, `evil.example`},
	{"nested-self-closing-template", `<template><template/><link rel="stylesheet" href="https://evil.example/x.css"></template><link rel="stylesheet" href="https://evil.example/after.css">`, `evil.example`},
	{"self-closing-style", `<style/><link rel="stylesheet" href="https://evil.example/x.css">`, `evil.example`},
	{"self-closing-noscript", `<noscript/><link rel="stylesheet" href="https://evil.example/x.css">`, `evil.example`},
	{"self-closing-title", `<title/><link rel="stylesheet" href="https://evil.example/x.css">`, `evil.example`},
}

func TestHeadScrubReadsRealAttributesOnly(t *testing.T) {
	for _, tc := range headScrubAttrBypass {
		t.Run(tc.name, func(t *testing.T) {
			assertHeadScrubKeepsOut(t, tc.payload, tc.forbidden, "text inside another attribute, or an attribute after a closing quote, slipped past")
		})
	}
}

// TestHeadScrubKeepsSafeLinks: reading real attributes must not drop a
// safe link, including one whose data-* text mentions preload.
func TestHeadScrubKeepsSafeLinks(t *testing.T) {
	for _, keep := range []string{
		`<link rel="icon" href="/favicon.png">`,
		`<link data-note="rel=preload" rel="stylesheet" href="/a.css">`,
		`<link rel="alternate" hreflang="es" href="https://example.com/es/">`,
		`<link rel="manifest" href="/app.webmanifest">`,
	} {
		if got := stripInlineScripts(keep); got != keep {
			t.Errorf("a safe link was changed:\n in: %s\nout: %s", keep, got)
		}
	}
}
