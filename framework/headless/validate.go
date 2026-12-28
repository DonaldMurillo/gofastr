package headless

import (
	"strconv"
	"strings"
)

func hasControlBytes(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f })
}

func panicReason(prefix, reason string) {
	if reason != "" {
		panic(prefix + " — " + reason)
	}
	panic(prefix)
}

func requireNonEmpty(component, prop, val, reason string) {
	if val == "" {
		panicReason("headless: "+component+" requires "+prop, reason)
	}
}

func requireTrimmed(component, prop, val, reason string) {
	if strings.TrimSpace(val) == "" {
		panicReason("headless: "+component+" requires "+prop, reason)
	}
}

func checkNonNegative(component, prop string, n int, reason string) {
	if n < 0 {
		panicReason("headless: "+component+" "+prop+" "+strconv.Itoa(n)+" is negative", reason)
	}
}

func checkPositive(component, prop string, n int, reason string) {
	if n <= 0 {
		panicReason("headless: "+component+" "+prop+" "+strconv.Itoa(n)+" must be positive", reason)
	}
}

func checkIntRange(component, lowName, highName string, low, high int, reason string) {
	if low > high {
		panicReason("headless: "+component+" "+lowName+" "+strconv.Itoa(low)+" is above "+highName+" "+strconv.Itoa(high), reason)
	}
}

func checkPathNoQuery(component, path, reason string) {
	if path == "" {
		return
	}
	checkSameOrigin(component, "Path", path)
	if strings.ContainsAny(path, "?#") {
		panicReason("headless: "+component+" Path "+strconv.Quote(path)+" carries its own query or fragment", reason)
	}
}

func checkSelector(component, what, sel string) {
	requireNonEmpty(component, what, sel, "the observer has nothing to watch without it")
	checkNoControlBytes(component, what, sel)
	if strings.Contains(sel, "<") {
		panic("headless: " + component + " " + what + " must be a selector, not markup: " + sel)
	}
}

func checkNoControlBytes(component, what, s string) {
	if hasControlBytes(s) {
		panic("headless: " + component + " " + what + " carries a control byte — values the browser reads may not: " + s)
	}
}

func checkLabel(component, what, label string) {
	requireTrimmed(component, what, label, "a label of nothing but whitespace is a name nobody can read")
}

func checkFragmentID(component, what, id string) {
	requireNonEmpty(component, what, id, "a link to nothing is not a link")
	checkNoControlBytes(component, what, id)
	if strings.ContainsAny(id, "<>\"' #") {
		panic("headless: " + component + " " + what + " must be a bare id, not a selector or markup: " + id)
	}
}

func checkStorageKey(component, key string) {
	if strings.TrimSpace(key) == "" {
		panic("headless: " + component + " persistence key is required when persistence is asked for — an empty key writes the whole origin's state")
	}
	checkNoControlBytes(component, "persistence key", key)
}

func checkEnum(component, what, value string, allowed ...string) {
	for _, a := range allowed {
		if value == a {
			return
		}
	}
	panic("headless: " + component + " " + what + " must be one of " + strings.Join(allowed, ", ") + ", not " + value)
}

func duplicateIn(values []string) string {
	seen := make(map[string]bool, len(values))
	for _, v := range values {
		if seen[v] {
			return v
		}
		seen[v] = true
	}
	return ""
}

func checkNoDuplicateIDs(component string, ids []string) {
	if d := duplicateIn(ids); d != "" {
		panic("headless: " + component + " renders the id " + d + " twice — every reference to it now points at the first one")
	}
}
