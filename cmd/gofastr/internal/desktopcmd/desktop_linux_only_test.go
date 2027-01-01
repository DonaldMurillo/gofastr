//go:build linux

package desktopcmd

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/desktop"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/internal/filelock"
	"github.com/DonaldMurillo/gofastr/internal/linuxbundle"
	"github.com/DonaldMurillo/gofastr/internal/linuxbundle/linuxbundletest"
	"github.com/DonaldMurillo/gofastr/internal/procalive"
)

var linuxInstallFixtureBinary = sync.OnceValues(buildLinuxInstallFixtureBinary)

func buildLinuxInstallFixtureBinary() ([]byte, error) {
	dir, err := os.MkdirTemp("", "gofastr-install-fixture-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	main := filepath.Join(dir, "main.go")
	if err := os.WriteFile(main, []byte("package main\nimport (\"os\"; \"strings\")\nfunc main() { _, err := os.Stdout.WriteString(strings.Join(os.Args[1:], \"\\x00\") + \"\\x00\"); if err != nil { os.Exit(1) } }\n"), 0o600); err != nil {
		return nil, err
	}
	executable := filepath.Join(dir, "argv-fixture")
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, filepath.Join(runtime.GOROOT(), "bin", "go"), "build", "-trimpath", "-ldflags=-s -w", "-o", executable, main)
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS="+runtime.GOOS, "GOARCH="+runtime.GOARCH, "GOWORK=off", "GO111MODULE=off")
	if output, err := cmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("build standalone installer fixture: %w\n%s", err, output)
	}
	return os.ReadFile(executable)
}

func linuxInstallFixture(t *testing.T, scheme string) (string, linuxBundleManifest) {
	t.Helper()
	executable := filepath.Join(t.TempDir(), "argv-fixture")
	writeFileMode(t, executable, must(linuxInstallFixtureBinary())(t), 0o700)
	flags := desktopBuildFlags{id: "dev.example.install", version: "1.2.3", scheme: scheme}
	entries := must(linuxBundleEntries(flags, `Notes 100% "$HOME"`, runtime.GOARCH, executable, testLinuxPNG(t)))(t)
	dir := t.TempDir()
	for _, entry := range entries {
		data := entry.Data
		if entry.Source != "" {
			data = must(os.ReadFile(entry.Source))(t)
		}
		writeFileMode(t, filepath.Join(dir, filepath.FromSlash(entry.Name)), data, os.FileMode(entry.Mode))
	}
	var manifest linuxBundleManifest
	noErr(t, json.Unmarshal(must(os.ReadFile(filepath.Join(dir, "manifest.json")))(t), &manifest))
	return dir, manifest
}

func linuxInstallTestHome(t *testing.T) linuxInstallPaths {
	t.Helper()
	dir := t.TempDir()
	for k, v := range map[string]string{
		"HOME": filepath.Join(dir, `home space '$ & % quote"`), "XDG_DATA_HOME": filepath.Join(dir, `other data % '$ "`),
		"XDG_CONFIG_HOME": filepath.Join(dir, "config"), "XDG_DATA_DIRS": filepath.Join(dir, "system-data"),
		"XDG_CONFIG_DIRS": filepath.Join(dir, "system-config"), "XDG_CACHE_HOME": filepath.Join(dir, "cache"),
	} {
		t.Setenv(k, v)
	}
	return must(linuxUserInstallPaths())(t)
}

func writeLinuxTestManifest(t *testing.T, dir string, m linuxBundleManifest) {
	t.Helper()
	writeFileMode(t, filepath.Join(dir, "manifest.json"), must(json.Marshal(m))(t), 0o600)
}

