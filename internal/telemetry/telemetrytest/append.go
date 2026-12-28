// Package telemetrytest seeds the telemetry day files for tests.
package telemetrytest

import (
	"os"
	"testing"
	"time"

	itel "github.com/DonaldMurillo/gofastr/internal/telemetry"
)

// Append writes line to dir's file for records of kind stamped at,
// creating the file if needed.
func Append(t *testing.T, dir, kind string, at time.Time, line []byte) {
	t.Helper()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	f, err := root.OpenFile(itel.FileName(kind, at), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.Write(line); err != nil {
		t.Fatal(err)
	}
}
