package secrets

import (
	"path/filepath"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/fileperm/filepermtest"
)

func TestApprovalsFileIsReplacedWhole(t *testing.T) {
	approvals := filepath.Join(t.TempDir(), ApprovalsFile)
	yes := func(Request) (bool, error) { return true, nil }
	unset(t, "OPENROUTER_API_KEY", "ZAI_API_KEY")
	if _, err := LoadWithConsent(writeRepo(t, "OPENROUTER_API_KEY=sk-a\n"), approvals, false, yes); err != nil {
		t.Fatal(err)
	}
	unset(t, "OPENROUTER_API_KEY")
	b := writeRepo(t, "OPENROUTER_API_KEY=sk-b\n")
	filepermtest.AssertReplacesWhole(t, approvals, func() error {
		_, err := LoadWithConsent(b, approvals, false, yes)
		return err
	})
	filepermtest.AssertOwnerOnly(t, approvals, 0o600)
}