func TestLinuxInstallFixtureIgnoresHostApplets(t *testing.T) {
	bin := t.TempDir()
	target := filepath.Join(bin, "multicall-placeholder")
	writeFileMode(t, target, []byte("not an app ELF\n"), 0o700)
	for _, applet := range []string{"printf", "echo"} {
		noErr(t, os.Symlink(target, filepath.Join(bin, applet)))
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	standalone := filepath.Join(bin, "standalone")
	writeFileMode(t, standalone, must(buildLinuxInstallFixtureBinary())(t), 0o700)
	dir, manifest := linuxInstallFixture(t, "")
	args := []string{"", "argv with space", "'\"$HOME; %u"}
	want := []byte(strings.Join(args, "\x00") + "\x00")
	for _, exe := range []string{standalone, filepath.Join(dir, "bin", manifest.ID)} {
		if output, err := exec.Command(exe, args...).Output(); err != nil || !bytes.Equal(output, want) {
			t.Fatalf("standalone fixture depended on host applets: %v; %q", err, output)
		}
	}
}

func TestLinuxInstallRoundTrip(t *testing.T) {
	paths := linuxInstallTestHome(t)
	source, manifest := linuxInstallFixture(t, "gofastr-install-test")
	config := os.Getenv("XDG_CONFIG_HOME")
	defaults := []byte("[Default Applications]\nx-scheme-handler/gofastr-install-test=other.desktop;\n")
	defaultsPath := filepath.Join(config, "mimeapps.list")
	writeFileMode(t, defaultsPath, defaults, 0o600)
	noErr(t, installLinuxBundle(source))
	checkInstalledLinuxLayout(t, paths, manifest)
	if err := installLinuxBundle(source); err == nil {
		t.Fatal("in-place replacement accepted")
	}
	unrelated := filepath.Join(paths.applications, "unrelated.desktop")
	appData := filepath.Join(config, manifest.ID, "session.txt")
	writeFileMode(t, unrelated, []byte("unrelated"), 0o600)
	writeFileMode(t, appData, []byte("preserve"), 0o600)
	noErr(t, uninstallLinuxBundle(manifest.ID))
	for _, name := range []string{filepath.Join(paths.apps, manifest.ID), filepath.Join(paths.bin, manifest.ID), filepath.Join(paths.applications, manifest.ID+".desktop")} {
		if _, err := os.Lstat(name); !os.IsNotExist(err) {
			t.Fatalf("uninstall retained %s: %v", name, err)
		}
	}
	for _, name := range []string{unrelated, appData, defaultsPath} {
		must(os.Stat(name))(t)
	}
	if !bytes.Equal(must(os.ReadFile(defaultsPath))(t), defaults) {
		t.Fatal("default handler preferences changed")
	}
	noErr(t, installLinuxBundle(source))
	noErr(t, uninstallLinuxBundle(manifest.ID))
}

func checkInstalledLinuxLayout(t *testing.T, paths linuxInstallPaths, manifest linuxBundleManifest) {
	t.Helper()
	installed, launcher, desktopFile := filepath.Join(paths.apps, manifest.ID), filepath.Join(paths.bin, manifest.ID), filepath.Join(paths.applications, manifest.ID+".desktop")
	for _, tc := range []struct {
		path string
		mode os.FileMode
	}{{launcher, 0o700}, {desktopFile, 0o600}, {filepath.Join(installed, "bin", manifest.ID), 0o700}, {filepath.Join(installed, linuxInstallReceiptName), 0o600}} {
		if st := must(os.Stat(tc.path))(t); st.Mode().Perm() != tc.mode {
			t.Errorf("%s mode %o, want %o", tc.path, st.Mode().Perm(), tc.mode)
		}
	}
	args := []string{"", "route with spaces", "'\"$HOME; %u ", "gofastr-install-test://a?b=%20&c=x"}
	if output := must(exec.Command(launcher, args...).Output())(t); !bytes.Equal(output, []byte(strings.Join(args, "\x00")+"\x00")) {
		t.Fatalf("launcher arguments %q", output)
	}
	entry := must(os.ReadFile(desktopFile))(t)
	if !bytes.Contains(entry, []byte("MimeType=x-scheme-handler/gofastr-install-test;\n")) || !bytes.Contains(entry, []byte(" %u\n")) ||
		bytes.Contains(entry, []byte("DBusActivatable")) || bytes.Contains(entry, []byte("@BUNDLE_ROOT@")) {
		t.Fatalf("unexpected installed desktop entry:\n%s", entry)
	}
	if validator, err := exec.LookPath("desktop-file-validate"); err == nil {
		if out, err := exec.Command(validator, desktopFile).CombinedOutput(); err != nil {
			t.Fatalf("desktop-file-validate: %v\n%s", err, out)
		}
	}
	if _, err := exec.LookPath("update-desktop-database"); err == nil {
		if cache := must(os.ReadFile(filepath.Join(paths.applications, "mimeinfo.cache")))(t); !bytes.Contains(cache, []byte("x-scheme-handler/gofastr-install-test="+manifest.ID+".desktop;")) {
			t.Fatalf("handler not in MIME cache: %s", cache)
		}
	}
}

func TestLinuxInstallManifestRefusals(t *testing.T) {
	foreignPlatform := "linux-arm64"
	if runtime.GOARCH == "arm64" {
		foreignPlatform = "linux-amd64"
	}
	for _, tc := range []struct {
		name   string
		mutate func(*linuxBundleManifest)
	}{
		{"schema", func(m *linuxBundleManifest) { m.SchemaVersion = 2 }},
		{"traversal-id", func(m *linuxBundleManifest) { m.ID = "../../escape" }},
		{"platform", func(m *linuxBundleManifest) { m.Platform = "darwin-arm64" }},
		{"foreign-architecture", func(m *linuxBundleManifest) { m.Platform = foreignPlatform }},
		{"entrypoint", func(m *linuxBundleManifest) { m.EntryPoint = "../elsewhere" }},
		{"scheme", func(m *linuxBundleManifest) { m.EmbeddedScheme = "a;\nExec=bad" }},
		{"missing", func(m *linuxBundleManifest) { m.Files = m.Files[1:] }},
		{"duplicate", func(m *linuxBundleManifest) { m.Files[1] = m.Files[0] }},
		{"entry-traversal", func(m *linuxBundleManifest) { m.Files[0].Path = "../escape" }},
		{"mode", func(m *linuxBundleManifest) { m.Files[0].Mode = "0777" }},
		{"size", func(m *linuxBundleManifest) { m.Files[0].Size = 1 << 40 }},
		{"negative-size", func(m *linuxBundleManifest) { m.Files[0].Size = -1 }},
		{"hash", func(m *linuxBundleManifest) { m.Files[0].SHA256 = strings.Repeat("0", 64) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			paths := linuxInstallTestHome(t)
			dir, m := linuxInstallFixture(t, "")
			tc.mutate(&m)
			writeLinuxTestManifest(t, dir, m)
			if err := installLinuxBundle(dir); err == nil {
				t.Fatal("invalid manifest accepted")
			}
			if _, err := os.Lstat(paths.data); !os.IsNotExist(err) {
				t.Fatalf("invalid bundle created installation directory: %v", err)
			}
		})
	}
}

func TestLinuxInstallPayloadRefusals(t *testing.T) {
	for _, kind := range []string{"extra", "symlink", "fifo", "truncated", "non-ELF", "wrong-ELF-machine", "wrong-ELF-OS", "ELF-no-entry", "invalid-icon", "extra-directory", "manifest-symlink", "duplicate-json", "casefold-json", "nested-casefold-json"} {
		t.Run(kind, func(t *testing.T) {
			paths := linuxInstallTestHome(t)
			dir, m := linuxInstallFixture(t, "")
			mutateLinuxPayload(t, dir, &m, kind)
			start := time.Now()
			if err := installLinuxBundle(dir); err == nil {
				t.Fatal("invalid payload accepted")
			}
			if time.Since(start) > time.Second {
				t.Fatal("special input did not fail promptly")
			}
			if _, err := os.Lstat(paths.data); !os.IsNotExist(err) {
				t.Fatalf("invalid payload changed destinations: %v", err)
			}
		})
	}
}

func mutateLinuxPayload(t *testing.T, dir string, m *linuxBundleManifest, kind string) {
	t.Helper()
	target, manifestPath := filepath.Join(dir, "README.txt"), filepath.Join(dir, "manifest.json")
	switch kind {
	case "extra":
		writeFileMode(t, filepath.Join(dir, "unrelated"), []byte("retain"), 0o600)
	case "extra-directory":
		noErr(t, os.Mkdir(filepath.Join(dir, "other"), 0o700))
	case "symlink":
		noErr(t, os.Remove(target))
		noErr(t, os.Symlink("launch.sh", target))
	case "fifo":
		noErr(t, os.Remove(target))
		noErr(t, syscall.Mkfifo(target, 0o600))
	case "truncated":
		writeFileMode(t, target, []byte("changed"), 0o600)
	case "manifest-symlink":
		noErr(t, os.Rename(manifestPath, manifestPath+".old"))
		noErr(t, os.Symlink("manifest.json.old", manifestPath))
	case "nested-casefold-json":
		writeFileMode(t, manifestPath, bytes.Replace(must(os.ReadFile(manifestPath))(t), []byte(`"path"`), []byte(`"PATH"`), 1), 0o600)
	case "duplicate-json", "casefold-json":
		prefix := `{"schema_version":1,`
		if kind == "casefold-json" {
			prefix = `{"Schema_version":1,`
		}
		writeFileMode(t, manifestPath, append([]byte(prefix), must(os.ReadFile(manifestPath))(t)[1:]...), 0o600)
	default:
		mutateLinuxBinaryOrIcon(t, dir, m, kind)
	}
}

func mutateLinuxBinaryOrIcon(t *testing.T, dir string, m *linuxBundleManifest, kind string) {
	t.Helper()
	name, replacement := "bin/"+m.ID, []byte("not an ELF")
	if strings.HasPrefix(kind, "wrong-ELF-") || kind == "ELF-no-entry" {
		replacement = must(os.ReadFile(filepath.Join(dir, name)))(t)
		switch kind {
		case "wrong-ELF-machine":
			replacement[18], replacement[19] = 0, 0
		case "wrong-ELF-OS":
			replacement[7] = 9
		case "ELF-no-entry":
			clear(replacement[24:32])
		}
	} else if kind == "invalid-icon" {
		name, replacement = "icon.png", []byte("not a PNG")
	}
	writeFileMode(t, filepath.Join(dir, name), replacement, 0o700)
	for i := range m.Files {
		if m.Files[i].Path == name {
			m.Files[i].Size, m.Files[i].SHA256 = int64(len(replacement)), linuxInstallDigest(replacement)
		}
	}
	writeLinuxTestManifest(t, dir, *m)
}

func TestLinuxUninstallRetainsChanges(t *testing.T) {
	for _, kind := range []string{"payload", "extra", "launcher", "entry", "receipt", "symlink", "missing", "permissions"} {
		t.Run(kind, func(t *testing.T) { checkUninstallRetainsChange(t, kind) })
	}
}

func checkUninstallRetainsChange(t *testing.T, kind string) {
	t.Helper()
	paths := linuxInstallTestHome(t)
	source, m := linuxInstallFixture(t, "")
	noErr(t, installLinuxBundle(source))
	installed := filepath.Join(paths.apps, m.ID)
	target := map[string]string{
		"extra": filepath.Join(installed, "unrelated.txt"), "launcher": filepath.Join(paths.bin, m.ID),
		"entry": filepath.Join(paths.applications, m.ID+".desktop"), "receipt": filepath.Join(installed, linuxInstallReceiptName),
	}[kind]
	if target == "" {
		target = filepath.Join(installed, "README.txt")
	}
	original, _ := os.ReadFile(target)
	applyUninstallTamper(t, target, kind)
	if err := uninstallLinuxBundle(m.ID); err == nil {
		t.Fatal("changed installation removed")
	}
	assertInstallationKept(t, paths, m.ID)
	verifyUninstallTamperPreserved(t, target, kind, original)
}

func applyUninstallTamper(t *testing.T, target, kind string) {
	t.Helper()
	switch kind {
	case "symlink":
		noErr(t, os.Remove(target))
		noErr(t, os.Symlink("launch.sh", target))
	case "missing":
		noErr(t, os.Remove(target))
	case "permissions":
		noErr(t, os.Chmod(target, 0o644))
	default:
		writeFileMode(t, target, []byte("user change"), 0o600)
	}
}

func verifyUninstallTamperPreserved(t *testing.T, target, kind string, original []byte) {
	t.Helper()
	if kind == "symlink" || kind == "missing" {
		return
	}
	want := []byte("user change")
	if kind == "permissions" {
		want = original
	}
	if !bytes.Equal(must(os.ReadFile(target))(t), want) {
		t.Fatal("user change lost")
	}
	if kind == "permissions" && must(os.Stat(target))(t).Mode().Perm() != 0o644 {
		t.Fatal("user mode changed on refusal")
	}
}

func TestLinuxInstallPathRefusals(t *testing.T) {
	for _, kind := range []string{"symlink-data", "symlink-bin", "collision", "unsafe-home", "unsafe-data", "shared-applications"} {
		t.Run(kind, func(t *testing.T) {
			paths := linuxInstallTestHome(t)
			source, m := linuxInstallFixture(t, "")
			applyInstallPathSabotage(t, paths, m.ID, kind)
			if err := installLinuxBundle(source); err == nil {
				t.Fatal("unsafe destination accepted")
			}
			if _, err := os.Lstat(filepath.Join(paths.apps, m.ID)); !os.IsNotExist(err) {
				t.Fatalf("failed install left bundle: %v", err)
			}
			if kind == "collision" && string(must(os.ReadFile(filepath.Join(paths.bin, m.ID)))(t)) != "existing" {
				t.Fatal("collision overwritten")
			}
		})
	}
}

func applyInstallPathSabotage(t *testing.T, paths linuxInstallPaths, id, kind string) {
	t.Helper()
	switch kind {
	case "symlink-data":
		noErr(t, os.Symlink(t.TempDir(), paths.data))
	case "symlink-bin":
		noErr(t, os.MkdirAll(filepath.Dir(paths.bin), 0o700))
		noErr(t, os.Symlink(t.TempDir(), paths.bin))
	case "collision":
		writeFileMode(t, filepath.Join(paths.bin, id), []byte("existing"), 0o600)
	case "unsafe-home":
		t.Setenv("HOME", paths.bin+"=bad")
	case "unsafe-data":
		t.Setenv("XDG_DATA_HOME", paths.data+"\nExec=bad")
	case "shared-applications":
		noErr(t, os.MkdirAll(paths.applications, 0o700))
		noErr(t, os.Chmod(paths.applications, 0o777))
	}
}

func TestLinuxDesktopInstallCommands(t *testing.T) {
	for _, args := range [][]string{nil, {"--bundle"}, {"--bundle="}, {"--bundle=a", "--bundle=b"}, {"--other=x"}, {"--bundle=x", "positional"}} {
		if _, err := desktopInstallArgument(args, "--bundle"); err == nil {
			t.Errorf("bad flags accepted: %q", args)
		}
	}
	for _, target := range []string{"windows", "darwin"} {
		if output, code := verbOutput(t, func() { runDesktopInstall([]string{"--bundle=missing"}, false, target) }); code != 1 || !strings.Contains(output, "Linux only") {
			t.Fatalf("unsupported %s exit=%d out=%s", target, code, output)
		}
	}
}

func TestLinuxDesktopEntryWithoutScheme(t *testing.T) {
	data := must(linuxInstalledDesktopEntry(linuxBundleManifest{ID: "dev.example.notes", Name: "Notes"}, "/home/me/app", "/home/me/.local/bin/dev.example.notes"))(t)
	for _, bad := range []string{"%u", "MimeType=", "DBusActivatable"} {
		if bytes.Contains(data, []byte(bad)) {
			t.Fatalf("unembedded entry claims %s", bad)
		}
	}
}

func TestLinuxInstallerRealDesktopExec(t *testing.T) {
	gio, err := exec.LookPath("gio")
	if err != nil {
		t.Skip("GIO command not installed")
	}
	paths := linuxInstallTestHome(t)
	source, m := linuxInstallFixture(t, "gofastr-install-test")
	noErr(t, installLinuxBundle(source))
	uri := "gofastr-install-test://route/space%20here?literal=$HOME&quote='&pct=%25"
	want := []byte(uri + "\x00")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, gio, "launch", filepath.Join(paths.applications, m.ID+".desktop"), uri)
	cmd.WaitDelay = time.Second
	if out, err := cmd.CombinedOutput(); err != nil || !bytes.Equal(out, want) {
		t.Fatalf("gio launch: %v %q", err, out)
	}
	if _, err := exec.LookPath("update-desktop-database"); err != nil {
		t.Skip("handler lookup needs desktop-file-utils")
	}
	if reg, err := exec.CommandContext(ctx, gio, "mime", "x-scheme-handler/gofastr-install-test").CombinedOutput(); err != nil || !bytes.Contains(reg, []byte(m.ID+".desktop")) {
		t.Fatalf("real GIO handler lookup: %v %s", err, reg)
	}
	open := exec.CommandContext(ctx, gio, "open", uri)
	open.WaitDelay = time.Second
	if opened, err := open.CombinedOutput(); err != nil || !bytes.Equal(opened, want) {
		t.Fatalf("real handler activation: %v %q", err, opened)
	}
}

