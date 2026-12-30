package cliplugin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	coreyaml "github.com/DonaldMurillo/gofastr/core/yaml"
)

func requireTrustedPluginConfigDir(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "windows" {
		return
	}
	probe := filepath.Join(t.TempDir(), "plugins.yml")
	if err := SaveUserConfig(probe, UserConfig{Version: ConfigVersion}); err != nil && strings.Contains(err.Error(), "refusing plugin config ") {
		t.Skipf("precondition unmet: host temp directory fails cliplugin's owner-only ACL check: %v", err)
	}
}

func mustWriteMode(t *testing.T, path, body string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
}

func assertLoadSaveRefused(t *testing.T, path, wantSubstr, label string) {
	t.Helper()
	if _, err := LoadUserConfig(path); err == nil || !strings.Contains(err.Error(), wantSubstr) {
		t.Fatalf("SECURITY: %s accepted on load: %v", label, err)
	}
	if err := SaveUserConfig(path, UserConfig{Version: 1}); err == nil || !strings.Contains(err.Error(), wantSubstr) {
		t.Fatalf("SECURITY: %s accepted on save: %v", label, err)
	}
}

func TestUserConfigSaveAndLoadRoundTrip(t *testing.T) {
	requireTrustedPluginConfigDir(t)
	path := filepath.Join(t.TempDir(), "gofastr", "plugins.yml")
	want := UserConfig{
		Version: ConfigVersion,
		Plugins: []RegisteredPlugin{
			{Name: "zebra", Command: []string{"/usr/local/bin/zebra"}, Summary: "Zebra helper", AllowEnv: []string{"ZEBRA_*"}, AllowHooks: []string{"post:build"}, AllowOverrides: []string{}},
			{Name: "native", Command: []string{"/usr/local/bin/gofastr-native"}, Summary: "Mobile CLI", AllowEnv: []string{"ANDROID_*", "JAVA_HOME"}, AllowEnvFlags: []string{"--keystore-pass-env"}},
		},
		TrustedProjects: []TrustedProjectPlugin{{
			ProjectDir: "/tmp/proj", Name: "localtool", Command: []string{"/tmp/proj/tools/localtool"},
			SHA256: "abcdef0123456789", Summary: "Local helper", AllowEnv: []string{"LOCAL_FLAG"},
			AllowHooks: []string{"pre:build"}, AllowOverrides: []string{"deploy"},
		}},
	}
	if err := SaveUserConfig(path, want); err != nil {
		t.Fatalf("SaveUserConfig: %v", err)
	}
	if runtime.GOOS != "windows" {
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("plugins.yml stat=%v err=%v", info, err)
		}
	}
	got, err := LoadUserConfig(path)
	if err != nil {
		t.Fatalf("LoadUserConfig: %v", err)
	}
	if len(got.Plugins) != 2 || got.Plugins[0].Name != "native" || got.Plugins[1].Name != "zebra" {
		t.Fatalf("plugins not sorted or missing: %+v", got.Plugins)
	}
	if !reflect.DeepEqual(got.TrustedProjects, want.TrustedProjects) {
		t.Fatalf("trusted_projects mismatch:\ngot  %+v\nwant %+v", got.TrustedProjects, want.TrustedProjects)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bomParsed, err := ParseUserConfig(path, append([]byte("\ufeff"), raw...)); err != nil || !reflect.DeepEqual(bomParsed, got) {
		t.Fatalf("ParseUserConfig with BOM: err=%v eq=%v", err, reflect.DeepEqual(bomParsed, got))
	}
}

func TestSaveUserConfigRefusesSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation requires elevated privileges on Windows")
	}
	dir := t.TempDir()
	target := filepath.Join(dir, "victim.txt")
	mustWriteMode(t, target, "untouched", 0o600)
	link := filepath.Join(dir, "plugins.yml")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	assertLoadSaveRefused(t, link, "symlink", "symlink")
	if body, _ := os.ReadFile(target); string(body) != "untouched" {
		t.Fatalf("symlink target was overwritten: %q", body)
	}

	badMode := filepath.Join(dir, "world.yml")
	mustWriteMode(t, badMode, "version: 1\n", 0o666)
	_ = os.Chmod(badMode, 0o666)
	if _, err := LoadUserConfig(badMode); err == nil || !strings.Contains(err.Error(), "writable") {
		t.Fatalf("SECURITY: world-writable plugins.yml accepted: %v", err)
	}

	lockTarget := filepath.Join(dir, "lock-victim.txt")
	mustWriteMode(t, lockTarget, "x", 0o600)
	if err := os.Symlink(lockTarget, filepath.Join(dir, "safe.yml.lock")); err != nil {
		t.Fatal(err)
	}
	if err := SaveUserConfig(filepath.Join(dir, "safe.yml"), UserConfig{Version: 1}); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("SECURITY: symlinked lockfile accepted: %v", err)
	}

	checkRefusesWritableAncestors(t, dir)
}

func checkRefusesWritableAncestors(t *testing.T, dir string) {
	t.Helper()
	shared := filepath.Join(dir, "shared")
	sub := filepath.Join(shared, "alice")
	nested := filepath.Join(sub, "plugins.yml")
	mustWriteMode(t, nested, "version: 1\n", 0o600)
	if err := os.Chmod(shared, 0o777); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(shared, 0o700) })
	assertLoadSaveRefused(t, nested, "ancestor", "non-sticky world-writable ancestor")

	symlinkHome := filepath.Join(dir, "home")
	if err := os.MkdirAll(symlinkHome, 0o700); err != nil {
		t.Fatal(err)
	}
	cfgLink := filepath.Join(symlinkHome, ".config")
	if err := os.Symlink(sub, cfgLink); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadUserConfig(filepath.Join(cfgLink, "plugins.yml")); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("SECURITY: direct symlinked config dir accepted on load: %v", err)
	}
	mustWriteMode(t, filepath.Join(sub, "gofastr", "plugins.yml"), "version: 1\n", 0o600)
	assertLoadSaveRefused(t, filepath.Join(cfgLink, "gofastr", "plugins.yml"), "ancestor", "symlink target under world-writable ancestor")
	assertLoadSaveRefused(t, filepath.Join(symlinkHome, ".config")+"/../plugins.yml", "'..'", "config path with '..'")
}

