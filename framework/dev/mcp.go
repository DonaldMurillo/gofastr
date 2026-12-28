package dev

import "github.com/DonaldMurillo/gofastr/internal/devmode"

// MCPOptOutEnv turns the dev MCP surface off when it holds a false value.
const MCPOptOutEnv = devmode.MCPEnv

// DevMCPEnabled reports whether the dev MCP surface should auto-activate:
// the livereload gate with GOFASTR_DEV_MCP as its opt-out.
func DevMCPEnabled() bool {
	return Enabled() && !devmode.MCPOptedOut()
}
