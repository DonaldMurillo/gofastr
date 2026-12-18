package initcmd

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
)

// Every CLAUDE.md an older release generated, for fullstack, ui/minimal
// and barebones and in the .agents/ and older agents/ spellings, counts
// as stock: reinit replaces it with the AGENTS.md import without --force.
// An edited one is left alone.
//
//gofastr:test-reads cmd/gofastr/internal/initcmd/testdata/legacy/*.md
func TestReinitRefreshesLegacyStockClaudeMD(t *testing.T) {
	for _, name := range []string{"claude-fullstack.md", "claude-ui.md", "claude-barebones.md"} {
		old, err := os.ReadFile(filepath.Join("testdata", "legacy", name))
		if err != nil {
			t.Fatal(err)
		}
		checkLegacyClaudeRefresh(t, name, old)
		checkLegacyClaudeRefresh(t, name+" (agents/)", bytes.ReplaceAll(old, []byte(".agents/"), []byte("agents/")))
	}
}

func checkLegacyClaudeRefresh(t *testing.T, name string, legacy []byte) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "CLAUDE.md")
	if err := os.WriteFile(path, legacy, 0o644); err != nil {
		t.Fatal(err)
	}
	clitest.CovT_capStdout(t, func() { runReinit(dir, false) })
	if got, _ := os.ReadFile(path); string(got) != claudeMD {
		t.Fatalf("%s: stock legacy CLAUDE.md was not refreshed:\n%s", name, got)
	}
	edited := append(append([]byte{}, legacy...), "\nOur own rule.\n"...)
	if err := os.WriteFile(path, edited, 0o644); err != nil {
		t.Fatal(err)
	}
	clitest.CovT_capStdout(t, func() { runReinit(dir, false) })
	if got, _ := os.ReadFile(path); !bytes.Equal(got, edited) {
		t.Fatalf("%s: an edited CLAUDE.md must be left alone:\n%s", name, got)
	}
}

// A barebones project whose AGENTS.md is the stock text of an older
// release gets the current barebones AGENTS.md on reinit.
//
//gofastr:test-reads cmd/gofastr/internal/initcmd/testdata/legacy/agents-barebones.md
func TestReinitRefreshesLegacyBarebonesAgentsMD(t *testing.T) {
	old, err := os.ReadFile(filepath.Join("testdata", "legacy", "agents-barebones.md"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "AGENTS.md"), old, 0o644); err != nil {
		t.Fatal(err)
	}
	clitest.CovT_capStdout(t, func() { runReinit(dir, false) })
	if got, _ := os.ReadFile(filepath.Join(dir, "AGENTS.md")); !bytes.Equal(got, barebonesAgentsMD()) {
		t.Fatalf("stock legacy barebones AGENTS.md was not refreshed:\n%s", got)
	}
}
