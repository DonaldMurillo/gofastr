// Package surface holds the MCP tool that the processmodule-demo module
// lists and its host pins the digest of.
package surface

import (
	"encoding/json"

	"github.com/DonaldMurillo/gofastr/core/moduleproto"
)

// PingTool is the one MCP tool the demo exposes.
func PingTool() moduleproto.Tool {
	return moduleproto.Tool{
		ID:          "ping",
		Name:        "module.demo.ping",
		Description: "Reverse-queries the granted host entity and reports the row count.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"q":{"type":"string"}}}`),
	}
}
