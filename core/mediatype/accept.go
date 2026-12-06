// Package mediatype recognizes HTTP media types without imposing strict parsing.
package mediatype

import (
	"iter"
	"net/http"
	"slices"
	"strings"
)

// AcceptsAny matches lowercase types against a permissive, comma-separated
// Accept field. It ignores parameters, including quality and quoted values.
func AcceptsAny(field string, types ...string) bool {
	for mediaRange := range acceptRanges(field, false) {
		mediaType, _, _ := strings.Cut(mediaRange, ";")
		if slices.Contains(types, Fold(strings.TrimSpace(mediaType))) {
			return true
		}
	}
	return false
}

// AcceptsAnyHeader applies AcceptsAny to every nonblank Accept field line.
// present reports whether the header contains a nonblank Accept field line.
func AcceptsAnyHeader(header http.Header, types ...string) (matches, present bool) {
	for _, field := range header.Values("Accept") {
		if strings.TrimSpace(field) == "" {
			continue
		}
		present = true
		if AcceptsAny(field, types...) {
			return true, true
		}
	}
	return false, present
}

// AcceptRanges splits an Accept field on commas outside quoted parameters.
func AcceptRanges(field string) iter.Seq[string] {
	return acceptRanges(field, true)
}

func acceptRanges(field string, honorQuotes bool) iter.Seq[string] {
	return func(yield func(string) bool) {
		start, quoted := 0, false
		for i := 0; i < len(field); i++ {
			switch field[i] {
			case '\\':
				if quoted {
					i++
				}
			case '"':
				if honorQuotes {
					quoted = !quoted
				}
			case ',':
				if quoted {
					continue
				}
				if !yield(field[start:i]) {
					return
				}
				start = i + 1
			}
		}
		yield(field[start:])
	}
}
