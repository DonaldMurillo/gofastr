// Package editorjson writes editor states that JavaScript can read without rounding IDs.
package editorjson

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"

	"github.com/DonaldMurillo/gofastr/core/content"
)

// Encode checks the wire numbers, including nested attributes supplied by custom converters.
func Encode(state any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(state); err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(buf.Bytes()))
	dec.UseNumber()
	for {
		token, err := dec.Token()
		if err == io.EOF {
			return bytes.TrimSpace(buf.Bytes()), nil
		}
		if err != nil {
			return nil, err
		}
		if n, ok := token.(json.Number); ok {
			if v, err := n.Float64(); err != nil || math.Abs(v) >= 1<<53 {
				return nil, fmt.Errorf("content: number outside JavaScript's safe integer range: %w", content.ErrUnsupported)
			}
		}
	}
}
