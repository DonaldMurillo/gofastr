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
	"github.com/DonaldMurillo/gofastr/internal/treetest"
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
	return treetest.BuildGo(t, src, t.TempDir(), "testplugin")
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

const modalPluginSrc = `package main

import (
	"fmt"
	"os"
	"path/filepath"
)

const manifest = ` + "`" + `{"protocol_version":%d,"name":"modal","version":"v0.1.0","summary":"%s","min_gofastr_version":"%s","hooks":[{"phase":"pre","command":"build"}],"overrides":["deploy"]}` + "`" + `

func main() {
	switch os.Args[1] {
	case "--silent":
	case "--junk":
		fmt.Print("not json")
	case "--trailing":
		fmt.Printf(manifest+"{}", 1, "Modal", "v0.1.0")
	case "--future":
		fmt.Printf(manifest, 99, "Modal", "v0.1.0")
	case "--needs-v9":
		fmt.Printf(manifest, 1, "Modal", "v9.0.0")
	case "--fail":
		os.Exit(3)
	case "--cwd":
		wd, _ := os.Getwd()
		fmt.Printf(manifest, 1, filepath.Base(wd), "v0.1.0")
	default:
		fmt.Printf(manifest, 1, "Modal", "v0.1.0")
	}
}
`

func wantErrIs(t *testing.T, err, want error, wantSub string) {
	t.Helper()
	if !errors.Is(err, want) || (err != nil && !strings.Contains(err.Error(), wantSub)) {
		t.Fatalf("error = %v, want %v containing %q", err, want, wantSub)
	}
}

func TestProbeRejectsUnusableManifestOutput(t *testing.T) {
	bin := buildTestPlugin(t, modalPluginSrc)
	ctx := context.Background()
	for _, tc := range []struct{ mode, wantSub string }{
		{"--silent", "plugin returned empty manifest"},
		{"--junk", "decode manifest JSON"},
		{"--trailing", "trailing content after manifest JSON"},
		{"--fail", "manifest probe failed: exit status 3"},
	} {
		_, err := Probe(ctx, []string{bin, tc.mode}, "")
		wantErrIs(t, err, ErrInvalidManifest, tc.wantSub)
	}
	_, err := Probe(ctx, []string{filepath.Join(t.TempDir(), "absent")}, "")
	wantErrIs(t, err, ErrInvalidManifest, "manifest probe failed: ")
	_, err = Probe(ctx, nil, "")
	wantErrIs(t, err, ErrInvalidPath, "empty plugin command")

	workDir := t.TempDir()
	if m, err := Probe(ctx, []string{bin, "--cwd"}, workDir); err != nil || m.Summary != filepath.Base(workDir) {
		t.Fatalf("Probe did not run in workDir %q: m=%+v err=%v", workDir, m, err)
	}
	_, err = VerifyLiveCommand(ctx, []string{bin, "--needs-v9"}, "v1.0.0", "")
	wantErrIs(t, err, ErrIncompatibleVersion, "requires gofastr >= v9.0.0")
	_, err = VerifyLiveCommand(ctx, []string{bin, "--junk"}, "v1.0.0", "")
	wantErrIs(t, err, ErrInvalidManifest, "decode manifest JSON")
}

