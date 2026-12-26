package axetest

//gofastr:test-reads framework/testkit/axetest/testdata/axe.min.js

import (
	"os"
	"testing"
)

func TestAxeMinJSGzipParity(t *testing.T) {
	want, err := os.ReadFile("testdata/axe.min.js")
	if err != nil {
		t.Fatalf("read testdata/axe.min.js: %v", err)
	}
	got := axeMinJS()
	if got != string(want) {
		t.Fatalf("testdata/axe.min.js.gz differs from testdata/axe.min.js (got %d B, want %d B); run `go generate ./framework/testkit/axetest`", len(got), len(want))
	}
}
