//go:build !js

package stdlib

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/testinputs"
	"github.com/DonaldMurillo/gofastr/internal/wasmhost/wasmtest"
)

// TestDriverInWebAssembly runs this package's tests compiled for js/wasm,
// against the WebAssembly driver, once over real files and once over the file
// system a browser and a Worker give the app.
//
//gofastr:test-reads internal/wasmhost/
//gofastr:test-reads sqlite/internal/wasmdriver/
//gofastr:test-reads internal/jspromise/
func TestDriverInWebAssembly(t *testing.T) {
	node := wasmtest.Node(t)
	runner, err := filepath.Abs("../../internal/wasmhost/js/gotest.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(runner); err != nil {
		t.Fatal(err)
	}
	testinputs.Command(t, ".", wasmtest.Target...)
	for _, disk := range []string{"real", "memory"} {
		t.Run(disk, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), "go", "test", "-count=1", "-v", "-exec", node+" "+runner, ".")
			cmd.Env = append(os.Environ(), "GOFLAGS=", "GOFASTR_WASM_DISK="+disk)
			cmd.Env = append(cmd.Env, wasmtest.Target...)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			for _, name := range []string{"TestDriverKeepsWhatItCommitted", "TestDriverWritersWaitForEachOther"} {
				if !strings.Contains(string(out), "--- PASS: "+name+" ") {
					t.Errorf("%s did not run:\n%s", name, out)
				}
			}
		})
	}
}
