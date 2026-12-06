package openai

import _ "embed"

//go:embed filebridge.js
var fileBridgeScript string

// FileBridgeJS returns the opt-in file and WebMCP widget adapters.
// Load after BridgeJS and the standard widget client.
func FileBridgeJS() string { return fileBridgeScript }
