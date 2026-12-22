package buildcmd

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
)

// Every switch flag parseBuildOptions accepts is in --help: --no-generate
// and --no-contracts were parsed but missing from the usage text.
func TestBuildUsageListsEveryFlag(t *testing.T) {
	usage := clitest.CovT_capStdout(t, printBuildUsage)
	for _, flag := range []string{"--no-generate", "--no-a11y", "--no-embed-check", "--no-contracts", "--allow-unverified-embeds"} {
		if _, err := parseBuildOptions([]string{flag}); err != nil {
			t.Fatalf("parseBuildOptions(%q) = %v", flag, err)
		}
		if !strings.Contains(usage, flag) {
			t.Errorf("build usage does not mention %s", flag)
		}
	}
}

func TestBuildTargetFlags(t *testing.T) {
	usage := clitest.CovT_capStdout(t, printBuildUsage)
	for _, c := range []struct {
		args   []string
		output string // empty when the flags are refused
	}{
		{[]string{"--target=browser"}, filepath.Join("dist", "browser")},
		{[]string{"--target", "cloudflare"}, filepath.Join("dist", "cloudflare")},
		{[]string{"--target=browser", "-o=site"}, "site"},
		{[]string{"--target=browser", "--env-file=app.env"}, filepath.Join("dist", "browser")},
		{[]string{"--target=cloudflare", "--check"}, filepath.Join("dist", "cloudflare")},
		{[]string{"--target=wasi"}, ""},
		{[]string{"--target="}, ""},
		{[]string{"--check"}, ""},
		{[]string{"--env-file=app.env"}, ""},
		{[]string{"--target=cloudflare", "--env-file=app.env"}, ""},
		{[]string{"--target=browser", "--check", "-o=site"}, ""},
		{[]string{"--target=browser", "--check", "--env-file=app.env"}, ""},
	} {
		opts, err := parseBuildOptions(c.args)
		if opts.output != c.output || (err == nil) != (c.output != "") {
			t.Errorf("parseBuildOptions(%q) writes to %q, %v, want %q", c.args, opts.output, err, c.output)
		}
		if name, _, _ := strings.Cut(c.args[0], "="); !strings.Contains(usage, name) {
			t.Errorf("build usage does not mention %s", name)
		}
	}
}

func TestBuildRejectsUnknownFlag(t *testing.T) {
	_, err := parseBuildOptions([]string{"--pgk", "./cmd/example"})
	if err == nil {
		t.Fatal("expected mistyped build flag to fail")
	}
	if !strings.Contains(err.Error(), "--pgk") {
		t.Fatalf("error %q does not identify unknown flag", err)
	}
}

func TestBuildRejectsUnexpectedPositionalArgument(t *testing.T) {
	_, err := parseBuildOptions([]string{"./cmd/example"})
	if err == nil {
		t.Fatal("expected positional build argument to fail")
	}
	if !strings.Contains(err.Error(), "./cmd/example") {
		t.Fatalf("error %q does not identify unexpected argument", err)
	}
}

func TestBuildRejectsOptionLikePackageValue(t *testing.T) {
	_, err := parseBuildOptions([]string{"--pkg=-toolexec=helper"})
	if err == nil {
		t.Fatal("expected option-like package value to fail")
	}
	if !strings.Contains(err.Error(), "--pkg") {
		t.Fatalf("error %q does not identify --pkg", err)
	}
}

func TestBuildRejectsEmptyFlagValues(t *testing.T) {
	for _, flag := range []string{"--pkg", "--output", "-o"} {
		for _, args := range [][]string{{flag + "="}, {flag, ""}, {flag + "=", flag + "=value"}} {
			if _, err := parseBuildOptions(args); err == nil || !strings.Contains(err.Error(), flag) {
				t.Errorf("parseBuildOptions(%q) = %v, want an error naming %s", args, err, flag)
			}
		}
	}
}

func TestBuildAcceptsSpacedOutputValues(t *testing.T) {
	for _, flag := range []string{"--output", "-o"} {
		opts, err := parseBuildOptions([]string{flag, "bin/app"})
		if err != nil || opts.output != "bin/app" {
			t.Errorf("parseBuildOptions(%s bin/app) output = %q, %v; want bin/app", flag, opts.output, err)
		}
	}
}

func TestBuildAcceptsNoEmbedCheckFlag(t *testing.T) {
	opts, err := parseBuildOptions([]string{"--no-embed-check"})
	if err != nil {
		t.Fatalf("expected --no-embed-check to parse, got: %v", err)
	}
	if !opts.noEmbedCheck {
		t.Fatal("expected noEmbedCheck=true after --no-embed-check")
	}
	// The other skip flags stay independent.
	if opts.noGenerate || opts.noA11y {
		t.Fatal("expected --no-embed-check to set only noEmbedCheck")
	}
}
