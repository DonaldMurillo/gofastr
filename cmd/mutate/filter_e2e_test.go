package main

import (
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestFilterNeedsGuard(t *testing.T) {
	if filter := os.Getenv("GOFASTR_MUTATE_TEST_FILTER"); filter != "" {
		flag.CommandLine = flag.NewFlagSet("mutate", flag.ExitOnError)
		os.Args = append(append([]string{"mutate"}, strings.Fields(filter)...), ".")
		os.Exit(run())
	}
	fixture := writeFilterFixture(t)
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, filter := range []string{"-file guadr.go", "-file uard.go", "-file guard.go -line 300", "-line 300", "-line 300,301", "-file guard.go -line 3", "-file guard.go -line 3,300"} {
		t.Run(filter, func(t *testing.T) {
			command := exec.Command(binary, "-test.run=^TestFilterNeedsGuard$")
			command.Dir = fixture
			command.Env = append(os.Environ(), "GOWORK=off", "GOFASTR_MUTATE_TEST_FILTER="+filter)
			output, err := command.CombinedOutput()
			checkFilterRun(t, filter, string(output), err)
		})
	}
}

func writeFilterFixture(t *testing.T) string {
	t.Helper()
	fixture := t.TempDir()
	for name, content := range map[string]string{
		"go.mod":        "module example.com/guards\n\ngo 1.27\n",
		"guard.go":      "package guards\nfunc choose(value int) int {\nif value > 0 { return 1 }; return 0\n}\n",
		"guard_test.go": "package guards\nimport \"testing\"\nfunc TestChoose(t *testing.T) { if choose(1) != 1 || choose(-1) != 0 { t.Fatal(\"wrong branch\") } }\n",
		"aguard.go":     "package guards\nfunc other(value int) int {\nif value > 9 { return 1 }; return 0\n}\n",
	} {
		if err := os.WriteFile(filepath.Join(fixture, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return fixture
}

func checkFilterRun(t *testing.T, filter, output string, err error) {
	t.Helper()
	if filter == "-file guard.go -line 3" || filter == "-file guard.go -line 3,300" {
		if err != nil || !strings.Contains(output, "2 caught") {
			t.Fatalf("matching filter: %v\n%s", err, output)
		}
		return
	}
	if err == nil || !strings.Contains(output, "no guards matched") || !strings.Contains(output, "300") && !strings.Contains(output, "uard") {
		t.Fatalf("empty filter selection: %v\n%s; want a refusal naming the filter", err, output)
	}
}
