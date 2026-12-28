package exportcmd

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/framework"
)

func TestExportOptions(t *testing.T) {
	opts, err := parseExportOptions([]string{"--pkg", "./cmd/web", "--base=/docs", "out"})
	if err != nil || opts != (exportOptions{pkg: "./cmd/web", base: "/docs", dir: "out"}) {
		t.Fatalf("opts = %+v, err %v", opts, err)
	}
	for _, args := range [][]string{
		{},                         // no directory
		{"a", "b"},                 // two directories
		{"--base", "docs", "out"},  // relative base
		{"--base=/docs/", "out"},   // trailing slash
		{"--pkg", "--base", "out"}, // flag as a value
		{"--force", "out"},
	} {
		if _, err := parseExportOptions(args); err == nil {
			t.Errorf("%q parsed", args)
		}
	}
}

// TestExportRunsTheApp runs `gofastr export` against a fixture app and
// reads the site it wrote: both pages under the base path and the
// search battery's index beside them.
func TestExportRunsTheApp(t *testing.T) {
	if testing.Short() {
		t.Skip("compiles and runs an app")
	}
	dir := t.TempDir()
	RunExport([]string{"--pkg", "./testdata/exportapp", "--base", "/sub", dir})
	about, err := os.ReadFile(filepath.Join(dir, "about", "index.html"))
	if err != nil {
		t.Fatalf("about page missing: %v", err)
	}
	if !strings.Contains(string(about), "Wombats") || !strings.Contains(string(about), `"/sub/__gofastr/`) {
		t.Errorf("about page = %.300s", about)
	}
	if _, err := os.Stat(filepath.Join(dir, "__gofastr", "search", "manifest.json")); err != nil {
		t.Errorf("search index missing: %v", err)
	}
	// The receipt is the CLI's to read, not part of the site it ships.
	if _, err := os.Stat(filepath.Join(dir, framework.ExportReceiptFile)); !os.IsNotExist(err) {
		t.Errorf("the export receipt was left in the site: %v", err)
	}
}