func TestDiagnoseReportsLiveManifestHealth(t *testing.T) {
	bin := buildTestPlugin(t, modalPluginSrc)
	proj := t.TempDir()
	body, err := os.ReadFile(bin)
	if err != nil {
		t.Fatal(err)
	}
	local := makeDummyExecutable(t, filepath.Join(proj, "tools", filepath.Base(bin)), string(body))
	realLocal, err := filepath.EvalSymlinks(local)
	if err != nil {
		t.Fatal(err)
	}
	opts := ResolveOptions{
		UserConfig: UserConfig{Version: 1, Plugins: []RegisteredPlugin{
			{Name: "solo", Command: []string{bin}, AllowHooks: []string{"pre:build"}},
			{Name: "good", Command: []string{bin}, AllowOverrides: []string{"deploy"}},
			{Name: "twin", Command: []string{bin}, AllowOverrides: []string{"deploy"}},
			{Name: "future", Command: []string{bin, "--future"}},
			{Name: "old", Command: []string{bin, "--needs-v9"}},
			{Name: "junk", Command: []string{bin, "--junk"}},
			{Name: "build", Command: []string{bin}},
		}, TrustedProjects: []TrustedProjectPlugin{
			{ProjectDir: CanonicalProjectDir(proj), Name: "local", Command: []string{realLocal}, SHA256: "00"},
		}},
		ProjectConfig: ProjectConfig{ProjectDir: proj, Found: true, Plugins: []ProjectPlugin{{Name: "local", Command: []string{"./tools/" + filepath.Base(bin)}}}},
		Builtins:      testBuiltins(),
		SkipDigests:   true,
	}
	byName := map[string]Diagnostic{}
	for _, d := range Diagnose(context.Background(), opts, "v1.0.0", "", "") {
		byName[d.Name] = d
	}
	for name, want := range map[string]struct {
		status  PluginStatus
		wantSub string
	}{
		"solo":   {StatusReady, ""},
		"good":   {StatusConflict, ErrDuplicateOverride.Error() + ": built-in command(s) deploy overridden by multiple plugins"},
		"twin":   {StatusConflict, "overridden by multiple plugins"},
		"future": {StatusIncompatible, ErrProtocolMismatch.Error()},
		"old":    {StatusIncompatible, ErrIncompatibleVersion.Error()},
		"junk":   {StatusInvalid, "decode manifest JSON"},
		"build":  {StatusConflict, ErrBuiltinCollision.Error()},
		"local":  {StatusUntrusted, ErrTrustMismatch.Error()},
	} {
		d, ok := byName[name]
		if !ok || d.Status != want.status || !strings.Contains(d.Error, want.wantSub) || (want.wantSub == "") != (d.Error == "") {
			t.Errorf("diagnostic %q = %+v (found %v), want status %s with error containing %q", name, d, ok, want.status, want.wantSub)
		}
	}
	solo := byName["solo"]
	if solo.Version != "v0.1.0" || solo.ProtocolVersion != 1 || solo.Summary != "Modal" || !slices.Equal(solo.DeclaredOverr, []string{"deploy"}) ||
		len(solo.DeclaredHooks) != 1 || solo.DeclaredHooks[0].Target() != "pre:build" || !slices.Equal(solo.AllowHooks, []string{"pre:build"}) || solo.Source != SourceGlobal {
		t.Errorf("ready diagnostic lost manifest details: %+v", solo)
	}
	if byName["junk"].Version != "" || byName["local"].ProjectDir != CanonicalProjectDir(proj) {
		t.Errorf("failed diagnostics carry wrong details: junk=%+v local=%+v", byName["junk"], byName["local"])
	}
	if only := Diagnose(context.Background(), opts, "v1.0.0", "", "junk"); len(only) != 1 || only[0].Name != "junk" {
		t.Errorf("Diagnose filtered by name = %+v", only)
	}
}