func TestLinuxInstallCopyRollback(t *testing.T) {
	paths := linuxInstallTestHome(t)
	source, m := linuxInstallFixture(t, "")
	bundle := must(openLinuxInstallBundle(source, false, true))(t)
	defer bundle.Close()
	writeFileMode(t, filepath.Join(source, "launch.sh"), []byte("changed after validation"), 0o700)
	if err := installVerifiedLinuxBundle(bundle, paths); err == nil || !strings.Contains(err.Error(), "changed while copying") {
		t.Fatalf("mutation not caught: %v", err)
	}
	for _, name := range []string{filepath.Join(paths.apps, m.ID), filepath.Join(paths.bin, m.ID), filepath.Join(paths.applications, m.ID+".desktop")} {
		if _, err := os.Lstat(name); !os.IsNotExist(err) {
			t.Fatalf("rollback left %s: %v", name, err)
		}
	}
}

func TestLinuxInstallRelativeXDG(t *testing.T) {
	paths := linuxInstallTestHome(t)
	t.Setenv("XDG_DATA_HOME", "relative/not-used")
	actual := must(linuxUserInstallPaths())(t)
	if actual.data != filepath.Join(os.Getenv("HOME"), ".local", "share") || actual.bin != paths.bin {
		t.Fatalf("relative XDG handling: %+v", actual)
	}
}

