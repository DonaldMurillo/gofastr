package runtime

import (
	"sort"
	"strings"
	"sync"

	"github.com/DonaldMurillo/gofastr/core-ui/registry"
)

type demandLoadMarker struct {
	Marker string
	Module string
	Lazy   registry.LazyClass
}

var demandLoadMarkers = []demandLoadMarker{
	{"data-cui-rpc", "rpc", ""},
	{"data-kiln-tool", "rpc", ""},
	{"data-cui-fill-input", "widgethelpers", ""},
	{"data-cui-tick-elapsed", "widgethelpers", registry.LazyIdle},
	{"data-cui-persist-storage", "widgethelpers", registry.LazyIdle},
	{"data-cui-charcount-source", "widgethelpers", registry.LazyIdle},
	{"data-cui-clear-on-esc", "widgethelpers", ""},
	{"data-cui-submit-on-enter", "widgethelpers", ""},
	{"data-cui-disable-when-invalid", "widgethelpers", registry.LazyIdle},
	{"data-cui-computed", "computed", registry.LazyIdle},
	{"data-cui-compute", "compute", ""},
	{"data-cui-popover-anchor", "popover", ""},
	{"data-cui-push", "sse", ""},
	{"data-hui-system-offline", "sse", ""},
	{"data-cui-widget", "widgets", ""},
	{"data-cui-open", "widgets", ""},
	{"data-cui-autogrow", "textarea", registry.LazyIdle},
	{"data-cui-dropdown-wrap", "dropdown", ""},
	{"data-cui-reveal", "reveal", registry.LazyIdle},
	{"data-cui-animate-signal", "animate", ""},
	{"data-cui-drag-dismiss", "dragdismiss", ""},
	{"data-cui-poll", "poll", ""},
	{"data-cui-vt", "transition", ""},
	{"data-cui-vt-kinds", "transition", ""},
}

var (
	demandMarkerOnce   sync.Once
	demandMarkerByAttr map[string]string
	lazyMarkerByAttr   map[string]string
)

func demandMarkerAttrMaps() (load, lazy map[string]string) {
	demandMarkerOnce.Do(func() {
		demandMarkerByAttr = make(map[string]string, len(demandLoadMarkers))
		lazyMarkerByAttr = map[string]string{}
		for _, d := range demandLoadMarkers {
			demandMarkerByAttr[d.Marker] = d.Module
			if d.Lazy != "" {
				lazyMarkerByAttr[d.Marker] = string(d.Lazy)
			}
		}
	})
	return demandMarkerByAttr, lazyMarkerByAttr
}

// NeededModules returns the sorted demand modules whose markers appear in pageHTML, with their requirements.
func NeededModules(pageHTML string) []string {
	seen := make(map[string]bool, 8)
	out := make([]string, 0, 8)
	var add func(name string)
	add = func(name string) {
		if seen[name] {
			return
		}
		seen[name] = true
		if e, ok := registry.LookupBehavior(name); ok {
			for _, r := range e.Requires {
				add(r)
			}
		}
		out = append(out, name)
	}

	load, _ := demandMarkerAttrMaps()
	scanDataMarkers(pageHTML, load, registry.BehaviorMarkerIndex(), add)
	sort.Strings(out)
	return out
}

// LazyClassOf returns the strictest class a control in html needs, or "" when all can wait for lazy.js.
func LazyClassOf(html string) registry.LazyClass {
	seen := map[string]bool{}
	_, lazy := demandMarkerAttrMaps()
	scanDataMarkers(html, lazy, registry.LazyIndex(), func(class string) { seen[class] = true })
	for _, class := range []registry.LazyClass{registry.LazyEager, registry.LazyIdle} {
		if seen[string(class)] {
			return class
		}
	}
	return ""
}

func scanDataMarkers(pageHTML string, markers map[string]string, behByAttr map[string][]registry.BehaviorMarkerMatch, add func(string)) {
	for pos := 0; pos < len(pageHTML); {
		rel := strings.Index(pageHTML[pos:], "data-")
		if rel < 0 {
			return
		}
		start := pos + rel
		end := start + len("data-")
		for end < len(pageHTML) && isDataAttrByte(pageHTML[end]) {
			end++
		}
		attr := pageHTML[start:end]
		if mod, ok := markers[attr]; ok && isMarkerBoundary(pageHTML, end) {
			add(mod)
		}
		if targets := behByAttr[attr]; len(targets) > 0 {
			matchBehaviorTargets(pageHTML, start, end, targets, add)
		}
		pos = end
	}
}

func matchBehaviorTargets(pageHTML string, start, end int, targets []registry.BehaviorMarkerMatch, add func(string)) {
	for _, t := range targets {
		if len(t.Sub) == end-start {
			if isMarkerBoundary(pageHTML, end) {
				add(t.Name)
			}
			continue
		}
		if strings.HasPrefix(pageHTML[start:], t.Sub) && isMarkerBoundary(pageHTML, start+len(t.Sub)) {
			add(t.Name)
		}
	}
}

func isDataAttrByte(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || (c >= 'A' && c <= 'Z')
}

func isMarkerBoundary(pageHTML string, end int) bool {
	if end >= len(pageHTML) {
		return true
	}
	switch pageHTML[end] {
	case '=', '>', '/', '"', '\'', ' ', '\t', '\n', '\r':
		return true
	}
	return false
}

// DemandLoadModuleNames returns the sorted modules the demand-load table names.
func DemandLoadModuleNames() []string {
	seen := map[string]bool{}
	for _, m := range demandLoadMarkers {
		seen[m.Module] = true
	}
	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
