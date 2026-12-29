package main

import (
	"flag"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/outputtest"
)

func TestBenchRejectsUnknownApps(t *testing.T) {
	if selection := os.Getenv("GOFASTR_BENCH_TEST_APPS"); selection != "" {
		flag.CommandLine = flag.NewFlagSet("bench-resources", flag.ExitOnError)
		os.Args = []string{"bench-resources", "-apps=" + selection, "-out=" + os.Getenv("GOFASTR_BENCH_TEST_OUT")}
		main()
		return
	}
	for _, selection := range []string{"minmal", "minimal,crd", "minimal,", ",", " minimal,minimal "} {
		t.Run(selection, func(t *testing.T) {
			binary, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			command := exec.Command(binary, "-test.run=^TestBenchRejectsUnknownApps$")
			command.Env = append(os.Environ(), "GOFASTR_BENCH_TEST_APPS="+selection, "GOFASTR_BENCH_TEST_OUT="+t.TempDir(), "PATH=")
			output, err := command.CombinedOutput()
			if selection == " minimal,minimal " {
				if err != nil || strings.Count(string(output), "▶") != 1 {
					t.Fatalf("valid selection: exit=%v, output=%s", err, output)
				}
				return
			}
			if err == nil || !strings.Contains(string(output), "unknown app") || strings.Contains(string(output), "▶") {
				t.Fatalf("selection %q: exit=%v, output=%s; want unknown app refusal before any benchmark", selection, err, output)
			}
		})
	}
}

func TestPrintReportRowsServersFirstAndExplainsFailures(t *testing.T) {
	out := outputtest.Stdout(t, func() {
		printReport([]result{
			{App: "cmd-kiln", BinSizeBytes: 3 << 30, BuildWall: 1234 * time.Millisecond, BuildPeakRSS: 512},
			{App: "full", BuildErr: "build failed: a|b\nc"},
			{App: "crud", BinSizeBytes: 5 << 20, BuildWall: 2 * time.Second, BuildPeakRSS: 300 << 10, RuntimeErr: "did not become ready in 5s"},
			{App: "minimal", BinSizeBytes: 2048, BuildWall: time.Second, BuildPeakRSS: 1 << 20, IdleRSS: 10 << 20, LoadedRSS: 12 << 20, LoadRequests: 200, LoadDuration: 1500 * time.Microsecond},
		})
	})
	rows := []string{
		"| crud        | 5.0 MB | 2s | 300 KB | did not become ready in 5s | n/a | — |",
		"| full        | — | — | — | — | — | build failed: a\\|b c |",
		"| minimal     | 2 KB | 1s | 1.0 MB | 10.0 MB | 12.0 MB | 200 / 2ms |",
		"| cmd-kiln    | 3.00 GB | 1.23s | 512 B | n/a | n/a | — |",
	}
	if !strings.HasPrefix(out, "# bench-resources report\n\nPlatform: "+runtime.GOOS+"/"+runtime.GOARCH+", ") {
		t.Errorf("report header missing:\n%s", out)
	}
	if !strings.Contains(out, strings.Join(rows, "\n")+"\n\nNotes:\n") {
		t.Errorf("report rows wrong or out of order, want\n%s\ngot\n%s", strings.Join(rows, "\n"), out)
	}
}

func TestRunOneReportsFailuresInItsRow(t *testing.T) {
	t.Setenv("PATH", "")
	out := t.TempDir()
	r := runOne(appSpec{Name: "minimal", Package: "./benchmarks/apps/minimal", Port: 18080}, out, 1)
	if r.App != "minimal" || !strings.HasPrefix(r.BuildErr, "build failed: ") || r.BinSizeBytes != 0 || r.IdleRSS != 0 {
		t.Fatalf("build without a go toolchain: %+v", r)
	}
	runtimeRAM(&r, filepath.Join(out, "minimal"), appSpec{Name: "minimal", Port: 18080}, 1)
	if !strings.HasPrefix(r.RuntimeErr, "start: ") || r.LoadRequests != 0 {
		t.Fatalf("starting a binary that was never built: %+v", r)
	}
}

func TestWaitReadyAcceptsAnyNonServerError(t *testing.T) {
	for status, want := range map[int]bool{http.StatusOK: true, http.StatusNotFound: true, http.StatusInternalServerError: false} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }))
		deadline := time.Minute
		if !want {
			deadline = 20 * time.Millisecond
		}
		if got := waitReady(srv.URL, deadline); got != want {
			t.Errorf("status %d: waitReady = %v, want %v", status, got, want)
		}
		srv.Close()
	}
}
