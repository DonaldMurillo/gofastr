// Package names holds the repo analyzer vocabulary and parses allow markers
// without importing go/analysis.
package names

import (
	"regexp"
	"slices"
	"strings"
	"sync"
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

var marker = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^(?://|/\*)\s*gofastr:allow(-file)?\(([^)]*)\)([^\n]*)`)
})

// Marker is a parsed directive; the caller validates it and picks its lines.
type Marker struct {
	File   bool
	Rules  []string
	Reason string
}

// ParseMarker recognizes a directive at the start of a comment token.
func ParseMarker(comment string) (Marker, bool) {
	m := marker().FindStringSubmatch(comment)
	if m == nil {
		return Marker{}, false
	}
	reason := strings.TrimSpace(m[3])
	if strings.HasPrefix(comment, "/*") {
		reason = strings.TrimSuffix(reason, "*/")
	}
	reason = strings.TrimLeftFunc(reason, func(r rune) bool {
		return unicode.IsSpace(r) || strings.ContainsRune("-—:", r)
	})
	out := Marker{
		File:   m[1] != "",
		Reason: strings.TrimSpace(reason),
	}
	for _, rule := range SplitRuleList(m[2]) {
		if rule = strings.TrimSpace(rule); rule != "" {
			out.Rules = append(out.Rules, rule)
		}
	}
	return out, true
}
