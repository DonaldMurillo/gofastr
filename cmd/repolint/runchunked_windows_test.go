//go:build windows

package main

import "os"

// dieAsIfKilledByTerm ends the recorder with the status the shell gives a
// run killed by SIGTERM: Windows has no signal to send, and 143 is the
// status scripts/run-chunked.sh must then report.
func dieAsIfKilledByTerm() {
	os.Exit(143)
}
