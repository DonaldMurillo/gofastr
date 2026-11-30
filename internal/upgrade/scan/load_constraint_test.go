package scan

import (
	"runtime"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/upgrade"
)

// Legacy "// +build" lines are each a constraint, ANDed together.
func TestSolveLegacyPlusBuildLinesAreANDed(t *testing.T) {
	cfg, err := solveFileConfig([]byte("// +build windows\n// +build 386\n\npackage main\n"), "x.go")
	if err != nil || cfg.goos != "windows" || cfg.goarch != "386" {
		t.Fatalf("got %+v err=%v, want windows/386", cfg, err)
	}
}

// A _GOOS suffix constrains a test file too.
func TestFileOSArchReadsTestFileSuffix(t *testing.T) {
	for _, c := range []struct{ name, goos, goarch string }{
		{"x_windows_test.go", "windows", ""},
		{"x_linux_arm64_test.go", "linux", "arm64"},
		{"x_test.go", "", ""},
	} {
		if goos, goarch := fileOSArch(c.name); goos != c.goos || goarch != c.goarch {
			t.Errorf("fileOSArch(%q) = %s/%s, want %s/%s", c.name, goos, goarch, c.goos, c.goarch)
		}
	}
}

// A package whose every file targets another platform is still scanned.
func TestScanFullyConstrainedPackageHit(t *testing.T) {
	other := "windows"
	if runtime.GOOS == "windows" {
		other = "linux"
	}
	src := "//go:build " + other + "\n\npackage only\n\nimport \"example.com/kit/ui\"\n\nvar _ = ui.SiteHeader(\"o\")\n"
	n := &upgrade.Note{Find: upgrade.Find{Uses: []upgrade.Symbol{siteHeaderSym}}}
	res := mustRun(t, newWorkspace(t, defaultKit, map[string]string{
		"main.go":          plainMain(),
		"only/only.go":     src,
		"only/_ignored.go": src,
	}), n)
	wantHits(t, res, n, hitAt(src, "SiteHeader", "only/only.go", siteHeaderSym.String()))
	if len(res.Unscanned) != 0 {
		t.Errorf("Unscanned = %v, want none", res.Unscanned)
	}
}
