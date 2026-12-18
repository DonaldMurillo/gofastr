package initcmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
)

// The scaffold's agent guidance puts the dev loop where an agent reads
// first: the first section of AGENTS.md, which CLAUDE.md imports, and the
// host skill names `gofastr dev` before any `go run`. evals/dev-loop
// measures the behavior; this pins the placement it depends on.
func TestScaffoldLeadsWithDevLoop(t *testing.T) {
	dir := t.TempDir()
	clitest.CovT_chdir(t, dir)
	clitest.CovT_capStdout(t, func() { RunInit([]string{"devapp", "--no-entity"}) })

	if got := clitest.ReadFile(t, filepath.Join(dir, "devapp"), "CLAUDE.md"); got != "@AGENTS.md\n" {
		t.Errorf("CLAUDE.md = %q, want the AGENTS.md import", got)
	}
	for _, c := range []struct {
		file   string
		before string // the dev loop must appear above this line; "" for none
	}{
		{"AGENTS.md", "## Look it up"},
		{".claude/skills/gofastr-host/SKILL.md", ""},
	} {
		raw, err := os.ReadFile(filepath.Join(dir, "devapp", c.file))
		if err != nil {
			t.Fatal(err)
		}
		body := string(raw)
		dev := strings.Index(body, "`gofastr dev`")
		if dev < 0 {
			t.Errorf("%s does not name `gofastr dev`", c.file)
			continue
		}
		if anchor := strings.Index(body, c.before); c.before != "" && (anchor < 0 || dev > anchor) {
			t.Errorf("%s: `gofastr dev` (byte %d) must appear before %q (byte %d)", c.file, dev, c.before, anchor)
		}
		if run := strings.Index(body, "go run"); run >= 0 && run < dev {
			t.Errorf("%s: `go run` (byte %d) appears before `gofastr dev` (byte %d)", c.file, run, dev)
		}
		if !strings.Contains(body, "GOFASTR_DEV=1") {
			t.Errorf("%s: does not say why plain `go run .` never reloads (GOFASTR_DEV=1)", c.file)
		}
	}
}