func TestResolveProjectDeclarationsAndGrantValidation(t *testing.T) {
	proj := t.TempDir()
	exe := makeDummyExecutable(t, filepath.Join(proj, "tools", "custom"), "#!/bin/sh\n")
	realExe, err := filepath.EvalSymlinks(exe)
	if err != nil {
		t.Fatal(err)
	}
	sha, err := HashFile(realExe)
	if err != nil {
		t.Fatal(err)
	}
	res := Resolve(ResolveOptions{
		UserConfig: UserConfig{Version: 1, Plugins: []RegisteredPlugin{
			{Name: "native", Command: []string{exe}},
			{Name: "badhook", Command: []string{exe}, AllowHooks: []string{"pre:nosuch"}},
			{Name: "gone", Command: []string{filepath.Join(proj, "absent")}},
		}, TrustedProjects: []TrustedProjectPlugin{
			{ProjectDir: CanonicalProjectDir(proj), Name: "custom", Command: []string{realExe}, SHA256: sha, Summary: "Trusted helper", AllowEnvFlags: []string{"--pass-env"}},
		}},
		ProjectConfig: ProjectConfig{ProjectDir: proj, Found: true, Plugins: []ProjectPlugin{
			{Name: "native", Description: "Mobile", Install: "go install native"},
			{Name: "wanted", Description: "Wanted", Install: "go install wanted"},
			{Name: "bare"},
			{Name: "gen", Install: "x"},
			{Name: "dev", Command: []string{"./tools/custom"}},
			{Name: "badov", Command: []string{"./tools/custom"}, Overrides: []string{"nosuch"}},
			{Name: "gopkg", Command: []string{"./.gofastr/plugins/gopkg.exe"}, GoPackage: "example.com/p/cmd/gopkg", AllowEnvFlags: []string{"--pass-env"}},
			{Name: "custom", Command: []string{"./tools/custom"}, AllowEnvFlags: []string{"--pass-env"}},
		}},
		Builtins: testBuiltins(),
	})
	for _, want := range []struct {
		name    string
		source  PluginSource
		status  PluginStatus
		err     error
		wantSub string
	}{
		{"native", SourceGlobal, StatusReady, nil, ""},
		{"badhook", SourceGlobal, StatusInvalid, ErrInvalidManifest, `hook target "pre:nosuch" does not name a canonical built-in command`},
		{"gone", SourceGlobal, StatusInvalid, ErrInvalidPath, "absent"},
		{"wanted", SourceProject, StatusMissing, ErrPluginNotFound, "declared by this project but not registered; install with: go install wanted"},
		{"bare", SourceProject, StatusMissing, ErrPluginNotFound, `plugin "bare" is declared by this project but not registered`},
		{"gen", SourceProject, StatusConflict, ErrBuiltinCollision, `"gen" collides with built-in command "generate"`},
		{"dev", SourceProject, StatusConflict, ErrBuiltinCollision, `"dev" collides with built-in command "dev"`},
		{"badov", SourceProject, StatusInvalid, ErrInvalidManifest, `override target "nosuch"`},
		{"gopkg", SourceProject, StatusUntrusted, ErrUntrustedPlugin, `"gopkg" (example.com/p/cmd/gopkg) [requests: allow_env_flags=--pass-env] is not trusted`},
		{"custom", SourceProject, StatusReady, nil, ""},
	} {
		rp, ok := FindResolved(res, want.name)
		if !ok || rp.Source != want.source || rp.Status != want.status || !errors.Is(rp.Err, want.err) || !strings.Contains(rp.ErrorMessage, want.wantSub) {
			t.Errorf("resolved %q = %+v (found %v), want %s/%s err %v containing %q", want.name, rp, ok, want.source, want.status, want.err, want.wantSub)
		}
	}
	if native, _ := FindResolved(res, "native"); native.Summary != "Mobile" || native.InstallHint != "go install native" {
		t.Errorf("project declaration did not document the global plugin: %+v", native)
	}
	if custom, _ := FindResolved(res, "custom"); custom.Summary != "Trusted helper" || custom.SHA256 != sha || !slices.Equal(custom.AllowEnvFlags, []string{"--pass-env"}) || !custom.ProjectLocalBin {
		t.Errorf("trusted project plugin lost its trust record: %+v", custom)
	}
	if _, ok := FindResolved(res, "nosuch"); ok {
		t.Error("FindResolved reported a plugin that is not configured")
	}
	if len(res) != 10 {
		t.Errorf("Resolve returned %d entries, want 10 (a declaration of a global plugin adds none)", len(res))
	}
}

func TestVerifyProjectTrustNamesWhatChanged(t *testing.T) {
	exe := makeDummyExecutable(t, filepath.Join(t.TempDir(), "custom"), "#!/bin/sh\n")
	sha, err := HashFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		mutate  func(tr *TrustedProjectPlugin, pp *ProjectPlugin)
		want    error
		wantSub string
	}{
		{"unchanged", func(*TrustedProjectPlugin, *ProjectPlugin) {}, nil, ""},
		{"command", func(tr *TrustedProjectPlugin, _ *ProjectPlugin) { tr.Command = []string{exe + ".old"} }, ErrTrustMismatch, "command changed (trusted"},
		{"no digest", func(tr *TrustedProjectPlugin, _ *ProjectPlugin) { tr.SHA256 = "" }, ErrTrustMismatch, "missing its SHA-256 digest"},
		{"digest", func(tr *TrustedProjectPlugin, _ *ProjectPlugin) { tr.SHA256 = "00" }, ErrTrustMismatch, "executable changed since it was trusted"},
		{"env", func(_ *TrustedProjectPlugin, pp *ProjectPlugin) { pp.AllowEnv = []string{"B", "A", "B"} }, ErrTrustMismatch, "unapproved env vars (B)"},
		{"env flags", func(_ *TrustedProjectPlugin, pp *ProjectPlugin) { pp.AllowEnvFlags = []string{"--b-env"} }, ErrTrustMismatch, "unapproved env flags (--b-env)"},
		{"hooks", func(_ *TrustedProjectPlugin, pp *ProjectPlugin) { pp.Hooks = []string{"post:dev", "pre:build"} }, ErrTrustMismatch, "unapproved hooks (post:dev)"},
		{"overrides", func(_ *TrustedProjectPlugin, pp *ProjectPlugin) { pp.Overrides = []string{"dev"} }, ErrTrustMismatch, "unapproved overrides (dev)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			trust := TrustedProjectPlugin{Name: "custom", Command: []string{exe}, SHA256: strings.ToUpper(sha), AllowEnv: []string{"A"}, AllowEnvFlags: []string{"--a-env"}, AllowHooks: []string{"pre:build"}, AllowOverrides: []string{"deploy"}}
			pp := ProjectPlugin{Name: "custom", AllowEnv: []string{"A"}, AllowEnvFlags: []string{"--a-env"}, Hooks: []string{"pre:build"}, Overrides: []string{"deploy"}}
			tc.mutate(&trust, &pp)
			wantErrIs(t, verifyProjectTrust(trust, pp, []string{exe}, true), tc.want, tc.wantSub)
		})
	}
	gone := []string{exe + ".gone"}
	err = verifyProjectTrust(TrustedProjectPlugin{Name: "custom", Command: gone, SHA256: sha}, ProjectPlugin{Name: "custom"}, gone, true)
	wantErrIs(t, err, ErrInvalidPath, "hash ")
	if err := verifyProjectTrust(TrustedProjectPlugin{Name: "custom", Command: gone, SHA256: sha}, ProjectPlugin{Name: "custom"}, gone, false); err != nil {
		t.Fatalf("digest check ran although it was skipped: %v", err)
	}
}

