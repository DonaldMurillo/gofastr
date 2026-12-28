package cliplugin

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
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

func TestDecodeProjectPluginsRejectsBadGoPackageAndConfig(t *testing.T) {
	decode := func(t *testing.T, doc string) error {
		t.Helper()
		root, err := coreyaml.Parse(doc)
		if err != nil {
			t.Fatalf("parse: %v", err)
		}
		m, err := coreyaml.ExpectMap(root, "settings")
		if err != nil {
			t.Fatalf("settings: %v", err)
		}
		_, err = DecodeProjectPlugins(m["plugins"])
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
