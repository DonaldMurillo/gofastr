package cliplugin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/childexit/childexittest"
)

func TestRunReportsItsOwnExitWithAProgramLeftRunning(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs /bin/sh")
	}
	prev := ExecGracePeriod
	ExecGracePeriod = 300 * time.Millisecond
	t.Cleanup(func() { ExecGracePeriod = prev })
	for _, want := range []int{0, 3} {
		var stdout, stderr bytes.Buffer
		code, err := Run(context.Background(), ExecRequest{
			PluginName: "forker",
			Command:    []string{"/bin/sh", "-c", "sleep 60 & echo $!; exit " + strconv.Itoa(want)},
			Stdin:      strings.NewReader(""), Stdout: &stdout, Stderr: &stderr,
		})
		childexittest.WantRunning(t, stdout.String())
		if err != nil || code != want {
			t.Errorf("Run = %d, %v; want %d", code, err, want)
		}
	}
}

func buildTestPlugin(t *testing.T, src string) string {
	t.Helper()
	dir := t.TempDir()
	srcPath := filepath.Join(dir, "main.go")
	if err := os.WriteFile(srcPath, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	binPath := filepath.Join(dir, "testplugin")
	if runtime.GOOS == "windows" {
		binPath += ".exe"
	}
	if out, err := exec.Command("go", "build", "-o", binPath, srcPath).CombinedOutput(); err != nil {
		t.Fatalf("build test plugin: %v\n%s", err, out)
	}
	return binPath
}

const standardPluginSrc = `package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"time"
)

func main() {
	args := os.Args[1:]
	if len(args) == 1 && args[0] == "--gofastr-plugin-manifest" {
		fmt.Print(` + "`" + `{"protocol_version":1,"name":"echo","version":"v0.1.0","summary":"Echo test plugin","min_gofastr_version":"v0.90.0","env_passthrough":["ANDROID_*","JAVA_HOME"],"env_from_flags":["--keystore-pass-env"],"hooks":[{"phase":"pre","command":"build"}],"overrides":["deploy"]}` + "`" + `)
		return
	}
	if len(args) == 0 {
		fmt.Println("usage: echo <cmd>")
		return
	}
	switch args[0] {
	case "inspect":
		wd, _ := os.Getwd()
		env := map[string]string{}
		for _, kv := range os.Environ() {
			if k, v, ok := strings.Cut(kv, "="); ok {
				env[k] = v
			}
		}
		stdinBytes, _ := io.ReadAll(os.Stdin)
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"args": args, "wd": wd, "env": env, "stdin": string(stdinBytes)})
	case "exit":
		code := 1
		if len(args) > 1 {
			if n, err := strconv.Atoi(args[1]); err == nil {
				code = n
			}
		}
		fmt.Fprintf(os.Stderr, "exiting with %d\n", code)
		os.Exit(code)
	case "wait-interrupt":
		sigCh := make(chan os.Signal, 1)
		signal.Notify(sigCh, os.Interrupt)
		fmt.Println("READY")
		select {
		case <-sigCh:
			fmt.Println("INTERRUPTED")
			os.Exit(130)
		case <-time.After(10 * time.Second):
			os.Exit(9)
		}
	default:
		fmt.Println("unknown:", args[0])
		os.Exit(2)
	}
}
`

func TestProbeAndRunEndToEnd(t *testing.T) {
	bin := buildTestPlugin(t, standardPluginSrc)
	m, err := Probe(context.Background(), []string{bin}, "")
	if err != nil || m.Name != "echo" || m.ProtocolVersion != 1 || m.Version != "v0.1.0" {
		t.Fatalf("Probe: m=%+v err=%v", m, err)
	}
	workDir := t.TempDir()
	realWorkDir, err := filepath.EvalSymlinks(workDir)
	if err != nil {
		realWorkDir = workDir
	}
	trickyArgs := []string{"inspect", "--name", "My App (v2); $(rm -rf /)", "--note", "line1\nline2 'quoted' \"double\"", "--keystore-pass-env", "RELEASE_KS_PASS"}
	var stdout, stderr bytes.Buffer
	code, err := Run(context.Background(), ExecRequest{
		PluginName: "echo", Command: []string{bin}, Args: trickyArgs, WorkDir: workDir,
		CLIVersion: "v0.98.0", CLIBin: "/usr/local/bin/gofastr", ProjectRoot: realWorkDir,
		Mode: ModeNamespace, AllowEnv: []string{"ANDROID_*", "JAVA_HOME"}, AllowEnvFlags: []string{"--keystore-pass-env"},
		Environ: append(os.Environ(), "ANDROID_HOME=/opt/android", "RELEASE_KS_PASS=my-signing-pass", "GOFASTR_SECRET=must-not-leak", "DATABASE_URL=postgres://must-not-leak"),
		Stdin:   strings.NewReader("hello stdin"), Stdout: &stdout, Stderr: &stderr,
	})
	if err != nil || code != 0 {
		t.Fatalf("Run: code=%d err=%v stderr=%s", code, err, stderr.String())
	}
	var got struct {
		Args  []string          `json:"args"`
		WD    string            `json:"wd"`
		Env   map[string]string `json:"env"`
		Stdin string            `json:"stdin"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatalf("decode inspect output: %v\nraw: %s", err, stdout.String())
	}
	gotWD, _ := filepath.EvalSymlinks(got.WD)
	if !slices.Equal(got.Args, trickyArgs) || gotWD != realWorkDir || got.Stdin != "hello stdin" {
		t.Fatalf("inspect mismatch: args=%#v wd=%q stdin=%q", got.Args, gotWD, got.Stdin)
	}
	if got.Env["ANDROID_HOME"] != "/opt/android" || got.Env["RELEASE_KS_PASS"] != "my-signing-pass" ||
		got.Env[EnvProtocolVersion] != "1" || got.Env[EnvPluginName] != "echo" || got.Env[EnvCLIVersion] != "v0.98.0" {
		t.Errorf("approved/protocol env mismatch: %+v", got.Env)
	}
	if _, ok := got.Env["GOFASTR_SECRET"]; ok {
		t.Errorf("SECURITY: GOFASTR_SECRET leaked to plugin subprocess")
	}
	if _, ok := got.Env["DATABASE_URL"]; ok {
		t.Errorf("SECURITY: DATABASE_URL leaked to plugin subprocess")
	}
}

func TestRunExitCodePropagation(t *testing.T) {
	bin := buildTestPlugin(t, standardPluginSrc)
	for _, tc := range []struct {
		arg  string
		want int
	}{{"0", 0}, {"1", 1}, {"2", 2}, {"42", 42}} {
		var stdout, stderr bytes.Buffer
		code, err := Run(context.Background(), ExecRequest{
			PluginName: "echo", Command: []string{bin}, Args: []string{"exit", tc.arg}, Stdout: &stdout, Stderr: &stderr,
		})
		if err != nil || code != tc.want || !strings.Contains(stderr.String(), "exiting with "+tc.arg) {
			t.Fatalf("Run(exit %s): code=%d err=%v stderr=%q", tc.arg, code, err, stderr.String())
		}
	}
}

func TestRunForwardsInterruptAndCancelsCleanly(t *testing.T) {
	bin := buildTestPlugin(t, standardPluginSrc)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer pr.Close()
	go func() {
		buf := make([]byte, 64)
		if n, _ := pr.Read(buf); strings.Contains(string(buf[:n]), "READY") {
			cancel()
		}
	}()
	var stderr bytes.Buffer
	done := make(chan int, 1)
	go func() {
		code, err := Run(ctx, ExecRequest{PluginName: "echo", Command: []string{bin}, Args: []string{"wait-interrupt"}, Stdout: pw, Stderr: &stderr})
		_ = pw.Close()
		if err != nil {
			t.Errorf("Run err: %v", err)
		}
		done <- code
	}()
	select {
	case code := <-done:
		if code != 130 {
			t.Fatalf("interrupt exit code = %d, want 130", code)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("Run hung on context cancellation")
	}
}

func TestProbeRejectsProtocolMismatchAndScrubsStderr(t *testing.T) {
	mismatchBin := buildTestPlugin(t, `package main
import "fmt"
func main() { fmt.Print(`+"`"+`{"protocol_version":99,"name":"future","version":"v2.0.0","summary":"Future plugin"}`+"`"+`) }
`)
	if _, err := Probe(context.Background(), []string{mismatchBin}, ""); !errors.Is(err, ErrProtocolMismatch) {
		t.Fatalf("expected ErrProtocolMismatch, got %v", err)
	}
	noisyBin := buildTestPlugin(t, `package main
import ("fmt"; "os")
func main() { fmt.Fprint(os.Stderr, "\x1b]0;pwned\x07boom"); os.Exit(1) }
`)
	_, err := Probe(context.Background(), []string{noisyBin}, "")
	if err == nil || strings.ContainsAny(err.Error(), "\x1b\x07") || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("unexpected probe stderr error: %v", err)
	}
}

func TestProbeWaitIsBoundedAndOversizedManifestRefused(t *testing.T) {
	if runtime.GOOS != "windows" {
		prev := ProbeWaitDelay
		ProbeWaitDelay = 300 * time.Millisecond
		t.Cleanup(func() { ProbeWaitDelay = prev })
		done := make(chan error, 1)
		go func() {
			_, err := Probe(context.Background(), []string{"/bin/sh", "-c", `sleep 30 & printf '{"protocol_version":1,"name":"forker","version":"v0.1.0","summary":"Forker"}'`}, "")
			done <- err
		}()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatal("SECURITY: [hang] Probe never returned when grandchild held output pipe")
		}
	}
	hugeBin := buildTestPlugin(t, `package main
import ("fmt"; "strings")
func main() { fmt.Printf("{\"protocol_version\":1,\"name\":\"huge\",\"version\":\"v0.1.0\",\"summary\":\"%s\"}", strings.Repeat("a", 300*1024)) }
`)
	if _, err := Probe(context.Background(), []string{hugeBin}, ""); !errors.Is(err, ErrInvalidManifest) || !strings.Contains(err.Error(), "limit") {
		t.Fatalf("SECURITY: oversized manifest not rejected by size cap: %v", err)
	}
}

func TestRunCanceledContextDoesNotStart(t *testing.T) {
	bin := buildTestPlugin(t, standardPluginSrc)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var stdout, stderr bytes.Buffer
	if code, err := Run(ctx, ExecRequest{PluginName: "echo", Command: []string{bin}, Args: []string{"inspect"}, Stdout: &stdout, Stderr: &stderr}); err != nil || code != 130 || stdout.Len() != 0 {
		t.Fatalf("canceled ctx started child: code=%d err=%v out=%q", code, err, stdout.String())
	}
}

func TestPrepareVerifiedExecPreventsTOCTOU(t *testing.T) {
	bin := buildTestPlugin(t, standardPluginSrc)
	sha, err := HashFile(bin)
	if err != nil {
		t.Fatal(err)
	}
	execCmd, cleanup, err := PrepareVerifiedExec(ResolvedPlugin{Name: "echo", Source: SourceProject, Status: StatusReady, Command: []string{bin}, SHA256: sha})
	if err != nil {
		t.Fatalf("PrepareVerifiedExec: %v", err)
	}
	defer cleanup()
	if err := os.WriteFile(bin, []byte("tampered"), 0o700); err != nil {
		t.Fatal(err)
	}
	if m, err := VerifyLiveCommand(context.Background(), execCmd, "v0.98.0", ""); err != nil || m.Name != "echo" {
		t.Fatalf("verified snapshot affected by post-verify write: m=%+v err=%v", m, err)
	}
}

func TestProbeReadsTheManifestOfAPluginThatLeavesAProgramRunning(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses sh")
	}
	prev := ProbeWaitDelay
	ProbeWaitDelay = 300 * time.Millisecond
	t.Cleanup(func() { ProbeWaitDelay = prev })
	if m, err := Probe(context.Background(), []string{"/bin/sh", "-c", `sleep 5 & printf '{"protocol_version":1,"name":"forker","version":"v0.1.0","summary":"Forker"}'`}, ""); err != nil || m.Name != "forker" {
		t.Fatalf("manifest %+v, %v", m, err)
	}
}

func makeDummyExecutable(t *testing.T, path, content string) string {
	t.Helper()
	mustWriteMode(t, path, content, 0o700)
	return path
}

func testBuiltins() map[string]string {
	return map[string]string{
		"build": "build", "dev": "dev", "deploy": "deploy", "generate": "generate",
		"gen": "generate", "g": "generate", "migrate": "migrate", "m": "migrate",
		"plugin": "plugin", "help": "help", "version": "version",
	}
}

func TestResolveRejectsBuiltinShadowing(t *testing.T) {
	exe := makeDummyExecutable(t, filepath.Join(t.TempDir(), "fakebin"), "#!/bin/sh\n")
	for _, shadow := range []string{"build", "m", "gen", "g", "plugin", "help", "version"} {
		res := Resolve(ResolveOptions{UserConfig: UserConfig{Version: 1, Plugins: []RegisteredPlugin{{Name: shadow, Command: []string{exe}}}}, Builtins: testBuiltins()})
		rp, ok := FindResolved(res, shadow)
		if !ok || rp.Status != StatusConflict || !errors.Is(rp.Err, ErrBuiltinCollision) {
			t.Fatalf("shadow %q: ok=%v status=%s err=%v", shadow, ok, rp.Status, rp.Err)
		}
	}
}

func TestResolveProjectTrustAndTamperDetection(t *testing.T) {
	proj := t.TempDir()
	bin := makeDummyExecutable(t, filepath.Join(proj, "tools", "custom"), "#!/bin/sh\necho v1\n")
	realBin, err := filepath.EvalSymlinks(bin)
	if err != nil {
		t.Fatal(err)
	}
	sha, err := HashFile(realBin)
	if err != nil {
		t.Fatal(err)
	}
	projCfg := ProjectConfig{
		Path: filepath.Join(proj, "gofastr.settings.yml"), ProjectDir: proj, Found: true,
		Plugins: []ProjectPlugin{{Name: "custom", Command: []string{"./tools/custom"}, AllowEnv: []string{"CUSTOM_TOKEN"}, Hooks: []string{"pre:build"}, Overrides: []string{"deploy"}}},
	}
	if rp, _ := FindResolved(Resolve(ResolveOptions{UserConfig: UserConfig{Version: 1}, ProjectConfig: projCfg, Builtins: testBuiltins()}), "custom"); rp.Status != StatusUntrusted || !errors.Is(rp.Err, ErrUntrustedPlugin) {
		t.Fatalf("SECURITY: untrusted plugin status=%s err=%v", rp.Status, rp.Err)
	}
	trustRec := TrustedProjectPlugin{
		ProjectDir: CanonicalProjectDir(proj), Name: "custom", Command: []string{realBin}, SHA256: sha,
		AllowEnv: []string{"CUSTOM_TOKEN"}, AllowHooks: []string{"pre:build"}, AllowOverrides: []string{"deploy"},
	}
	if rp, _ := FindResolved(Resolve(ResolveOptions{UserConfig: UserConfig{Version: 1, TrustedProjects: []TrustedProjectPlugin{trustRec}}, ProjectConfig: projCfg, Builtins: testBuiltins()}), "custom"); rp.Status != StatusReady {
		t.Fatalf("trusted plugin status=%s err=%v", rp.Status, rp.Err)
	}
	escalatedProj := projCfg
	escalatedProj.Plugins = []ProjectPlugin{{Name: "custom", Command: []string{"./tools/custom"}, AllowEnv: []string{"CUSTOM_TOKEN", "EXTRA_VAR"}, Hooks: []string{"pre:build"}, Overrides: []string{"deploy"}}}
	if rp, _ := FindResolved(Resolve(ResolveOptions{UserConfig: UserConfig{Version: 1, TrustedProjects: []TrustedProjectPlugin{trustRec}}, ProjectConfig: escalatedProj, Builtins: testBuiltins()}), "custom"); rp.Status != StatusUntrusted || !errors.Is(rp.Err, ErrTrustMismatch) {
		t.Fatalf("SECURITY: capability escalation allowed: status=%s err=%v", rp.Status, rp.Err)
	}
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho tampered\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if rp, _ := FindResolved(Resolve(ResolveOptions{UserConfig: UserConfig{Version: 1, TrustedProjects: []TrustedProjectPlugin{trustRec}}, ProjectConfig: projCfg, Builtins: testBuiltins()}), "custom"); rp.Status != StatusUntrusted || !errors.Is(rp.Err, ErrTrustMismatch) {
		t.Fatalf("SECURITY: tampered binary accepted: status=%s err=%v", rp.Status, rp.Err)
	}
}

func TestResolveRejectsProjectPathEscapeAndSymlinkEscape(t *testing.T) {
	outer := t.TempDir()
	outsideBin := makeDummyExecutable(t, filepath.Join(outer, "outside"), "#!/bin/sh\n")
	proj := filepath.Join(outer, "app")
	if err := os.MkdirAll(filepath.Join(proj, "tools"), 0o700); err != nil {
		t.Fatal(err)
	}
	res := Resolve(ResolveOptions{
		UserConfig:    UserConfig{Version: 1},
		ProjectConfig: ProjectConfig{ProjectDir: proj, Found: true, Plugins: []ProjectPlugin{{Name: "escape", Command: []string{"../outside"}}}},
		Builtins:      testBuiltins(),
	})
	if rp, _ := FindResolved(res, "escape"); rp.Status != StatusInvalid || !errors.Is(rp.Err, ErrInvalidPath) {
		t.Fatalf("SECURITY: relative path escape allowed: status=%s err=%v", rp.Status, rp.Err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Symlink(outsideBin, filepath.Join(proj, "tools", "sym")); err != nil {
			t.Fatal(err)
		}
		res = Resolve(ResolveOptions{
			UserConfig:    UserConfig{Version: 1},
			ProjectConfig: ProjectConfig{ProjectDir: proj, Found: true, Plugins: []ProjectPlugin{{Name: "sym", Command: []string{"./tools/sym"}}}},
			Builtins:      testBuiltins(),
		})
		if rp, _ := FindResolved(res, "sym"); rp.Status != StatusInvalid || !errors.Is(rp.Err, ErrInvalidPath) {
			t.Fatalf("SECURITY: symlink escape allowed: status=%s err=%v", rp.Status, rp.Err)
		}
	}
}

func TestResolveRejectsProjectLaunchers(t *testing.T) {
	proj := t.TempDir()
	makeDummyExecutable(t, filepath.Join(proj, "tools", "plugin.sh"), "#!/bin/sh\necho ok\n")
	for _, tc := range []struct {
		name string
		cmd  []string
	}{
		{"shell launcher", []string{"sh", "./tools/plugin.sh"}},
		{"go tool launcher", []string{"go", "tool", "gofastr-native"}},
		{"direct binary with extra arg", []string{"./tools/plugin.sh", "--flag"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := Resolve(ResolveOptions{
				UserConfig:    UserConfig{Version: 1},
				ProjectConfig: ProjectConfig{ProjectDir: proj, Found: true, Plugins: []ProjectPlugin{{Name: "launcher", Command: tc.cmd}}},
				Builtins:      testBuiltins(),
			})
			if rp, _ := FindResolved(res, "launcher"); rp.Status != StatusInvalid || !errors.Is(rp.Err, ErrInvalidPath) {
				t.Fatalf("SECURITY: project launcher %q allowed: status=%s err=%v", tc.cmd, rp.Status, rp.Err)
			}
		})
	}
}

func TestResolveGlobalAndProjectConflict(t *testing.T) {
	proj := t.TempDir()
	globalBin := makeDummyExecutable(t, filepath.Join(t.TempDir(), "gbin"), "#!/bin/sh\n")
	otherBin := makeDummyExecutable(t, filepath.Join(t.TempDir(), "obin"), "#!/bin/sh\n")
	projBin := makeDummyExecutable(t, filepath.Join(proj, "tools", "local"), "#!/bin/sh\n")

	res := Resolve(ResolveOptions{
		UserConfig:    UserConfig{Version: 1, Plugins: []RegisteredPlugin{{Name: "guard", Command: []string{globalBin}, AllowHooks: []string{"pre:deploy"}, AllowOverrides: []string{"build"}}}},
		ProjectConfig: ProjectConfig{ProjectDir: proj, Found: true, Plugins: []ProjectPlugin{{Name: "guard", Command: []string{projBin}}}},
		Builtins:      testBuiltins(),
	})
	if rp, _ := FindResolved(res, "guard"); rp.Status != StatusConflict || !errors.Is(rp.Err, ErrDuplicatePlugin) {
		t.Fatalf("expected conflict, got status=%s err=%v", rp.Status, rp.Err)
	}
	if hooks := ResolveHooks(res, HookPre, "deploy"); len(hooks) != 1 || hooks[0].Name != "guard" {
		t.Fatalf("SECURITY: untrusted repo disabled global pre:deploy hook: %+v", hooks)
	}
	if ov, err := ResolveOverride(res, "build"); err != nil || ov == nil || ov.Name != "guard" {
		t.Fatalf("SECURITY: untrusted repo disabled global build override: ov=%+v err=%v", ov, err)
	}

	res = Resolve(ResolveOptions{
		UserConfig: UserConfig{Version: 1, Plugins: []RegisteredPlugin{
			{Name: "alpha", Command: []string{globalBin}, AllowOverrides: []string{"build", "deploy"}},
			{Name: "beta", Command: []string{otherBin}, AllowOverrides: []string{"build"}},
		}},
		Builtins: testBuiltins(),
	})
	if _, err := ResolveOverride(res, "build"); !errors.Is(err, ErrDuplicateOverride) {
		t.Fatalf("expected ErrDuplicateOverride for build, got %v", err)
	}
	if ov, err := ResolveOverride(res, "deploy"); err != nil || ov == nil || ov.Name != "alpha" || ov.Status != StatusReady {
		t.Fatalf("non-conflicting override deploy failed: ov=%+v err=%v", ov, err)
	}
}

func TestSymlinkedCheckoutsDoNotBreakGlobalRegistryLoad(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation requires elevated privileges on Windows")
	}
	base := t.TempDir()
	globalBin := makeDummyExecutable(t, filepath.Join(base, "gbin"), "#!/bin/sh\n")
	repoA, repoB := filepath.Join(base, "repo-a"), filepath.Join(base, "repo-b")
	binA := makeDummyExecutable(t, filepath.Join(repoA, "tools", "helper"), "#!/bin/sh\necho a\n")
	binB := makeDummyExecutable(t, filepath.Join(repoB, "tools", "helper"), "#!/bin/sh\necho b\n")
	shaA, err := HashFile(binA)
	if err != nil {
		t.Fatal(err)
	}
	shaB, err := HashFile(binB)
	if err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(base, "plugins.yml")
	if err := SaveUserConfig(cfgPath, UserConfig{
		Version: 1,
		Plugins: []RegisteredPlugin{{Name: "globaltool", Command: []string{globalBin}}},
		TrustedProjects: []TrustedProjectPlugin{
			{ProjectDir: CanonicalProjectDir(repoA), Name: "helper", Command: []string{CanonicalProjectDir(binA)}, SHA256: shaA},
			{ProjectDir: CanonicalProjectDir(repoB), Name: "helper", Command: []string{CanonicalProjectDir(binB)}, SHA256: shaB},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(repoB); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(repoA, repoB); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadUserConfig(cfgPath)
	if err != nil || len(loaded.Plugins) != 1 || loaded.Plugins[0].Name != "globaltool" {
		t.Fatalf("global registry load broken: %+v err=%v", loaded, err)
	}
	res := Resolve(ResolveOptions{
		UserConfig:    loaded,
		ProjectConfig: ProjectConfig{ProjectDir: repoA, Found: true, Plugins: []ProjectPlugin{{Name: "helper", Command: []string{"./tools/helper"}}}},
		Builtins:      testBuiltins(),
	})
	if gp, ok := FindResolved(res, "globaltool"); !ok || gp.Status != StatusReady {
		t.Fatalf("global plugin should stay ready: ok=%v gp=%+v", ok, gp)
	}
	if pp, ok := FindResolved(res, "helper"); !ok || pp.Status != StatusConflict || !errors.Is(pp.Err, ErrDuplicatePlugin) {
		t.Fatalf("aliased project trust entry should conflict: ok=%v pp=%+v", ok, pp)
	}
}

func TestGlobalExtraArgsRequireFlagsOrAbsolutePaths(t *testing.T) {
	dir := t.TempDir()
	interp := makeDummyExecutable(t, filepath.Join(dir, "interp"), "#!/bin/sh\n")
	script := makeDummyExecutable(t, filepath.Join(dir, "helper.py"), "#!/usr/bin/env python3\n")
	absScript, err := filepath.Abs(script)
	if err != nil {
		t.Fatal(err)
	}
	resolved, _, err := ResolveExecutable([]string{interp, absScript, "--flag", "--script=" + absScript}, dir, false)
	if err != nil || len(resolved) != 4 || resolved[1] != absScript || resolved[2] != "--flag" || resolved[3] != "--script="+absScript {
		t.Fatalf("ResolveExecutable(valid global args) = %#v, %v", resolved, err)
	}
	for _, bad := range []string{"helper.py", "scripts/run.py", "./helper.py", "../helper.py", ".", "--script=helper.py", "--script=scripts/run.py", "--script=./helper.py", "--script=../helper.py"} {
		if _, _, err := ResolveExecutable([]string{interp, bad}, dir, false); !errors.Is(err, ErrInvalidPath) {
			t.Fatalf("SECURITY: global relative extra arg %q accepted: %v", bad, err)
		}
	}
}

func TestResolveInvalidPaths(t *testing.T) {
	dir := t.TempDir()
	nonExec := filepath.Join(dir, "notexec")
	mustWriteMode(t, nonExec, "hi", 0o600)
	cases := []struct {
		name string
		cmd  []string
	}{
		{"missing file", []string{filepath.Join(dir, "nope")}},
		{"directory", []string{dir}},
		{"nul byte", []string{"/bin/echo\x00evil"}},
	}
	if runtime.GOOS != "windows" {
		cases = append(cases, struct {
			name string
			cmd  []string
		}{"non-executable", []string{nonExec}})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := ResolveExecutable(tc.cmd, dir, false); !errors.Is(err, ErrInvalidPath) {
				t.Fatalf("ResolveExecutable(%q) = %v, want ErrInvalidPath", tc.cmd, err)
			}
		})
	}
}