func TestLinuxInstallCacheFailureWarning(t *testing.T) {
	paths := linuxInstallTestHome(t)
	source, m := linuxInstallFixture(t, "")
	t.Setenv("PATH", t.TempDir())
	output := clitest.CovT_capOutput(t, func() { noErr(t, installLinuxBundle(source)) })
	if !strings.Contains(output, "MIME cache refresh did not complete") {
		t.Fatal(output)
	}
	must(os.Stat(filepath.Join(paths.applications, m.ID+".desktop")))(t)
}

func TestLinuxInstallDirectoryOwnership(t *testing.T) {
	uid := uint32(os.Geteuid())
	foreign := uid + 1
	for _, tc := range []struct {
		name       string
		owner      uint32
		mode       os.FileMode
		leaf, want bool
	}{
		{"own ancestor", uid, 0o755, false, true}, {"root ancestor", 0, 0o755, false, true},
		{"root sticky temp", 0, os.ModeSticky | 0o777, false, true}, {"own sticky temp", uid, os.ModeSticky | 0o777, false, true},
		{"foreign 0755", foreign, 0o755, false, false}, {"foreign sticky", foreign, os.ModeSticky | 0o777, false, false},
		{"root writable", 0, 0o777, false, false}, {"own leaf", uid, 0o700, true, true},
		{"own writable leaf", uid, 0o777, true, false}, {"own shared group", uid, 0o775, false, false}, {"foreign leaf", foreign, 0o700, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := linuxInstallDirectoryPolicy(tc.owner, tc.mode, tc.leaf); got != tc.want {
				t.Fatalf("policy=%v want %v", got, tc.want)
			}
		})
	}
}

