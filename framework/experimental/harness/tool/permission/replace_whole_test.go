package permission

import (
	"path/filepath"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/fileperm/filepermtest"
)

func TestRuleFilesAreReplacedWhole(t *testing.T) {
	dir := t.TempDir()
	preset := filepath.Join(dir, "preset.json")
	if err := SavePreset(preset, &PresetFile{Rules: []Rule{{Tool: "Read", Action: DecisionAllow}}}); err != nil {
		t.Fatal(err)
	}
	filepermtest.AssertReplacesWhole(t, preset, func() error {
		return SavePreset(preset, &PresetFile{Rules: []Rule{{Tool: "Ls", Action: DecisionAllow}}})
	})
	filepermtest.AssertOwnerOnly(t, preset, 0o600)

	e := New(nil)
	e.PersistencePath = filepath.Join(dir, "permissions.json")
	if err := e.AddPersistentRule(Rule{Tool: "Read", Action: DecisionAllow}); err != nil {
		t.Fatal(err)
	}
	filepermtest.AssertReplacesWhole(t, e.PersistencePath, func() error {
		return e.AddPersistentRule(Rule{Tool: "Ls", Action: DecisionAllow})
	})
	filepermtest.AssertOwnerOnly(t, e.PersistencePath, 0o600)
}
