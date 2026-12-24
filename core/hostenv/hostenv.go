// Package hostenv reads the GOFASTR_ variables that both the framework and a battery act on.
package hostenv

import (
	"fmt"
	"os"
	"strings"
)

func Secret() string { return os.Getenv("GOFASTR_SECRET") }

func InBrowser() bool { return os.Getenv("GOFASTR_WASM_HOST") == "browser" }

type SetupMode int

const (
	SetupAuto SetupMode = iota
	SetupOff
	SetupForce
)

// Setup returns whether first-run setup runs while incomplete (SetupAuto, the default), never, or even when complete.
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