func TestLinuxArchiveRejectsSpecialIcon(t *testing.T) {
	dir := t.TempDir()
	fifo, link := filepath.Join(dir, "icon.pipe"), filepath.Join(dir, "icon-link")
	noErr(t, syscall.Mkfifo(fifo, 0o600))
	noErr(t, os.Symlink(fifo, link))
	executable := must(os.Executable())(t)
	for _, tc := range []struct{ name, path string }{{"fifo", fifo}, {"symlink-to-fifo", link}, {"directory", dir}, {"device", "/dev/null"}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, executable, "-test.run=^TestLinuxArchiveSpecialIconProcess$", "-test.v")
			cmd.WaitDelay = time.Second
			cmd.Env = append(os.Environ(), "GOFASTR_TEST_SPECIAL_ICON="+tc.path)
			output, err := cmd.CombinedOutput()
			if ctx.Err() != nil || err != nil || !strings.Contains(string(output), "--- PASS: TestLinuxArchiveSpecialIconProcess (") {
				t.Fatalf("special icon check: ctx=%v err=%v\n%s", ctx.Err(), err, output)
			}
		})
	}
}

func TestLinuxArchiveSpecialIconProcess(t *testing.T) {
	icon := os.Getenv("GOFASTR_TEST_SPECIAL_ICON")
	if icon == "" {
		t.Skip("subprocess helper")
	}
	output := filepath.Join(t.TempDir(), "not-created")
	f := desktopBuildFlags{format: "tar.gz", id: "dev.example.notes", version: "1.0", icon: icon, pkg: "./missing", out: output}
	if err := buildLinuxDesktopArchive(f, "Notes", "amd64"); err == nil || !strings.Contains(err.Error(), "regular PNG file") {
		t.Fatalf("expected regular-file refusal, got %v", err)
	}
	if _, err := os.Lstat(output); !os.IsNotExist(err) {
		t.Fatalf("invalid icon changed output: %v", err)
	}
}

func installWithResources(t *testing.T) (linuxInstallPaths, string) {
	t.Helper()
	paths := linuxInstallTestHome(t)
	exe := filepath.Join(t.TempDir(), "app")
	writeFileMode(t, exe, linuxbundletest.ELF(runtime.GOARCH, "app"), 0o700)
	f := desktopBuildFlags{
		id: "dev.example.tools", version: "1.2.3", format: "tar.gz", out: filepath.Join(t.TempDir(), "dist"),
		resources: resourceFolder(t, map[string]string{"bin/deep/helper": "#!/bin/sh\n", "data/read me.txt": "x"}),
	}
	f.resourceFiles = must(listDesktopResources(f, "linux"))(t)
	entries := must(linuxBundleEntries(f, "Tools", runtime.GOARCH, exe, testLinuxPNG(t)))(t)
	for i, e := range entries {
		if e.Source != "" {
			entries[i].Data = must(os.ReadFile(e.Source))(t)
		}
	}
	noErr(t, installLinuxBundle(linuxbundletest.WriteSource(t, t.TempDir(), entries)))
	return paths, f.id
}

func TestLinuxInstallKeepsAndRemovesResources(t *testing.T) {
	paths, id := installWithResources(t)
	installed := filepath.Join(paths.apps, id, "resources")
	for name, mode := range map[string]fs.FileMode{"bin/deep/helper": 0o700, "data/read me.txt": 0o600, "bin/deep": 0o700 | fs.ModeDir} {
		if st, err := os.Stat(filepath.Join(installed, filepath.FromSlash(name))); err != nil || st.Mode() != mode {
			t.Errorf("%s: %v, %v; want %v", name, st, err, mode)
		}
	}
	noErr(t, uninstallLinuxBundle(id))
	if len(must(os.ReadDir(paths.apps))(t)) != 0 {
		t.Fatal("uninstall left entries")
	}
}

