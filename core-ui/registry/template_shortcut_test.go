package registry

import "testing"

var templatePages = []string{
	``,
	`<`,
	`<template`,
	`<p>a < b</p><i data-cui-comp="c"></i>`,
	`<TeMpLaTe data-x=">"><i data-cui-comp="a"></i></template>`,
	`<!-- <template> --><i data-cui-comp="c"></i>`,
	`</template><i data-cui-comp="c"></i>`,
	`<<template><i data-cui-comp="a"></i>`,
	`<p title="<template>"></p>`,
}

// opensTemplate answers the shortcut's question the slow way.
func opensTemplate(html string) bool {
	for i := indexTemplateTag(html, 0); i >= 0; i = indexTemplateTag(html, i+1) {
		if html[i+1] != '/' {
			return true
		}
	}
	return false
}

// ScanSplit runs on every finished page. A page with no template skips
// the tag walk, and that shortcut must never miss a template the walk
// would have found: its markers would count as rendered.
func TestTemplateShortcutMissesNoTemplate(t *testing.T) {
	for _, html := range templatePages {
		if opensTemplate(html) && !mayHoldTemplate(html) {
			t.Errorf("%q opens a template and the shortcut skipped it", html)
		}
	}
	for _, i := range []int{3, 6} {
		page := templatePages[i]
		scan := testing.AllocsPerRun(20, func() { scanNames(page, nil) })
		if split := testing.AllocsPerRun(20, func() { ScanSplit(page) }); split > scan {
			t.Errorf("%q opens no template and was still split: %v allocations, %v to scan it", page, split, scan)
		}
	}
}

func FuzzTemplateShortcut(f *testing.F) {
	for _, html := range templatePages {
		f.Add(html)
	}
	f.Fuzz(func(t *testing.T, html string) {
		if opensTemplate(html) && !mayHoldTemplate(html) {
			t.Fatalf("%q opens a template and the shortcut skipped it", html)
		}
	})
}
