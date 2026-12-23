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
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/desktop"
	"github.com/DonaldMurillo/gofastr/internal/procalive"
)

const updateE2EID = "dev.gofastr.updatee2e"

type updateE2EReport struct {
	PID              int    `json:"pid"`
	Predecessor      string `json:"predecessor"`
	Available        bool   `json:"available"`
	FeedVersion      string `json:"feed_version"`
	Window           bool   `json:"window"`
	Shell            string `json:"shell"`
	SessionLeader    bool   `json:"session_leader"`
	PredecessorAlive bool   `json:"predecessor_alive"`
	Helper           string `json:"helper"`
	Error            string `json:"error"`
}

// TestLinuxDesktopUpdateEndToEnd runs the whole Linux update path in
// real processes, on the desktoptest shell in place of GTK: build 1.0.0
// and 2.0.0 as release archives, install 1.0.0 with desktop install,
// sign a feed offering 2.0.0, start the installed launcher, let 1.0.0
// install the update and relaunch, and check that 2.0.0 started after
// it, cleared the previous installation, and that desktop uninstall
// then removes every installed file.
func TestLinuxDesktopUpdateEndToEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the app twice")
	}
	runLinuxUpdateEndToEnd(t, false)
}

// TestLinuxDesktopUpdateNative is TestLinuxDesktopUpdateEndToEnd on the
// GTK and WebKitGTK shell: 1.0.0 opens a real window before it installs
// the update, and the relaunched 2.0.0 opens its own. It runs
// in scripts/test-linux-desktop.sh, under Xvfb and a session bus.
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
		env = append(env, "UPDATEMAIN_NATIVE=1")
	}
	paths := linuxInstallTestHome(t)
	extracted := filepath.Join(t.TempDir(), "v1")
	extractTestTarGz(t, first, extracted)
	if err := installLinuxBundle(extracted); err != nil {
		t.Fatalf("install 1.0.0: %v", err)
	}

	before, after := runUpdateReleases(t, filepath.Join(paths.bin, updateE2EID), env)
	if !before.Available || before.FeedVersion != "2.0.0" || before.Error != "" || !before.Window {
		t.Fatalf("1.0.0 saw %+v", before)
	}
	checkRelaunchedRelease(t, before, after)
	for version, r := range map[string]updateE2EReport{"1.0.0": before, "2.0.0": after} {
		if onTestShell := strings.Contains(r.Shell, "desktoptest"); onTestShell == native {
			t.Errorf("pid %d ran on %s, native=%v", r.PID, r.Shell, native)
		}
		if r.Helper != "helper "+version {
			t.Errorf("the helper packaged with %s answered %q", version, r.Helper)
		}
	}
	checkUpdatedInstallation(t, paths)
	if err := uninstallLinuxBundle(updateE2EID); err != nil {
		t.Fatalf("desktop uninstall refused the updated installation: %v", err)
	}
	for _, p := range []string{filepath.Join(paths.bin, updateE2EID), filepath.Join(paths.applications, updateE2EID+".desktop")} {
		if _, err := os.Lstat(p); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s survived uninstall: %v", p, err)
		}
	}
	if left, _ := os.ReadDir(paths.apps); len(left) != 0 {
		t.Errorf("the apps directory still holds %d entries", len(left))
	}
}

// buildUpdateRelease builds version's archive with a helper in a folder of
// its own, so the update adds one folder and drops another.
func buildUpdateRelease(t *testing.T, dist, version string) string {
	t.Helper()
	f := desktopBuildFlags{id: updateE2EID, version: version, pkg: "./testdata/updatemain", out: filepath.Join(dist, version), format: "tar.gz"}
	f.resources = resourceFolder(t, map[string]string{"bin/" + version + "/helper": "#!/bin/sh\necho helper " + version + "\n", "data.txt": version})
	var err error
	if f.resourceFiles, err = listDesktopResources(f, "linux"); err != nil {
		t.Fatal(err)
	}
	if err := buildLinuxDesktopArchive(f, "Update E2E", runtime.GOARCH); err != nil {
		t.Fatalf("build %s: %v", version, err)
	}
	root, err := linuxBundleRoot(f, "Update E2E", runtime.GOARCH)
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(f.out, root+".tar.gz")
}

