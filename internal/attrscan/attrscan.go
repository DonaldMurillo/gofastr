// Package attrscan finds data-cui-* attribute values in rendered HTML
// with a byte scan instead of a regexp.
package attrscan

import (
	"iter"
	"strings"
)

const prefix = "data-cui-"

// Values yields, in document order, the value of every attribute named
// "data-cui-"+n (n one of names, tried in order) the way the regexp
//
//	[\s/]data-cui-(?:name1|name2|…)="(<valid>+)"   (closed)
//	[\s/]data-cui-(?:name1|name2|…)="(<valid>+)    (not closed)
//
// does under FindAllStringSubmatch. valid must refuse '"'.
func Values(html string, names []string, valid func(byte) bool, closed bool) iter.Seq[string] {
	return func(yield func(string) bool) {
		floor := 0
		for i := 0; i < len(html); {
			j := strings.Index(html[i:], prefix)
			if j < 0 {
				return
			}
			at := i + j
			i = at + 1
			if at-1 < floor || !boundary(html[at-1]) {
				continue
			}
			rest := html[at+len(prefix):]
			start := -1
			for _, n := range names {
				if len(rest) > len(n)+1 && rest[:len(n)] == n && rest[len(n)] == '=' && rest[len(n)+1] == '"' {
					start = at + len(prefix) + len(n) + 2
					break
				}
			}
			if start < 0 {
				continue
			}
			end := start
			for end < len(html) && valid(html[end]) {
				end++
			}
			if end == start {
				continue
			}
			next := end
			if closed {
				if end == len(html) || html[end] != '"' {
					continue
				}
				next = end + 1
			}
			if !yield(html[start:end]) {
				return
			}
			i, floor = next, next
		}
	}
}

func boundary(c byte) bool {
	switch c {
	case ' ', '\t', '\n', '\f', '\r', '/':
		return true
	}
	return false
}
