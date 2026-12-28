package verifycmd

import (
	"os"
	"strings"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/suite"
	"golang.org/x/tools/go/analysis/multichecker"
)

const vettoolEnv = "GOFASTR_VETTOOL"

// RunAsVettoolIfMarked runs the analyzer suite and exits when `go vet`
// started this process as its vettool, and returns otherwise.
func RunAsVettoolIfMarked() {
	if os.Getenv(vettoolEnv) == "1" && IsVetCall(os.Args[1:]) {
		multichecker.Main(suite.Analyzers()...)
	}
}

// IsVetCall reports whether args are a call `go vet` makes on a vettool:
// -V=full, -flags, or flags ending in a package's .cfg file.
func IsVetCall(args []string) bool {
	if len(args) == 0 {
		return false
	}
	if len(args) == 1 && (args[0] == "-V=full" || args[0] == "-flags") {
		return true
	}
	return strings.HasSuffix(args[len(args)-1], ".cfg")
}

var osExecutable = os.Executable

func selfVettool() (args, env []string) {
	self, err := osExecutable()
	if err != nil {
		return nil, nil
	}
	return []string{"-vettool=" + self}, append(os.Environ(), vettoolEnv+"=1")
}