// serveUpdateRelease signs a feed offering archive as 2.0.0, serves both,
// and answers the environment that points updatemain at them.
func serveUpdateRelease(t *testing.T, archive string) []string {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	keyPath := filepath.Join(t.TempDir(), "update.key")
	if err := os.WriteFile(keyPath, []byte(hex.EncodeToString(priv.Seed())+hex.EncodeToString(pub)), 0o600); err != nil {
		t.Fatal(err)
	}
	feedDir := t.TempDir()
	srv := httptest.NewServer(http.FileServer(http.Dir(feedDir)))
	t.Cleanup(srv.Close)
	data, err := os.ReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(feedDir, "app.tar.gz"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := desktop.SignUpdateFeed(feedDir, keyPath, "2.0.0", "", "linux-"+runtime.GOARCH, archive, srv.URL+"/app.tar.gz", 0); err != nil {
		t.Fatalf("desktop feed refused the Linux archive: %v", err)
	}
	return []string{"UPDATEMAIN_FEED=" + srv.URL + "/manifest.json", "UPDATEMAIN_KEY=" + hex.EncodeToString(pub)}
}

// runUpdateReleases runs the installed launcher and answers what it saw and
// what the release it relaunched as saw.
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
		entries, _ := os.ReadDir(reports)
		for _, e := range entries {
			if strings.HasSuffix(e.Name(), ".json") && e.Name() != strconv.Itoa(first.PID)+".json" {
				second = readUpdateReport(t, reports, mustAtoi(t, e.Name()[:len(e.Name())-len(".json")]), &output)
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
	if second.Predecessor != strconv.Itoa(first.PID) {
		t.Fatalf("2.0.0 named predecessor %q, want 1.0.0's pid %d", second.Predecessor, first.PID)
	}
	if second.Available || second.FeedVersion != "2.0.0" || second.Error != "" || !second.Window {
		t.Fatalf("2.0.0 saw %+v", second)
	}
	if second.PredecessorAlive {
		t.Fatal("2.0.0 opened its window while 1.0.0 was still running")
	}
	if !second.SessionLeader {
		t.Fatal("2.0.0 does not run in a session of its own")
	}
	waitUntil(t, "2.0.0 to exit", func() bool { return !procalive.Alive(second.PID) })
}

func checkUpdatedInstallation(t *testing.T, paths linuxInstallPaths) {
	t.Helper()
	installed := filepath.Join(paths.apps, updateE2EID)
	manifest, err := os.ReadFile(filepath.Join(installed, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var m linuxBundleManifest
	if err := json.Unmarshal(manifest, &m); err != nil || m.Version != "2.0.0" {
		t.Fatalf("installed manifest version %q (%v), want 2.0.0", m.Version, err)
	}
	for _, gone := range []string{installed + "~old", filepath.Join(installed, "resources", "bin", "1.0.0")} {
		if _, err := os.Lstat(gone); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("2.0.0 kept %s of the previous release: %v", filepath.Base(gone), err)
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
	if err := json.Unmarshal(data, &r); err != nil {
		t.Fatal(err)
	}
	return r
}

func mustAtoi(t *testing.T, s string) int {
	t.Helper()
	n, err := strconv.Atoi(s)
	if err != nil {
		t.Fatal(err)
	}
	return n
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

// extractTestTarGz unpacks a release archive's one root directory into dest.
func extractTestTarGz(t *testing.T, archive, dest string) {
	t.Helper()
	f, err := os.Open(archive)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		_, rel, _ := strings.Cut(hdr.Name, "/")
		target := filepath.Join(dest, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, data, fs.FileMode(hdr.Mode)); err != nil {
			t.Fatal(err)
		}
	}
}