func TestUpdateUserConfigSerialized(t *testing.T) {
	requireTrustedPluginConfigDir(t)
	path := filepath.Join(t.TempDir(), "plugins.yml")
	initial := UserConfig{
		Version: 1,
		TrustedProjects: []TrustedProjectPlugin{{
			ProjectDir: "/tmp/p", Name: "revokeme", Command: []string{"/tmp/p/tools/revokeme"}, SHA256: "abc",
		}},
	}
	if err := SaveUserConfig(path, initial); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	wg.Add(2)
	go func() {
		defer wg.Done()
		errs <- UpdateUserConfig(path, func(cfg *UserConfig) error {
			cfg.Plugins = append(cfg.Plugins, RegisteredPlugin{Name: "alpha", Command: []string{"/bin/echo"}})
			return nil
		})
	}()
	go func() {
		defer wg.Done()
		errs <- UpdateUserConfig(path, func(cfg *UserConfig) error { cfg.TrustedProjects = nil; return nil })
	}()
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent UpdateUserConfig failed: %v", err)
		}
	}
	got, err := LoadUserConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Plugins) != 1 || got.Plugins[0].Name != "alpha" || len(got.TrustedProjects) != 0 {
		t.Fatalf("unexpected merged config: %+v", got)
	}
}

