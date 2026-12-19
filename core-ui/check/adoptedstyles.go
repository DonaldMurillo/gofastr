package check

import (
	"path/filepath"
	"regexp"
	"strings"
)

var (
	reNewCSSStyleSheet   = regexp.MustCompile(`\bnew\s+CSSStyleSheet\b`)
	reReplaceSyncCall    = regexp.MustCompile(`\.\s*replaceSync\s*\(`)
	reAdoptedStyleSheets = regexp.MustCompile(`\.\s*adoptedStyleSheets\b`)
)

const adoptedSinkFix = "; Constructable Stylesheets bypass HTML style-src element checks and must stay confined to _adoptPartialCSS in core-ui/runtime/frag/nav.js (which slices only server-framed X-Gofastr-CSS bytes before HTML parsing)"

// LintAdoptedStylesSinks checks runtime/adopted-css-is-single-sink.
func LintAdoptedStylesSinks(roots ...string) (*Result, error) {
	res := &Result{}
	files, err := loadJSSources(roots...)
	if err != nil {
		return nil, err
	}
	for _, f := range files {
		checkAdoptedStylesFile(f, res)
	}
	return res, nil
}

func checkAdoptedStylesFile(f jsSource, res *Result) {
	norm := filepath.ToSlash(filepath.Clean(f.Path))
	isOwner := norm == "core-ui/runtime/frag/nav.js" || strings.HasSuffix(norm, "/core-ui/runtime/frag/nav.js")

	checkAdoptedSinkOccurrences(res, f, isOwner, reNewCSSStyleSheet.FindAllStringIndex(f.Blank, -1), 1,
		"new CSSStyleSheet() outside the single audited adoption helper",
		"more than one new CSSStyleSheet() in core-ui/runtime/frag/nav.js")
	checkAdoptedSinkOccurrences(res, f, isOwner, reReplaceSyncCall.FindAllStringIndex(f.Blank, -1), 1,
		".replaceSync() outside the single audited adoption helper",
		"more than one .replaceSync() in core-ui/runtime/frag/nav.js")
	checkAdoptedSinkOccurrences(res, f, isOwner, reAdoptedStyleSheets.FindAllStringIndex(f.Blank, -1), 2,
		".adoptedStyleSheets outside the single audited adoption helper",
		"extra .adoptedStyleSheets access in core-ui/runtime/frag/nav.js")

	for _, lit := range jsStringLiterals(f.Code) {
		if strings.Contains(strings.ToLower(lit.text), "data-cui-css") {
			res.add(f.Path, f.lineOf(lit.pos), "[adopted-styles-sink] DOM-carried data-cui-css attribute is forbidden; inline navigation CSS must stay header-framed via X-Gofastr-CSS before HTML parsing")
		}
	}
}

func checkAdoptedSinkOccurrences(res *Result, f jsSource, isOwner bool, locs [][]int, maxAllowed int, outsideMsg, overCapMsg string) {
	if !isOwner {
		for _, loc := range locs {
			res.add(f.Path, f.lineOf(loc[0]), "[adopted-styles-sink] "+outsideMsg+adoptedSinkFix)
		}
		return
	}
	if len(locs) <= maxAllowed {
		return
	}
	for _, loc := range locs[maxAllowed:] {
		res.add(f.Path, f.lineOf(loc[0]), "[adopted-styles-sink] "+overCapMsg+adoptedSinkFix)
	}
}