func TestLinuxUninstallRefusesChangedResources(t *testing.T) {
	for name, change := range map[string]func(string) error{
		"a file the user added":  func(dir string) error { return os.WriteFile(filepath.Join(dir, "data", "mine"), nil, 0o600) },
		"a helper made readable": func(dir string) error { return os.Chmod(filepath.Join(dir, "bin", "deep", "helper"), 0o755) },
		"a changed data file": func(dir string) error {
			return os.WriteFile(filepath.Join(dir, "data", "read me.txt"), []byte("y"), 0o600)
		},
	} {
		t.Run(name, func(t *testing.T) {
			paths, id := installWithResources(t)
			noErr(t, change(filepath.Join(paths.apps, id, "resources")))
			if err := uninstallLinuxBundle(id); err == nil || !strings.Contains(err.Error(), "refusing uninstall") {
				t.Fatalf("uninstall = %v, want refusal", err)
			}
			for _, kept := range []string{filepath.Join(paths.bin, id), filepath.Join(paths.apps, id, "resources", "data", "read me.txt")} {
				must(os.Stat(kept))(t)
			}
		})
	}
}

func TestLinuxBuildListsWhatInstallAccepts(t *testing.T) {
	dir := t.TempDir()
	writeFileMode(t, filepath.Join(dir, `a\b`), nil, 0o600)
	f := desktopBuildFlags{resources: dir, format: "tar.gz", out: filepath.Join(t.TempDir(), "dist")}
	if files, err := listDesktopResources(f, "linux"); err == nil {
		t.Fatalf("listed %v, which %s cannot carry", files, linuxbundle.ManifestName)
	}
}

func TestLinuxBuildEmbedsScheme(t *testing.T) {
	if runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64" {
		t.Skip("Linux desktop supports amd64 and arm64")
	}
	fixture := t.TempDir()
	clitest.WriteFileAll(t, filepath.Join(fixture, "go.mod"), "module github.com/DonaldMurillo/gofastr\n\ngo 1.21\n")
	clitest.WriteFileAll(t, filepath.Join(fixture, "battery", "desktop", "scheme.go"), "package desktop\nvar builtDeepLinkScheme = \"unembedded\"\nfunc Scheme() string { return builtDeepLinkScheme }\n")
	clitest.WriteFileAll(t, filepath.Join(fixture, "main.go"), "package main\nimport (\"fmt\"; \"github.com/DonaldMurillo/gofastr/battery/desktop\")\nfunc main() { fmt.Println(desktop.Scheme()) }\n")
	t.Chdir(fixture)
	t.Setenv("GOARCH", runtime.GOARCH)
	for _, format := range []string{"executable", "tar.gz"} {
		for _, scheme := range []string{"", "gofastr-test+v1"} {
			t.Run(format+"/"+scheme, func(t *testing.T) { checkLinuxBuiltScheme(t, format, scheme) })
		}
	}
}

func checkLinuxBuiltScheme(t *testing.T, format, scheme string) {
	t.Helper()
	out := filepath.Join(t.TempDir(), "dist")
	f := desktopBuildFlags{id: "dev.example.scheme", version: "1.0.0", pkg: ".", out: out, format: format, scheme: scheme}
	noErr(t, buildLinuxDesktop(f, "Scheme Fixture"))
	executable := filepath.Join(out, "Scheme Fixture")
	if format == "tar.gz" {
		root := f.id + "-" + f.version + "-linux-" + runtime.GOARCH
		_, contents := decodeLinuxArchive(t, must(os.ReadFile(filepath.Join(out, root+".tar.gz")))(t))
		executable = filepath.Join(t.TempDir(), "archived-app")
		writeFileMode(t, executable, contents[root+"/bin/"+f.id], 0o700)
	}
	want := scheme
	if want == "" {
		want = "unembedded"
	}
	if got := strings.TrimSpace(string(must(exec.Command(executable).Output())(t))); got != want {
		t.Fatalf("compiled scheme = %q, want %q", got, want)
	}
}

func assertInstallationKept(t *testing.T, paths linuxInstallPaths, id string) {
	t.Helper()
	for _, p := range []string{filepath.Join(paths.apps, id, linuxInstallReceiptName), filepath.Join(paths.bin, id), filepath.Join(paths.applications, id+".desktop")} {
		must(os.Lstat(p))(t)
	}
}

func TestLinuxUninstallClearsUpdateLeftovers(t *testing.T) {
	paths := linuxInstallTestHome(t)
	source, manifest := linuxInstallFixture(t, "")
	noErr(t, installLinuxBundle(source))
	installed := filepath.Join(paths.apps, manifest.ID)
	old, stray := installed+"~old", installed+"~new"
	must(exec.Command("cp", "-a", installed, old).CombinedOutput())(t)
	writeFileMode(t, filepath.Join(stray, "notes.txt"), []byte("not an installation"), 0o600)
	noErr(t, uninstallLinuxBundle(manifest.ID))
	for _, p := range []string{installed, old} {
		if _, err := os.Lstat(p); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s survived uninstall: %v", filepath.Base(p), err)
		}
	}
	must(os.Stat(filepath.Join(stray, "notes.txt")))(t)
}