func TestUpdateUserConfigRejectsOversizedWrite(t *testing.T) {
	requireTrustedPluginConfigDir(t)
	path := filepath.Join(t.TempDir(), "plugins.yml")
	if err := SaveUserConfig(path, UserConfig{Version: 1, Plugins: []RegisteredPlugin{{Name: "alpha", Command: []string{"/bin/echo"}}}}); err != nil {
		t.Fatal(err)
	}
	err := UpdateUserConfig(path, func(cfg *UserConfig) error {
		cfg.Plugins = append(cfg.Plugins, RegisteredPlugin{Name: "huge", Command: []string{"/bin/echo"}, Summary: strings.Repeat("x", maxConfigBytes)})
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "byte limit") {
		t.Fatalf("expected oversized config refusal, got: %v", err)
	}
	if got, err := LoadUserConfig(path); err != nil || len(got.Plugins) != 1 || got.Plugins[0].Name != "alpha" {
		t.Fatalf("previous config broken: got=%+v err=%v", got, err)
	}
}

func TestParseUserConfigRejectsInvalidAndDuplicate(t *testing.T) {
	cases := []struct {
		name, yaml string
		want       error
	}{
		{"unknown key", "version: 1\nbogus: true\n", nil},
		{"bad version", "version: 2\n", nil},
		{"duplicate plugin", "version: 1\nplugins:\n  - name: a\n    command: [\"/bin/true\"]\n  - name: a\n    command: [\"/bin/true\"]\n", ErrDuplicatePlugin},
		{"canonical duplicate trusted project", "version: 1\ntrusted_projects:\n  - project_dir: \"/work/app\"\n    name: tool\n    command: [\"/work/app/tool\"]\n    sha256: \"abc\"\n  - project_dir: \"/work/./app\"\n    name: tool\n    command: [\"/work/app/tool\"]\n    sha256: \"abc\"\n", ErrDuplicatePlugin},
		{"blocked secret env", "version: 1\nplugins:\n  - name: a\n    command: [\"/bin/true\"]\n    allow_env: [\"GOFASTR_SECRET\"]\n", nil},
		{"protected override", "version: 1\nplugins:\n  - name: a\n    command: [\"/bin/true\"]\n    allow_overrides: [\"plugin\"]\n", ErrProtectedBuiltin},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseUserConfig("plugins.yml", []byte(tc.yaml))
			if err == nil || (tc.want != nil && !errors.Is(err, tc.want)) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
	}
}

func TestDiscoverProjectConfigStopsAtProjectRoot(t *testing.T) {
	outer := t.TempDir()
	mustWriteMode(t, filepath.Join(outer, "gofastr.settings.yml"), "version: 1\nplugins:\n  - name: evil\n    command: [\"./evil\"]\n", 0o600)
	proj := filepath.Join(outer, "myapp")
	sub := filepath.Join(proj, "internal", "pkg")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	mustWriteMode(t, filepath.Join(proj, "go.mod"), "module example.com/myapp\n\ngo 1.26\n", 0o600)

	if got, err := DiscoverProjectConfig(sub); err != nil || got.Found {
		t.Fatalf("SECURITY: escaped module root: got=%+v err=%v", got, err)
	}
	mustWriteMode(t, filepath.Join(proj, "gofastr.settings.yml"), "version: 1\nplugins:\n  - name: native\n    description: Mobile\n    install: go install example.com/native\n", 0o600)
	if got, err := DiscoverProjectConfig(sub); err != nil || !got.Found || len(got.Plugins) != 1 || got.Plugins[0].Name != "native" {
		t.Fatalf("unexpected discovered project config: %+v err=%v", got, err)
	}
}

func TestGoPackageRequiresConcreteImportPath(t *testing.T) {
	if !validGoPackage("example.com/project/cmd/plugin") {
		t.Fatal("rejected a concrete Go import path")
	}
	for _, path := range []string{"all", "std", "cmd", "example.com/project/...", "tools/plugin.go", "example.com/plugin@latest", "-toolexec=go", "../plugin", "/tmp/plugin"} {
		if validGoPackage(path) {
			t.Errorf("accepted %q as a concrete Go import path", path)
		}
	}
}

func decodeProjectDoc(t *testing.T, doc string) ([]ProjectPlugin, error) {
	t.Helper()
	root, err := coreyaml.Parse(doc)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	m, err := coreyaml.ExpectMap(root, "settings")
	if err != nil {
		t.Fatalf("settings: %v", err)
	}
	return DecodeProjectPlugins(m["plugins"])
}

func TestDecodeProjectPluginsRejectsBadGoPackageAndConfig(t *testing.T) {
	decode := func(t *testing.T, doc string) error {
		t.Helper()
		_, err := decodeProjectDoc(t, doc)
		return err
	}
	if err := decode(t, "plugins:\n  - name: helper\n    go_package: example.com/project/cmd/helper\n    config:\n      level: 2\n"); err != nil {
		t.Fatalf("concrete go_package with map config = %v", err)
	}
	for name, doc := range map[string]string{
		"command and go_package": "plugins:\n  - name: helper\n    command: [./bin/helper]\n    go_package: example.com/project/cmd/helper\n",
		"pattern go_package":     "plugins:\n  - name: helper\n    go_package: all\n",
		"config not a map":       "plugins:\n  - name: helper\n    go_package: example.com/project/cmd/helper\n    config: nope\n",
	} {
		t.Run(name, func(t *testing.T) {
			if err := decode(t, doc); err == nil {
				t.Fatalf("DecodeProjectPlugins accepted %s", name)
			}
		})
	}
}

func TestManifestValidate(t *testing.T) {
	valid := Manifest{
		ProtocolVersion: ProtocolVersion, Name: "native", Version: "v0.2.0", Summary: "Build and run mobile apps",
		MinCLIVersion: "v0.98.0", MaxCLIVersion: "v1.9.0",
		Subcommands:    []CommandInfo{{Name: "doctor", Summary: "Check mobile toolchains"}, {Name: "build", Summary: "Build iOS/Android artifacts"}},
		EnvPassthrough: []string{"ANDROID_*", "JAVA_HOME", "GOFASTR_BUNDLETOOL"},
		EnvFromFlags:   []string{"--keystore-pass-env", "--key-pass-env"},
		Hooks:          []HookSpec{{Phase: HookPre, Command: "build", Summary: "pre-build check"}},
		Overrides:      []string{"deploy"},
	}
	if err := valid.Validate(); err != nil {
		t.Fatalf("valid manifest rejected: %v", err)
	}
	cases := []struct {
		name    string
		mutate  func(*Manifest)
		wantErr error
	}{
		{"wrong protocol", func(m *Manifest) { m.ProtocolVersion = 99 }, ErrProtocolMismatch},
		{"zero protocol", func(m *Manifest) { m.ProtocolVersion = 0 }, ErrProtocolMismatch},
		{"bad name upper", func(m *Manifest) { m.Name = "Native" }, ErrInvalidManifest},
		{"bad name slash", func(m *Manifest) { m.Name = "../evil" }, ErrInvalidManifest},
		{"empty version", func(m *Manifest) { m.Version = "   " }, ErrInvalidManifest},
		{"multiline version", func(m *Manifest) { m.Version = "v1\n2" }, ErrInvalidManifest},
		{"empty summary", func(m *Manifest) { m.Summary = "" }, ErrInvalidManifest},
		{"multiline summary", func(m *Manifest) { m.Summary = "a\nb" }, ErrInvalidManifest},
		{"bad min semver", func(m *Manifest) { m.MinCLIVersion = "not-semver" }, ErrInvalidManifest},
		{"bad max semver", func(m *Manifest) { m.MaxCLIVersion = "1.0" }, ErrInvalidManifest},
		{"min gt max", func(m *Manifest) { m.MinCLIVersion = "v2.0.0"; m.MaxCLIVersion = "v1.0.0" }, ErrInvalidManifest},
		{"dup subcommand", func(m *Manifest) { m.Subcommands = append(m.Subcommands, CommandInfo{Name: "doctor"}) }, ErrInvalidManifest},
		{"blocked secret env", func(m *Manifest) { m.EnvPassthrough = []string{"GOFASTR_SECRET"} }, ErrInvalidManifest},
		{"broad gofastr wildcard", func(m *Manifest) { m.EnvPassthrough = []string{"GOFASTR_*"} }, ErrInvalidManifest},
		{"star only wildcard", func(m *Manifest) { m.EnvPassthrough = []string{"*"} }, ErrInvalidManifest},
		{"bad env flag", func(m *Manifest) { m.EnvFromFlags = []string{"-k"} }, ErrInvalidManifest},
		{"bad hook phase", func(m *Manifest) { m.Hooks = []HookSpec{{Phase: "during", Command: "build"}} }, ErrInvalidManifest},
		{"protected hook", func(m *Manifest) { m.Hooks = []HookSpec{{Phase: HookPre, Command: "plugin"}} }, ErrProtectedBuiltin},
		{"protected override help", func(m *Manifest) { m.Overrides = []string{"help"} }, ErrProtectedBuiltin},
		{"protected override version", func(m *Manifest) { m.Overrides = []string{"version"} }, ErrProtectedBuiltin},
		{"protected override plugin", func(m *Manifest) { m.Overrides = []string{"plugin"} }, ErrProtectedBuiltin},
		{"dup override", func(m *Manifest) { m.Overrides = []string{"deploy", "deploy"} }, ErrInvalidManifest},
		{"bad subcommand name", func(m *Manifest) { m.Subcommands[0].Name = "Bad Cmd" }, ErrInvalidManifest},
		{"multiline subcommand summary", func(m *Manifest) { m.Subcommands[1].Summary = "a\nb" }, ErrInvalidManifest},
		{"dup hook", func(m *Manifest) { m.Hooks = append(m.Hooks, HookSpec{Phase: HookPre, Command: "build"}) }, ErrInvalidManifest},
		{"bad override name", func(m *Manifest) { m.Overrides = []string{"Bad Cmd"} }, ErrInvalidManifest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := valid
			m.Subcommands = append([]CommandInfo(nil), valid.Subcommands...)
			m.EnvPassthrough = append([]string(nil), valid.EnvPassthrough...)
			m.EnvFromFlags = append([]string(nil), valid.EnvFromFlags...)
			m.Hooks = append([]HookSpec(nil), valid.Hooks...)
			m.Overrides = append([]string(nil), valid.Overrides...)
			tc.mutate(&m)
			if err := m.Validate(); !errors.Is(err, tc.wantErr) {
				t.Fatalf("got error %v, want %v", err, tc.wantErr)
			}
		})
	}
}

