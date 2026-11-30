// Package more pins the spellings no other mapwriter fixture holds.
package more

import (
	"encoding/json"
	"fmt"
	"strings"
)

func bytesOut(m map[byte]bool, sb *strings.Builder) {
	for k := range m {
		sb.WriteByte(k) // want `writing to output while ranging a map`
	}
}

// recorder has a Write method but is no io.Writer and no string writer.
type recorder struct{ seen []string }

func (r *recorder) Write(s string) { r.seen = append(r.seen, s) }

func notAWriter(m map[string]int, r *recorder) {
	for k := range m {
		r.Write(k)
	}
}

// A json.RawMessage map is wire input, and an error naming a value derived
// from the key names a random entry.
func rawRefusal(params map[string]json.RawMessage) error {
	for k := range params {
		field := strings.ToUpper(k)
		if field == "" {
			return fmt.Errorf("bad field %s", field) // want `returning an error built from a map range's entry`
		}
	}
	return nil
}
