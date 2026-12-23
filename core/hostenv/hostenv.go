// Package hostenv reads the GOFASTR_ variables that both the framework and a battery act on.
package hostenv

import (
	"fmt"
	"os"
	"strings"
)

// Secret returns GOFASTR_SECRET as it is set, or "".
func Secret() string { return os.Getenv("GOFASTR_SECRET") }

// InBrowser reports whether the app runs as a browser build, which sets GOFASTR_WASM_HOST to browser.
func InBrowser() bool { return os.Getenv("GOFASTR_WASM_HOST") == "browser" }

// SetupMode is what GOFASTR_SETUP asks of first-run setup.
type SetupMode int

const (
	// SetupAuto runs setup while it is incomplete.
	SetupAuto SetupMode = iota
	// SetupOff never runs setup.
	SetupOff
	// SetupForce runs setup even when it is complete.
	SetupForce
)

// Setup returns the mode GOFASTR_SETUP names in any letter case, SetupAuto when it is empty, and an error for any other value.
func Setup() (SetupMode, error) {
	value := os.Getenv("GOFASTR_SETUP")
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", "auto":
		return SetupAuto, nil
	case "off":
		return SetupOff, nil
	case "force":
		return SetupForce, nil
	}
	return SetupAuto, fmt.Errorf("GOFASTR_SETUP=%q: invalid value (want off|force|auto)", value)
}