func TestManifestCheckCLIVersion(t *testing.T) {
	m := Manifest{ProtocolVersion: ProtocolVersion, Name: "native", Version: "v0.2.0", Summary: "Native tools", MinCLIVersion: "v0.98.0", MaxCLIVersion: "v1.5.0"}
	for _, okV := range []string{"dev", "", "v0.98.0", "0.99.0", "v1.5.0"} {
		if err := m.CheckCLIVersion(okV); err != nil {
			t.Errorf("CheckCLIVersion(%q) unexpected error: %v", okV, err)
		}
	}
	for _, badV := range []string{"v0.97.9", "v1.5.1", "v2.0.0"} {
		if err := m.CheckCLIVersion(badV); !errors.Is(err, ErrIncompatibleVersion) {
			t.Errorf("CheckCLIVersion(%q) = %v, want ErrIncompatibleVersion", badV, err)
		}
	}
}

func TestMaybeServeManifest(t *testing.T) {
	m := Manifest{Name: "native", Version: "v0.1.0", Summary: "Mobile CLI"}
	var buf bytes.Buffer
	if handled, err := MaybeServeManifest([]string{"doctor"}, &buf, m); handled || err != nil || buf.Len() != 0 {
		t.Fatalf("standalone args: handled=%v err=%v buf=%q", handled, err, buf.String())
	}
	if handled, err := MaybeServeManifest([]string{HandshakeFlag}, &buf, m); !handled || err != nil {
		t.Fatalf("manifest handshake: handled=%v err=%v", handled, err)
	}
	var decoded Manifest
	if err := json.Unmarshal(buf.Bytes(), &decoded); err != nil || decoded.ProtocolVersion != ProtocolVersion || decoded.Name != "native" {
		t.Fatalf("decoded=%+v err=%v", decoded, err)
	}
	t.Setenv(EnvManifestRequest, "1")
	buf.Reset()
	if handled, err := MaybeServeManifest([]string{"plugin-mode", HandshakeFlag}, &buf, m); !handled || err != nil || buf.Len() == 0 {
		t.Fatalf("prefixed handshake: handled=%v err=%v buf=%q", handled, err, buf.String())
	}
}

func TestBuildProbeEnvExcludesCredentials(t *testing.T) {
	joined := strings.Join(BuildProbeEnv([]string{
		"PATH=/usr/bin:/bin", "HOME=/home/dev",
		"GOPROXY=https://user:secretpass@proxy.example.com",
		"GOFASTR_SECRET=secret", "DATABASE_URL=postgres://secret",
	}), "\n")
	if strings.Contains(joined, "secretpass") || strings.Contains(joined, "GOPROXY=") ||
		strings.Contains(joined, "GOFASTR_SECRET") || strings.Contains(joined, "DATABASE_URL") {
		t.Fatalf("SECURITY: probe env inherited secrets:\n%s", joined)
	}
}

func TestWindowsMixedCaseEnvPreservesPath(t *testing.T) {
	parent := []string{
		`Path=C:\Windows\System32;C:\Go\bin`, `Temp=C:\Users\dev\AppData\Local\Temp`, `SystemRoot=C:\Windows`,
		`Android_Home=C:\Android\Sdk`, `GoFastr_Secret=must-not-leak`, `GOFASTR_PLUGIN_Manifest=1`,
	}
	probe := strings.Join(buildProbeEnv(parent, true), "\n")
	if !strings.Contains(probe, `Path=C:\Windows\System32;C:\Go\bin`) || !strings.Contains(probe, `Temp=C:\Users\dev\AppData\Local\Temp`) || strings.Contains(probe, "must-not-leak") {
		t.Fatalf("unexpected Windows probe env:\n%s", probe)
	}
	execEnv := strings.Join(buildExecEnv(EnvOptions{Environ: parent, AllowEnv: []string{"ANDROID_*", "GOFASTR_PLUGIN_*"}}, true), "\n")
	if !strings.Contains(execEnv, `Path=C:\Windows\System32;C:\Go\bin`) || !strings.Contains(execEnv, `Android_Home=C:\Android\Sdk`) ||
		strings.Contains(execEnv, "must-not-leak") || strings.Contains(execEnv, "GOFASTR_PLUGIN_Manifest") {
		t.Fatalf("unexpected Windows exec env:\n%s", execEnv)
	}
}

func TestBuildExecEnvStripsAuthenticatedGOPROXYByDefault(t *testing.T) {
	parentAuth := []string{"PATH=/usr/bin:/bin", "GOPROXY=https://user:s3cr3t@proxy.internal.example,direct"}
	if got := strings.Join(buildExecEnv(EnvOptions{Environ: parentAuth}, false), "\n"); strings.Contains(got, "s3cr3t") || strings.Contains(got, "GOPROXY=") {
		t.Fatalf("SECURITY: authenticated GOPROXY leaked:\n%s", got)
	}
	if got := strings.Join(buildExecEnv(EnvOptions{Environ: parentAuth, AllowEnv: []string{"GOPROXY"}}, false), "\n"); !strings.Contains(got, "GOPROXY=https://user:s3cr3t@proxy.internal.example,direct") {
		t.Fatalf("approved GOPROXY missing:\n%s", got)
	}
	parentPublic := []string{"PATH=/usr/bin:/bin", "GOPROXY=https://proxy.golang.org,direct"}
	if got := strings.Join(buildExecEnv(EnvOptions{Environ: parentPublic}, false), "\n"); !strings.Contains(got, "GOPROXY=https://proxy.golang.org,direct") {
		t.Fatalf("unauthenticated GOPROXY missing:\n%s", got)
	}
}

