package openai

import _ "embed"

//go:embed bridge.js
var bridgeScript string

// BridgeJS returns the optional host-capability adapter to concatenate before
// the app's own script in mcp.WidgetDocument. It depends on the standard widget
// client, not on a separate SDK.
func BridgeJS() string { return bridgeScript }
