package buildcmd

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
)

func TestMergeBuildLDFlagsPreservesGoFlags(t *testing.T) {
	for _, tc := range []struct {
		name    string
		goflags string
		extra   string
		want    string
	}{
		{"default", "", "", "-s -w"},
		{"other goflags only", "-mod=mod -tags=fts5", "", "-s -w"},
		{"unquoted ldflags", "-mod=mod -ldflags=-X=main.ver=1.0", "", "-s -w -X=main.ver=1.0"},
		{"double-dash ldflags", "--ldflags=-X=main.ver=1.0", "", "-s -w -X=main.ver=1.0"},
		{"double-quoted whole field", `"-ldflags=-X main.ver=1.0 -X main.env=prod"`, "", "-s -w -X main.ver=1.0 -X main.env=prod"},
		{"single-quoted whole field", `'-ldflags=-X main.ver=1.0'`, "", "-s -w -X main.ver=1.0"},
		{"quoted value after equals", `-ldflags="-X main.ver=1.0"`, "", "-s -w -X main.ver=1.0"},
		{"single-quoted value after equals", `-ldflags='-X main.ver=1.0'`, "", "-s -w -X main.ver=1.0"},
		{"embedded apostrophe in unquoted value", `-ldflags=-X=main.who=O'Reilly -mod=mod`, "", "-s -w -X=main.who=O'Reilly"},
		{"inner quotes preserved", `"-ldflags=-X 'main.msg=hello world'"`, "", "-s -w -X 'main.msg=hello world'"},
		{"last goflags ldflags wins", `-ldflags=-X=main.ver=old -ldflags=-X=main.ver=new`, "", "-s -w -X=main.ver=new"},
		{"empty goflags ldflags", `-ldflags=`, "", "-s -w"},
		{"extra cli ldflags only", "", "-X main.commit=abc", "-s -w -X main.commit=abc"},
		{"goflags and extra cli ldflags merged in order", `"-ldflags=-X main.ver=1.0"`, "-X main.commit=abc", "-s -w -X main.ver=1.0 -X main.commit=abc"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := mergeBuildLDFlags(tc.goflags, tc.extra); got != tc.want {
				t.Errorf("mergeBuildLDFlags(%q, %q) = %q, want %q", tc.goflags, tc.extra, got, tc.want)
			}
		})
	}
}

func TestBuildUsageMentionsTrimpathAndLDFlags(t *testing.T) {
	usage := clitest.CovT_capStdout(t, printBuildUsage)
	for _, want := range []string{`-trimpath -ldflags="-s -w"`, "--ldflags"} {
		if !strings.Contains(usage, want) {
			t.Errorf("build usage does not mention %s", want)
		}
	}
	opts, err := parseBuildOptions([]string{"--ldflags=-X main.v=1"})
	if err != nil || opts.ldflags != "-X main.v=1" {
		t.Fatalf("parseBuildOptions(--ldflags) = %+v, %v", opts, err)
	}
	if _, err := parseBuildOptions([]string{"--target=browser", "--ldflags=-X main.v=1"}); err == nil {
		t.Fatal("expected --ldflags with --target to fail")
	}
}

func TestRunBuildPreservesGoFlagsLDFlags(t *testing.T) {
	dir := t.TempDir()
	clitest.WriteFileAll(t, filepath.Join(dir, "go.mod"), "module ldflagstest\n\ngo 1.21\n")
	clitest.WriteFileAll(t, filepath.Join(dir, "main.go"),
		"package main\n\nimport \"fmt\"\n\nvar version = \"dev\"\nvar commit = \"none\"\n\nfunc main() { fmt.Printf(\"%s:%s\", version, commit) }\n")
	clitest.CovT_chdir(t, dir)
	t.Setenv("GOFLAGS", `"-ldflags=-X main.version=2.3.4"`)

	output := clitest.TestExecutablePath(filepath.Join(dir, "app"))
	code := clitest.CovT_capExit(t, func() {
		RunBuild([]string{"--no-generate", "--no-a11y", "--no-embed-check", "--no-contracts", "--ldflags=-X main.commit=deadbeef", "-o=" + output})
	})
	if code != -1 {
		t.Fatalf("RunBuild exited %d", code)
	}
	out, err := exec.Command(output).Output()
	if err != nil {
		t.Fatalf("run built binary: %v", err)
	}
	if string(out) != "2.3.4:deadbeef" {
		t.Fatalf("binary output = %q, want 2.3.4:deadbeef", out)
	}
}