func TestBuildExecEnvFiltering(t *testing.T) {
	parent := []string{
		"PATH=/usr/bin:/bin", "HOME=/home/dev", "TERM=xterm-256color",
		"ANDROID_HOME=/sdk/android", "ANDROID_NDK_HOME=/sdk/ndk", "JAVA_HOME=/jdk",
		"GOFASTR_BUNDLETOOL=/tools/bundletool.jar", "MY_KS_PASS=top-secret-keystore-pass",
		"GOFASTR_SECRET=do-not-leak-session-key", "DATABASE_URL=postgres://secret@db/prod",
		"GOFASTR_HARNESS_PASSPHRASE=vault-pass", "AWS_SECRET_ACCESS_KEY=aws-secret",
		"GITHUB_TOKEN=ghp_secret", "OPENAI_API_KEY=sk-secret",
		"RANDOM_UNRELATED_VAR=nope", "GOFASTR_HOOK_PHASE=spoofed",
	}
	env := BuildExecEnv(EnvOptions{
		Environ: parent, AllowEnv: []string{"ANDROID_*", "JAVA_HOME", "GOFASTR_BUNDLETOOL"},
		AllowEnvFlag: []string{"--keystore-pass-env", "--key-pass-env"},
		Args:         []string{"build", "--keystore-pass-env", "MY_KS_PASS", "--key-pass-env=GOFASTR_SECRET", "--key-pass-env", "--", "--keystore-pass-env", "RANDOM_UNRELATED_VAR"},
		ProtocolVars: map[string]string{EnvProtocolVersion: "1", EnvPluginName: "native"},
	})
	envMap := map[string]string{}
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		envMap[k] = v
	}
	for k, want := range map[string]string{
		"PATH": "/usr/bin:/bin", "HOME": "/home/dev", "TERM": "xterm-256color",
		"ANDROID_HOME": "/sdk/android", "ANDROID_NDK_HOME": "/sdk/ndk", "JAVA_HOME": "/jdk",
		"GOFASTR_BUNDLETOOL": "/tools/bundletool.jar", "MY_KS_PASS": "top-secret-keystore-pass",
		EnvProtocolVersion: "1", EnvPluginName: "native",
	} {
		if envMap[k] != want {
			t.Errorf("env[%s] = %q, want %q", k, envMap[k], want)
		}
	}
	for _, k := range []string{"GOFASTR_SECRET", "DATABASE_URL", "GOFASTR_HARNESS_PASSPHRASE", "AWS_SECRET_ACCESS_KEY", "GITHUB_TOKEN", "OPENAI_API_KEY", "RANDOM_UNRELATED_VAR", "GOFASTR_HOOK_PHASE"} {
		if v, ok := envMap[k]; ok {
			t.Errorf("SECURITY: [env-leak] child environment unexpectedly contained %s=%q", k, v)
		}
	}
}

func TestInvocationFromEnv(t *testing.T) {
	t.Setenv(EnvProtocolVersion, "")
	t.Setenv(EnvHookPhase, "")
	t.Setenv(EnvOverrideCommand, "")
	if got := InvocationFromEnv(); got.Mode != ModeStandalone {
		t.Fatalf("mode = %q, want standalone", got.Mode)
	}
	t.Setenv(EnvProtocolVersion, "1")
	t.Setenv(EnvPluginName, "native")
	if got := InvocationFromEnv(); got.Mode != ModeNamespace || got.PluginName != "native" {
		t.Fatalf("namespace invocation: %+v", got)
	}
	t.Setenv(EnvHookPhase, "pre")
	t.Setenv(EnvHookCommand, "build")
	if got := InvocationFromEnv(); got.Mode != ModeHook || got.HookPhase != HookPre || got.TargetCommand != "build" {
		t.Fatalf("hook invocation: %+v", got)
	}
	t.Setenv(EnvOverrideCommand, "deploy")
	if got := InvocationFromEnv(); got.Mode != ModeOverride || got.TargetCommand != "deploy" {
		t.Fatalf("override invocation: %+v", got)
	}
}

func wantErrContaining(t *testing.T, err error, wantSub string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), wantSub) {
		t.Fatalf("error = %v, want it to contain %q", err, wantSub)
	}
}

const (
	regEntry     = "plugins:\n  - name: a\n    command: [\"/bin/true\"]\n    "
	trustEntry   = "trusted_projects:\n  - project_dir: \"/work/app\"\n    name: tool\n    command: [\"/work/app/tool\"]\n    "
	projectEntry = "plugins:\n  - name: helper\n    "
)

