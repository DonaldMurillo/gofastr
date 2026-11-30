// Package f pins the quiet shapes no other fixture holds.
package f

import (
	"errors"
	"fmt"
)

// A comma-ok index with a non-literal key separates presence for every
// non-literal key of that map.
func dynamicPresence(m map[string]any, key, other string) (string, error) {
	if _, present := m[key]; !present {
		return "", errors.New("missing")
	}
	s, ok := m[other].(string)
	if !ok {
		return "", nil
	}
	return s, nil
}

// A literal with no error result is judged by its own pass: it has no
// channel to surface the wrong type, even inside a function that does.
func outer(m map[string]any) error {
	get := func() string {
		s, ok := m["k"].(string)
		if !ok {
			return ""
		}
		return s
	}
	_ = get()
	return nil
}

// A map of a non-empty interface cannot hold a wrong JSON type.
func typed(m map[string]fmt.Stringer) (*named, error) {
	n, ok := m["k"].(*named)
	if !ok {
		return nil, nil
	}
	return n, nil
}

type named struct{}

func (*named) String() string { return "" }

// Asserting to an interface yields nil on failure, a different failure.
func describe(p any) string {
	s, _ := p.(fmt.Stringer)
	return fmt.Sprint(s)
}