func TestGrantLookupsOnResolvedPlugins(t *testing.T) {
	b := testBuiltins()
	for _, tc := range []struct {
		hooks, overrides []string
		builtins         map[string]string
		want             error
		wantSub          string
	}{
		{[]string{"pre:nosuch"}, []string{"nosuch"}, nil, nil, ""},
		{[]string{"post:build"}, []string{"deploy"}, b, nil, ""},
		{[]string{"nocolon"}, nil, b, ErrInvalidManifest, "must be pre:<command> or post:<command>"},
		{[]string{"pre:gen"}, nil, b, ErrInvalidManifest, `hook target "pre:gen" does not name a canonical built-in command`},
		{nil, []string{"help"}, b, ErrProtectedBuiltin, `"help"`},
		{nil, []string{"m"}, b, ErrInvalidManifest, `override target "m" does not name a canonical built-in command`},
	} {
		wantErrIs(t, validateGrantsAgainstBuiltins(tc.hooks, tc.overrides, tc.builtins), tc.want, tc.wantSub)
	}

	plugins := []ResolvedPlugin{
		{Name: "zeta", Status: StatusReady, AllowHooks: []string{"pre:build"}, AllowOverrides: []string{"deploy", "help"}, ConflictedOverrides: []string{"deploy"}},
		{Name: "alpha", Status: StatusReady, AllowHooks: []string{"pre:build", "pre:help"}},
		{Name: "off", Status: StatusUntrusted, AllowHooks: []string{"pre:build"}, AllowOverrides: []string{"dev"}},
	}
	for _, builtin := range []string{"help", "dev", "generate"} {
		if ov, err := ResolveOverride(plugins, builtin); ov != nil || err != nil {
			t.Errorf("ResolveOverride(%q) = %+v, %v; want no override", builtin, ov, err)
		}
	}
	_, err := ResolveOverride(plugins, "deploy")
	wantErrIs(t, err, ErrDuplicateOverride, `built-in command "deploy" is overridden by multiple plugins`)
	if hooks := ResolveHooks(plugins, HookPre, "help"); hooks != nil {
		t.Errorf("protected built-in got hooks: %+v", hooks)
	}
	if hooks := ResolveHooks(plugins, HookPre, "build"); len(hooks) != 2 || hooks[0].Name != "alpha" || hooks[1].Name != "zeta" {
		t.Errorf("ResolveHooks(pre:build) = %+v, want alpha then zeta", hooks)
	}

}