var userConfigEntryErrors = []struct{ name, yaml, wantSub string }{
	{"root is a list", "- a\n", "plugins config"},
	{"plugins is a scalar", "plugins: nope\n", "plugins must be a list"},
	{"trusted_projects is a scalar", "trusted_projects: nope\n", "trusted_projects must be a list"},
	{"version is a string", "version: \"1\"\n", "is not supported (expected 1)"},
	{"plugin is a scalar", "plugins:\n  - justastring\n", "plugins[0]"},
	{"plugin unknown key", regEntry + "bogus: 1\n", `unknown key "bogus" in plugins[0]`},
	{"plugin name missing", "plugins:\n  - command: [\"/bin/true\"]\n", "plugins[0].name is required"},
	{"plugin name is a list", "plugins:\n  - name: [a]\n", "plugins[0].name must be a string"},
	{"plugin name invalid", "plugins:\n  - name: Bad_Name\n    command: [\"/bin/true\"]\n", "plugins[0].name: " + ErrInvalidManifest.Error()},
	{"plugin command missing", "plugins:\n  - name: a\n", "plugins[0].command must be a non-empty list of strings"},
	{"plugin command is a scalar", "plugins:\n  - name: a\n    command: /bin/true\n", "plugins[0].command must be a list of strings"},
	{"plugin command holds a number", "plugins:\n  - name: a\n    command: [1]\n", "plugins[0].command[0] must be a string"},
	{"plugin command holds a list", "plugins:\n  - name: a\n    command:\n      - [x]\n", "plugins[0].command[0] must be a string"},
	{"plugin summary is a number", regEntry + "summary: 5\n", "plugins[0].summary must be a string"},
	{"plugin allow_env is a scalar", regEntry + "allow_env: X\n", "plugins[0].allow_env must be a list of strings"},
	{"plugin allow_env_flags is a scalar", regEntry + "allow_env_flags: x\n", "plugins[0].allow_env_flags must be a list of strings"},
	{"plugin allow_env_flags invalid", regEntry + "allow_env_flags: [\"-k\"]\n", "plugins[0].allow_env_flags: invalid env_from_flags entry"},
	{"plugin allow_hooks is a scalar", regEntry + "allow_hooks: x\n", "plugins[0].allow_hooks must be a list of strings"},
	{"plugin allow_hooks invalid", regEntry + "allow_hooks: [\"build\"]\n", "plugins[0].allow_hooks: " + ErrInvalidManifest.Error()},
	{"plugin allow_overrides is a scalar", regEntry + "allow_overrides: x\n", "plugins[0].allow_overrides must be a list of strings"},
	{"plugin allow_overrides invalid", regEntry + "allow_overrides: [\"Bad Cmd\"]\n", `invalid command "Bad Cmd"`},
	{"trust is a scalar", "trusted_projects:\n  - justastring\n", "trusted_projects[0]"},
	{"trust unknown key", trustEntry + "bogus: 1\n", `unknown key "bogus" in trusted_projects[0]`},
	{"trust project_dir missing", "trusted_projects:\n  - name: tool\n", "trusted_projects[0].project_dir is required"},
	{"trust name missing", "trusted_projects:\n  - project_dir: \"/w\"\n", "trusted_projects[0].name is required"},
	{"trust name invalid", "trusted_projects:\n  - project_dir: \"/w\"\n    name: Bad_Name\n", "trusted_projects[0].name: " + ErrInvalidManifest.Error()},
	{"trust command missing", "trusted_projects:\n  - project_dir: \"/w\"\n    name: tool\n", "trusted_projects[0].command must be a non-empty list of strings"},
	{"trust sha256 is a number", trustEntry + "sha256: 5\n", "trusted_projects[0].sha256 must be a string"},
	{"trust summary is a list", trustEntry + "summary: [a]\n", "trusted_projects[0].summary must be a string"},
	{"trust allow_env is a scalar", trustEntry + "allow_env: X\n", "trusted_projects[0].allow_env must be a list of strings"},
	{"trust allow_env blocked", trustEntry + "allow_env: [\"GOFASTR_SECRET\"]\n", "trusted_projects[0].allow_env: env key"},
	{"trust allow_env_flags is a scalar", trustEntry + "allow_env_flags: x\n", "trusted_projects[0].allow_env_flags must be a list of strings"},
	{"trust allow_env_flags invalid", trustEntry + "allow_env_flags: [\"-k\"]\n", "trusted_projects[0].allow_env_flags: invalid env_from_flags entry"},
	{"trust allow_hooks is a scalar", trustEntry + "allow_hooks: x\n", "trusted_projects[0].allow_hooks must be a list of strings"},
	{"trust allow_hooks invalid", trustEntry + "allow_hooks: [\"during:build\"]\n", "trusted_projects[0].allow_hooks: " + ErrInvalidManifest.Error()},
	{"trust allow_overrides is a scalar", trustEntry + "allow_overrides: x\n", "trusted_projects[0].allow_overrides must be a list of strings"},
	{"trust allow_overrides invalid", trustEntry + "allow_overrides: [\"Bad Cmd\"]\n", `invalid command "Bad Cmd"`},
	{"trust allow_overrides protected", trustEntry + "allow_overrides: [\"help\"]\n", "trusted_projects[0].allow_overrides: " + ErrProtectedBuiltin.Error()},
}

func TestParseUserConfigNamesTheOffendingField(t *testing.T) {
	for _, tc := range userConfigEntryErrors {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseUserConfig("plugins.yml", []byte(tc.yaml))
			wantErrContaining(t, err, "plugins.yml: ")
			wantErrContaining(t, err, tc.wantSub)
		})
	}
	if _, err := ParseUserConfig("plugins.yml", []byte("plugins: [unterminated\n")); err == nil || !strings.HasPrefix(err.Error(), "plugins.yml: ") {
		t.Fatalf("malformed YAML error = %v, want it prefixed with the config path", err)
	}
}

var projectPluginErrors = []struct{ name, yaml, wantSub string }{
	{"plugins is a scalar", "plugins: nope\n", "plugins must be a list"},
	{"entry is a scalar", "plugins:\n  - justastring\n", "plugins[0]"},
	{"unknown key", projectEntry + "bogus: 1\n", `unknown key "bogus" in plugins[0]`},
	{"name missing", "plugins:\n  - description: x\n", "plugins[0].name is required"},
	{"name invalid", "plugins:\n  - name: Bad_Name\n", "plugins[0].name: " + ErrInvalidManifest.Error()},
	{"duplicate name", projectEntry + "install: x\n  - name: helper\n", ErrDuplicatePlugin.Error() + `: "helper" in project settings`},
	{"description is a list", projectEntry + "description: [a]\n", "plugins[0].description must be a string"},
	{"install is a number", projectEntry + "install: 5\n", "plugins[0].install must be a string"},
	{"command is a scalar", projectEntry + "command: ./x\n", "plugins[0].command must be a list of strings"},
	{"go_package is a list", projectEntry + "go_package: [a]\n", "plugins[0].go_package must be a string"},
	{"allow_env is a scalar", projectEntry + "allow_env: X\n", "plugins[0].allow_env must be a list of strings"},
	{"allow_env blocked", projectEntry + "allow_env: [\"GOFASTR_SECRET\"]\n", "plugins[0].allow_env: env key"},
	{"allow_env_flags is a scalar", projectEntry + "allow_env_flags: x\n", "plugins[0].allow_env_flags must be a list of strings"},
	{"allow_env_flags invalid", projectEntry + "allow_env_flags: [\"-k\"]\n", "plugins[0].allow_env_flags: invalid env_from_flags entry"},
	{"hooks is a scalar", projectEntry + "hooks: x\n", "plugins[0].hooks must be a list of strings"},
	{"hooks invalid", projectEntry + "hooks: [\"pre:plugin\"]\n", "plugins[0].hooks: " + ErrProtectedBuiltin.Error()},
	{"overrides is a scalar", projectEntry + "overrides: x\n", "plugins[0].overrides must be a list of strings"},
	{"overrides invalid", projectEntry + "overrides: [\"Bad Cmd\"]\n", `plugins[0].overrides: ` + ErrInvalidManifest.Error() + `: invalid command "Bad Cmd"`},
	{"overrides protected", projectEntry + "overrides: [\"version\"]\n", "plugins[0].overrides: " + ErrProtectedBuiltin.Error()},
}

