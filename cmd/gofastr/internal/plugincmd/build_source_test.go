package plugincmd

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/core/cliplugin"
)

func TestBuildProjectPluginUsesLocalModule(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake Go tool is a POSIX script")
	}
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	t.Setenv("CGO_ENABLED", "1")
	t.Setenv("GOWORK", filepath.Join(dir, "outside.go.work"))
	t.Setenv("GOTOOLCHAIN", "auto")
	const tool = `#!/bin/sh
set -eu
[ "$CGO_ENABLED" = 0 ]
[ "$GOWORK" = off ]
[ "$GOTOOLCHAIN" = local ]
[ "$#" -eq 7 ]
[ "$1" = build ]
[ "$2" = -mod=readonly ]
[ "$3" = -buildvcs=false ]
[ "$4" = -trimpath ]
[ "$5" = -o ]
[ "$7" = example.com/helper ]
printf 'plugin' > "$6"
`
	if err := os.WriteFile(filepath.Join(dir, "go"), []byte(tool), 0o700); err != nil {
		t.Fatal(err)
	}
	path, cleanup, err := buildProjectPlugin(t.Context(), dir, "example.com/helper")
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if data, err := os.ReadFile(path); err != nil || string(data) != "plugin" {
		t.Fatalf("build artifact = %q, %v", data, err)
	}
}

func TestInstallProjectPluginConfinesCache(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	snapshot := filepath.Join(outside, "snapshot.exe")
	if err := os.WriteFile(snapshot, []byte("verified plugin"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, ".gofastr")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	dest := filepath.Join(".gofastr", "plugins", "sample.exe")
	if err := installProjectPlugin(root, dest, snapshot); err == nil {
		t.Fatal("installed plugin through a directory symlink outside the project")
	}
	if _, err := os.Stat(filepath.Join(outside, "plugins")); !os.IsNotExist(err) {
		t.Fatalf("outside cache was modified: %v", err)
	}
}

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

func TestComputeApprovedGrantsEnforcesOptInAndManifestBounds(t *testing.T) {
	builtins := map[string]string{
		"build":    "build",
		"deploy":   "deploy",
		"validate": "validate",
		"plugin":   "plugin",
		"help":     "help",
		"version":  "version",
	}
	manifest := cliplugin.Manifest{
		ProtocolVersion: cliplugin.ProtocolVersion,
		Name:            "native",
		Version:         "v0.1.0",
		Summary:         "Native CLI",
		EnvPassthrough:  []string{"ANDROID_*", "JAVA_HOME"},
		EnvFromFlags:    []string{"--keystore-pass-env"},
		Hooks:           []cliplugin.HookSpec{{Phase: cliplugin.HookPre, Command: "build"}},
		Overrides:       []string{"deploy"},
	}

	// Default add approves manifest env vars/flags, but NEVER hooks or overrides.
	env, envFlags, hooks, overrides, err := computeApprovedGrants(manifest, grantFlags{}, builtins)
	if err != nil {
		t.Fatalf("computeApprovedGrants default: %v", err)
	}
	if len(env) != 2 || len(envFlags) != 1 || len(hooks) != 0 || len(overrides) != 0 {
		t.Fatalf("unexpected default grants: env=%v flags=%v hooks=%v overrides=%v", env, envFlags, hooks, overrides)
	}

	// --no-manifest-env suppresses manifest env passthrough.
	env, envFlags, _, _, err = computeApprovedGrants(manifest, grantFlags{noManifestEnv: true}, builtins)
	if err != nil || len(env) != 0 || len(envFlags) != 0 {
		t.Fatalf("--no-manifest-env failed: env=%v flags=%v err=%v", env, envFlags, err)
	}

	// Requesting a hook NOT declared in manifest is refused.
	if _, _, _, _, err := computeApprovedGrants(manifest, grantFlags{allowHooks: []string{"post:build"}}, builtins); err == nil {
		t.Fatal("expected refusal for undeclared hook")
	}

	// Requesting an override NOT declared in manifest is refused.
	if _, _, _, _, err := computeApprovedGrants(manifest, grantFlags{allowOverride: []string{"build"}}, builtins); err == nil {
		t.Fatal("expected refusal for undeclared override")
	}

	// Protected built-in override is refused.
	if _, _, _, _, err := computeApprovedGrants(manifest, grantFlags{allowOverride: []string{"plugin"}}, builtins); err == nil {
		t.Fatal("expected refusal for protected override")
	}

	// Explicit opt-in for declared hook + override succeeds.
	_, _, hooks, overrides, err = computeApprovedGrants(manifest, grantFlags{
		allowHooks:    []string{"pre:build"},
		allowOverride: []string{"deploy"},
	}, builtins)
	if err != nil || len(hooks) != 1 || hooks[0] != "pre:build" || len(overrides) != 1 || overrides[0] != "deploy" {
		t.Fatalf("explicit opt-in failed: hooks=%v overrides=%v err=%v", hooks, overrides, err)
	}
}

func TestParseGrantFlagsAndPositionals(t *testing.T) {
	pos, g, err := parseGrantFlagsAndPositionals([]string{
		"native", "/usr/local/bin/gofastr-native",
		"--allow-env", "ANDROID_*",
		"--allow-env=JAVA_HOME",
		"--allow-env-flag", "--keystore-pass-env",
		"--allow-hook", "pre:build",
		"--allow-override=deploy",
		"--no-manifest-env",
	})
	if err != nil {
		t.Fatalf("parseGrantFlagsAndPositionals: %v", err)
	}
	if len(pos) != 2 || pos[0] != "native" || pos[1] != "/usr/local/bin/gofastr-native" {
		t.Fatalf("unexpected positionals: %v", pos)
	}
	if !g.noManifestEnv || len(g.allowEnv) != 2 || len(g.allowEnvFlags) != 1 || len(g.allowHooks) != 1 || len(g.allowOverride) != 1 {
		t.Fatalf("unexpected grants: %+v", g)
	}

	// Unknown flag refused.
	if _, _, err := parseGrantFlagsAndPositionals([]string{"native", "--bogus"}); err == nil {
		t.Fatal("expected unknown flag error")
	}
	// Missing value refused.
	if _, _, err := parseGrantFlagsAndPositionals([]string{"native", "--allow-env", "--no-manifest-env"}); err == nil {
		t.Fatal("expected missing value error")
	}
}

func TestKnownCompanionHintNative(t *testing.T) {
	h, ok := LookupCompanionHint("native")
	if !ok || h.Install == "" || h.Register == "" {
		t.Fatalf("missing native companion hint: %+v ok=%v", h, ok)
	}
	if _, ok := LookupCompanionHint("definitely-unknown"); ok {
		t.Fatal("unexpected hint for unknown command")
	}
}