// A main that exits 0 without reaching App.Start exported nothing, and
// `gofastr export` reported "Exported to <dir>" over an empty or stale
// directory. The app writes a receipt for the run the CLI names; with
// none, the export failed.
func TestExportFailsWithoutReceipt(t *testing.T) {
	if testing.Short() {
		t.Skip("compiles and runs an app")
	}
	dir := t.TempDir()
	// A stale receipt from an earlier run must not count for this one.
	if err := os.WriteFile(filepath.Join(dir, framework.ExportReceiptFile), []byte(`{"run":"old"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var code int
	out := clitest.CovT_capStdout(t, func() {
		code = clitest.CovT_capExit(t, func() {
			RunExport([]string{"--pkg", "./testdata/noexportapp", dir})
		})
	})
	if code != 1 {
		t.Fatalf("export of an app that never exported exited %d, want 1\n%s", code, out)
	}
	if strings.Contains(out, "Exported to") {
		t.Errorf("reported success:\n%s", out)
	}
}

// The receipt is required only when the app's framework writes one:
// this repository's own packages, and a go.mod pinning the release
// that added it or later. An older pin, or a replace directive whose
// source version is unknown, keeps the exit status as the only signal.
func TestExportReceiptRequired(t *testing.T) {
	gomod := func(t *testing.T, body string) string {
		t.Helper()
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	const req = "module example.com/app\n\ngo 1.24\n\nrequire github.com/DonaldMurillo/gofastr "
	for _, tc := range []struct {
		name, gomod string
		want        receiptPolicy
	}{
		{"old pin", req + "v0.95.0\n", receiptUnknown},
		{"pseudo before the release", req + "v0.95.1-0.20261101000000-abcdefabcdef\n", receiptUnknown},
		{"the release", req + "v0.96.0\n", receiptRequired},
		{"later", req + "v0.97.2\n", receiptRequired},
		{"replaced", req + "v0.96.0\n\nreplace github.com/DonaldMurillo/gofastr => ../gofastr\n", receiptUnknown},
		{"no gofastr", "module example.com/app\n\ngo 1.24\n", receiptUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := exportReceiptPolicy(gomod(t, tc.gomod)); got != tc.want {
				t.Errorf("policy = %v, want %v", got, tc.want)
			}
		})
	}
	if got := exportReceiptPolicy("./testdata/noexportapp"); got != receiptRequired {
		t.Errorf("a package inside this repository: policy = %v, want required", got)
	}
}

func TestReceiptRejectsTrailingOrOversizedData(t *testing.T) {
	for name, suffix := range map[string]string{
		"second JSON value": "{}",
		"oversized":         strings.Repeat(" ", maxReceiptBytes),
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			body := `{"run":"test","pages":1}` + suffix
			if err := os.WriteFile(filepath.Join(dir, framework.ExportReceiptFile), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, _, _, err := readReceipt(dir); err == nil {
				t.Fatal("accepted invalid receipt")
			}
		})
	}
}

func TestExportRefusesAReceiptForAnotherRun(t *testing.T) {
	if testing.Short() {
		t.Skip("compiles and runs an app")
	}
	dir := t.TempDir()
	var code int
	out := clitest.CovT_capStdout(t, func() {
		code = clitest.CovT_capExit(t, func() {
			RunExport([]string{"--pkg", "./testdata/otherrunapp", dir})
		})
	})
	if code != 1 || strings.Contains(out, "Exported") {
		t.Fatalf("a receipt naming another run was accepted: exit %d\n%s", code, out)
	}
}

func TestClearReceiptRemovesAnEarlierRun(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, framework.ExportReceiptFile)
	if err := os.WriteFile(path, []byte(`{"run":"old"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := clearReceipt(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("an earlier run's receipt survived: %v", err)
	}
	if err := clearReceipt(dir); err != nil {
		t.Fatalf("no receipt to clear is not an error: %v", err)
	}
}

func TestReadReceiptIsBounded(t *testing.T) {
	dir := t.TempDir()
	body := `{"run":"` + strings.Repeat("a", maxReceiptBytes) + `","pages":1}`
	if err := os.WriteFile(filepath.Join(dir, framework.ExportReceiptFile), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := readReceipt(dir); err == nil {
		t.Fatal("a receipt larger than maxReceiptBytes was read whole")
	}
}

// fakeExport runs RunExport with app in place of the app's main, given
// the export directory and run id RunExport passed, and returns the exit
// code and combined output.
func fakeExport(t *testing.T, dir string, app func(dir, run string)) (int, string) {
	t.Helper()
	old := runApp
	t.Cleanup(func() { runApp = old })
	runApp = func(cmd *exec.Cmd) error {
		env := map[string]string{}
		for _, kv := range cmd.Env {
			if k, v, ok := strings.Cut(kv, "="); ok {
				env[k] = v
			}
		}
		app(env["GOFASTR_EXPORT"], env["GOFASTR_EXPORT_RUN"])
		return nil
	}
	var code int
	out := clitest.CovT_capOutput(t, func() {
		code = clitest.CovT_capExit(t, func() {
			RunExport([]string{"--pkg", "./testdata/noexportapp", dir})
		})
	})
	return code, out
}

func writeReceipt(t *testing.T, dir, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, framework.ExportReceiptFile), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestExportClearsAnEarlierReceiptBeforeTheAppRuns(t *testing.T) {
	dir := t.TempDir()
	writeReceipt(t, dir, `{"run":"old"}`)
	code, out := fakeExport(t, dir, func(dir, _ string) {
		if _, err := os.Stat(filepath.Join(dir, framework.ExportReceiptFile)); !os.IsNotExist(err) {
			t.Errorf("the earlier receipt was still there when the app started: %v", err)
		}
	})
	if code != 1 || !strings.Contains(out, "exited 0 but exported nothing") {
		t.Fatalf("an app that wrote no receipt after an earlier run: exit %d\n%s", code, out)
	}
}

func TestExportChecksTheRunTheReceiptNames(t *testing.T) {
	t.Run("another run", func(t *testing.T) {
		code, out := fakeExport(t, t.TempDir(), func(dir, _ string) {
			writeReceipt(t, dir, `{"run":"another-run","pages":3}`)
		})
		if code != 1 || !strings.Contains(out, "names another run") || strings.Contains(out, "Exported") {
			t.Fatalf("a receipt naming another run was accepted: exit %d\n%s", code, out)
		}
	})
	t.Run("this run", func(t *testing.T) {
		code, out := fakeExport(t, t.TempDir(), func(dir, run string) {
			writeReceipt(t, dir, `{"run":"`+run+`","pages":3}`)
		})
		if code != -1 || !strings.Contains(out, "Exported 3 page(s)") {
			t.Fatalf("the receipt for this run was refused: exit %d\n%s", code, out)
		}
	})
}