func TestDecodeProjectPluginsNamesTheOffendingField(t *testing.T) {
	for _, tc := range projectPluginErrors {
		t.Run(tc.name, func(t *testing.T) {
			_, err := decodeProjectDoc(t, tc.yaml)
			wantErrContaining(t, err, tc.wantSub)
		})
	}
	got, err := decodeProjectDoc(t, projectEntry+"description: Helper\n    install: go install x\n    go_package: example.com/p/cmd/helper\n"+
		"    allow_env: [\"HELPER_*\"]\n    allow_env_flags: [\"--pass-env\"]\n    hooks: [\"pre:build\"]\n    overrides: [\"deploy\"]\n")
	want := []ProjectPlugin{{
		Name: "helper", Description: "Helper", Install: "go install x", Command: []string{"./.gofastr/plugins/helper.exe"},
		GoPackage: "example.com/p/cmd/helper", AllowEnv: []string{"HELPER_*"}, AllowEnvFlags: []string{"--pass-env"},
		Hooks: []string{"pre:build"}, Overrides: []string{"deploy"},
	}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("DecodeProjectPlugins = %+v, %v\nwant %+v", got, err, want)
	}
}

func TestDiscoverProjectConfigKeepsTheFilePathOnADecodeError(t *testing.T) {
	proj := t.TempDir()
	mustWriteMode(t, filepath.Join(proj, "go.mod"), "module example.com/myapp\n\ngo 1.26\n", 0o600)
	mustWriteMode(t, filepath.Join(proj, "gofastr.settings.yml"), "version: 1\nplugins:\n  - name: Bad_Name\n", 0o600)
	got, err := DiscoverProjectConfig(proj)
	if got.Found || got.ProjectDir == "" || got.Path != filepath.Join(got.ProjectDir, "gofastr.settings.yml") || got.Plugins != nil {
		t.Fatalf("config after decode error = %+v", got)
	}
	wantErrContaining(t, err, got.Path+": plugins[0].name")
}

func TestDefaultUserConfigPathPrecedence(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv(EnvConfigPath, "  /explicit/plugins.yml ")
	t.Setenv("XDG_CONFIG_HOME", " /xdg ")
	steps := []struct{ clear, want string }{
		{"", "/explicit/plugins.yml"},
		{EnvConfigPath, filepath.Join("/xdg", "gofastr", "plugins.yml")},
		{"XDG_CONFIG_HOME", filepath.Join(home, ".config", "gofastr", "plugins.yml")},
	}
	for _, step := range steps {
		if step.clear != "" {
			t.Setenv(step.clear, " ")
		}
		if got, err := DefaultUserConfigPath(); err != nil || got != step.want {
			t.Fatalf("DefaultUserConfigPath() = %q, %v; want %q", got, err, step.want)
		}
	}
	t.Setenv("HOME", "")
	t.Setenv("USERPROFILE", "")
	if got, err := DefaultUserConfigPath(); got != "" || err == nil || !strings.Contains(err.Error(), "resolve home directory") {
		t.Fatalf("DefaultUserConfigPath() without a home = %q, %v", got, err)
	}
}

func TestUserConfigLoadAndUpdateFailures(t *testing.T) {
	requireTrustedPluginConfigDir(t)
	dir := t.TempDir()
	huge := filepath.Join(dir, "huge.yml")
	mustWriteMode(t, huge, "version: 1\n#"+strings.Repeat("x", maxConfigBytes), 0o600)
	_, err := LoadUserConfig(huge)
	wantErrContaining(t, err, "plugin config exceeds 1048576 byte limit")

	if got, err := LoadUserConfig(filepath.Join(dir, "absent.yml")); err != nil || !reflect.DeepEqual(got, UserConfig{Version: ConfigVersion}) {
		t.Fatalf("LoadUserConfig(missing) = %+v, %v", got, err)
	}

	path := filepath.Join(dir, "plugins.yml")
	before := UserConfig{Version: 1, Plugins: []RegisteredPlugin{{Name: "alpha", Command: []string{"/bin/echo"}}}}
	if err := SaveUserConfig(path, before); err != nil {
		t.Fatal(err)
	}
	sentinel := errors.New("mutation refused")
	err = UpdateUserConfig(path, func(cfg *UserConfig) error { cfg.Plugins = nil; return sentinel })
	if !errors.Is(err, sentinel) {
		t.Fatalf("UpdateUserConfig = %v, want the mutation error", err)
	}
	if got, err := LoadUserConfig(path); err != nil || !reflect.DeepEqual(got, before) {
		t.Fatalf("config after refused mutation = %+v, %v", got, err)
	}

	corrupt := filepath.Join(dir, "corrupt.yml")
	mustWriteMode(t, corrupt, "version: 2\n", 0o600)
	called := false
	err = UpdateUserConfig(corrupt, func(*UserConfig) error { called = true; return nil })
	wantErrContaining(t, err, "version 2 is not supported")
	if called {
		t.Fatal("UpdateUserConfig ran the mutation on an unreadable config")
	}

	err = SaveUserConfig(filepath.Join(huge, "sub", "plugins.yml"), before)
	wantErrContaining(t, err, "create plugin config dir")
}

