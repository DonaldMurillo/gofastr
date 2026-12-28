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
}

var demandLoadMarkers = []demandLoadMarker{
	{"data-cui-rpc", "rpc"},
	{"data-kiln-tool", "rpc"},
	{"data-cui-fill-input", "widgethelpers"},
	{"data-cui-tick-elapsed", "widgethelpers"},
	{"data-cui-persist-storage", "widgethelpers"},
	{"data-cui-charcount-source", "widgethelpers"},
	{"data-cui-clear-on-esc", "widgethelpers"},
	{"data-cui-submit-on-enter", "widgethelpers"},
	{"data-cui-disable-when-invalid", "widgethelpers"},
	{"data-cui-computed", "computed"},
	{"data-cui-compute", "compute"},
	{"data-cui-popover-anchor", "popover"},
	{"data-cui-push", "sse"},
	{"data-hui-system-offline", "sse"},
	{"data-cui-widget", "widgets"},
	{"data-cui-open", "widgets"},
	{"data-cui-autogrow", "textarea"},
	{"data-cui-dropdown-wrap", "dropdown"},
	{"data-cui-reveal", "reveal"},
	{"data-cui-animate-signal", "animate"},
	{"data-cui-drag-dismiss", "dragdismiss"},
	{"data-cui-poll", "poll"},
	{"data-cui-vt", "transition"},
	{"data-cui-vt-kinds", "transition"},
}

var (
	demandMarkerOnce   sync.Once
	demandMarkerByAttr map[string]string
)

func demandMarkerAttrMap() map[string]string {
	demandMarkerOnce.Do(func() {
		m := make(map[string]string, len(demandLoadMarkers))
		for _, d := range demandLoadMarkers {
			m[d.Marker] = d.Module
		}
		demandMarkerByAttr = m
	})
	return demandMarkerByAttr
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

	scanDataMarkers(pageHTML, registry.BehaviorMarkerIndex(), add)
	sort.Strings(out)
	return out
}

func scanDataMarkers(pageHTML string, behByAttr map[string][]registry.BehaviorMarkerMatch, add func(string)) {
	markers := demandMarkerAttrMap()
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
