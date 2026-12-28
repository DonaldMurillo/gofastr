package rebound

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
)

func filter(k []string) ([]string, error) { return k, nil }

func Render(m map[string]string) (string, error) {
	var b strings.Builder
	keys := slices.Collect(maps.Keys(m))
	keys, err := filter(keys)
	if err != nil {
		return "", err
	}
	for _, k := range keys {
		b.WriteString(k) // want `writing to output while ranging a map:`
	}
	return b.String(), nil
}

func normalize(m map[string]int) (map[string]int, error) { return m, nil }

func First() error {
	m := map[string]int{"a": 1, "b": 2}
	m, err := normalize(m)
	if err != nil {
		return err
	}
	for k := range m {
		return fmt.Errorf("unknown %q", k) // want `returning an error built from a map`
	}
	return errors.New("none")
}

type cnt struct{}

func (cnt) len(m map[string]int) int { return 1 }

func Only(c cnt, in map[string]int) string {
	var b strings.Builder
	if c.len(in) == 1 {
		for k := range in {
			b.WriteString(k) // want `writing to output while ranging a map:`
		}
	}
	return b.String()
}

func IO(w io.Writer, m map[string]int) {
	for k := range m {
		io.WriteString(w, k)
	}
}