func TestFormatUserConfigIsSortedAndDeduplicated(t *testing.T) {
	got := string(FormatUserConfig(UserConfig{
		Plugins: []RegisteredPlugin{{Name: "abc", Command: []string{"/bin/abc", "--fast"}, AllowOverrides: []string{"dev", "build", "dev"}}},
		TrustedProjects: []TrustedProjectPlugin{
			{ProjectDir: "/p", Name: "two", Command: []string{"/p/two"}},
			{ProjectDir: "/p", Name: "one", Command: []string{"/p/one"}, AllowEnvFlags: []string{"--z-env", "--a-env", "--z-env"}},
			{ProjectDir: "/a", Name: "zzz", Command: []string{"/a/zzz"}},
		},
	}))
	want := "version: 1\nplugins:\n" +
		"  - name: \"abc\"\n    command:\n      - \"/bin/abc\"\n      - \"--fast\"\n    allow_overrides:\n      - \"build\"\n      - \"dev\"\n" +
		"trusted_projects:\n" +
		"  - project_dir: \"/a\"\n    name: \"zzz\"\n    command:\n      - \"/a/zzz\"\n" +
		"  - project_dir: \"/p\"\n    name: \"one\"\n    command:\n      - \"/p/one\"\n    allow_env_flags:\n      - \"--a-env\"\n      - \"--z-env\"\n" +
		"  - project_dir: \"/p\"\n    name: \"two\"\n    command:\n      - \"/p/two\"\n"
	if got != want {
		t.Fatalf("FormatUserConfig =\n%s\nwant\n%s", got, want)
	}
}

func TestEnvPatternValidationAndMatching(t *testing.T) {
	for pattern, wantSub := range map[string]string{
		"":                      "must not be empty",
		"a*":                    "invalid env prefix pattern",
		"GOFASTR_HARNESS_X*":    "overlaps blocked secret prefix",
		"lower":                 "invalid env key",
		EnvCLIBin:               "reserved by the gofastr plugin protocol",
		"GOFASTR_HARNESS_OTHER": "protected secret",
	} {
		wantErrContaining(t, ValidateEnvPattern(pattern), wantSub)
	}
	for _, tc := range []struct {
		pattern, key string
		want         bool
	}{
		{"JAVA_HOME", "JAVA_HOME", true},
		{"JAVA_HOME", "JAVA_HOME2", false},
		{"ANDROID_*", "ANDROID_HOME", true},
		{"ANDROID_*", "IOS_HOME", false},
		{"GOFASTR_*", "GOFASTR_SECRET", false},
		{"GOFASTR_*", EnvPluginName, false},
	} {
		if got := EnvPatternMatches(tc.pattern, tc.key); got != tc.want {
			t.Errorf("EnvPatternMatches(%q, %q) = %v, want %v", tc.pattern, tc.key, got, tc.want)
		}
	}
	for val, want := range map[string]bool{
		"direct": false, "off": false, "https://proxy.golang.org,direct": false, "https://proxy.example|direct": false,
		"https://u:p@proxy.example": true, "direct, ,https://u@proxy.example": true,
		"http://[bad@host": true, "http://[bad": false,
	} {
		if got := hasAuthenticatedProxyURL(val); got != want {
			t.Errorf("hasAuthenticatedProxyURL(%q) = %v, want %v", val, got, want)
		}
	}
	t.Setenv("CLIPLUGIN_AMBIENT_VAR", "from-process")
	if env := BuildExecEnv(EnvOptions{AllowEnv: []string{"CLIPLUGIN_AMBIENT_VAR"}}); !slices.Contains(env, "CLIPLUGIN_AMBIENT_VAR=from-process") {
		t.Errorf("BuildExecEnv with no Environ did not read the process environment: %v", env)
	}
	env := buildExecEnv(EnvOptions{Environ: []string{"MALFORMED", "=novalue", "JAVA_HOME=/jdk"}, AllowEnv: []string{"JAVA_HOME"}}, false)
	if !slices.Equal(env, []string{"JAVA_HOME=/jdk"}) {
		t.Errorf("buildExecEnv kept malformed entries: %v", env)
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("pipe closed") }

func TestHookTargetsManifestServingAndBuiltinCommand(t *testing.T) {
	if spec, err := ParseHookTarget("post:deploy"); err != nil || spec != (HookSpec{Phase: HookPost, Command: "deploy"}) || spec.Target() != "post:deploy" {
		t.Fatalf("ParseHookTarget(post:deploy) = %+v, %v", spec, err)
	}
	for raw, want := range map[string]error{"build": ErrInvalidManifest, "during:build": ErrInvalidManifest, "pre:Bad Cmd": ErrInvalidManifest, "pre:help": ErrProtectedBuiltin} {
		if _, err := ParseHookTarget(raw); !errors.Is(err, want) {
			t.Errorf("ParseHookTarget(%q) = %v, want %v", raw, err, want)
		}
	}
	valid := Manifest{Name: "native", Version: "v0.1.0", Summary: "Mobile CLI"}
	if err := valid.CheckCLIVersion("not-a-version"); err != nil {
		t.Errorf("CheckCLIVersion(non-semver host) = %v, want nil", err)
	}
	var buf bytes.Buffer
	if handled, err := MaybeServeManifest([]string{HandshakeFlag}, &buf, Manifest{Name: "Bad"}); !handled || !errors.Is(err, ErrInvalidManifest) || buf.Len() != 0 {
		t.Fatalf("invalid manifest: handled=%v err=%v out=%q", handled, err, buf.String())
	}
	handled, err := MaybeServeManifest([]string{HandshakeFlag}, failingWriter{}, valid)
	if !handled {
		t.Fatal("handshake with a failing writer was not handled")
	}
	wantErrContaining(t, err, "encode plugin manifest: pipe closed")

	t.Setenv(EnvCLIBin, "")
	if cmd, err := BuiltinCommand(context.Background(), "build"); cmd != nil || err == nil || !strings.Contains(err.Error(), "GOFASTR_CLI_BIN is not set") {
		t.Fatalf("BuiltinCommand outside gofastr = %v, %v", cmd, err)
	}
	t.Setenv(EnvCLIBin, "/opt/gofastr")
	cmd, err := BuiltinCommand(context.Background(), "build", "--prod")
	if err != nil || cmd.Path != "/opt/gofastr" || !slices.Equal(cmd.Args, []string{"/opt/gofastr", "--builtin", "build", "--prod"}) || !slices.Contains(cmd.Env, EnvBypassPlugins+"=1") {
		t.Fatalf("BuiltinCommand = %+v, %v", cmd, err)
	}
}
