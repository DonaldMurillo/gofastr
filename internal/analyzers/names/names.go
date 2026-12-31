// Package names holds the repo analyzer vocabulary and parses allow markers
// without importing go/analysis.
package names

import (
	"github.com/DonaldMurillo/gofastr/core/lazyre"
	"slices"
	"strings"
	"unicode"
)

// Analyzers is every repo analyzer the vettool registers, by the name a
// marker uses: //gofastr:allow(<name>) <why>.
var Analyzers = []string{
	"asciifold",
	"bareduration",
	"callbackunderlock",
	"clienttimeout",
	"compositekey",
	"credfetch",
	"deferreset",
	"controlbytes",
	"discardeddecode",
	"discardederr",
	"discardmutator",
	"divlimit",
	"embedskip",
	"emitident",
	"emptyerrbranch",
	"errleak",
	"fieldtypeswitch",
	"fixedtmp",
	"floatnum",
	"fmtformat",
	"growmap",
	"intwrap",
	"iounderlock",
	"keytrim",
	"laxcoerce",
	"laxenvelope",
	"layoutfunc",
	"mapwriter",
	"negdur",
	"nonfinite",
	"nowritedeadline",
	"nullarray",
	"optzero",
	"poisonedconn",
	"nowaitdelay",
	"nostore",
	"quoteident",
	"rawtext",
	"recovercallback",
	"recoverlog",
	"reflectset",
	"reqparamlimit",
	"sanitizefix",
	"resolvedial",
	"retainwrite",
	"rootread",
	"rootwrite",
	"secretcompare",
	"settlectx",
	"setupexit",
	"siblingresult",
	"silentskip",
	"textbind",
	"tightenshared",
	"timestampid",
	"unboundedbody",
	"unboundedresp",
	"unrechecked",
	"unseated",
	"worldreadable",
	"wrapwriter",

	"recoverwrite",
	"statusrange",
	"doublewrite",
	"listheader",
	"authpresence",
	"fanoutreq",
	"multipartparse",
	"ratelimitkey",
	"rsakeysize",

	"hookedread",

	"combinedparse",
	"guardbypass",
	"nilmapwrite",
	"readscopebuilder",
	"txmultiwrite",
	"atomicwrite",
	"wireomitempty",
	"wallclockdate",
	"globalstate",
}

// Lints is every source lint outside the vettool that honours the same
// marker spelling.
var Lints = []string{
	"layerprefix",
	"runtimeprose",
}

// Known reports whether name is in Analyzers or Lints.
func Known(name string) bool {
	return slices.Contains(Analyzers, name) || slices.Contains(Lints, name)
}

// SplitRuleList splits a marker's rule list on commas, spaces and tabs.
func SplitRuleList(list string) []string {
	return strings.FieldsFunc(list, func(r rune) bool {
		return r == ',' || r == ' ' || r == '\t'
	})
}

var (
	marker    = lazyre.Pattern{Expr: `^(?://|/\*)\s*gofastr:allow(?:-(file|block|begin|end))?\(([^)]*)\)([^\n]*)`}
	endMarker = lazyre.Pattern{Expr: `^(?://|/\*)\s*gofastr:allow-end(?:\s+([^\n]*)|\*/|\s*$)`}
)

// Marker is a parsed directive; the caller validates it and picks its lines.
type Marker struct {
	File   bool
	Block  bool
	Begin  bool
	End    bool
	Rules  []string
	Reason string
}

// LineScoped reports whether m is a plain line-level `gofastr:allow(...)` directive.
func (m Marker) LineScoped() bool { return !m.File && !m.Block && !m.Begin && !m.End }

// DirectiveName returns the canonical directive prefix without leading comment tokens.
func (m Marker) DirectiveName() string {
	switch {
	case m.File:
		return "gofastr:allow-file"
	case m.Block:
		return "gofastr:allow-block"
	case m.Begin:
		return "gofastr:allow-begin"
	case m.End:
		return "gofastr:allow-end"
	default:
		return "gofastr:allow"
	}
}

// ParseMarker recognizes a directive at the start of a comment token.
func ParseMarker(comment string) (Marker, bool) {
	if m := marker.FindStringSubmatch(comment); m != nil {
		out := Marker{
			File:   m[1] == "file",
			Block:  m[1] == "block",
			Begin:  m[1] == "begin",
			End:    m[1] == "end",
			Reason: cleanMarkerReason(comment, m[3]),
		}
		for _, rule := range SplitRuleList(m[2]) {
			if rule = strings.TrimSpace(rule); rule != "" {
				out.Rules = append(out.Rules, rule)
			}
		}
		return out, true
	}
	if m := endMarker.FindStringSubmatch(comment); m != nil {
		return Marker{
			End:    true,
			Reason: cleanMarkerReason(comment, m[1]),
		}, true
	}
	return Marker{}, false
}

func cleanMarkerReason(comment, raw string) string {
	reason := strings.TrimSpace(raw)
	if strings.HasPrefix(comment, "/*") {
		reason = strings.TrimSuffix(reason, "*/")
	}
	reason = strings.TrimLeftFunc(reason, func(r rune) bool {
		return unicode.IsSpace(r) || strings.ContainsRune("-—:", r)
	})
	return strings.TrimSpace(reason)
}