func TestLinuxUninstallRefusesAChangedLauncherOrEntryMode(t *testing.T) {
	for _, target := range []string{"launcher", "desktop entry"} {
		t.Run(target, func(t *testing.T) {
			paths := linuxInstallTestHome(t)
			source, manifest := linuxInstallFixture(t, "")
			noErr(t, installLinuxBundle(source))
			path := filepath.Join(paths.bin, manifest.ID)
			if target == "desktop entry" {
				path = filepath.Join(paths.applications, manifest.ID+".desktop")
			}
			noErr(t, os.Chmod(path, 0o755))
			if err := uninstallLinuxBundle(manifest.ID); err == nil {
				t.Fatal("uninstall accepted changed mode")
			}
			assertInstallationKept(t, paths, manifest.ID)
		})
	}
}

func TestLinuxUninstallWaitsForAnUpdate(t *testing.T) {
	paths := linuxInstallTestHome(t)
	source, manifest := linuxInstallFixture(t, "")
	noErr(t, installLinuxBundle(source))
	held := must(os.OpenFile(filepath.Join(paths.apps, linuxbundle.LockName(manifest.ID)), os.O_CREATE|os.O_RDWR, 0o600))(t)
	if ok, err := filelock.TryLock(held); err != nil || !ok {
		t.Fatalf("TryLock = %v, %v", ok, err)
	}
	if err := uninstallLinuxBundle(manifest.ID); err == nil || !strings.Contains(err.Error(), "installing an update") {
		t.Fatalf("uninstall during update = %v", err)
	}
	assertInstallationKept(t, paths, manifest.ID)
	_ = held.Close()
	noErr(t, uninstallLinuxBundle(manifest.ID))
	if len(must(os.ReadDir(paths.apps))(t)) != 0 {
		t.Fatal("uninstall left entries in apps dir")
	}
}

func TestLinuxUninstallAfterAnInterruptedUpdate(t *testing.T) {
	paths := linuxInstallTestHome(t)
	source, manifest := linuxInstallFixture(t, "")
	noErr(t, installLinuxBundle(source))
	dir := filepath.Join(paths.apps, manifest.ID)
	noErr(t, os.Rename(dir, dir+"~old"))
	noErr(t, uninstallLinuxBundle(manifest.ID))
	for _, p := range []string{dir + "~old", filepath.Join(paths.bin, manifest.ID), filepath.Join(paths.applications, manifest.ID+".desktop")} {
		if _, err := os.Lstat(p); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s survived uninstall: %v", filepath.Base(p), err)
		}
	}
}

func TestLinuxUninstallRefusesADamagedInstallationBesideAnOldCopy(t *testing.T) {
	paths := linuxInstallTestHome(t)
	source, manifest := linuxInstallFixture(t, "")
	noErr(t, installLinuxBundle(source))
	dir := filepath.Join(paths.apps, manifest.ID)
	must(exec.Command("cp", "-a", dir, dir+"~old").CombinedOutput())(t)
	noErr(t, os.Remove(filepath.Join(dir, "README.txt")))
	if err := uninstallLinuxBundle(manifest.ID); err == nil {
		t.Fatal("uninstall accepted damaged installation")
	}
	assertInstallationKept(t, paths, manifest.ID)
	must(os.Stat(filepath.Join(dir+"~old", linuxInstallReceiptName)))(t)
}

const updateE2EID = "dev.gofastr.updatee2e"

type updateE2EReport struct {
	PID              int    `json:"pid"`
	Predecessor      string `json:"predecessor"`
	Available        bool   `json:"available"`
	FeedVersion      string `json:"feed_version"`
	Window           bool   `json:"window"`
	Page             bool   `json:"page"`
	Shell            string `json:"shell"`
	SessionLeader    bool   `json:"session_leader"`
	PredecessorAlive bool   `json:"predecessor_alive"`
	Helper           string `json:"helper"`
	Error            string `json:"error"`
}

func TestLinuxDesktopUpdateEndToEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the app twice")
	}
	runLinuxUpdateEndToEnd(t, false)
}

func TestLinuxDesktopUpdateNative(t *testing.T) {
	if os.Getenv("GOFASTR_LINUX_NATIVE") != "1" {
		t.Skip("set GOFASTR_LINUX_NATIVE=1 in a graphical session")
	}
	runLinuxUpdateEndToEnd(t, true)
}

func runLinuxUpdateEndToEnd(t *testing.T, native bool) {
	dist := t.TempDir()
	first, second := buildUpdateRelease(t, dist, "1.0.0"), buildUpdateRelease(t, dist, "2.0.0")
	env := append(serveUpdateRelease(t, second), "GOFASTR_DESKTOP_UPDATE_PREDECESSOR=")
	if native {
		// The install home hides the machine's data folders, and WebKit aborts
		// its network process without GTK's settings schemas.
		env = append(env, "UPDATEMAIN_NATIVE=1", "GSETTINGS_SCHEMA_DIR=/usr/share/glib-2.0/schemas")
	}
	paths := linuxInstallTestHome(t)
	extracted := filepath.Join(t.TempDir(), "v1")
	extractTestTarGz(t, first, extracted)
	noErr(t, installLinuxBundle(extracted))
	before, after := runUpdateReleases(t, filepath.Join(paths.bin, updateE2EID), env)
	if !before.Available || before.FeedVersion != "2.0.0" || before.Error != "" || !before.Window {
		t.Fatalf("1.0.0 saw %+v", before)
	}
	checkRelaunchedRelease(t, before, after)
	for version, r := range map[string]updateE2EReport{"1.0.0": before, "2.0.0": after} {
		if strings.Contains(r.Shell, "desktoptest") == native || native && !r.Page || r.Helper != "helper "+version {
			t.Errorf("version %s report mismatch: %+v", version, r)
		}
	}
	checkUpdatedInstallation(t, paths)
	noErr(t, uninstallLinuxBundle(updateE2EID))
	for _, p := range []string{filepath.Join(paths.bin, updateE2EID), filepath.Join(paths.applications, updateE2EID+".desktop")} {
		if _, err := os.Lstat(p); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s survived uninstall: %v", p, err)
		}
	}
	if left, _ := os.ReadDir(paths.apps); len(left) != 0 {
		t.Errorf("apps directory still holds %d entries", len(left))
	}
}

