package xmore

import (
	"bytes"
	"encoding/json"
)

// A test's decodes pin no contract: neither the lax decode of a strict
// type nor a strict decode of a type production decodes lax.
func decodeInTest(raw []byte) {
	var e envelope
	_ = json.Unmarshal(raw, &e)
	var t testOnly
	_ = DecodeStrict(bytes.NewReader(raw), &t)
}
