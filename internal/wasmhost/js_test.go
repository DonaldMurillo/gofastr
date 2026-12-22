package wasmhost_test

import (
	"os"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/wasmhost"
	"github.com/DonaldMurillo/gofastr/internal/wasmhost/wasmtest"
)

func testdata(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestDiskActsAsAFileSystem(t *testing.T) {
	wasmtest.Run(t, map[string][]byte{"disk.test.mjs": wasmhost.TestHost(wasmhost.App{}, testdata(t, "disk.test.mjs"))}, "disk.test.mjs")
}

func TestCookiesFollowTheirRules(t *testing.T) {
	script, err := os.ReadFile("js/cookies.js")
	if err != nil {
		t.Fatal(err)
	}
	wasmtest.Run(t, map[string][]byte{"cookies.test.mjs": append(script, testdata(t, "cookies.test.mjs")...)}, "cookies.test.mjs")
}

// TestWorkerRunsTheApp runs a Cloudflare build in Node over a stand-in for the
// platform.
//
//gofastr:test-reads framework/internal/jshost/
func TestWorkerRunsTheApp(t *testing.T) {
	wasmtest.Node(t)
	wasmtest.Worker(t, wasmtest.Build(t, "../../framework/internal/jshost/testdata/app"), testdata(t, "worker.test.mjs"))
}