func TestEffectiveEnvGrantsAndManifestCapabilities(t *testing.T) {
	m := Manifest{EnvFromFlags: []string{"--pass-env", "-bad"}, Hooks: []HookSpec{{Phase: HookPre, Command: "build"}}, Overrides: []string{"deploy"}}
	rp := ResolvedPlugin{AllowEnv: []string{"JAVA_HOME", "GOFASTR_SECRET", "ANDROID_*", "JAVA_HOME"}, AllowEnvFlags: []string{"--pass-env", "--undeclared-env", "-bad"}}
	env, flags := EffectiveEnvGrants(rp, m)
	if !slices.Equal(env, []string{"ANDROID_*", "JAVA_HOME"}) || !slices.Equal(flags, []string{"--pass-env"}) {
		t.Errorf("EffectiveEnvGrants = %v, %v", env, flags)
	}
	if env, flags := EffectiveEnvGrants(ResolvedPlugin{}, m); env != nil || flags != nil {
		t.Errorf("EffectiveEnvGrants with no approvals = %v, %v", env, flags)
	}
	if !ManifestSupportsHook(m, "pre:build") || ManifestSupportsHook(m, "post:build") || !ManifestSupportsOverride(m, "deploy") || ManifestSupportsOverride(m, "build") {
		t.Errorf("manifest capability lookups disagree with %+v", m)
	}
	absent := filepath.Join(t.TempDir(), "absent")
	if CanonicalProjectDir("") != "" || CanonicalProjectDir(absent) != absent {
		t.Errorf("CanonicalProjectDir: empty=%q absent=%q", CanonicalProjectDir(""), CanonicalProjectDir(absent))
	}
}

func TestPrepareVerifiedExecRefusesUnverifiablePlugins(t *testing.T) {
	exe := makeDummyExecutable(t, filepath.Join(t.TempDir(), "custom.bin"), "#!/bin/sh\necho hi\n")
	sha, err := HashFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		rp      ResolvedPlugin
		want    error
		wantSub string
	}{
		{ResolvedPlugin{Status: StatusInvalid, Err: ErrPluginNotFound}, ErrPluginNotFound, ""},
		{ResolvedPlugin{Status: StatusReady}, ErrInvalidPath, "empty plugin command"},
		{ResolvedPlugin{Name: "x", Status: StatusReady, Source: SourceProject, Command: []string{exe}}, ErrTrustMismatch, `project plugin "x" has no SHA-256 trust digest`},
		{ResolvedPlugin{Status: StatusReady, Source: SourceProject, Command: []string{exe + ".gone"}, SHA256: sha}, ErrInvalidPath, "open "},
		{ResolvedPlugin{Name: "x", Status: StatusReady, Source: SourceProject, Command: []string{exe}, SHA256: "00"}, ErrTrustMismatch, "executable changed since it was trusted"},
	} {
		cmd, cleanup, err := PrepareVerifiedExec(tc.rp)
		wantErrIs(t, err, tc.want, tc.wantSub)
		if cmd != nil || cleanup != nil {
			t.Errorf("refused plugin %+v still returned a command %v", tc.rp, cmd)
		}
	}
	_, _, err = PrepareVerifiedExec(ResolvedPlugin{Name: "x", Status: StatusMissing})
	wantErrContaining(t, err, `plugin "x" is not ready (missing)`)

	global := ResolvedPlugin{Status: StatusReady, Source: SourceGlobal, Command: []string{exe, "--flag"}}
	cmd, cleanup, err := PrepareVerifiedExec(global)
	if err != nil || !slices.Equal(cmd, global.Command) {
		t.Fatalf("unpinned global plugin: cmd=%v err=%v", cmd, err)
	}
	cleanup()

	global.SHA256 = strings.ToUpper(sha)
	cmd, cleanup, err = PrepareVerifiedExec(global)
	if err != nil || len(cmd) != 2 || cmd[0] == exe || filepath.Ext(cmd[0]) != ".bin" || cmd[1] != "--flag" {
		t.Fatalf("pinned plugin was not snapshotted: cmd=%v err=%v", cmd, err)
	}
	if got, err := os.ReadFile(cmd[0]); err != nil || string(got) != "#!/bin/sh\necho hi\n" {
		t.Fatalf("snapshot content = %q, %v", got, err)
	}
	cleanup()
	if _, err := os.Stat(cmd[0]); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("cleanup left the snapshot behind: %v", err)
	}
}