func buildUpdateRelease(t *testing.T, dist, version string) string {
	t.Helper()
	f := desktopBuildFlags{
		id: updateE2EID, version: version, pkg: "./testdata/updatemain", out: filepath.Join(dist, version), format: "tar.gz",
		resources: resourceFolder(t, map[string]string{"bin/" + version + "/helper": "#!/bin/sh\necho helper " + version + "\n", "data.txt": version}),
	}
	f.resourceFiles = must(listDesktopResources(f, "linux"))(t)
	noErr(t, buildLinuxDesktopArchive(f, "Update E2E", runtime.GOARCH))
	return filepath.Join(f.out, must(linuxBundleRoot(f, "Update E2E", runtime.GOARCH))(t)+".tar.gz")
}

func serveUpdateRelease(t *testing.T, archive string) []string {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(nil)
	noErr(t, err)
	keyPath := filepath.Join(t.TempDir(), "update.key")
	writeFileMode(t, keyPath, []byte(hex.EncodeToString(priv.Seed())+hex.EncodeToString(pub)), 0o600)
	feedDir := t.TempDir()
	srv := httptest.NewServer(http.FileServer(http.Dir(feedDir)))
	t.Cleanup(srv.Close)
	writeFileMode(t, filepath.Join(feedDir, "app.tar.gz"), must(os.ReadFile(archive))(t), 0o600)
	noErr(t, desktop.SignUpdateFeed(feedDir, keyPath, "2.0.0", "", "linux-"+runtime.GOARCH, archive, srv.URL+"/app.tar.gz", 0))
	return []string{"UPDATEMAIN_FEED=" + srv.URL + "/manifest.json", "UPDATEMAIN_KEY=" + hex.EncodeToString(pub)}
}

func runUpdateReleases(t *testing.T, launcher string, env []string) (first, second updateE2EReport) {
	t.Helper()
	reports := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, launcher)
	cmd.Env = append(append(os.Environ(), env...), "UPDATEMAIN_REPORTS="+reports)
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	if err := cmd.Run(); err != nil {
		t.Fatalf("1.0.0 exited with %v:\n%s", err, output.String())
	}
	first = readUpdateReport(t, reports, cmd.Process.Pid, &output)
	waitUntil(t, "the relaunched 2.0.0 to report", func() bool {
		for _, e := range must(os.ReadDir(reports))(t) {
			if strings.HasSuffix(e.Name(), ".json") && e.Name() != strconv.Itoa(first.PID)+".json" {
				second = readUpdateReport(t, reports, must(strconv.Atoi(strings.TrimSuffix(e.Name(), ".json")))(t), &output)
				return true
			}
		}
		return false
	})
	t.Cleanup(func() {
		if procalive.Alive(second.PID) {
			if p, err := os.FindProcess(second.PID); err == nil {
				_ = p.Kill()
			}
		}
	})
	return first, second
}

func checkRelaunchedRelease(t *testing.T, first, second updateE2EReport) {
	t.Helper()
	if second.Predecessor != strconv.Itoa(first.PID) || second.Available || second.FeedVersion != "2.0.0" ||
		second.Error != "" || !second.Window || second.PredecessorAlive || !second.SessionLeader {
		t.Fatalf("relaunched 2.0.0 report mismatch: %+v (first pid %d)", second, first.PID)
	}
	waitUntil(t, "2.0.0 to exit", func() bool { return !procalive.Alive(second.PID) })
}

func checkUpdatedInstallation(t *testing.T, paths linuxInstallPaths) {
	t.Helper()
	installed := filepath.Join(paths.apps, updateE2EID)
	var m linuxBundleManifest
	noErr(t, json.Unmarshal(must(os.ReadFile(filepath.Join(installed, "manifest.json")))(t), &m))
	if m.Version != "2.0.0" {
		t.Fatalf("installed manifest version %q, want 2.0.0", m.Version)
	}
	for _, gone := range []string{installed + "~old", filepath.Join(installed, "resources", "bin", "1.0.0")} {
		if _, err := os.Lstat(gone); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("2.0.0 kept %s of previous release: %v", filepath.Base(gone), err)
		}
	}
}

func readUpdateReport(t *testing.T, dir string, pid int, output *bytes.Buffer) updateE2EReport {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, strconv.Itoa(pid)+".json"))
	if err != nil {
		t.Fatalf("no report from pid %d: %v\n%s", pid, err, output.String())
	}
	var r updateE2EReport
	noErr(t, json.Unmarshal(data, &r))
	return r
}

func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(60 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

func extractTestTarGz(t *testing.T, archive, dest string) {
	t.Helper()
	f := must(os.Open(archive))(t)
	defer f.Close()
	tr := tar.NewReader(must(gzip.NewReader(f))(t))
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return
		}
		noErr(t, err)
		_, rel, _ := strings.Cut(hdr.Name, "/")
		writeFileMode(t, filepath.Join(dest, filepath.FromSlash(rel)), must(io.ReadAll(tr))(t), fs.FileMode(hdr.Mode))
	}
}
