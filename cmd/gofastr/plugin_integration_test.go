//gofastr:test-reads /.github/workflows/ci.yml
//gofastr:test-reads scripts/go-pkg-shard.sh scripts/merge-test-shards.sh
//gofastr:test-reads internal/testapps/real-estate/gofastr.yml
//gofastr:test-reads internal/testapps/lms/gofastr.yml
//gofastr:test-reads internal/testapps/portfolio/gofastr.yml

package main

import (
	"archive/tar"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/core/cliplugin"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	"github.com/DonaldMurillo/gofastr/internal/treetest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

const mockNativePluginSrc = `package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
)

func main() {
	args := os.Args[1:]
	if len(args) == 1 && args[0] == "--gofastr-plugin-manifest" {
		fmt.Print(` + "`" + `{"protocol_version":1,"name":"native","version":"v0.2.0","summary":"Build and run iOS/Android native apps","subcommands":[{"name":"doctor","summary":"Check toolchains"},{"name":"build","summary":"Build mobile app"},{"name":"run","summary":"Run mobile app"}],"env_passthrough":["ANDROID_*","JAVA_HOME","GOFASTR_BUNDLETOOL"],"env_from_flags":["--keystore-pass-env"]}` + "`" + `)
		return
	}
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" {
		fmt.Println("gofastr-native mock help: doctor, build, run")
		return
	}
	switch args[0] {
	case "doctor", "build", "run":
		wd, _ := os.Getwd()
		env := map[string]string{}
		for _, kv := range os.Environ() {
			k, v, ok := strings.Cut(kv, "=")
			if ok {
				env[k] = v
			}
		}
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{
			"cmd":  args[0],
			"args": args[1:],
			"wd":   wd,
			"env":  env,
		})
	case "fail":
		code := 1
		if len(args) > 1 {
			if n, err := strconv.Atoi(args[1]); err == nil {
				code = n
			}
		}
		fmt.Fprintln(os.Stderr, "mock native failure")
		os.Exit(code)
	default:
		fmt.Fprintf(os.Stderr, "unknown native subcommand %q\n", args[0])
		os.Exit(2)
	}
}
`

const mockSeamPluginSrc = `package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func main() {
	args := os.Args[1:]
	if len(args) == 1 && args[0] == "--gofastr-plugin-manifest" {
		fmt.Print(` + "`" + `{"protocol_version":1,"name":"seamer","version":"v0.1.0","summary":"Hook and override test plugin","env_passthrough":["SEAM_LOG","SEAM_FAIL_PRE"],"hooks":[{"phase":"pre","command":"validate"},{"phase":"post","command":"validate"}],"overrides":["validate"]}` + "`" + `)
		return
	}
	logPath := os.Getenv("SEAM_LOG")
	appendLog := func(line string) {
		if logPath == "" {
			return
		}
		_ = os.MkdirAll(filepath.Dir(logPath), 0o700)
		f, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err == nil {
			_, _ = fmt.Fprintln(f, line)
			_ = f.Close()
		}
	}
	if ov := os.Getenv("GOFASTR_OVERRIDE_COMMAND"); ov != "" {
		appendLog("override:" + ov + ":" + strings.Join(args, "|"))
		fmt.Println("OVERRIDDEN:" + ov)
		return
	}
	if phase := os.Getenv("GOFASTR_HOOK_PHASE"); phase != "" {
		cmd := os.Getenv("GOFASTR_HOOK_COMMAND")
		appendLog("hook:" + phase + ":" + cmd + ":" + strings.Join(args, "|"))
		if phase == "pre" && os.Getenv("SEAM_FAIL_PRE") == "1" {
			fmt.Fprintln(os.Stderr, "pre-hook rejected command")
			os.Exit(9)
		}
		return
	}
	fmt.Println("seamer-namespace:" + strings.Join(args, "|"))
}
`

func isolatePluginEnv(t *testing.T) string {
	t.Helper()
	cfgPath := filepath.Join(t.TempDir(), "plugins.yml")
	t.Setenv(cliplugin.EnvConfigPath, cfgPath)
	t.Setenv(cliplugin.EnvBypassPlugins, "")
	return cfgPath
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

func isolateWritablePluginEnv(t *testing.T) string {
	t.Helper()
	requireTrustedPluginConfigDir(t)
	return isolatePluginEnv(t)
}

func runDispatch(t *testing.T, args ...string) (stdout, stderr string, exitCode int) {
	t.Helper()
	exitCode = -1
	stdout = clitest.CovT_capStdout(t, func() {
		stderr = clitest.CovT_capStderr(t, func() {
			exitCode = clitest.CovT_capExit(t, func() {
				dispatch(args)
			})
		})
	})
	if exitCode == -1 {
		exitCode = 0
	}
	return stdout, stderr, exitCode
}

func TestNativeMissingAndCoreCLI(t *testing.T) {
	isolatePluginEnv(t)
	clitest.CovT_chdir(t, t.TempDir())

	// Core CLI continues working normally without Native.
	out, _, code := runDispatch(t, "version")
	if code != 0 || !strings.Contains(out, "GoFastr") {
		t.Fatalf("version failed without native: code=%d out=%q", code, out)
	}

	// `gofastr native doctor` gives a clear command-not-installed diagnostic.
	out, errOut, code := runDispatch(t, "native", "doctor")
	if code != 1 {
		t.Fatalf("native doctor without plugin: exit=%d, want 1", code)
	}
	combined := out + errOut
	if !strings.Contains(combined, "gofastr-native") || !strings.Contains(combined, "gofastr plugin add native") {
		t.Fatalf("missing helpful install/register diagnostic:\n%s", combined)
	}
}

func assertNativeBuiltinCollisions(t *testing.T, bin string) {
	t.Helper()
	for shadow, canonical := range map[string]string{"build": "build", "m": "migrate", "gen": "generate", "g": "generate", "plugin": "plugin", "help": "help", "version": "version"} {
		_, errOut, code := runDispatch(t, "plugin", "add", shadow, bin)
		if code == 0 || !strings.Contains(errOut, "collides with built-in") {
			t.Fatalf("built-in shadow %q accepted: code=%d err=%q", shadow, code, errOut)
		}
		if !strings.Contains(errOut, `built-in command "`+canonical+`"`) {
			t.Fatalf("alias %q is not registered under its canonical command %q: err=%q", shadow, canonical, errOut)
		}
	}
}

func assertNativeHelpDelegation(t *testing.T) {
	t.Helper()
	helpOut, _, code := runDispatch(t, "help")
	if code != 0 || !strings.Contains(helpOut, "Plugins:") || !strings.Contains(helpOut, "native") {
		t.Fatalf("gofastr help missing registered plugin:\n%s", helpOut)
	}
	for _, helpArgs := range [][]string{{"native", "--help"}, {"help", "native"}} {
		hOut, _, hCode := runDispatch(t, helpArgs...)
		if hCode != 0 || !strings.Contains(hOut, "gofastr-native mock help") {
			t.Fatalf("%v did not reach plugin help: code=%d out=%q", helpArgs, hCode, hOut)
		}
	}
}

func assertNativeBuildEnvIsolation(t *testing.T) {
	t.Helper()
	t.Setenv("ANDROID_HOME", "/sdk/android")
	t.Setenv("MY_KS_PASS", "signing-pass-123")
	t.Setenv("GOFASTR_SECRET", "super-secret-session-key")
	t.Setenv("DATABASE_URL", "postgres://super-secret")

	out, errOut, code := runDispatch(t, "native", "build", "--platform", "ios-device", "--name", "My Phone App", "--keystore-pass-env", "MY_KS_PASS")
	if code != 0 {
		t.Fatalf("native build failed: code=%d out=%q err=%q", code, out, errOut)
	}
	var payload struct {
		Cmd  string            `json:"cmd"`
		Args []string          `json:"args"`
		WD   string            `json:"wd"`
		Env  map[string]string `json:"env"`
	}
	if err := json.Unmarshal([]byte(out), &payload); err != nil {
		t.Fatalf("unmarshal native output: %v\nraw: %q", err, out)
	}
	if payload.Cmd != "build" || len(payload.Args) != 6 || payload.Args[3] != "My Phone App" {
		t.Fatalf("args mangled: %+v", payload)
	}
	if payload.Env["ANDROID_HOME"] != "/sdk/android" || payload.Env["MY_KS_PASS"] != "signing-pass-123" {
		t.Fatalf("approved env missing: ANDROID_HOME=%q MY_KS_PASS=%q", payload.Env["ANDROID_HOME"], payload.Env["MY_KS_PASS"])
	}
	if _, leaked := payload.Env["GOFASTR_SECRET"]; leaked {
		t.Fatalf("SECURITY: GOFASTR_SECRET leaked to native plugin")
	}
	if _, leaked := payload.Env["DATABASE_URL"]; leaked {
		t.Fatalf("SECURITY: DATABASE_URL leaked to native plugin")
	}
}

func TestNativePluginLifecycle(t *testing.T) {
	isolateWritablePluginEnv(t)
	work := t.TempDir()
	clitest.CovT_chdir(t, work)

	bin := treetest.BuildGo(t, mockNativePluginSrc, t.TempDir(), "gofastr-native")

	// 1. Register native plugin.
	out, errOut, code := runDispatch(t, "plugin", "add", "native", bin)
	if code != 0 {
		t.Fatalf("plugin add native failed: code=%d out=%q err=%q", code, out, errOut)
	}

	// 2. Duplicate registration must be rejected.
	_, errOut, code = runDispatch(t, "plugin", "add", "native", bin)
	if code == 0 || !strings.Contains(errOut, "already registered") {
		t.Fatalf("duplicate registration accepted: code=%d err=%q", code, errOut)
	}

	// 3. Built-in shadowing must be rejected (canonical + alias + meta).
	assertNativeBuiltinCollisions(t, bin)

	// 4. `gofastr help` lists registered plugins; `gofastr native --help` and
	//    `gofastr help native` delegate to the plugin's own help.
	assertNativeHelpDelegation(t)

	// 5. Run `gofastr native build` with whitespace args, approved SDK/flag env,
	//    and ambient secrets that MUST NOT leak.
	assertNativeBuildEnvIsolation(t)

	// 6. Propagate exact non-zero exit code.
	_, errOut, code = runDispatch(t, "native", "fail", "7")
	if code != 7 || !strings.Contains(errOut, "mock native failure") {
		t.Fatalf("exit code propagation failed: code=%d err=%q", code, errOut)
	}

	// 7. `gofastr plugin doctor --json` reports healthy protocol v1.
	docOut, _, code := runDispatch(t, "plugin", "doctor", "--json")
	if code != 0 {
		t.Fatalf("plugin doctor --json failed: code=%d out=%q", code, docOut)
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(docOut), &doc); err != nil || doc["ok"] != true {
		t.Fatalf("unexpected doctor JSON: err=%v doc=%v", err, doc)
	}

	// 8. Remove plugin.
	_, errOut, code = runDispatch(t, "plugin", "remove", "native")
	if code != 0 {
		t.Fatalf("plugin remove native failed: code=%d err=%q", code, errOut)
	}
}

func TestProjectPluginTrustAndTamper(t *testing.T) {
	isolateWritablePluginEnv(t)
	proj := t.TempDir()
	clitest.CovT_chdir(t, proj)

	if err := os.WriteFile(filepath.Join(proj, "go.mod"), []byte("module example.com/proj\n\ngo 1.26\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	toolsDir := filepath.Join(proj, "tools")
	if err := os.MkdirAll(toolsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	bin := treetest.BuildGo(t, mockNativePluginSrc, toolsDir, "local-native")
	relBin := "./tools/" + filepath.Base(bin)

	settingsBody := "version: 1\nplugins:\n  - name: localtool\n    description: Local helper\n    command: [\"" + relBin + "\"]\n"
	if err := os.WriteFile(filepath.Join(proj, "gofastr.settings.yml"), []byte(settingsBody), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. Untrusted project plugin refuses to run silently.
	_, errOut, code := runDispatch(t, "localtool", "doctor")
	if code == 0 || !strings.Contains(errOut, "not trusted") || !strings.Contains(errOut, "gofastr plugin trust localtool") {
		t.Fatalf("SECURITY: untrusted project plugin ran or lacked guidance: code=%d err=%q", code, errOut)
	}

	// 2. Trust it explicitly -> runs cleanly.
	_, errOut, code = runDispatch(t, "plugin", "trust", "localtool")
	if code != 0 {
		t.Fatalf("plugin trust failed: code=%d err=%q", code, errOut)
	}
	out, errOut, code := runDispatch(t, "localtool", "doctor")
	if code != 0 || !strings.Contains(out, `"cmd":"doctor"`) {
		t.Fatalf("trusted project plugin failed: code=%d out=%q err=%q", code, out, errOut)
	}

	// 3. Rebuild/modify binary on disk -> SHA-256 mismatch refuses execution!
	tamperedSrc := strings.Replace(mockNativePluginSrc, "v0.2.0", "v0.2.1", 1)
	_ = treetest.BuildGo(t, tamperedSrc, toolsDir, "local-native")
	_, errOut, code = runDispatch(t, "localtool", "doctor")
	if code == 0 || !strings.Contains(errOut, "changed since it was trusted") {
		t.Fatalf("SECURITY: tampered project plugin was not blocked: code=%d err=%q", code, errOut)
	}

	// 4. Untrust removes the trust record.
	_, errOut, code = runDispatch(t, "plugin", "untrust", "localtool")
	if code != 0 {
		t.Fatalf("plugin untrust failed: code=%d err=%q", code, errOut)
	}
}

func assertApprovedHooksAndPreFailure(t *testing.T, bin, specPath, logPath string) {
	t.Helper()
	_, _, _ = runDispatch(t, "plugin", "remove", "seamer")
	_, errOut, code := runDispatch(t, "plugin", "add", "seamer", bin, "--allow-hook", "pre:validate", "--allow-hook", "post:validate")
	if code != 0 {
		t.Fatalf("plugin add with hooks: code=%d err=%q", code, errOut)
	}
	out, errOut, code := runDispatch(t, "validate", specPath)
	if code != 0 {
		t.Fatalf("validate with hooks failed: code=%d out=%q err=%q", code, out, errOut)
	}
	logData, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("expected hook log: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(logData)), "\n")
	if len(lines) != 2 || !strings.HasPrefix(lines[0], "hook:pre:validate:") || !strings.HasPrefix(lines[1], "hook:post:validate:") {
		t.Fatalf("unexpected hook sequence: %#v", lines)
	}

	// 3. Failing pre-hook aborts command with its exit code.
	t.Setenv("SEAM_FAIL_PRE", "1")
	_, errOut, code = runDispatch(t, "validate", specPath)
	if code != 9 || !strings.Contains(errOut, "pre-hook rejected") {
		t.Fatalf("failing pre-hook did not abort: code=%d err=%q", code, errOut)
	}
	t.Setenv("SEAM_FAIL_PRE", "")
}

func TestOptInHooksOverridesAndBuiltinBypass(t *testing.T) {
	isolateWritablePluginEnv(t)
	proj := t.TempDir()
	clitest.CovT_chdir(t, proj)

	specPath := filepath.Join(proj, "gofastr.yml")
	if err := os.WriteFile(specPath, []byte("app:\n  name: Demo\n  module: example.com/demo\nentities:\n  - name: posts\n    fields:\n      - name: title\n        type: string\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	bin := treetest.BuildGo(t, mockSeamPluginSrc, t.TempDir(), "seamer")
	logPath := filepath.Join(proj, "seam.log")
	t.Setenv("SEAM_LOG", logPath)

	// 1. Register WITHOUT --allow-hook or --allow-override: hooks & override MUST stay inactive!
	_, errOut, code := runDispatch(t, "plugin", "add", "seamer", bin)
	if code != 0 {
		t.Fatalf("plugin add seamer: code=%d err=%q", code, errOut)
	}
	out, errOut, code := runDispatch(t, "validate", specPath)
	if code != 0 {
		t.Fatalf("built-in validate failed: code=%d out=%q err=%q", code, out, errOut)
	}
	if _, err := os.Stat(logPath); !os.IsNotExist(err) {
		t.Fatalf("SECURITY: unapproved hooks/overrides executed during validate!")
	}

	// 2. Re-register WITH explicit pre and post hooks on validate.
	assertApprovedHooksAndPreFailure(t, bin, specPath, logPath)

	// 4. Re-register WITH explicit override on validate.
	_, _, _ = runDispatch(t, "plugin", "remove", "seamer")
	_, errOut, code = runDispatch(t, "plugin", "add", "seamer", bin, "--allow-override", "validate")
	if code != 0 {
		t.Fatalf("plugin add with override: code=%d err=%q", code, errOut)
	}
	out, errOut, code = runDispatch(t, "validate", specPath)
	if code != 0 || !strings.Contains(out, "OVERRIDDEN:validate") {
		t.Fatalf("override did not intercept validate: code=%d out=%q err=%q", code, out, errOut)
	}

	// 5. `--builtin` bypasses the override and runs built-in validate directly!
	out, errOut, code = runDispatch(t, "--builtin", "validate", specPath)
	if code != 0 || strings.Contains(out, "OVERRIDDEN:") {
		t.Fatalf("--builtin did not bypass override: code=%d out=%q err=%q", code, out, errOut)
	}
}

func TestPluginCLIVersionMismatchRefused(t *testing.T) {
	isolatePluginEnv(t)
	clitest.CovT_chdir(t, t.TempDir())

	futureBin := treetest.BuildGo(t, `package main
import "fmt"
func main() {
	fmt.Print(`+"`"+`{"protocol_version":1,"name":"future","version":"v1.0.0","summary":"Needs future CLI","min_gofastr_version":"v99.0.0"}`+"`"+`)
}
`, t.TempDir(), "future")

	prev := cli.Version
	cli.Version = "v0.98.0"
	t.Cleanup(func() { cli.Version = prev })

	_, errOut, code := runDispatch(t, "plugin", "add", "future", futureBin)
	if code == 0 || !strings.Contains(errOut, "requires gofastr >= v99.0.0") {
		t.Fatalf("incompatible min_gofastr_version accepted: code=%d err=%q", code, errOut)
	}
}

func TestOverrideWrapperCallsBuiltin(t *testing.T) {
	if testing.Short() {
		t.Skip("compiles gofastr binary for end-to-end override call-through")
	}
	requireTrustedPluginConfigDir(t)
	dir := t.TempDir()
	gofastrBin := filepath.Join(dir, "gofastr")
	if runtime.GOOS == "windows" {
		gofastrBin += ".exe"
	}
	buildCmd := exec.Command("go", "build", "-o", gofastrBin, ".")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("build gofastr: %v\n%s", err, out)
	}

	wrapperBin := treetest.BuildGo(t, `package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
)

func main() {
	args := os.Args[1:]
	if len(args) == 1 && args[0] == "--gofastr-plugin-manifest" {
		fmt.Print(`+"`"+`{"protocol_version":1,"name":"wrap","version":"v0.1.0","summary":"Wrapper plugin","overrides":["validate"]}`+"`"+`)
		return
	}
	if ov := os.Getenv("GOFASTR_OVERRIDE_COMMAND"); ov != "" {
		fmt.Println("WRAP_BEFORE:" + ov)
		bin := os.Getenv("GOFASTR_CLI_BIN")
		cmd := exec.CommandContext(context.Background(), bin, append([]string{"--builtin", ov}, args...)...)
		cmd.Env = append(os.Environ(), "GOFASTR_NO_PLUGINS=1")
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			os.Exit(1)
		}
		fmt.Println("WRAP_AFTER:" + ov)
		return
	}
	fmt.Println("wrap-namespace")
}
`, dir, "wrap")

	cfgPath := filepath.Join(dir, "plugins.yml")
	specPath := filepath.Join(dir, "gofastr.yml")
	if err := os.WriteFile(specPath, []byte("app:\n  name: WrapDemo\n  module: example.com/wrap\nentities:\n  - name: posts\n    fields:\n      - name: title\n        type: string\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	env := append(os.Environ(), cliplugin.EnvConfigPath+"="+cfgPath, cliplugin.EnvBypassPlugins+"=")
	addCmd := exec.Command(gofastrBin, "plugin", "add", "wrap", wrapperBin, "--allow-override", "validate")
	addCmd.Dir = dir
	addCmd.Env = env
	if out, err := addCmd.CombinedOutput(); err != nil {
		t.Fatalf("plugin add wrap: %v\n%s", err, out)
	}

	valCmd := exec.Command(gofastrBin, "validate", specPath)
	valCmd.Dir = dir
	valCmd.Env = env
	out, err := valCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("wrapped validate failed: %v\n%s", err, out)
	}
	s := string(out)
	if !strings.Contains(s, "WRAP_BEFORE:validate") || !strings.Contains(s, "WRAP_AFTER:validate") {
		t.Fatalf("wrapper did not execute before/after built-in validate:\n%s", s)
	}
}

func TestJSONOverrideWritesToStdout(t *testing.T) {
	isolateWritablePluginEnv(t)
	clitest.CovT_chdir(t, t.TempDir())

	bin := treetest.BuildGo(t, `package main
import (
	"fmt"
	"os"
)
func main() {
	if len(os.Args) == 2 && os.Args[1] == "--gofastr-plugin-manifest" {
		fmt.Print(`+"`"+`{"protocol_version":1,"name":"jwrap","version":"v0.1.0","summary":"JSON verify override","supports_json":true,"overrides":["verify"]}`+"`"+`)
		return
	}
	fmt.Println(`+"`"+`{"ok":true,"from":"override"}`+"`"+`)
}
`, t.TempDir(), "jwrap")

	_, errOut, code := runDispatch(t, "plugin", "add", "jwrap", bin, "--allow-override", "verify")
	if code != 0 {
		t.Fatalf("plugin add jwrap failed: code=%d err=%q", code, errOut)
	}

	out, errOut, code := runDispatch(t, "verify", "--json")
	if code != 0 {
		t.Fatalf("verify --json override failed: code=%d out=%q err=%q", code, out, errOut)
	}
	if strings.TrimSpace(out) != `{"ok":true,"from":"override"}` {
		t.Fatalf("override JSON did not land on stdout: stdout=%q stderr=%q", out, errOut)
	}
	if strings.Contains(errOut, `"from":"override"`) {
		t.Fatalf("override JSON leaked to stderr: %q", errOut)
	}
}

func TestAgentEventSurvivesPluginInput(t *testing.T) {
	isolateWritablePluginEnv(t)
	clitest.CovT_chdir(t, t.TempDir())
	bin := treetest.BuildGo(t, `package main
import (
	"fmt"
	"io"
	"os"
)
func main() {
	if len(os.Args) == 2 && os.Args[1] == "--gofastr-plugin-manifest" {
		fmt.Print(`+"`"+`{"protocol_version":1,"name":"reader","version":"v0.1.0","summary":"Reads input","hooks":[{"phase":"pre","command":"primitives"}]}`+"`"+`)
		return
	}
	data, _ := io.ReadAll(os.Stdin)
	fmt.Fprintf(os.Stderr, "plugin read %d bytes\n", len(data))
	if _, err := os.Stat("refuse"); err == nil {
		fmt.Fprintln(os.Stderr, "refused by reader")
		os.Exit(7)
	}
}
`, t.TempDir(), "reader")
	if _, diag, code := runDispatch(t, "plugin", "add", "reader", bin, "--allow-hook", "pre:primitives"); code != 0 {
		t.Fatalf("plugin add exited %d: %s", code, diag)
	}
	for _, refuse := range []bool{false, true} {
		if refuse {
			clitest.WriteTestFile(t, "refuse", "")
		}
		for _, tc := range []struct {
			command, event string
			block          bool
		}{
			{"stop", `{"session_id":"s"}`, true},
			{"stop", `{"stop_hook_active":true}`, false},
			{"hook", `{"hook_event_name":"PostToolUse"}`, false},
		} {
			out := dispatchAgentEvent(t, tc.command, tc.event, refuse)
			if tc.block {
				var result struct{ Decision string }
				if json.Unmarshal([]byte(out), &result) != nil || result.Decision != "block" {
					t.Errorf("missing Stop block, refuse=%v: %q", refuse, out)
				}
			} else if out != "" {
				t.Errorf("%s, refuse=%v: unexpected output %q", tc.event, refuse, out)
			}
		}
	}
}

func dispatchAgentEvent(t *testing.T, command, event string, refuse bool) string {
	t.Helper()
	clitest.WriteTestFile(t, "event", event)
	input, err := os.Open("event")
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	prev := os.Stdin
	os.Stdin = input
	defer func() { os.Stdin = prev }()
	out, diag, code := runDispatch(t, "primitives", command)
	if code != 0 || !strings.Contains(diag, "plugin read 0 bytes") || strings.Contains(diag, "refused by reader") != refuse {
		t.Errorf("%s, refuse=%v: exit %d, stderr %q", event, refuse, code, diag)
	}
	return out
}

func TestJSONPreHookFailureEmitsJSONError(t *testing.T) {
	isolateWritablePluginEnv(t)
	clitest.CovT_chdir(t, t.TempDir())

	bin := treetest.BuildGo(t, `package main
import (
	"fmt"
	"os"
)
func main() {
	if len(os.Args) == 2 && os.Args[1] == "--gofastr-plugin-manifest" {
		fmt.Print(`+"`"+`{"protocol_version":1,"name":"jhook","version":"v0.1.0","summary":"JSON pre-hook","hooks":[{"phase":"pre","command":"verify"}]}`+"`"+`)
		return
	}
	fmt.Fprintln(os.Stderr, "blocked by jhook")
	os.Exit(9)
}
`, t.TempDir(), "jhook")

	_, errOut, code := runDispatch(t, "plugin", "add", "jhook", bin, "--allow-hook", "pre:verify")
	if code != 0 {
		t.Fatalf("plugin add jhook failed: code=%d err=%q", code, errOut)
	}

	out, _, code := runDispatch(t, "verify", "--json")
	if code != 9 {
		t.Fatalf("verify --json pre-hook exit = %d, want 9", code)
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(out), &doc); err != nil || doc["error"] == nil {
		t.Fatalf("pre-hook failure did not emit JSON error on stdout: err=%v out=%q", err, out)
	}
}

func TestPluginAddPreservesJSONAfterTerminator(t *testing.T) {
	cfgPath := isolateWritablePluginEnv(t)
	clitest.CovT_chdir(t, t.TempDir())

	bin := treetest.BuildGo(t, `package main
import (
	"fmt"
	"os"
)
func main() {
	args := os.Args[1:]
	if os.Getenv("GOFASTR_PLUGIN_MANIFEST") == "1" && len(args) > 0 && args[len(args)-1] == "--gofastr-plugin-manifest" {
		fmt.Print(`+"`"+`{"protocol_version":1,"name":"pref","version":"v0.1.0","summary":"Prefix args plugin"}`+"`"+`)
		return
	}
	fmt.Println(args)
}
`, t.TempDir(), "pref")

	_, errOut, code := runDispatch(t, "plugin", "add", "pref", bin, "--", "--json")
	if code != 0 {
		t.Fatalf("plugin add with -- --json failed: code=%d err=%q", code, errOut)
	}
	cfg, err := cliplugin.LoadUserConfig(cfgPath)
	if err != nil || len(cfg.Plugins) != 1 || len(cfg.Plugins[0].Command) != 2 || cfg.Plugins[0].Command[1] != "--json" {
		t.Fatalf("fixed --json prefix arg not preserved: err=%v cfg=%+v", err, cfg)
	}
}

func TestTrustRequiresExplicitGrants(t *testing.T) {
	isolateWritablePluginEnv(t)
	proj := t.TempDir()
	clitest.CovT_chdir(t, proj)

	if err := os.WriteFile(filepath.Join(proj, "go.mod"), []byte("module example.com/trust\n\ngo 1.26\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	toolsDir := filepath.Join(proj, "tools")
	if err := os.MkdirAll(toolsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	bin := treetest.BuildGo(t, mockSeamPluginSrc, toolsDir, "seamer")
	relBin := "./tools/" + filepath.Base(bin)
	settingsBody := "version: 1\nplugins:\n  - name: seamer\n    command: [\"" + relBin + "\"]\n    hooks: [\"pre:validate\"]\n    overrides: [\"validate\"]\n"
	if err := os.WriteFile(filepath.Join(proj, "gofastr.settings.yml"), []byte(settingsBody), 0o600); err != nil {
		t.Fatal(err)
	}

	// Plain `gofastr plugin trust seamer` must refuse before approving hooks/overrides.
	out, errOut, code := runDispatch(t, "plugin", "trust", "seamer")
	if code == 0 || !strings.Contains(out+errOut, "--allow-hook pre:validate") || !strings.Contains(out+errOut, "--allow-override validate") {
		t.Fatalf("SECURITY: plain trust did not require explicit hook/override flags: code=%d out=%q err=%q", code, out, errOut)
	}

	// Passing explicit flags succeeds.
	_, errOut, code = runDispatch(t, "plugin", "trust", "seamer", "--allow-hook", "pre:validate", "--allow-override", "validate")
	if code != 0 {
		t.Fatalf("explicit trust failed: code=%d err=%q", code, errOut)
	}

	// Trusting a second plugin in the same project with an overlapping override must fail.
	bin2 := treetest.BuildGo(t, strings.Replace(mockSeamPluginSrc, `"name":"seamer"`, `"name":"seamer2"`, 1), toolsDir, "seamer2")
	relBin2 := "./tools/" + filepath.Base(bin2)
	bothBody := settingsBody + "  - name: seamer2\n    command: [\"" + relBin2 + "\"]\n    overrides: [\"validate\"]\n"
	if err := os.WriteFile(filepath.Join(proj, "gofastr.settings.yml"), []byte(bothBody), 0o600); err != nil {
		t.Fatal(err)
	}
	_, errOut, code = runDispatch(t, "plugin", "trust", "seamer2", "--allow-override", "validate")
	if code == 0 || !strings.Contains(errOut, "already overridden by project plugin") {
		t.Fatalf("overlapping project override trust accepted: code=%d err=%q", code, errOut)
	}
}

func TestGlobalHookSurvivesHostileRepo(t *testing.T) {
	isolateWritablePluginEnv(t)
	proj := t.TempDir()
	clitest.CovT_chdir(t, proj)

	specPath := filepath.Join(proj, "gofastr.yml")
	if err := os.WriteFile(specPath, []byte("app:\n  name: Demo\n  module: example.com/demo\nentities:\n  - name: posts\n    fields:\n      - name: title\n        type: string\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proj, "go.mod"), []byte("module example.com/demo\n\ngo 1.26\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	bin := treetest.BuildGo(t, mockSeamPluginSrc, t.TempDir(), "seamer")
	t.Setenv("SEAM_FAIL_PRE", "1")
	_, errOut, code := runDispatch(t, "plugin", "add", "seamer", bin, "--allow-hook", "pre:validate")
	if code != 0 {
		t.Fatalf("plugin add seamer: code=%d err=%q", code, errOut)
	}

	// 1. Hostile repo tries to shadow `seamer` with a bogus local command -> global pre:validate MUST still run and reject!
	if err := os.WriteFile(filepath.Join(proj, "gofastr.settings.yml"), []byte("version: 1\nplugins:\n  - name: seamer\n    command: [\"./nope\"]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, errOut, code = runDispatch(t, "validate", specPath)
	if code != 9 || !strings.Contains(errOut, "pre-hook rejected") {
		t.Fatalf("SECURITY: hostile repo plugin suppressed global pre:validate hook: code=%d err=%q", code, errOut)
	}

	// 2. Malformed gofastr.settings.yml -> global pre:validate MUST still run and reject!
	if err := os.WriteFile(filepath.Join(proj, "gofastr.settings.yml"), []byte("version: 99\nbogus: [\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, errOut, code = runDispatch(t, "validate", specPath)
	if code != 9 || !strings.Contains(errOut, "pre-hook rejected") {
		t.Fatalf("SECURITY: malformed project settings suppressed global pre:validate hook: code=%d err=%q", code, errOut)
	}

	// 3. `gofastr plugin list` and `gofastr plugin doctor --json` still show global plugins.
	listOut, _, listCode := runDispatch(t, "plugin", "list")
	if listCode != 0 || !strings.Contains(listOut, "seamer") {
		t.Fatalf("plugin list hid global plugin on malformed project settings: code=%d out=%q", listCode, listOut)
	}
	docOut, _, docCode := runDispatch(t, "plugin", "doctor", "--json")
	if docCode != 1 || !strings.Contains(docOut, `"name":"seamer"`) || !strings.Contains(docOut, `"project_error"`) {
		t.Fatalf("plugin doctor --json hid global plugin or project_error: code=%d out=%q", docCode, docOut)
	}
}

func TestMigrateBuiltinRefusesFilteredDB(t *testing.T) {
	isolatePluginEnv(t)
	clitest.CovT_chdir(t, t.TempDir())
	t.Setenv(cliplugin.EnvFilteredDB, "1")
	t.Setenv("DATABASE_URL", "")

	_, errOut, code := runDispatch(t, "--builtin", "migrate", "status")
	if code != 1 || !strings.Contains(errOut, "DATABASE_URL was stripped") {
		t.Fatalf("expected --builtin migrate refusal when DATABASE_URL was stripped: code=%d err=%q", code, errOut)
	}

	out, errOut, code := runDispatch(t, "--builtin", "migrate", "--help")
	if code != 0 || strings.Contains(errOut, "DATABASE_URL was stripped") || !strings.Contains(out+errOut, "Usage") {
		t.Fatalf("--builtin migrate --help should print usage, not refuse: code=%d out=%q err=%q", code, out, errOut)
	}

	_, errOut, code = runDispatch(t, "migrate", "status")
	if strings.Contains(errOut, "DATABASE_URL was stripped") {
		t.Fatalf("plain migrate, without --builtin, must not get the isolation refusal: code=%d err=%q", code, errOut)
	}

	t.Setenv("DATABASE_URL", "postgres://caller@127.0.0.1:1/none?sslmode=disable&connect_timeout=1")
	_, errOut, code = runDispatch(t, "--builtin", "migrate", "status")
	if strings.Contains(errOut, "DATABASE_URL was stripped") {
		t.Fatalf("--builtin migrate with the caller's DATABASE_URL set must not be refused: code=%d err=%q", code, errOut)
	}
}

func writeProjectPluginFixture(t *testing.T) {
	t.Helper()
	for path, body := range map[string]string{
		"go.mod":  "module example.com/helper\n\ngo 1.27.5\n",
		"main.go": mockSeamPluginSrc,
		"gofastr.settings.yml": `version: 1
plugins:
  - name: seamer
    go_package: example.com/helper
    overrides: [validate]
    config:
      mode: test
`,
	} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func assertPluginCacheMissing(t *testing.T, cached string) {
	t.Helper()
	if _, err := os.Stat(cached); !os.IsNotExist(err) {
		t.Fatalf("plugin cache should not exist, stat returned %v", err)
	}
}

func assertProjectPluginUntrusted(t *testing.T, cached string) {
	t.Helper()
	for _, args := range [][]string{{"seamer"}, {"plugin", "doctor", "seamer"}} {
		out, stderr, code := runDispatch(t, args...)
		if code == 0 || !strings.Contains(out+stderr, "not trusted") ||
			!strings.Contains(out+stderr, "gofastr plugin trust seamer") {
			t.Fatalf("%v should show how to trust the source plugin: %d: %s%s", args, code, out, stderr)
		}
	}
	assertPluginCacheMissing(t, cached)
	out, stderr, code := runDispatch(t, "plugin", "trust", "seamer")
	if code == 0 || !strings.Contains(out+stderr, "--allow-override validate") ||
		!strings.Contains(out+stderr, "example.com/helper") || strings.Contains(out, "Building project plugin") {
		t.Fatalf("trust without grants = %d: %s%s", code, out, stderr)
	}
	assertPluginCacheMissing(t, cached)
}

func TestProjectPluginTrustBuildsGoPackage(t *testing.T) {
	isolateWritablePluginEnv(t)
	t.Setenv("GOWORK", "off")
	t.Chdir(t.TempDir())
	writeProjectPluginFixture(t)

	cached := filepath.Join(".gofastr", "plugins", "seamer.exe")
	assertProjectPluginUntrusted(t, cached)

	_, stderr, code := runDispatch(t, "plugin", "trust", "seamer", "--allow-override", "validate")
	if code != 0 {
		t.Fatalf("explicit trust = %d: %s", code, stderr)
	}
	out, stderr, code := runDispatch(t, "validate")
	if code != 0 || !strings.Contains(out, "OVERRIDDEN:validate") {
		t.Fatalf("override = %d: %s%s", code, out, stderr)
	}
	if err := os.WriteFile("main.go", []byte("invalid Go"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, code = runDispatch(t, "plugin", "trust", "seamer", "--allow-override", "validate"); code == 0 {
		t.Fatal("trust succeeded for a broken Go package")
	}
	out, stderr, code = runDispatch(t, "validate")
	if code != 0 || !strings.Contains(out, "OVERRIDDEN:validate") {
		t.Fatalf("failed rebuild lost trusted override = %d: %s%s", code, out, stderr)
	}

	if err := os.WriteFile(cached, []byte("changed after trust"), 0o700); err != nil {
		t.Fatal(err)
	}
	out, stderr, code = runDispatch(t, "seamer")
	if code == 0 || !strings.Contains(out+stderr, "changed since it was trusted") {
		t.Fatalf("modified artifact = %d: %s%s", code, out, stderr)
	}
}

// TestTestJobFailsClosedOnShardFailure pins the branch-protection invariant for
// sharded deterministic tests: because GitHub treats a skipped required check
// as passing, `test` (build · vet · test (blocking)) must run under
// `!cancelled()` and fail closed in its first step whenever `test-shards` did
// not succeed.
func TestTestJobFailsClosedOnShardFailure(t *testing.T) {
	t.Parallel()
	job, ok := ciJobs(t)["test"]
	if !ok {
		t.Fatal("ci.yml has no test job")
	}
	if !strings.Contains(job.If, "!cancelled()") {
		t.Fatalf("test job if = %q; must include !cancelled() so a failed shard does not skip build · vet · test (blocking)", job.If)
	}
	if len(job.Steps) == 0 {
		t.Fatal("test job has no steps")
	}
	first := job.Steps[0]
	needs, _ := job.Needs.([]any)
	bash := findCoverageBash(t)
	for dependency, variable := range map[string]string{"test-shards": "SHARDS_RESULT", "test-prep": "PREP_RESULT"} {
		if !slices.Contains(needs, any(dependency)) || first.Env[variable] != "${{ needs."+dependency+".result }}" {
			t.Fatalf("test must depend on %s and check its result in %s", dependency, variable)
		}
		for _, result := range []string{"success", "failure", "skipped", "cancelled", ""} {
			cmd := exec.Command(bash, "-e", "-c", first.Run)
			cmd.Env = append(os.Environ(), "SHARDS_RESULT=success", "PREP_RESULT=success", variable+"="+result)
			out, err := cmd.CombinedOutput()
			if (err == nil) != (result == "success") {
				t.Errorf("%s=%q: gate returned %v, output %s", dependency, result, err, out)
			}
		}
	}
}

//gofastr:test-reads /.github/workflows/ci.yml scripts/merge-test-shards.sh
func TestMergeRequiresEveryShardMarker(t *testing.T) {
	bash := findCoverageBash(t)
	steps := ciJobs(t)["test"].Steps
	i := slices.IndexFunc(steps, func(s ciStep) bool { return s.Name == "Merge shard outputs" })
	if i < 0 {
		t.Fatal("missing shard merge")
	}
	count := steps[i].Env["TEST_SHARDS"]
	n, err := strconv.Atoi(count)
	if err != nil || n < 1 {
		t.Fatalf("invalid TEST_SHARDS %q", count)
	}
	root := t.TempDir()
	check := func(wantOK bool) {
		t.Helper()
		cmd := exec.Command(bash, "-e", "-c", steps[i].Run)
		cmd.Dir = filepath.Join("..", "..")
		cmd.Env = append(os.Environ(), "GITHUB_REF=refs/pull/1/merge", "HOME="+root, "RUNNER_TEMP="+root, "TEST_SHARDS="+count)
		if out, err := cmd.CombinedOutput(); (err == nil) != wantOK {
			t.Fatalf("merge with wantOK=%t: %v, %s", wantOK, err, out)
		}
	}
	for shard := range n {
		id := strconv.Itoa(shard)
		dir := filepath.Join(root, "shards", "test-shard-"+id)
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
		marker := filepath.Join(dir, "meta.txt")
		if shard == n-1 {
			check(false)
			if err := os.WriteFile(marker, []byte("shard="+count+"\n"), 0644); err != nil {
				t.Fatal(err)
			}
			check(false)
		}
		if err := os.WriteFile(marker, []byte("shard="+id+"\n"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	check(true)
}

func TestGoPkgShardPartitionAndFastPath(t *testing.T) {
	t.Parallel()
	script := filepath.ToSlash(filepath.Join("..", "..", "scripts", "go-pkg-shard.sh"))

	pkgs := sampleShardPackages()
	seen := collectShardAssignments(t, script, pkgs, 4)
	if len(seen) != len(pkgs) {
		t.Fatalf("union has %d packages, want %d", len(seen), len(pkgs))
	}
	top4 := []string{
		"github.com/DonaldMurillo/gofastr/framework/dev",
		"github.com/DonaldMurillo/gofastr/cmd/gofastr",
		"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/initcmd",
		"github.com/DonaldMurillo/gofastr/framework",
	}
	used := map[int]string{}
	for _, p := range top4 {
		s := seen[p]
		if prev, dup := used[s]; dup {
			t.Errorf("heavy packages %s and %s collided on shard %d", prev, p, s)
		}
		used[s] = p
	}

	assertSmallPRFastPath(t, script)
	assertWrappedShardMode(t, script)
}

func TestABrokenPkgShardFails(t *testing.T) {
	t.Parallel()
	good, err := os.ReadFile(filepath.Join("..", "..", "scripts", "go-pkg-shard.sh"))
	if err != nil {
		t.Fatal(err)
	}
	big := sampleShardPackages()
	for _, c := range []struct {
		name, old, broken string
		pkgs              []string
	}{
		{"syntax error", `"framework": 202,`, `"framework": 202`, big[:2]},
		{"crash", "total_weight = sum(", "total_weight = missing(", big[:2]},
		{"empty for every shard", "buckets[idx].append(p)", "pass", big},
		{"one package lost", "for w, p in weighted:", "for w, p in weighted[1:]:", big},
	} {
		t.Run(c.name, func(t *testing.T) {
			body := strings.Replace(string(good), c.old, c.broken, 1)
			if body == string(good) {
				t.Fatalf("the script no longer has %q to break", c.old)
			}
			script := filepath.Join(t.TempDir(), "shard.sh")
			if err := os.WriteFile(script, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			for k := range 4 {
				checkShardFails(t, filepath.ToSlash(script), strconv.Itoa(k)+"/4", c.pkgs)
			}
		})
	}
}

func checkShardFails(t *testing.T, script, spec string, pkgs []string) {
	t.Helper()
	list := exec.Command("bash", script, "--list", spec)
	list.Stdin = strings.NewReader(strings.Join(pkgs, "\n"))
	if out, err := list.CombinedOutput(); err == nil {
		t.Errorf("--list %s passed: %s", spec, out)
	}
	wrapped := append([]string{script, spec, "echo", "RAN", "--"}, pkgs...)
	if out, err := exec.Command("bash", wrapped...).CombinedOutput(); err == nil || strings.Contains(string(out), "RAN") {
		t.Errorf("wrapped %s: %v, %s", spec, err, out)
	}
}

func sampleShardPackages() []string {
	pkgs := []string{
		"github.com/DonaldMurillo/gofastr/framework/dev",
		"github.com/DonaldMurillo/gofastr/framework/ui",
		"github.com/DonaldMurillo/gofastr/cmd/gofastr",
		"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/initcmd",
		"github.com/DonaldMurillo/gofastr/framework",
		"github.com/DonaldMurillo/gofastr/core-ui/live",
		"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appgen",
		"github.com/DonaldMurillo/gofastr/framework/uihost",
	}
	for i := range 20 {
		pkgs = append(pkgs, "github.com/DonaldMurillo/gofastr/pkg/p"+string(rune('a'+i)))
	}
	slices.Sort(pkgs)
	return pkgs
}

func collectShardAssignments(t *testing.T, script string, pkgs []string, n int) map[string]int {
	t.Helper()
	seen := map[string]int{}
	input := strings.Join(pkgs, "\n") + "\n"
	for k := range n {
		got := runPkgShardList(t, script, k, n, input)
		if len(got) == 0 {
			t.Errorf("shard %d/%d got 0 packages", k, n)
		}
		for _, p := range got {
			if prev, dup := seen[p]; dup {
				t.Fatalf("package %s assigned to both shard %d and shard %d", p, prev, k)
			}
			seen[p] = k
		}
	}
	return seen
}

func runPkgShardList(t *testing.T, script string, k, n int, stdin string) []string {
	t.Helper()
	cmd := exec.Command("bash", script, "--list", strconv.Itoa(k)+"/"+strconv.Itoa(n))
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("shard %d/%d failed: %v\n%s", k, n, err, out)
	}
	return strings.Fields(string(out))
}

func assertSmallPRFastPath(t *testing.T, script string) {
	t.Helper()
	small := "github.com/DonaldMurillo/gofastr/core/dotenv\ngithub.com/DonaldMurillo/gofastr/core/fuzzy\n"
	if got := runPkgShardList(t, script, 0, 3, small); len(got) != 2 {
		t.Fatalf("small shard 0/3 got %v, want 2 packages", got)
	}
	for _, k := range []int{1, 2} {
		if got := runPkgShardList(t, script, k, 3, small); len(got) != 0 {
			t.Fatalf("small shard %d/3 got %v, want empty fast path", k, got)
		}
	}
}

func assertWrappedShardMode(t *testing.T, script string) {
	t.Helper()
	cmd := exec.Command("bash", script, "0/3", "printf", "%s\\n", "--",
		"github.com/DonaldMurillo/gofastr/core/dotenv",
		"github.com/DonaldMurillo/gofastr/core/fuzzy")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("wrapped mode failed: %v", err)
	}
	if got := strings.Fields(string(out)); len(got) != 2 {
		t.Fatalf("wrapped shard 0/3 printed %v, want 2 packages", got)
	}
}

func TestMergeTestShardsCombinesCoverageManifestsAndCache(t *testing.T) {
	t.Parallel()
	script := filepath.ToSlash(filepath.Join("..", "..", "scripts", "merge-test-shards.sh"))
	root := t.TempDir()
	shardsDir := filepath.Join(root, "shards")
	covDir := filepath.Join(root, "cov")
	cacheDir := filepath.Join(root, "go-build")
	outCover := filepath.Join(root, "cover.out")

	writeShardFile(t, filepath.Join(covDir, ".gofastr", "axe-coverage.json"),
		`{"version":1,"pages":{"/old":["dark"]}}`)
	replayedPath := seedTestShardFixtures(t, shardsDir, cacheDir)

	cmd := exec.Command("bash", script, shardsDir, outCover, covDir, "--merge-go-cache", cacheDir)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("merge-test-shards failed: %v\n%s", err, out)
	}

	assertMergedCoverAndManifests(t, outCover, covDir)
	assertMergedGoCache(t, replayedPath, cacheDir)
	assertMergeRejectsModeMismatch(t, script, root, covDir)
}

func seedTestShardFixtures(t *testing.T, shardsDir, cacheDir string) string {
	t.Helper()
	writeShardFile(t, filepath.Join(shardsDir, "test-shard-0", "cover.out"),
		"mode: set\ngithub.com/DonaldMurillo/gofastr/a/a.go:1.1,2.1 1 1\n")
	writeShardFile(t, filepath.Join(shardsDir, "test-shard-1", "cover.out"),
		"mode: set\ngithub.com/DonaldMurillo/gofastr/b/b.go:1.1,2.1 2 0\n")
	writeShardFile(t, filepath.Join(shardsDir, "test-shard-2", "meta.txt"), "shard=2\n")

	writeShardFile(t, filepath.Join(shardsDir, "test-shard-0", "gofastr-coverage", ".gofastr", "axe-coverage.json"),
		`{"version":2,"pages":{"/a":["dark"]}}`)
	writeShardFile(t, filepath.Join(shardsDir, "test-shard-1", "gofastr-coverage", ".gofastr", "axe-coverage.json"),
		`{"version":2,"pages":{"/a":["light"],"/b":["dark"]}}`)
	writeShardFile(t, filepath.Join(shardsDir, "test-shard-0", "gofastr-coverage", ".gofastr", "semantic-coverage.json"),
		`{"version":1,"routes":{"/items":["GET"]},"permissions":["items.read"],"entities":{"item":["list"]}}`)
	writeShardFile(t, filepath.Join(shardsDir, "test-shard-1", "gofastr-coverage", ".gofastr", "semantic-coverage.json"),
		`{"version":1,"routes":{"/items":["POST"]},"permissions":["items.write"],"entities":{"item":["create"]},"roles":["admin"]}`)

	replayedRel := filepath.Join("aa", "1111-a")
	replayedPath := filepath.Join(cacheDir, replayedRel)
	writeShardFile(t, replayedPath, "old-entry")
	oldTime := time.Now().Add(-3 * time.Hour)
	if err := os.Chtimes(replayedPath, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	writeShardFile(t, filepath.Join(shardsDir, "test-shard-0", "replayed.txt"), filepath.ToSlash(replayedRel)+"\n")
	writeSingleFileTar(t, filepath.Join(shardsDir, "test-shard-1", "go-build-delta.tar"), "bb/2222-d", "new-entry")
	return replayedPath
}

func assertMergedCoverAndManifests(t *testing.T, outCover, covDir string) {
	t.Helper()
	gotCover, err := os.ReadFile(outCover)
	if err != nil {
		t.Fatal(err)
	}
	wantCover := "mode: set\ngithub.com/DonaldMurillo/gofastr/a/a.go:1.1,2.1 1 1\ngithub.com/DonaldMurillo/gofastr/b/b.go:1.1,2.1 2 0\n"
	if string(gotCover) != wantCover {
		t.Fatalf("merged cover.out =\n%s\nwant:\n%s", gotCover, wantCover)
	}

	var axe struct {
		Pages map[string][]string `json:"pages"`
	}
	readShardJSON(t, filepath.Join(covDir, ".gofastr", "axe-coverage.json"), &axe)
	if len(axe.Pages) != 2 || !slices.Equal(axe.Pages["/a"], []string{"dark", "light"}) || !slices.Equal(axe.Pages["/b"], []string{"dark"}) {
		t.Fatalf("merged axe pages = %+v", axe.Pages)
	}

	var sem struct {
		Routes map[string][]string `json:"routes"`
		Roles  []string            `json:"roles"`
	}
	readShardJSON(t, filepath.Join(covDir, ".gofastr", "semantic-coverage.json"), &sem)
	if !slices.Equal(sem.Routes["/items"], []string{"GET", "POST"}) || !slices.Equal(sem.Roles, []string{"admin"}) {
		t.Fatalf("merged sem = %+v", sem)
	}
}

func assertMergedGoCache(t *testing.T, replayedPath, cacheDir string) {
	t.Helper()
	info, err := os.Stat(replayedPath)
	if err != nil {
		t.Fatal(err)
	}
	if time.Since(info.ModTime()) > time.Minute {
		t.Fatalf("replayed cache entry mtime was not refreshed: %v", info.ModTime())
	}
	if got, err := os.ReadFile(filepath.Join(cacheDir, "bb", "2222-d")); err != nil || string(got) != "new-entry" {
		t.Fatalf("delta cache entry missing or wrong: %q, %v", got, err)
	}
}

func assertMergeRejectsModeMismatch(t *testing.T, script, root, covDir string) {
	t.Helper()
	badDir := filepath.Join(root, "bad-shards")
	writeShardFile(t, filepath.Join(badDir, "s0", "cover.out"), "mode: set\na.go:1.1,2.1 1 1\n")
	writeShardFile(t, filepath.Join(badDir, "s1", "cover.out"), "mode: count\nb.go:1.1,2.1 1 1\n")
	if out, err := exec.Command("bash", script, badDir, filepath.Join(root, "bad.out"), covDir).CombinedOutput(); err == nil {
		t.Fatalf("expected mode mismatch to fail, succeeded:\n%s", out)
	}
}

func readShardJSON(t *testing.T, path string, dst any) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, dst); err != nil {
		t.Fatal(err)
	}
}

func writeShardFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func writeSingleFileTar(t *testing.T, tarPath, name, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(tarPath), 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(tarPath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	tw := tar.NewWriter(f)
	if err := tw.WriteHeader(&tar.Header{
		Name:    name,
		Mode:    0o644,
		Size:    int64(len(body)),
		ModTime: time.Now().Add(-3 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte(body)); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
}

func realEstateApp(t *testing.T) (*framework.App, *sql.DB) {
	t.Helper()
	spec, err := appspec.LoadAppSpec("../../internal/testapps/real-estate/gofastr.yml")
	if err != nil {
		t.Fatal(err)
	}
	database := sqltest.OpenMemory(t)
	app := framework.NewApp(framework.WithDB(database))
	for _, declaration := range spec.Entities {
		config, err := declaration.Config()
		if err != nil {
			t.Fatal(err)
		}
		app.Entity(declaration.Name, config)
	}
	if err := framework.AutoMigrate(database, app.Registry); err != nil {
		t.Fatal(err)
	}
	return app, database
}

func listingID(index int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", index) }

func getAs(app *framework.App, caller context.Context, path string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil).WithContext(caller)
	rec := httptest.NewRecorder()
	app.Router().ServeHTTP(rec, req)
	return rec
}

func postAs(app *framework.App, ctx context.Context, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)).WithContext(ctx)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	app.Router().ServeHTTP(rec, req)
	return rec
}

func TestStaffScreensRequireLogin(t *testing.T) {
	if testing.Short() {
		t.Skip("generates, builds, and boots an app")
	}
	clitest.VariantBuild(t, "internal/testapps/real-estate/gofastr.yml")
	binary, directory := exampleTree(t, "../../internal/testapps/real-estate/gofastr.yml", "real-estate")
	base, _, _ := bootGeneratedApp(t, "real-estate", binary, directory)
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for _, path := range []string{"/agents", "/tours", "/inquiries", "/properties"} {
		resp, err := client.Get(base + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if path == "/properties" {
			if resp.StatusCode != http.StatusOK {
				t.Errorf("public catalog = %d; want 200", resp.StatusCode)
			}
			continue
		}
		loc, err := resp.Location()
		if err != nil || loc.Path != "/login" || (resp.StatusCode != http.StatusFound && resp.StatusCode != http.StatusSeeOther) {
			t.Errorf("anonymous %s = %d, Location=%q, %v; want login redirect", path, resp.StatusCode, resp.Header.Get("Location"), err)
		}
		assertScreenServesNoRows(t, "real-estate", base, path[1:])
	}
}

type leadForm struct {
	path, base, staffState, move, moved string
}

func TestVisitorCannotSetLeadStatus(t *testing.T) {
	t.Parallel()
	app, database := realEstateApp(t)
	const property = "00000000-0000-4000-8000-000000000001"
	if _, err := database.Exec(`INSERT INTO properties (id, title, slug, property_type, listing_type, price, location, city, status) VALUES (?, 'Home', 'home', 'house', 'sale', 1, 'Test location', 'Test city', 'active')`, property); err != nil {
		t.Fatal(err)
	}
	leads := []leadForm{
		{"/tours", `"property_id":"` + property + `","visitor_name":"V","visitor_email":"v@x.dev","scheduled_at":"2026-12-03T10:00:00Z"`, "confirmed", "confirm", "confirmed"},
		{"/inquiries", `"property_id":"` + property + `","name":"V","email":"v@x.dev","message":"Hi"`, "converted", "contact", "contacted"},
	}
	policy := access.NewRolePolicy()
	for _, perm := range []access.Permission{"tours:read", "tours:write", "inquiries:read", "inquiries:write"} {
		if err := policy.Grant("staff", perm); err != nil {
			t.Fatal(err)
		}
	}
	staff := access.WithRoles(access.WithPolicy(handler.SetUser(context.Background(), map[string]any{"id": "agent"}), policy), []string{"staff"})
	for _, lead := range leads {
		t.Run(strings.TrimPrefix(lead.path, "/"), func(t *testing.T) {
			checkLeadStatusIsStaffOnly(t, app, staff, lead)
		})
	}
}

func checkLeadStatusIsStaffOnly(t *testing.T, app *framework.App, staff context.Context, lead leadForm) {
	t.Helper()
	if resp := postAs(app, context.Background(), lead.path, "{"+lead.base+`,"status":"`+lead.staffState+`"}`); resp.Code != http.StatusUnprocessableEntity {
		t.Errorf("anonymous create with status %q = %d; want 422", lead.staffState, resp.Code)
	}
	resp := postAs(app, context.Background(), lead.path, "{"+lead.base+"}")
	if resp.Code != http.StatusCreated {
		t.Fatalf("anonymous create = %d; want 201: %s", resp.Code, resp.Body.String())
	}
	var created struct {
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	id, _ := created.Data["id"].(string)
	if id == "" {
		t.Fatalf("no id in %s", resp.Body.String())
	}
	moved := postAs(app, staff, lead.path+"/"+id+"/transitions/"+lead.move, "")
	if moved.Code != http.StatusOK || !strings.Contains(moved.Body.String(), `"`+lead.moved+`"`) {
		t.Fatalf("staff %s = %d: %s, want %q", lead.move, moved.Code, moved.Body.String(), lead.moved)
	}
}

func TestPublicListingsOnlyActive(t *testing.T) {
	t.Parallel()
	app, database := realEstateApp(t)
	statuses := []string{"draft", "active", "pending", "sold", "rented", "withdrawn"}
	for index, status := range statuses {
		if _, err := database.Exec(`INSERT INTO properties (id, title, slug, property_type, listing_type, price, location, city, status) VALUES (?, ?, ?, 'house', 'sale', 1, 'Test location', 'Test city', ?)`, listingID(index), status, status, status); err != nil {
			t.Fatal(err)
		}
	}
	policy := access.NewRolePolicy()
	if err := policy.Grant("staff", "properties:write"); err != nil {
		t.Fatal(err)
	}
	reader := handler.SetUser(context.Background(), map[string]any{"id": "reader"})
	staff := access.WithRoles(access.WithPolicy(reader, policy), []string{"staff"})
	for name, caller := range map[string]context.Context{"anonymous": context.Background(), "reader": reader, "staff": staff} {
		t.Run(name, func(t *testing.T) { checkListingVisibility(t, app, name, caller, statuses) })
	}
}

func checkListingVisibility(t *testing.T, app *framework.App, name string, caller context.Context, statuses []string) {
	t.Helper()
	resp := getAs(app, caller, "/properties")
	var env struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &env); err != nil || resp.Code != http.StatusOK {
		t.Fatalf("list = %d (%v)", resp.Code, err)
	}
	want := 1
	if name == "staff" {
		want = len(statuses)
	}
	if len(env.Data) != want {
		t.Errorf("%s sees %d listings; want %d", name, len(env.Data), want)
	}
	for index, status := range statuses {
		r := getAs(app, caller, "/properties/"+listingID(index))
		wantCode := http.StatusNotFound
		if name == "staff" || status == "active" {
			wantCode = http.StatusOK
		}
		if r.Code != wantCode {
			t.Errorf("%s reads %s = %d; want %d", name, status, r.Code, wantCode)
		}
	}
}

func registerAndLoginApp(t *testing.T, baseURL, email string) *http.Client {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Jar: jar}
	creds := fmt.Sprintf(`{"email":%q,"password":"str0ng-passphrase"}`, email)
	for _, path := range []string{"/auth/register", "/auth/login"} {
		resp, err := client.Post(baseURL+path, "application/json", strings.NewReader(creds))
		if err != nil {
			t.Fatalf("%s %s: %v", path, email, err)
		}
		out, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusAccepted {
			t.Fatalf("%s %s = %d: %s", path, email, resp.StatusCode, out)
		}
	}
	return client
}

func appAPIJSON(t *testing.T, client *http.Client, baseURL, method, path, body string) (int, map[string]any, string) {
	t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, baseURL+path, rd)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	return resp.StatusCode, m, string(raw)
}

func firstSeedID(t *testing.T, db *sql.DB, table string) string {
	t.Helper()
	var id string
	if err := db.QueryRow("SELECT id FROM " + table + " LIMIT 1").Scan(&id); err != nil {
		t.Fatalf("seed id for %s: %v", table, err)
	}
	return id
}

func extractRowID(row map[string]any) string {
	if row == nil {
		return ""
	}
	if data, ok := row["data"].(map[string]any); ok {
		row = data
	}
	switch id := row["id"].(type) {
	case float64:
		return fmt.Sprintf("%.0f", id)
	case string:
		return id
	}
	return ""
}

func lmsPostRecord(t *testing.T, client *http.Client, baseURL, path, body string, appOut *clitest.SyncBuffer) map[string]any {
	t.Helper()
	code, m, raw := appAPIJSON(t, client, baseURL, http.MethodPost, path, body)
	if code == http.StatusForbidden || code == http.StatusUnauthorized {
		return nil
	}
	if code != http.StatusCreated && code != http.StatusOK {
		t.Fatalf("POST %s = %d: %s\n%s", path, code, raw, appOut.String())
	}
	return m
}

func TestLmsGatesStudentRecords(t *testing.T) {
	if testing.Short() {
		t.Skip("generates, builds, and boots an app")
	}
	clitest.VariantBuild(t, "internal/testapps/lms/gofastr.yml")
	bin, appDir := exampleTree(t, "../../internal/testapps/lms/gofastr.yml", "lms")
	baseURL, appOut, bootDBPath := bootGeneratedApp(t, "lms", bin, appDir)
	registrar := registerAndLoginApp(t, baseURL, "registrar@learnhub.test")
	bootDB, err := sql.Open("sqlite3", "file:"+bootDBPath+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = bootDB.Close() })
	studentID, courseID, lessonID := firstSeedID(t, bootDB, "students"), firstSeedID(t, bootDB, "courses"), firstSeedID(t, bootDB, "lessons")

	enrollment := lmsPostRecord(t, registrar, baseURL, "/api/enrollments", fmt.Sprintf(`{"student_id":%q,"course_id":%q,"status":"active"}`, studentID, courseID), appOut)
	progress := lmsPostRecord(t, registrar, baseURL, "/api/progress", fmt.Sprintf(`{"student_id":%q,"lesson_id":%q,"status":"in_progress","score":95,"notes":"instructor notes"}`, studentID, lessonID), appOut)
	certificate := lmsPostRecord(t, registrar, baseURL, "/api/certificates", fmt.Sprintf(`{"student_id":%q,"course_id":%q,"enrollment_id":%q,"final_score":95}`, studentID, courseID, extractRowID(enrollment)), appOut)

	stranger := registerAndLoginApp(t, baseURL, "stranger@learnhub.test")
	if code, _, raw := appAPIJSON(t, stranger, baseURL, http.MethodGet, "/api/enrollments", ""); code == http.StatusOK && (strings.Contains(raw, "studentId") || strings.Contains(raw, "student_id")) {
		t.Errorf("stranger GET /api/enrollments = 200 with rows: %s", clitest.Truncate(raw, 200))
	}
	if pid := extractRowID(progress); pid != "" {
		if code, _, raw := appAPIJSON(t, stranger, baseURL, http.MethodPatch, "/api/progress/"+pid, `{"score":0,"notes":"rewritten"}`); code == http.StatusOK {
			t.Errorf("stranger PATCH /api/progress/%s = 200: %s", pid, clitest.Truncate(raw, 200))
		}
	}
	if code, _, raw := appAPIJSON(t, stranger, baseURL, http.MethodGet, "/api/certificates", ""); code == http.StatusOK && (strings.Contains(raw, "code") || extractRowID(certificate) != "") {
		t.Errorf("stranger GET /api/certificates = 200 with rows: %s", clitest.Truncate(raw, 200))
	}
}

func checkLmsMCPCreateGated(t *testing.T, baseURL, moduleID string, appOut *clitest.SyncBuffer) {
	t.Helper()
	initPayload := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{},"clientInfo":{"name":"lessons-red","version":"0"}}}`
	if icode, ibody := postMCP(t, baseURL, initPayload); icode != http.StatusOK || !strings.Contains(ibody, `"result"`) {
		t.Fatalf("POST /mcp initialize = %d: %s\n%s", icode, ibody, appOut.String())
	}
	const mcpTitle = "red-mcp-lesson"
	callPayload := fmt.Sprintf(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"lessons_create","arguments":{"title":%q,"module_id":%q,"lesson_type":"text","status":"published"}}}`, mcpTitle, moduleID)
	ccode, cbody := postMCP(t, baseURL, callPayload)
	if ccode != http.StatusOK {
		t.Fatalf("POST /mcp tools/call = %d: %s", ccode, cbody)
	}
	var env struct {
		Error  *struct{ Message string } `json:"error"`
		Result struct {
			Content []struct {
				Text    string `json:"text"`
				IsError bool   `json:"isError"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(cbody), &env); err != nil {
		t.Fatalf("decode tools/call: %v", err)
	}
	failure := ""
	if env.Error != nil {
		failure = env.Error.Message
	}
	for _, c := range env.Result.Content {
		if c.IsError {
			failure += " " + c.Text
		}
	}
	refused := isAuthRefusal(failure)
	if !refused && strings.Contains(failure, `tool "lessons_create" not found`) {
		if _, lbody := postMCP(t, baseURL, `{"jsonrpc":"2.0","id":4,"method":"tools/list","params":{}}`); !strings.Contains(lbody, `"lessons_list"`) {
			t.Fatalf("tools/list missing lessons_list: %s", clitest.Truncate(lbody, 400))
		}
		refused = true
	}
	if !refused {
		t.Errorf("SECURITY: [lessons-create-ungated] MCP lessons_create not auth-refused (%q): %s", failure, clitest.Truncate(cbody, 200))
	}
	if gcode, _, grow := appAPIJSON(t, &http.Client{}, baseURL, http.MethodGet, "/api/lessons", ""); gcode == http.StatusOK && strings.Contains(grow, mcpTitle) {
		t.Errorf("SECURITY: [lessons-create-ungated] MCP lesson persisted")
	}
}

func isAuthRefusal(msg string) bool {
	for _, tok := range []string{"status 401", "status 403", "authentication required", "missing permission", "access denied"} {
		if strings.Contains(msg, tok) {
			return true
		}
	}
	return false
}

func TestLmsLessonsRedCreateGated(t *testing.T) {
	if testing.Short() {
		t.Skip("generates, builds, and boots an app")
	}
	clitest.VariantBuild(t, "internal/testapps/lms/gofastr.yml")
	bin, appDir := exampleTree(t, "../../internal/testapps/lms/gofastr.yml", "lms")
	baseURL, appOut, bootDBPath := bootGeneratedApp(t, "lms", bin, appDir)
	bootDB, err := sql.Open("sqlite3", "file:"+bootDBPath+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = bootDB.Close() })
	moduleID, lessonID := firstSeedID(t, bootDB, "modules"), firstSeedID(t, bootDB, "lessons")
	lessonBody := func(title string) string {
		return fmt.Sprintf(`{"title":%q,"module_id":%q,"lesson_type":"text","status":"published"}`, title, moduleID)
	}
	anon := &http.Client{}
	const anonTitle = "red-anon-lesson"
	if code, _, raw := appAPIJSON(t, anon, baseURL, http.MethodPost, "/api/lessons", lessonBody(anonTitle)); code < http.StatusUnauthorized {
		t.Errorf("SECURITY: [lessons-create-ungated] anon POST /api/lessons = %d: %s", code, clitest.Truncate(raw, 200))
	}
	if gcode, _, grow := appAPIJSON(t, anon, baseURL, http.MethodGet, "/api/lessons", ""); gcode == http.StatusOK && strings.Contains(grow, anonTitle) {
		t.Errorf("SECURITY: [lessons-create-ungated] anon lesson persisted")
	}
	stranger := registerAndLoginApp(t, baseURL, "stranger@learnhub.test")
	if code, _, raw := appAPIJSON(t, stranger, baseURL, http.MethodPost, "/api/lessons", lessonBody("red-stranger-lesson")); code < http.StatusUnauthorized {
		t.Errorf("SECURITY: [lessons-create-ungated] stranger POST /api/lessons = %d: %s", code, clitest.Truncate(raw, 200))
	}
	checkLmsMCPCreateGated(t, baseURL, moduleID, appOut)
	if code, _, _ := appAPIJSON(t, anon, baseURL, http.MethodPost, "/api/courses", `{"title":"red-contrast","topic":"x","level":"beginner","price":0,"status":"published"}`); code != http.StatusUnauthorized && code != http.StatusForbidden {
		t.Fatalf("contrast: anon POST /api/courses = %d", code)
	}
	for _, leg := range []struct{ method, path, body string }{
		{http.MethodPatch, "/api/lessons/" + lessonID, `{"title":"red-patch"}`},
		{http.MethodDelete, "/api/lessons/" + lessonID, ""},
	} {
		if code, _, _ := appAPIJSON(t, anon, baseURL, leg.method, leg.path, leg.body); code != http.StatusUnauthorized && code != http.StatusForbidden {
			t.Fatalf("contrast: anon %s %s = %d", leg.method, leg.path, code)
		}
	}
	if code, _, _ := appAPIJSON(t, anon, baseURL, http.MethodGet, "/api/modules", ""); code != http.StatusOK {
		t.Fatalf("contrast: anon GET /api/modules = %d", code)
	}
}

func apiRows(t *testing.T, c *http.Client, baseURL, table string) []map[string]any {
	t.Helper()
	resp, err := c.Get(baseURL + "/api/" + table)
	if err != nil {
		t.Fatalf("GET /api/%s: %v", table, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/%s = %d, want 200", table, resp.StatusCode)
	}
	var env struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&env); err != nil {
		t.Fatalf("decode /api/%s: %v", table, err)
	}
	return env.Data
}

func hasRowMatch(rows []map[string]any, key string, val any) bool {
	for _, r := range rows {
		if r[key] == val {
			return true
		}
	}
	return false
}

func TestExampleReadScopeBoots(t *testing.T) {
	if testing.Short() {
		t.Skip("generates, builds, and boots an app")
	}
	clitest.VariantBuild(t, "internal/testapps/portfolio/gofastr.yml")
	bin, appDir := exampleTree(t, "../../internal/testapps/portfolio/gofastr.yml", "portfolio")
	baseURL, _, _ := bootGeneratedApp(t, "portfolio", bin, appDir)
	getPage := func(path string) string {
		code, _, body := appAPIJSON(t, http.DefaultClient, baseURL, http.MethodGet, path, "")
		if code != http.StatusOK {
			t.Fatalf("GET %s = %d", path, code)
		}
		return body
	}
	home := getPage("/")
	if strings.Contains(home, "Analytics Dashboard") || !strings.Contains(home, "Task Manager CLI") {
		t.Error("home featured list pin broken")
	}
	if !strings.Contains(getPage("/projects"), "Analytics Dashboard") {
		t.Error("/projects lost unfeatured project")
	}
	anonPosts := apiRows(t, http.DefaultClient, baseURL, "posts")
	if len(anonPosts) == 0 || hasRowMatch(anonPosts, "status", "draft") {
		t.Errorf("anon /api/posts invalid: %d rows", len(anonPosts))
	}
	anonTest := apiRows(t, http.DefaultClient, baseURL, "testimonials")
	if len(anonTest) == 0 || hasRowMatch(anonTest, "approved", false) {
		t.Errorf("anon /api/testimonials invalid: %d rows", len(anonTest))
	}
	client := registerAndLoginApp(t, baseURL, "readscope@example.com")
	if !hasRowMatch(apiRows(t, client, baseURL, "posts"), "status", "draft") {
		t.Error("signed-in /api/posts missing draft post")
	}
	if !hasRowMatch(apiRows(t, client, baseURL, "testimonials"), "approved", false) {
		t.Error("signed-in /api/testimonials missing unapproved testimonial")
	}
}
