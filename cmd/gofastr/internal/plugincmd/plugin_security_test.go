package plugincmd

import (
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/core/cliplugin"
)

// requireTrustedPluginConfigDir probes cliplugin's own config-directory safety
// check on Windows and skips when the host's %TEMP%/%USERPROFILE% ancestor
// chain carries write ACEs for untrusted SIDs. On non-Windows hosts it is a
// no-op so real permission regressions never turn into skips.
func requireTrustedPluginConfigDir(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "windows" {
		return
	}
	probe := filepath.Join(t.TempDir(), "plugins.yml")
	err := cliplugin.SaveUserConfig(probe, cliplugin.UserConfig{Version: cliplugin.ConfigVersion})
	if err != nil && strings.Contains(err.Error(), "refusing plugin config ") {
		t.Skipf("precondition unmet: host temp directory fails cliplugin's owner-only ACL check (clean %%TEMP%%/%%USERPROFILE%% ancestor DACLs required): %v", err)
	}
}

func TestUntrustFromChildWithBrokenSettings(t *testing.T) {
	requireTrustedPluginConfigDir(t)
	for name, settingsText := range map[string]string{
		"plugin typo":     "plugins:\n  - name: check\n    commnad: [./check]\n",
		"unknown section": "plugins:\n  - name: check\n    command: [./check]\nplugns: []\n",
		"yaml syntax":     "plugins: [\n",
	} {
		t.Run(name, func(t *testing.T) {
			project := cliplugin.CanonicalProjectDir(clitest.WriteModule(t, map[string]string{
				"gofastr.settings.yml": settingsText,
				"internal/keep":        "",
			}))
			other := cliplugin.CanonicalProjectDir(t.TempDir())
			registry := filepath.Join(t.TempDir(), "plugins.yml")
			t.Setenv(cliplugin.EnvConfigPath, registry)
			cfg := cliplugin.UserConfig{
				Version: cliplugin.ConfigVersion,
				TrustedProjects: []cliplugin.TrustedProjectPlugin{
					{ProjectDir: project, Name: "check", Command: []string{filepath.Join(project, "check")}},
					{ProjectDir: other, Name: "check", Command: []string{filepath.Join(other, "check")}},
				},
			}
			if err := cliplugin.SaveUserConfig(registry, cfg); err != nil {
				t.Fatal(err)
			}
			t.Chdir(filepath.Join(project, "internal"))
			var code int
			out := clitest.CovT_capOutput(t, func() {
				code = clitest.CovT_capExit(t, func() { RunPlugin([]string{"untrust", "check"}) })
			})
			if code != -1 {
				t.Fatalf("untrust from project subdirectory exited %d: %s", code, out)
			}
			got, err := cliplugin.LoadUserConfig(registry)
			if err != nil {
				t.Fatal(err)
			}
			if records := got.TrustedProjects; len(records) != 1 || records[0].ProjectDir != other {
				t.Errorf("trust records after untrust = %+v, want only the other project's record", records)
			}
		})
	}
}
