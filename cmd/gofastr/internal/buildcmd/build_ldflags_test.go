package buildcmd

import (
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
)

func TestBuildLDFlagArgsPreservesGoFlagsAndPatterns(t *testing.T) {
	for _, tc := range []struct {
		name    string
		goflags string
		extra   string
		want    []string
	}{
		{"default", "", "", []string{"-ldflags=-s -w"}},
		{"other goflags only", "-mod=mod -tags=fts5", "", []string{"-ldflags=-s -w"}},
		{"unquoted ldflags", "-mod=mod -ldflags=-X=main.ver=1.0", "", []string{"-ldflags=-s -w -X=main.ver=1.0"}},
		{"double-dash ldflags", "--ldflags=-X=main.ver=1.0", "", []string{"-ldflags=-s -w -X=main.ver=1.0"}},
		{"double-quoted whole field", `"-ldflags=-X main.ver=1.0 -X main.env=prod"`, "", []string{"-ldflags=-s -w -X main.ver=1.0 -X main.env=prod"}},
		{"single-quoted whole field", `'-ldflags=-X main.ver=1.0'`, "", []string{"-ldflags=-s -w -X main.ver=1.0"}},
		{"quoted value after equals", `-ldflags="-X main.ver=1.0"`, "", []string{"-ldflags=-s -w -X main.ver=1.0"}},
		{"single-quoted value after equals", `-ldflags='-X main.ver=1.0'`, "", []string{"-ldflags=-s -w -X main.ver=1.0"}},
		{"embedded apostrophe in unquoted value", `-ldflags=-X=main.who=O'Reilly -mod=mod`, "", []string{"-ldflags=-s -w -X=main.who=O'Reilly"}},
		{"inner quotes preserved", `"-ldflags=-X 'main.msg=hello world'"`, "", []string{"-ldflags=-s -w -X 'main.msg=hello world'"}},
		{"last goflags ldflags wins", `-ldflags=-X=main.ver=old -ldflags=-X=main.ver=new`, "", []string{"-ldflags=-s -w -X=main.ver=new"}},
		{"empty goflags ldflags", `-ldflags=`, "", []string{"-ldflags=-s -w"}},
		{"extra cli ldflags only", "", "-X main.commit=abc", []string{"-ldflags=-s -w -X main.commit=abc"}},
		{"goflags and extra cli ldflags merged in order", `"-ldflags=-X main.ver=1.0"`, "-X main.commit=abc", []string{"-ldflags=-s -w -X main.ver=1.0 -X main.commit=abc"}},
		{"all pattern in goflags", `-ldflags=all=-X=main.version=1.0`, "", []string{"-ldflags=all=-s -w -X=main.version=1.0"}},
		{"all pattern with cli extra", `"-ldflags=all=-X main.version=1.0"`, "-X main.commit=abc", []string{"-ldflags=all=-s -w -X main.version=1.0 -X main.commit=abc"}},
		{"package pattern in goflags", `-ldflags=example.com/pkg=-X=main.version=1.0`, "", []string{"-ldflags=-s -w", "-ldflags=example.com/pkg=-s -w -X=main.version=1.0"}},
		{"package pattern with cli extra", `-ldflags=example.com/pkg=-X=main.version=1.0`, "-X main.commit=abc", []string{"-ldflags=-s -w -X main.commit=abc", "-ldflags=example.com/pkg=-s -w -X=main.version=1.0 -X main.commit=abc"}},
		{"multiple patterns preserve order", `"-ldflags=all=-X main.a=1" "-ldflags=example.com/pkg=-X main.b=2"`, "", []string{"-ldflags=all=-s -w -X main.a=1", "-ldflags=example.com/pkg=-s -w -X main.b=2"}},
		{"pattern qualified cli extra", "", `all=-X main.commit=abc`, []string{"-ldflags=all=-s -w -X main.commit=abc"}},
		{"package pattern cli extra", "", `example.com/pkg=-X main.commit=abc`, []string{"-ldflags=-s -w", "-ldflags=example.com/pkg=-s -w -X main.commit=abc"}},
		{"matching pattern cli extra merges", `-ldflags=all=-X=main.ver=1.0`, `all=-X main.commit=abc`, []string{"-ldflags=all=-s -w -X=main.ver=1.0 -X main.commit=abc"}},
		{"unscoped goflags plus all cli extra", `-ldflags=-X=main.version=prod`, `all=-X=main.commit=abc`, []string{"-ldflags=all=-s -w -X=main.commit=abc", "-ldflags=-s -w -X=main.version=prod -X=main.commit=abc"}},
		{"package pattern goflags plus all cli extra", `-ldflags=example.com/pkg=-X=main.version=prod`, `all=-X=main.commit=abc`, []string{"-ldflags=all=-s -w -X=main.commit=abc", "-ldflags=example.com/pkg=-s -w -X=main.version=prod -X=main.commit=abc"}},
		{"unscoped goflags plus package cli extra", `-ldflags=-X=main.version=prod`, `example.com/pkg=-X=main.commit=abc`, []string{"-ldflags=-s -w -X=main.version=prod", "-ldflags=example.com/pkg=-s -w -X=main.version=prod -X=main.commit=abc"}},
		{"all goflags plus package cli extra", `-ldflags=all=-X=main.version=prod`, `example.com/pkg=-X=main.commit=abc`, []string{"-ldflags=all=-s -w -X=main.version=prod", "-ldflags=example.com/pkg=-s -w -X=main.version=prod -X=main.commit=abc"}},
		{"main pattern goflags not inherited by package cli extra", `-ldflags=main=-X=main.version=prod`, `example.com/pkg=-X=main.commit=abc`, []string{"-ldflags=-s -w", "-ldflags=main=-s -w -X=main.version=prod", "-ldflags=example.com/pkg=-s -w -X=main.commit=abc"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := buildLDFlagArgs(tc.goflags, tc.extra); !slices.Equal(got, tc.want) {
				t.Errorf("buildLDFlagArgs(%q, %q) = %q, want %q", tc.goflags, tc.extra, got, tc.want)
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

	for _, tc := range []struct {
		name    string
		goflags string
		extra   string
		want    string
	}{
		{"unscoped", `"-ldflags=-X main.version=2.3.4"`, "-X main.commit=deadbeef", "2.3.4:deadbeef"},
		{"all pattern", `-ldflags=all=-X=main.version=3.4.5`, "-X main.commit=cafe", "3.4.5:cafe"},
		{"unscoped goflags plus all cli", `-ldflags=-X=main.version=prod`, "all=-X=main.commit=abc", "prod:abc"},
		{"unscoped goflags plus matching pkg cli", `-ldflags=-X=main.version=prod`, "ldflagstest=-X=main.commit=def", "prod:def"},
		{"matching pkg pattern", `-ldflags=ldflagstest=-X=main.version=4.5.6`, "", "4.5.6:none"},
		{"main selector is an import path, not the package clause", `-ldflags=main=-X=main.version=prod`, "ldflagstest=-X=main.commit=abc", "dev:abc"},
		{"other pkg pattern", `-ldflags=example.com/other=-X=main.version=9.9.9`, "-X main.commit=abcd", "dev:abcd"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GOFLAGS", tc.goflags)
			output := clitest.TestExecutablePath(filepath.Join(t.TempDir(), "app"))
			args := []string{"--no-generate", "--no-a11y", "--no-embed-check", "--no-contracts", "-o=" + output}
			if tc.extra != "" {
				args = append(args, "--ldflags="+tc.extra)
			}
			code := clitest.CovT_capExit(t, func() { RunBuild(args) })
			if code != -1 {
				t.Fatalf("RunBuild exited %d", code)
			}
			out, err := exec.Command(output).Output()
			if err != nil {
				t.Fatalf("run built binary: %v", err)
			}
			if string(out) != tc.want {
				t.Fatalf("binary output = %q, want %q", out, tc.want)
			}
		})
	}
}
