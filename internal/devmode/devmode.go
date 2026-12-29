// Package devmode implements the process environment's development-mode gate.
package devmode

import (
	"os"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/config"
)

// TerminalEnv tells an app whose stderr is gofastr dev's pipe that a terminal reads the other end.
const TerminalEnv = "GOFASTR_DEV_TERMINAL"

// StderrTerminal reports whether gofastr dev copies this process's stderr to a terminal.
func StderrTerminal() bool { return Enabled() && config.EnvBool(TerminalEnv) }

// Enabled reports whether GOFASTR_DEV is truthy outside a production-like environment.
func Enabled() bool {
	return !ProductionLike() && config.EnvBool("GOFASTR_DEV")
}

// VerifyPreview reports whether the process is the temporary app gofastr verify starts for its browser checks.
func VerifyPreview() bool { return Enabled() && os.Getenv("GOFASTR_VERIFY_PREVIEW") == "1" }

// ProductionLike reports whether GOFASTR_ENV names an environment where every dev feature stays off.
func ProductionLike() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("GOFASTR_ENV"))) {
	case "production", "prod", "live", "staging":
		return true
	}
	return false
}

// ProductionRuntime reports whether the process is running as a compiled
// binary outside dev mode (GOFASTR_DEV=1) and outside `go test`.
func ProductionRuntime() bool {
	if Enabled() {
		return false
	}
	if len(os.Args) > 0 {
		arg0 := os.Args[0]
		if strings.HasSuffix(arg0, ".test") || strings.HasSuffix(arg0, ".test.exe") {
			return false
		}
	}
	return true
}

const MCPEnv = "GOFASTR_DEV_MCP"

// MCPOptedOut reports whether MCPEnv turns the dev MCP surface off.
func MCPOptedOut() bool { return OptedOut(MCPEnv) }

// OptedOut reports whether a dev feature's opt-out variable is set to a false value; an unparseable one opts out of nothing.
func OptedOut(env string) bool {
	on, err := strconv.ParseBool(os.Getenv(env))
	return err == nil && !on
}
