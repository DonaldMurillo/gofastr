// Package names holds the retired-name data model and the rule for which
// names the runtime check keeps.
package names

import (
	"strings"

	"github.com/DonaldMurillo/gofastr/internal/asciicase"
)

// Note is the breaking migration note that retired a name.
type Note struct {
	Version string
	Change  string
}

// Entry is one retired name and the note that retired it. Kind is
// "class" or "attr"; an attr Name with a trailing "-" retires every
// extension of it.
type Entry struct {
	Kind string
	Name string
	Note *Note
}

// Keep returns the entries the runtime check reads, in order.
func Keep(entries []Entry) []Entry {
	var kept []Entry
	classes := map[string]bool{}
	attrs := map[string]bool{}
	for _, e := range entries {
		switch e.Kind {
		case "class":
			if !kitClass(e.Name) || classes[e.Name] {
				continue
			}
			classes[e.Name] = true
		case "attr":
			lower := asciicase.Lower(e.Name)
			if !kitAttr(lower) || attrs[lower] {
				continue
			}
			attrs[lower] = true
		default:
			continue
		}
		kept = append(kept, e)
	}
	return kept
}

func kitClass(name string) bool {
	return strings.HasPrefix(name, "ui-") || strings.HasPrefix(name, "fui-") || strings.HasPrefix(name, "cui-")
}

func kitAttr(lower string) bool {
	return strings.HasPrefix(lower, "data-cui-") || strings.HasPrefix(lower, "data-fui-") || strings.HasPrefix(lower, "data-hui-")
}

// ClassMatches reports whether token is name or one of its BEM forms.
func ClassMatches(token, name string) bool {
	rest, ok := strings.CutPrefix(token, name)
	return ok && (rest == "" || IsBEMSuffix(rest))
}

// IsBEMSuffix reports whether s starts at a BEM element or modifier boundary.
func IsBEMSuffix(s string) bool {
	return strings.HasPrefix(s, "__") || strings.HasPrefix(s, "--")
}