func TestResolveExecutableLookupRules(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	exe := makeDummyExecutable(t, filepath.Join(dir, "pathtool.exe"), "#!/bin/sh\n")
	for _, tc := range []struct {
		name    string
		cmd     []string
		base    string
		confine bool
		wantSub string
	}{
		{"no command", nil, dir, false, "command must not be empty"},
		{"blank command", []string{"  "}, dir, false, "command must not be empty"},
		{"NUL in argument", []string{exe, "a\x00b"}, dir, false, "command[1] contains NUL byte"},
		{"empty global argument", []string{exe, ""}, dir, false, "command[1] must not be empty"},
		{"project PATH launcher", []string{"pathtool.exe"}, dir, true, "must be a direct path inside the project root, not a PATH launcher"},
		{"missing project root", []string{exe}, filepath.Join(dir, "absent"), true, "resolve project root"},
		{"not on PATH", []string{"gofastr-no-such-tool"}, "", false, `executable "gofastr-no-such-tool" not found`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := ResolveExecutable(tc.cmd, tc.base, tc.confine)
			wantErrIs(t, err, ErrInvalidPath, tc.wantSub)
		})
	}
	t.Setenv("PATH", dir)
	if got, local, err := ResolveExecutable([]string{"pathtool.exe", "--flag"}, "", false); err != nil || local || !slices.Equal(got, []string{exe, "--flag"}) {
		t.Fatalf("PATH lookup = %v, local=%v, %v", got, local, err)
	}
	t.Chdir(dir)
	if got, local, err := ResolveExecutable([]string{"./pathtool.exe"}, "", false); err != nil || !local || !slices.Equal(got, []string{exe}) {
		t.Fatalf("cwd-relative lookup = %v, local=%v, %v", got, local, err)
	}
}

func runInspect(t *testing.T, bin string, req ExecRequest) map[string]string {
	t.Helper()
	var stdout, stderr bytes.Buffer
	req.Command, req.Args, req.Stdin, req.Stdout, req.Stderr = []string{bin}, []string{"inspect"}, strings.NewReader(""), &stdout, &stderr
	if code, err := Run(context.Background(), req); err != nil || code != 0 {
		t.Fatalf("Run: code=%d err=%v stderr=%s", code, err, stderr.String())
	}
	var got struct {
		Env map[string]string `json:"env"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatalf("decode inspect output: %v\nraw: %s", err, stdout.String())
	}
	return got.Env
}

func TestRunTellsThePluginHowItWasInvoked(t *testing.T) {
	bin := buildTestPlugin(t, standardPluginSrc)
	hook := runInspect(t, bin, ExecRequest{PluginName: "echo", Mode: ModeHook, HookPhase: HookPost, TargetCommand: "build"})
	if _, isOverride := hook[EnvOverrideCommand]; hook[EnvHookPhase] != "post" || hook[EnvHookCommand] != "build" || isOverride {
		t.Errorf("hook invocation env = %v", hook)
	}
	withDB := runInspect(t, bin, ExecRequest{PluginName: "echo", Mode: ModeOverride, TargetCommand: "deploy", Environ: append(os.Environ(), "DATABASE_URL=postgres://x")})
	if _, leaked := withDB["DATABASE_URL"]; withDB[EnvOverrideCommand] != "deploy" || withDB[EnvFilteredDB] != "1" || withDB[EnvHookPhase] != "" || leaked {
		t.Errorf("override invocation env = %v", withDB)
	}
	blankDB := runInspect(t, bin, ExecRequest{PluginName: "echo", Mode: ModeOverride, TargetCommand: "deploy", Environ: append(os.Environ(), "DATABASE_URL=  ")})
	if _, flagged := blankDB[EnvFilteredDB]; flagged || blankDB[EnvOverrideCommand] != "deploy" {
		t.Errorf("override with a blank DATABASE_URL env = %v", blankDB)
	}

	code, err := Run(context.Background(), ExecRequest{PluginName: "echo"})
	if code != 1 {
		t.Errorf("Run with no command returned code %d, want 1", code)
	}
	wantErrIs(t, err, ErrInvalidPath, "empty plugin command")
	var out bytes.Buffer
	code, err = Run(context.Background(), ExecRequest{PluginName: "ghost", Command: []string{filepath.Join(t.TempDir(), "absent")}, Stdin: strings.NewReader(""), Stdout: &out, Stderr: &out})
	if code != 1 || err == nil || !strings.Contains(err.Error(), `start plugin "ghost"`) {
		t.Errorf("Run of a missing binary = %d, %v", code, err)
	}

	exitWith := func(code string) error { return exec.Command(bin, "exit", code).Run() }
	for _, tc := range []struct {
		err         error
		interrupted bool
		want        int
	}{
		{nil, false, 0},
		{errors.New("wait failed"), false, 1},
		{errors.New("wait failed"), true, 130},
		{exitWith("1"), true, 130},
		{exitWith("7"), true, 7},
		{exitWith("7"), false, 7},
	} {
		if got := exitCodeFromWait(tc.err, tc.interrupted); got != tc.want {
			t.Errorf("exitCodeFromWait(%v, interrupted=%v) = %d, want %d", tc.err, tc.interrupted, got, tc.want)
		}
	}
}
