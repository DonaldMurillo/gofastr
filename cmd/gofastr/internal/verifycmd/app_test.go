package verifycmd

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/contracts"
	"github.com/DonaldMurillo/gofastr/framework/localrun"
	"github.com/DonaldMurillo/gofastr/framework/semcov"
)

func TestFullAppSelectsOnlyRunnableRoots(t *testing.T) {
	t.Setenv("GOFASTR_VERIFY_CHILD", "")
	dir := t.TempDir()
	check := func(want bool) {
		t.Helper()
		p, err := contracts.NewPass(dir, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := (verifyOptions{}).fullApp(p); got != want {
			t.Fatalf("full app = %v, want %v", got, want)
		}
		for _, o := range []verifyOptions{{changed: true}, {noVet: true}, {rules: []string{"GOFASTR1101"}}, {fix: true}, {baselineWrite: true}} {
			if o.fullApp(p) {
				t.Fatalf("unexpected execution for %+v", o)
			}
		}
	}
	check(false)
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\nfunc main() {}"), 0600); err != nil {
		t.Fatal(err)
	}
	check(true)
	t.Setenv("GOFASTR_VERIFY_CHILD", "1")
	check(false)
}

func TestRunningAppRequiresLocalDevAndSameDirectory(t *testing.T) {
	dir := t.TempDir()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	base := "http://" + listener.Addr().String()
	runs := []localrun.Record{
		{Dir: dir, Dev: true, URL: "https://example.org"},
		{Dir: dir, URL: base},
		{Dir: t.TempDir(), Dev: true, URL: base},
		{Dir: dir, Dev: true, URL: base},
	}
	if got := runningApp(dir, runs); got != runs[3].URL {
		t.Fatalf("wrong server %s", got)
	}
	if got := runningApp(dir, runs[:3]); got != "" {
		t.Fatalf("unexpected server %s", got)
	}
	_ = listener.Close()
	if got := runningApp(dir, runs); got != "" {
		t.Fatalf("used dead listener %s", got)
	}
}

func TestAppTestsRefreshEvidenceAndPropagateFailures(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("GOFASTR_SEMANTIC_COVERAGE_DIR", dir)
	t.Setenv("GOWORK", "off")
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module example.org/sample\ngo 1.24\n")
	write("main.go", "package main\nfunc main(){}")
	if err := os.Mkdir(filepath.Join(dir, ".gofastr"), 0700); err != nil {
		t.Fatal(err)
	}
	write(semcov.FileName, `{"version":1,"routes":{"/removed":["GET"]}}`)
	if err := runAppTests(dir); err != nil {
		t.Fatal(err)
	}
	if m, err := semcov.Read(dir); err != nil || len(m.Routes) != 0 {
		t.Fatalf("old test credited %v, %v", m, err)
	}
	write("main_test.go", `package main
import "testing"
func TestFail(t *testing.T){t.Fatal("denial should return 403")}`)
	if err := runAppTests(dir); err == nil || !strings.Contains(err.Error(), "denial should return 403") {
		t.Fatalf("lost failed test: %v", err)
	}
}
