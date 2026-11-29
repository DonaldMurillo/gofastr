package a

import "encoding/json"

// A test may drop a parse error: quiet.
func parseInTest(b []byte) {
	var v map[string]string
	_ = json.Unmarshal(b, &v)
}
