package agentscmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
)

// sync on the barebones AGENTS.md, which has no table to refresh, says how
// to switch to the framework one instead of only naming missing markers.
func TestAgentsSyncPointsBarebonesAtInit(t *testing.T) {
	dir := t.TempDir()
	body := BarebonesAgentsMarker + "\n# AGENTS.md: barebones GoFastr app\n"
	if err := os.WriteFile(filepath.Join(dir, "AGENTS.md"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	var code int
	out := clitest.CovT_capOutput(t, func() {
		code = clitest.CovT_capExit(t, func() { runAgentsSync([]string{dir}) })
	})
	if code != 1 {
		t.Fatalf("agents sync on a barebones AGENTS.md exited %d, want 1", code)
	}
	if !strings.Contains(out, "delete it and run `gofastr agents init`") {
		t.Errorf("agents sync on a barebones AGENTS.md gives no way forward:\n%s", out)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "AGENTS.md")); string(got) != body {
		t.Errorf("agents sync changed the barebones AGENTS.md:\n%s", got)
	}
	if _, err := os.Stat(filepath.Join(dir, AgentsDetailDir)); err == nil {
		t.Errorf("agents sync wrote %s/ for a barebones project", AgentsDetailDir)
	}
}
