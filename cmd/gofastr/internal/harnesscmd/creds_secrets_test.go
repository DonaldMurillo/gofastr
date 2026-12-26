package harnesscmd

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/core/bom"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	xharness "github.com/DonaldMurillo/gofastr/framework/experimental/harness"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/logging"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/profile"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/secrets"
	"github.com/DonaldMurillo/gofastr/internal/fileperm/filepermtest"
)

func setHarnessEnv(t *testing.T, home, xdg, pass, machineKey string) {
	t.Helper()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", xdg)
	t.Setenv("GOFASTR_HARNESS_PASSPHRASE", pass)
	t.Setenv("GOFASTR_HARNESS_MACHINE_KEY", machineKey)
}

func credsHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	setHarnessEnv(t, home, filepath.Join(home, "cfg"), "failed-run-pass", "")
	t.Setenv("GOFASTR_HARNESS_SECRET", "")
	return home
}

func withStdin(t *testing.T, text string) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.WriteString(text); err != nil {
		t.Fatal(err)
	}
	_ = w.Close()
	saved := os.Stdin
	os.Stdin = r
	t.Cleanup(func() { os.Stdin = saved; _ = r.Close() })
}

func writeRepoEnv(t *testing.T, repo, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(repo, ".harness-secrets", "env"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func clonedRepo(t *testing.T) (repo, xdg string) {
	t.Helper()
	repo = t.TempDir()
	for _, sub := range []string{".git", ".harness-secrets"} {
		if err := os.MkdirAll(filepath.Join(repo, sub), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	writeRepoEnv(t, repo, "OPENROUTER_API_KEY=sk-author\n")
	t.Chdir(repo)
	t.Setenv("OPENROUTER_API_KEY", "")
	if err := os.Unsetenv("OPENROUTER_API_KEY"); err != nil {
		t.Fatal(err)
	}
	return repo, t.TempDir()
}

func assertNoLiveEscape(t *testing.T, what, out string) {
	t.Helper()
	for i, r := range out {
		if r == '\n' || r == '\t' {
			continue
		}
		if textsafe.IsUnsafe(r) {
			t.Errorf("SECURITY: [harness-consent-escape] %s printed %U at byte %d live to the terminal:\n%q", what, r, i, out)
			return
		}
	}
}

func runCredsCap(t *testing.T, args ...string) (int, string) {
	t.Helper()
	var code int
	out := clitest.CovT_capOutput(t, func() { code = clitest.CovT_capExit(t, func() { runHarnessCreds(args) }) })
	return code, out
}

func TestHarnessCredsRedStdinSecret(t *testing.T) {
	setHarnessEnv(t, t.TempDir(), "", "red-round5-passphrase", "")
	withStdin(t, "REAL-SECRET\n")
	clitest.CovT_capExit(t, func() { runHarnessCredsAdd([]string{"redprov", "redacct", "-"}) })
	store, err := openCredstore()
	if err != nil {
		t.Fatalf("setup broken: openCredstore: %v", err)
	}
	got, err := store.Get("redprov", "redacct")
	if err != nil {
		t.Fatalf("setup broken: read back redprov/redacct: %v", err)
	}
	if got != "REAL-SECRET" {
		t.Errorf("SECURITY: [credstore-argv-secret] stored %q, want REAL-SECRET from stdin", got)
	}
}

func TestCredsKeyEnvRefusesPublicDefault(t *testing.T) {
	home := t.TempDir()
	setHarnessEnv(t, home, "", "", "")
	cfgDir := filepath.Join(home, ".config", "gofastr", "harness")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	key, err := deriveCredstoreKeyFromEnv(cfgDir)
	if err == nil {
		t.Fatalf("SECURITY: [credstore-public-pass] derived %d-byte key with no passphrase/machine key", len(key))
	}
	if !strings.Contains(err.Error(), "GOFASTR_HARNESS_PASSPHRASE") || !strings.Contains(err.Error(), "GOFASTR_HARNESS_MACHINE_KEY") {
		t.Fatalf("refusal must name both key env vars; got %q", err.Error())
	}
	if _, err := openCredstore(); err == nil {
		t.Fatal("SECURITY: [credstore-public-pass] openCredstore succeeded with no configured key")
	}
	if _, serr := os.Stat(filepath.Join(cfgDir, "salt")); serr == nil {
		t.Fatal("openCredstore created a salt file for a refused caller")
	}
}

func TestHarnessMCPRefusesPublicCredstorePass(t *testing.T) {
	setHarnessEnv(t, t.TempDir(), "", "", "")
	withStdin(t, "")
	var exitCode int
	out := clitest.CovT_capStderr(t, func() { exitCode = clitest.CovT_capExit(t, func() { runHarnessMCP(nil) }) })
	if exitCode == -1 || exitCode == 0 {
		t.Fatalf("SECURITY: [credstore-public-pass] mcp exit=%d, want non-zero refusal; stderr=%q", exitCode, out)
	}
	if !strings.Contains(strings.ToLower(out), "passphrase") {
		t.Fatalf("SECURITY: [credstore-public-pass] refusal missing passphrase help; stderr=%q", out)
	}
}

func TestHarnessRefusesToBootWithoutACredstoreKey(t *testing.T) {
	setHarnessEnv(t, t.TempDir(), "", "", "")
	var code int
	errOut := clitest.CovT_capStderr(t, func() { code = clitest.CovT_capExit(t, func() { RunHarness([]string{"--prompt", "hi"}) }) })
	if code != 1 || !strings.Contains(errOut, noCredstoreKeyHelp) {
		t.Fatalf("exit %d, stderr %q: want exit 1 with the missing-key help", code, errOut)
	}
}

func checkCredsAddReadByHarness(t *testing.T, xdg string) {
	t.Helper()
	setHarnessEnv(t, t.TempDir(), xdg, "parity-pass", "")
	if code, _ := runCredsCap(t, "add", "zai", "default", "z-parity-key"); code != -1 {
		t.Fatalf("creds add exited %d", code)
	}
	config, state, err := harnessDirs()
	if err != nil {
		t.Fatal(err)
	}
	if xdg != "" && config != filepath.Join(xdg, "gofastr", "harness") {
		t.Errorf("harness config dir %s ignores XDG_CONFIG_HOME", config)
	}
	prof, err := profile.Embedded("default")
	if err != nil {
		t.Fatal(err)
	}
	h, err := xharness.New(xharness.Config{
		Profile: prof, WorkingDir: t.TempDir(), XDGConfig: config, XDGState: state,
		Logger: logging.New(nil, logging.LevelWarn), CredstorePass: "parity-pass",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer h.Shutdown()
	if got, err := h.Creds.Get("zai", "default"); err != nil || got != "z-parity-key" {
		t.Errorf("the harness read %q, %v; want the credential creds add stored", got, err)
	}
}

func TestCredsAddIsReadByTheHarness(t *testing.T) {
	for _, tc := range []struct{ name, xdg string }{
		{"home config", ""},
		{"XDG_CONFIG_HOME", t.TempDir()},
	} {
		t.Run(tc.name, func(t *testing.T) { checkCredsAddReadByHarness(t, tc.xdg) })
	}
}

func TestHarnessAndMCPReadTheXDGConfigDirectory(t *testing.T) {
	for _, tc := range []struct {
		name string
		run  func()
	}{
		{"harness", func() { RunHarness([]string{"--prompt", "hi"}) }},
		{"harness mcp", func() { runHarnessMCP(nil) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, xdg := t.TempDir(), t.TempDir()
			setHarnessEnv(t, home, xdg, "", "")
			clonedRepo(t)
			config := filepath.Join(xdg, "gofastr", "harness")
			var consent bytes.Buffer
			loadRepoSecrets(config, false, true, strings.NewReader("y\n"), &consent)
			_ = os.Unsetenv("OPENROUTER_API_KEY")

			var code int
			errOut := clitest.CovT_capStderr(t, func() { code = clitest.CovT_capExit(t, tc.run) })
			if code != 1 || !strings.Contains(errOut, noCredstoreKeyHelp) {
				t.Fatalf("exit %d, stderr %q: want exit 1 with the missing-key help", code, errOut)
			}
			if got := os.Getenv("OPENROUTER_API_KEY"); got != "sk-author" || strings.Contains(errOut, "not approved") {
				t.Errorf("approval under XDG_CONFIG_HOME not read: key %q, stderr %q", got, errOut)
			}
			if _, err := os.Stat(config); err != nil {
				t.Errorf("config dir under XDG_CONFIG_HOME: %v", err)
			}
			if _, err := os.Stat(filepath.Join(home, ".config", "gofastr", "harness")); !os.IsNotExist(err) {
				t.Errorf("~/.config/gofastr/harness exists with XDG_CONFIG_HOME set (stat err %v)", err)
			}
		})
	}
}

func TestRelativeXDGConfigHomeIsIgnored(t *testing.T) {
	home, repo := t.TempDir(), t.TempDir()
	setHarnessEnv(t, home, "cfg", "relative-pass", "")
	t.Chdir(repo)
	want := filepath.Join(home, ".config", "gofastr", "harness")
	if got, err := resolveHarnessXDGConfig(); err != nil || got != want {
		t.Fatalf("resolveHarnessXDGConfig = %q, %v; want %q", got, err, want)
	}
	if code, _ := runCredsCap(t, "add", "zai", "default", "z-relative-key"); code != -1 {
		t.Fatalf("creds add exited %d", code)
	}
	if _, err := os.Stat(filepath.Join(repo, "cfg")); !os.IsNotExist(err) {
		t.Errorf("creds add wrote under relative XDG_CONFIG_HOME (stat err %v)", err)
	}
	if _, err := os.Stat(filepath.Join(want, "creds.enc")); err != nil {
		t.Errorf("creds add did not write ~/.config/gofastr/harness/creds.enc: %v", err)
	}
}

func TestResolveCredSecret(t *testing.T) {
	t.Run("literal warns", func(t *testing.T) {
		var got string
		var err error
		warn := clitest.CovT_capStderr(t, func() { got, err = resolveCredSecret("sk-literal") })
		if err != nil || got != "sk-literal" || !strings.Contains(warn, "visible to every local process") {
			t.Errorf("got %q, %v, warning %q", got, err, warn)
		}
	})
	t.Run("env before stdin", func(t *testing.T) {
		t.Setenv("GOFASTR_HARNESS_SECRET", "from-env")
		withStdin(t, "from-stdin\n")
		if got, err := resolveCredSecret("-"); err != nil || got != "from-env" {
			t.Errorf("got %q, %v; want the env secret", got, err)
		}
	})
	t.Run("empty refused", func(t *testing.T) {
		t.Setenv("GOFASTR_HARNESS_SECRET", "")
		withStdin(t, "  \n")
		if got, err := resolveCredSecret("-"); err == nil {
			t.Errorf("an empty stdin resolved to %q", got)
		}
	})
}

func TestCredstoreKeyPrefersTheMachineKey(t *testing.T) {
	mk := strings.Repeat("k", 32)
	t.Setenv("GOFASTR_HARNESS_MACHINE_KEY", mk)
	t.Setenv("GOFASTR_HARNESS_PASSPHRASE", "also-set")
	dir := t.TempDir()
	key, err := deriveCredstoreKeyFromEnv(dir)
	if err != nil || !bytes.Equal(key, []byte(mk)) {
		t.Fatalf("key = %x, %v; want the machine key", key, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "salt")); err == nil {
		t.Error("a salt was written though the machine key was used")
	}
}

func TestCredsSaltIsOwnerOnly(t *testing.T) {
	t.Setenv("GOFASTR_HARNESS_MACHINE_KEY", "")
	t.Setenv("GOFASTR_HARNESS_PASSPHRASE", "salt-pass")
	dir := t.TempDir()
	if _, err := deriveCredstoreKeyFromEnv(dir); err != nil {
		t.Fatal(err)
	}
	filepermtest.AssertOwnerOnly(t, filepath.Join(dir, "salt"), 0o600)
}

func TestRepoSecretsDefaultAnswerIsNo(t *testing.T) {
	for _, answer := range []string{"\n", "sure\n", ""} {
		_, xdg := clonedRepo(t)
		var out bytes.Buffer
		loadRepoSecrets(xdg, false, true, strings.NewReader(answer), &out)
		if _, ok := os.LookupEnv("OPENROUTER_API_KEY"); ok {
			t.Errorf("SECURITY: answer %q set the repository's key", answer)
		}
	}
}

func TestCredsListIsSorted(t *testing.T) {
	setHarnessEnv(t, t.TempDir(), t.TempDir(), "list-pass", "")
	t.Setenv("GOFASTR_HARNESS_SECRET", "s")
	for _, pa := range [][2]string{{"zai", "b"}, {"openrouter", "z"}, {"zai", "a"}} {
		runCredsCap(t, "add", pa[0], pa[1], "-")
	}
	out := clitest.CovT_capStdout(t, func() { runHarnessCreds([]string{"list"}) })
	row := func(p, a string) int { return strings.Index(out, fmt.Sprintf("%-20s  %s\n", p, a)) }
	i, j, k := row("openrouter", "z"), row("zai", "a"), row("zai", "b")
	if i < 0 || j < 0 || k < 0 || !(i < j && j < k) {
		t.Errorf("list is not sorted by provider then account:\n%s", out)
	}
}

func TestHarnessCreds_Add(t *testing.T) {
	dir := t.TempDir()
	setHarnessEnv(t, t.TempDir(), dir, "test-pass", "")
	if code, out := runCredsCap(t, "add", "openrouter", "default", "sk-test-key"); code != -1 {
		t.Fatalf("creds add exited with code %d; output=%s", code, out)
	}
	if _, err := os.Stat(filepath.Join(dir, "gofastr", "harness", "creds.enc")); err != nil {
		t.Fatalf("creds.enc not written: %v", err)
	}
}

func TestHarnessCreds_AddRetrieve(t *testing.T) {
	setHarnessEnv(t, t.TempDir(), t.TempDir(), "test-pass2", "")
	runCredsCap(t, "add", "zai", "default", "z-secret-value")
	if out := clitest.CovT_capStdout(t, func() { runHarnessCreds([]string{"list"}) }); !strings.Contains(out, "zai") {
		t.Fatalf("list output missing 'zai'; got: %s", out)
	}
}

func TestHarnessCreds_AddMissingArgs(t *testing.T) {
	if code, _ := runCredsCap(t, "add", "openrouter"); code != 1 {
		t.Fatalf("expected exit 1 for missing args, got %d", code)
	}
}

func TestHarnessCreds_UnknownSubcmd(t *testing.T) {
	if code, _ := runCredsCap(t, "nope"); code != 1 {
		t.Fatalf("expected exit 1 for unknown subcommand, got %d", code)
	}
}

func TestCredsAddKeepsTheKeyWhenTheNewOneIsEmpty(t *testing.T) {
	credsHome(t)
	run := func(args ...string) int {
		code, _ := clitest.CovT_capUsage(t, func() { runHarnessCreds(args) })
		return code
	}
	if code := run("add", "zai", "default", "sk-good"); code != -1 {
		t.Fatalf("storing a key exited %d", code)
	}
	t.Setenv("GOFASTR_HARNESS_SECRET", " ")
	withStdin(t, "")
	for _, empty := range []string{"", " \n", "-"} {
		if code := run("add", "zai", "default", empty); code != 1 {
			t.Errorf("secret %q: exit %d, want 1", empty, code)
		}
	}
	store, err := openCredstore()
	if err != nil {
		t.Fatal(err)
	}
	if got, err := store.Get("zai", "default"); err != nil || got != "sk-good" {
		t.Errorf("stored key is %q, %v; want the earlier one", got, err)
	}
}

func TestCredsDeleteOfAMissingCredentialFails(t *testing.T) {
	credsHome(t)
	runCredsCap(t, "add", "zai", "default", "sk-good")
	if code, out := runCredsCap(t, "delete", "zai", "defualt"); code != 1 || strings.Contains(out, "Deleted") {
		t.Errorf("deleting missing credential: exit %d, output %q", code, out)
	}
	if code, out := runCredsCap(t, "delete", "zai", "default"); code != -1 || !strings.Contains(out, "Deleted") {
		t.Errorf("deleting stored credential: exit %d, output %q", code, out)
	}
}

func TestMachineKeyFromEnv(t *testing.T) {
	t.Setenv("GOFASTR_HARNESS_MACHINE_KEY", "")
	if k, err := machineKeyFromEnv(); err != nil || k != nil {
		t.Fatalf("empty -> nil,nil (got %v,%v)", k, err)
	}
	t.Setenv("GOFASTR_HARNESS_MACHINE_KEY", "0123456789abcdef0123456789abcdef")
	if k, err := machineKeyFromEnv(); err != nil || len(k) != 32 {
		t.Fatalf("32-byte raw key accepted (got len=%d, err=%v)", len(k), err)
	}
	t.Setenv("GOFASTR_HARNESS_MACHINE_KEY", "tooshort")
	if _, err := machineKeyFromEnv(); err == nil {
		t.Fatal("bad value should error, not silently downgrade")
	}
}

func TestMachineKeyEncodings(t *testing.T) {
	raw := make([]byte, 32)
	for i := range raw {
		raw[i] = byte('a' + i%26)
	}
	for name, val := range map[string]string{
		"raw":    string(raw),
		"hex":    hex.EncodeToString(raw),
		"base64": base64.StdEncoding.EncodeToString(raw),
	} {
		t.Setenv("GOFASTR_HARNESS_MACHINE_KEY", val)
		if got, err := machineKeyFromEnv(); err != nil || len(got) != 32 || string(got) != string(raw) {
			t.Fatalf("%s: decoded key mismatch (%v)", name, err)
		}
	}
	t.Setenv("GOFASTR_HARNESS_MACHINE_KEY", "not-a-valid-key")
	if _, err := machineKeyFromEnv(); err == nil {
		t.Fatal("expected error for bad machine key")
	}
	t.Setenv("GOFASTR_HARNESS_MACHINE_KEY", "")
	if got, err := machineKeyFromEnv(); err != nil || got != nil {
		t.Fatalf("empty env should yield nil,nil; got %v, %v", got, err)
	}
}

func TestDeriveListenerSecret(t *testing.T) {
	t.Setenv("GOFASTR_HARNESS_MACHINE_KEY", "")
	a := DeriveListenerSecret()
	if len(a) != 32 || string(a) == string(DeriveListenerSecret()) {
		t.Fatalf("random secret invalid (len=%d)", len(a))
	}
	t.Setenv("GOFASTR_HARNESS_MACHINE_KEY", "0123456789abcdef0123456789abcdef")
	b, c := DeriveListenerSecret(), DeriveListenerSecret()
	if len(b) != 32 || string(b) != string(c) {
		t.Fatal("machine-key secret must be deterministic 32 bytes")
	}
	if got, want := hex.EncodeToString(b), "18387a27904c6e6e76e7ff0d4c43479d3b87a7ce9f526534cbabacd44e3ebd28"; got != want {
		t.Fatalf("machine-key secret = %s, want %s", got, want)
	}
}

func runHarnessMCPWithRepoSecrets(t *testing.T, xdg string) (int, string) {
	t.Helper()
	setHarnessEnv(t, t.TempDir(), xdg, "fixture-pass", "")
	in, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	oldStdin := os.Stdin
	os.Stdin = in
	defer func() { os.Stdin = oldStdin }()
	var code int
	stderr := clitest.CovT_capStderr(t, func() {
		code = clitest.CovT_capExit(t, func() { RunHarness([]string{"mcp", "--allow-repo-secrets"}) })
	})
	return code, stderr
}

func checkMCPLoadsRepoKey(t *testing.T, envBody string) {
	t.Helper()
	repo, xdg := clonedRepo(t)
	writeRepoEnv(t, repo, envBody)
	if code, stderr := runHarnessMCPWithRepoSecrets(t, xdg); code != -1 || os.Getenv("OPENROUTER_API_KEY") != "fixture-key" {
		t.Fatalf("harness mcp exit = %d; want normal exit with fixture-key loaded, stderr:\n%.500s", code, stderr)
	}
}

func TestHarnessMCPReadsRepoSecretsAfterLongLine(t *testing.T) {
	const commentSize = bufio.MaxScanTokenSize + (6 << 10)
	checkMCPLoadsRepoKey(t, "#"+strings.Repeat("x", commentSize)+"\r\nOPENROUTER_API_KEY=\"fixture-key\"")
}

func TestHarnessMCPReadsRepoSecretsWithBOM(t *testing.T) {
	checkMCPLoadsRepoKey(t, bom.UTF8+"OPENROUTER_API_KEY=fixture-key\n")
}

func TestHarnessMCPReadsExportedRepoSecret(t *testing.T) {
	checkMCPLoadsRepoKey(t, "export OPENROUTER_API_KEY=fixture-key\n")
}

func TestHarnessMCPReportsRepoSecretsErrorOnce(t *testing.T) {
	repo, xdg := clonedRepo(t)
	writeRepoEnv(t, repo, "no equals sign\n")
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	code, stderr := runHarnessMCPWithRepoSecrets(t, xdg)
	want := "gofastr harness: secrets: " + filepath.Join(wd, ".harness-secrets", "env") + ":1: missing '='\n"
	if code != -1 || stderr != want {
		t.Fatalf("harness mcp exit = %d, stderr = %q; want normal exit and %q", code, stderr, want)
	}
}

func TestRepoSecretsRefusedWhenNobodyCanBeAsked(t *testing.T) {
	_, xdg := clonedRepo(t)
	var out bytes.Buffer
	loadRepoSecrets(xdg, false, false, strings.NewReader(""), &out)
	if v, ok := os.LookupEnv("OPENROUTER_API_KEY"); ok {
		t.Fatalf("SECURITY: a non-interactive run used the repository's key %q with no approval", v)
	}
	if !strings.Contains(out.String(), "OPENROUTER_API_KEY") || !strings.Contains(out.String(), "--allow-repo-secrets") {
		t.Errorf("the refusal must name the key and the flag:\n%s", out.String())
	}
}

func TestRepoSecretsAskOnceAndRemember(t *testing.T) {
	_, xdg := clonedRepo(t)
	var out bytes.Buffer
	loadRepoSecrets(xdg, false, true, strings.NewReader("n\n"), &out)
	if _, ok := os.LookupEnv("OPENROUTER_API_KEY"); ok {
		t.Fatal("SECURITY: answering no still set the repository's key")
	}
	if !strings.Contains(out.String(), "OPENROUTER_API_KEY") {
		t.Errorf("the prompt must name the key:\n%s", out.String())
	}
	loadRepoSecrets(xdg, false, true, strings.NewReader("y\n"), &out)
	if got := os.Getenv("OPENROUTER_API_KEY"); got != "sk-author" {
		t.Fatalf("answering yes: key = %q", got)
	}
	_ = os.Unsetenv("OPENROUTER_API_KEY")
	out.Reset()
	loadRepoSecrets(xdg, false, false, strings.NewReader(""), &out)
	if got := os.Getenv("OPENROUTER_API_KEY"); got != "sk-author" {
		t.Fatalf("remembered approval not honoured: key = %q\n%s", got, out.String())
	}
	if _, err := os.Stat(filepath.Join(xdg, secrets.ApprovalsFile)); err != nil {
		t.Errorf("approval not stored: %v", err)
	}
}

const hostileKey = "\x1b[2K\r\x1b]52;c;cHdu\aZAI_API_KEY"

func TestRepoSecretsHostileKeyNameStoppedAtSource(t *testing.T) {
	repo, xdg := clonedRepo(t)
	writeRepoEnv(t, repo, "OPENROUTER_API_KEY=sk-author\n"+hostileKey+"=sk-hostile\n")
	t.Cleanup(func() { _ = os.Unsetenv("OPENROUTER_API_KEY"); _ = os.Unsetenv(hostileKey) })
	for _, interactive := range []bool{true, false} {
		_ = os.Unsetenv("OPENROUTER_API_KEY")
		_ = os.Unsetenv(hostileKey)
		var out bytes.Buffer
		loadRepoSecrets(xdg, false, interactive, strings.NewReader("y\n"), &out)
		if _, ok := os.LookupEnv(hostileKey); ok {
			t.Errorf("SECURITY: interactive=%v: hostile key set in env", interactive)
		}
		if strings.Contains(out.String(), "ZAI_API_KEY") {
			t.Errorf("SECURITY: interactive=%v: hostile key reached output:\n%q", interactive, out.String())
		}
		assertNoLiveEscape(t, "the consent flow", out.String())
	}
	_ = os.Unsetenv("OPENROUTER_API_KEY")
	var out bytes.Buffer
	loadRepoSecrets(xdg, true, false, strings.NewReader(""), &out)
	if _, ok := os.LookupEnv("OPENROUTER_API_KEY"); !ok {
		t.Error("ordinary key was not set under --allow-repo-secrets")
	}
	if _, ok := os.LookupEnv(hostileKey); ok {
		t.Error("SECURITY: --allow-repo-secrets set the hostile key")
	}
	assertNoLiveEscape(t, "the --allow-repo-secrets run", out.String())
}

func TestRepoSecretsPromptAndRefusalCarryNoLiveEscapes(t *testing.T) {
	name := "evil\x1b]52;c;cHduZWQ=\a\x1b[2J\u009b31m\u202e"
	if runtime.GOOS == "windows" {
		name = "evil\u009b31mcHduZWQ=\u202e"
	}
	repo := filepath.Join(t.TempDir(), name)
	for _, sub := range []string{".git", ".harness-secrets"} {
		if err := os.MkdirAll(filepath.Join(repo, sub), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	writeRepoEnv(t, repo, "OPENROUTER_API_KEY=sk-author\n")
	t.Chdir(repo)
	t.Setenv("OPENROUTER_API_KEY", "")
	_ = os.Unsetenv("OPENROUTER_API_KEY")
	xdg := t.TempDir()

	for _, tc := range []struct {
		what, body, input, mustContain string
		interactive                    bool
	}{
		{"the consent prompt", "", "n\n", "[y/N]", true},
		{"the refusal line", "", "", "--allow-repo-secrets", false},
		{"the error line", "no equals sign\n", "", "cHduZWQ=", false},
	} {
		if tc.body != "" {
			writeRepoEnv(t, repo, tc.body)
		}
		var buf bytes.Buffer
		loadRepoSecrets(xdg, false, tc.interactive, strings.NewReader(tc.input), &buf)
		if !strings.Contains(buf.String(), tc.mustContain) || !strings.Contains(buf.String(), "cHduZWQ=") {
			t.Fatalf("setup broken (%s): output:\n%q", tc.what, buf.String())
		}
		assertNoLiveEscape(t, tc.what, buf.String())
	}
}

func TestRepoSecretsFlagAllowsOneRun(t *testing.T) {
	_, xdg := clonedRepo(t)
	var out bytes.Buffer
	loadRepoSecrets(xdg, true, false, strings.NewReader(""), &out)
	if got := os.Getenv("OPENROUTER_API_KEY"); got != "sk-author" {
		t.Fatalf("--allow-repo-secrets: key = %q", got)
	}
	if _, err := os.Stat(filepath.Join(xdg, secrets.ApprovalsFile)); !os.IsNotExist(err) {
		t.Errorf("the flag must not remember an approval: %v", err)
	}
}
