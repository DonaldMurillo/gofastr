package initcmd

import (
	"io/fs"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
)

// onboardingBudget caps the Markdown gofastr init writes for an agent to
// read. Releases through v0.101 wrote 165.8 KB across 32 files; evals of
// the 6 KB set scored the same or better on every model tried.
const onboardingBudget = 10 * 1024

// Every template's onboarding is AGENTS.md, a CLAUDE.md that imports it,
// and (framework templates) the host skill: no DESIGN.md, no .agents/,
// and all of it under the budget.
func TestInitOnboardingFitsTheBudget(t *testing.T) {
	for _, tmpl := range []initTemplate{templateFullstack, templateUI, templateMinimal, templateBarebones} {
		t.Run(string(tmpl), func(t *testing.T) {
			root := scaffoldApp(t, "app", "--template="+string(tmpl))
			if got := clitest.ReadFile(t, root, "CLAUDE.md"); got != "@AGENTS.md\n" {
				t.Errorf("CLAUDE.md = %q, want %q", got, "@AGENTS.md\n")
			}
			for _, absent := range []string{"DESIGN.md", ".agents", "agents"} {
				if clitest.FileExists(root, absent) {
					t.Errorf("init wrote %s", absent)
				}
			}
			total, files := markdownBytes(t, root)
			if total > onboardingBudget {
				t.Errorf("init wrote %d bytes of Markdown across %v; the budget is %d", total, files, onboardingBudget)
			}
		})
	}
}

func markdownBytes(t *testing.T, root string) (int64, []string) {
	t.Helper()
	var total int64
	var files []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && d.Name() == ".git" {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(d.Name(), ".md") {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		total += info.Size()
		files = append(files, rel)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return total, files
}
