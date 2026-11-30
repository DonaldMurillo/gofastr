// Package routeseg holds the app router's segment constraints (":id:int",
// ":id:uuid", ":slug:alpha", ":code:alnum").
package routeseg

import (
	"slices"
	"strings"
)

var constraints = []struct {
	name     string
	match    func(string) bool
	disjoint []string
}{
	{"int", isAllDigits, []string{"alpha", "uuid"}},
	{"uuid", isUUID, []string{"int", "alpha", "alnum"}},
	{"alpha", isAllAlpha, []string{"int", "uuid"}},
	{"alnum", isAllAlnum, []string{"uuid"}},
}

func lookup(name string) (int, bool) {
	for i, c := range constraints {
		if c.name == name {
			return i, true
		}
	}
	return 0, false
}

// Constraint returns the constraint name declared on a dynamic segment
// ("" when none). ":id:int" → "int"; ":id" and ":path*" → "".
func Constraint(seg string) string {
	if !strings.HasPrefix(seg, ":") {
		return ""
	}
	rest := seg[1:]
	if _, after, ok := strings.Cut(rest, ":"); ok {
		return after
	}
	return ""
}

// ConstraintOK reports whether val, a decoded path segment, satisfies the
// constraint declared on seg; an absent or unknown one passes.
func ConstraintOK(seg, val string) bool {
	i, ok := lookup(Constraint(seg))
	return !ok || constraints[i].match(val)
}

// Valid reports whether name is a constraint the router enforces.
func Valid(name string) bool {
	_, ok := lookup(name)
	return ok
}

// Names lists the constraints the router enforces.
func Names() []string {
	out := make([]string, len(constraints))
	for i, c := range constraints {
		out[i] = c.name
	}
	return out
}

// Overlap reports whether one value can satisfy both constraints. An
// empty name is unconstrained and overlaps every constraint.
func Overlap(a, b string) bool {
	if a == "" || b == "" || a == b {
		return true
	}
	i, okA := lookup(a)
	j, okB := lookup(b)
	if !okA || !okB {
		return true
	}
	return !slices.Contains(constraints[i].disjoint, b) && !slices.Contains(constraints[j].disjoint, a)
}

func isAllAlpha(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') {
			return false
		}
	}
	return true
}

func isAllAlnum(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') {
			return false
		}
	}
	return true
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func isUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := range 36 {
		c := s[i]
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		default:
			if !isHexDigit(c) {
				return false
			}
		}
	}
	return true
}

func isHexDigit(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}
