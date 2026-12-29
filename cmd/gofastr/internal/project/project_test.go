package project

import (
	"context"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/core/settings"
)

func TestIsGoIdentifier(t *testing.T) {
	good := []string{"_x", "Foo", "bar9", "A_b2"}
	for _, s := range good {
		if !IsGoIdentifier(s) {
			t.Errorf("isGoIdentifier(%q) = false, want true", s)
		}
	}
	bad := []string{"", "9x", "a-b", "a b", "a.b"}
	for _, s := range bad {
		if IsGoIdentifier(s) {
			t.Errorf("isGoIdentifier(%q) = true, want false", s)
		}
	}
}

func TestNormalizeFrameworkVersion(t *testing.T) {
	for _, tc := range []struct {
		in, want string
	}{
		{"0.39.1", "v0.39.1"},
		{"v0.39.1", "v0.39.1"},
		{"dev", ""},
		{"(devel)", ""},
		{"not-a-version", ""},
	} {
		if got := normalizeFrameworkVersion(tc.in); got != tc.want {
			t.Errorf("normalizeFrameworkVersion(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestFirstGoPackageNameSkipsIgnoredFilesAndReadsUnfinishedClause(t *testing.T) {
	dir := t.TempDir()
	for _, input := range [][2]string{
		{".old.go", "package hidden\n"},
		{"_old.go", "package ignored\n"},
		{"app.go", "package app\nfunc unfinished(\n"},
	} {
		if err := os.WriteFile(filepath.Join(dir, input[0]), []byte(input[1]), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got, ok, err := FirstGoPackageName(dir, "")
	if err != nil || !ok || got != "app" {
		t.Fatalf("package %q, found %v, error %v; want app", got, ok, err)
	}
}

func TestIsReleaseTag(t *testing.T) {
	for v, want := range map[string]bool{
		"v1.2.3":                               true,
		"v0.95.0":                              true,
		"v1.2":                                 false,
		"dev":                                  false,
		"v1.2.3+dirty":                         false,
		"v0.0.0-20260101120000-abcdefabcdef":   false,
		"v1.2.4-0.20260101120000-abcdefabcdef": false,
		"":                                     false,
	} {
		if got := IsReleaseTag(v); got != want {
			t.Errorf("IsReleaseTag(%q) = %v, want %v", v, got, want)
		}
	}
}

func TestCanonicalDBDriver(t *testing.T) {
	for in, want := range map[string]string{
		"sqlite":     "sqlite3",
		"SQLite3":    "sqlite3",
		" postgres ": "postgres",
		"PostgreSQL": "postgres",
		"mysql":      "mysql",
		"MySQL":      "mysql",
		" mssql ":    "mssql",
		" MSSQL ":    "MSSQL",
		"":           "",
	} {
		if got := CanonicalDBDriver(in); got != want {
			t.Errorf("CanonicalDBDriver(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestUnmountedBehindNeedsTwoReleases(t *testing.T) {
	if !UnmountedBehind("v0.90.0", "v0.95.0") {
		t.Error("UnmountedBehind(v0.90.0, v0.95.0) = false, want true")
	}
	for _, pair := range [][2]string{
		{"v0.95.0", "v0.95.0"},
		{"v0.96.0", "v0.95.0"},
		{"dev", "v0.95.0"},
		{"v0.90.0", "dev"},
		{"v0.0.0-20260101120000-abcdefabcdef", "v0.95.0"},
	} {
		if UnmountedBehind(pair[0], pair[1]) {
			t.Errorf("UnmountedBehind(%q, %q) = true, want false", pair[0], pair[1])
		}
	}
}

func TestUnmountedSettingsWithNoFileNamesTheRootFile(t *testing.T) {
	root := t.TempDir()
	path, entries, err := UnmountedSettings(root)
	if err != nil || entries != nil {
		t.Fatalf("UnmountedSettings on an empty dir = %v, %v; want no entries and no error", entries, err)
	}
	if want := filepath.Join(root, settings.FileName); path != want {
		t.Fatalf("path = %q, want %q", path, want)
	}
}

func TestBuildTargetFromSymlink(t *testing.T) {
	dir := t.TempDir()
	for name, body := range map[string]string{"go.mod": "module example.com/app\n\ngo 1.24\n", "main.go": "package main\nfunc main(){}"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(dir, alias); err != nil {
		t.Skip(err)
	}
	t.Chdir(alias)
	t.Setenv("PWD", alias)
	want, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := BuildTargetDir(context.Background(), "."); err != nil || got != want {
		t.Fatalf("build target %q, want %q: %v", got, want, err)
	}
}

func TestValidateBuildTargetWantsPackageMain(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module example.com/lib\n\ngo 1.24\n")
	write("lib.go", "package lib\n")
	t.Chdir(dir)
	err := ValidateBuildTarget(context.Background(), ".")
	if err == nil || !strings.Contains(err.Error(), `"lib"`) {
		t.Fatalf("ValidateBuildTarget on package lib = %v; want an error naming lib", err)
	}
	write("lib.go", "package main\n\nfunc main() {}\n")
	if _, err := BuildTargetDir(context.Background(), "./lib.go"); err == nil {
		t.Fatal("single-file build shares identity with the whole package")
	}
	if err := ValidateBuildTarget(context.Background(), "."); err != nil {
		t.Fatalf("ValidateBuildTarget on package main = %v", err)
	}
}

func stubReadBuildInfo(t *testing.T, info *debug.BuildInfo) {
	t.Helper()
	old := ReadBuildInfo
	ReadBuildInfo = func() (*debug.BuildInfo, bool) { return info, info != nil }
	t.Cleanup(func() { ReadBuildInfo = old })
}

func TestCliVersionReadsOnlyTheGofastrModule(t *testing.T) {
	withCLIVersion(t, "dev")
	for main, want := range map[string]string{
		GofastrModule:                  "v0.87.0",
		GofastrModule + "/cmd/gofastr": "v0.87.0",
		GofastrModule + "X":            "dev",
		GofastrModule + "/framework":   "dev",
		"example.com/app":              "dev",
	} {
		stubReadBuildInfo(t, &debug.BuildInfo{Main: debug.Module{Path: main, Version: "v0.87.0"}})
		if got := CliVersion(); got != want {
			t.Errorf("CliVersion() with main module %q = %q, want %q", main, got, want)
		}
	}
}

func TestInstalledFrameworkVersionIsEmptyForADevBuild(t *testing.T) {
	withCLIVersion(t, "dev")
	stubReadBuildInfo(t, &debug.BuildInfo{Main: debug.Module{Path: GofastrModule, Version: "(devel)"}})
	if got := InstalledFrameworkVersion(); got != "" {
		t.Fatalf("InstalledFrameworkVersion() = %q for a dev build, want empty", got)
	}
	// A go build from a checkout stamps the VCS state: "+dirty" for
	// uncommitted changes, a pseudo-version for a commit past a tag. Neither
	// is a version go mod tidy can be sure to fetch, so init must not pin it.
	checkout := []debug.BuildSetting{{Key: "vcs.revision", Value: "abcdefabcdef0123"}}
	for _, stamped := range []string{"v0.101.0+dirty", "v0.101.1-0.20261217120000-abcdefabcdef", "v0.101.1-0.20261217120000-abcdefabcdef+dirty"} {
		stubReadBuildInfo(t, &debug.BuildInfo{Main: debug.Module{Path: GofastrModule, Version: stamped}, Settings: checkout})
		if got := InstalledFrameworkVersion(); got != "" {
			t.Errorf("InstalledFrameworkVersion() = %q for a checkout build stamped %q, want empty", got, stamped)
		}
	}
	// go install module@main builds from the module cache, with no VCS
	// settings; its pseudo-version names a published commit.
	const published = "v0.101.1-0.20261217120000-abcdefabcdef"
	stubReadBuildInfo(t, &debug.BuildInfo{Main: debug.Module{Path: GofastrModule, Version: published}})
	if got := InstalledFrameworkVersion(); got != published {
		t.Errorf("InstalledFrameworkVersion() = %q from go install @main, want %q", got, published)
	}
	stubReadBuildInfo(t, &debug.BuildInfo{Main: debug.Module{Path: GofastrModule, Version: "v0.87.0"}})
	if got := InstalledFrameworkVersion(); got != "v0.87.0" {
		t.Fatalf("InstalledFrameworkVersion() = %q from go install build info, want v0.87.0", got)
	}
	withCLIVersion(t, "0.88.1")
	if got := InstalledFrameworkVersion(); got != "v0.88.1" {
		t.Fatalf("InstalledFrameworkVersion() = %q with ldflags 0.88.1, want v0.88.1", got)
	}
}

func TestVersionLinePrintsCommitTimeOnlyWithoutABuildDate(t *testing.T) {
	withCLIVersion(t, "v1.0.0")
	stubReadBuildInfo(t, &debug.BuildInfo{Settings: []debug.BuildSetting{
		{Key: "vcs.revision", Value: "0123456789abcdef0123"},
		{Key: "vcs.time", Value: "2026-01-02T03:04:05Z"},
	}})
	oldCommit, oldDate := cli.Commit, cli.BuildDate
	t.Cleanup(func() { cli.Commit, cli.BuildDate = oldCommit, oldDate })
	cli.Commit, cli.BuildDate = "none", "unknown"
	if got, want := VersionLine(), "GoFastr v1.0.0 (commit: 0123456789ab, committed: 2026-01-02T03:04:05Z)"; got != want {
		t.Fatalf("VersionLine() = %q, want %q", got, want)
	}
	cli.Commit, cli.BuildDate = "feedface", "2026-02-03"
	if got, want := VersionLine(), "GoFastr v1.0.0 (commit: feedface, built: 2026-02-03)"; got != want {
		t.Fatalf("VersionLine() = %q, want %q", got, want)
	}
}

// Registry parsing and validation live in internal/upgrade
// (registry_test.go): the embedded file and the refusal table. The
// version helpers are tested in internal/semver (semver_test.go). What
// stays here is the CLI: go.mod reading, argument parsing, and the
// renderer.

func TestGoModGofastrVersion(t *testing.T) {
	dir := t.TempDir()
	clitest.WriteFileAll(t, filepath.Join(dir, "go.mod"), `module example.com/app

go 1.26

require (
	github.com/DonaldMurillo/gofastr v0.21.0
	github.com/other/dep v1.2.3
)
`)
	v, replaced, err := GoModGofastrVersion(dir)
	if err != nil {
		t.Fatalf("goModGofastrVersion: %v", err)
	}
	if v != "v0.21.0" || replaced {
		t.Errorf("got v=%q replaced=%v", v, replaced)
	}
}

func TestGoModGofastrVersionReplaceDirective(t *testing.T) {
	dir := t.TempDir()
	clitest.WriteFileAll(t, filepath.Join(dir, "go.mod"), `module example.com/app

go 1.26

require github.com/DonaldMurillo/gofastr v0.21.0

replace github.com/DonaldMurillo/gofastr => ../gofastr
`)
	v, replaced, err := GoModGofastrVersion(dir)
	if err != nil {
		t.Fatalf("goModGofastrVersion: %v", err)
	}
	if v != "v0.21.0" || !replaced {
		t.Errorf("got v=%q replaced=%v, want v0.21.0 + replaced", v, replaced)
	}
}

func TestGoModGofastrVersionBlockReplace(t *testing.T) {
	dir := t.TempDir()
	clitest.WriteFileAll(t, filepath.Join(dir, "go.mod"), `module example.com/app

go 1.26

require github.com/DonaldMurillo/gofastr v0.21.0

replace (
	github.com/DonaldMurillo/gofastr => ../gofastr
	github.com/other/dep => ../dep
)
`)
	v, replaced, err := GoModGofastrVersion(dir)
	if err != nil {
		t.Fatalf("goModGofastrVersion: %v", err)
	}
	if v != "v0.21.0" || !replaced {
		t.Errorf("block-form replace must be detected: v=%q replaced=%v", v, replaced)
	}
}

// Only a require names the current version: a gofastr line inside an
// exclude (or retract) block is not one.
func TestGoModVersionIgnoresExcludeBlock(t *testing.T) {
	dir := t.TempDir()
	clitest.WriteFileAll(t, filepath.Join(dir, "go.mod"), `module example.com/app

go 1.27

require github.com/DonaldMurillo/gofastr v0.80.0

exclude (
	github.com/DonaldMurillo/gofastr v0.85.1
)
`)
	v, replaced, err := GoModGofastrVersion(dir)
	if err != nil {
		t.Fatalf("goModGofastrVersion: %v", err)
	}
	if v != "v0.80.0" || replaced {
		t.Errorf("got v=%q replaced=%v, want v0.80.0 from the require", v, replaced)
	}
}

func writeGoMod(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(dir, "internal", "app")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	return sub
}

func withCLIVersion(t *testing.T, v string) {
	t.Helper()
	old := cli.Version
	cli.Version = v
	t.Cleanup(func() { cli.Version = old })
}

func TestVersionMismatchWarns(t *testing.T) {
	withCLIVersion(t, "v0.94.1")
	t.Setenv(EnvNoVersionCheck, "")
	dir := writeGoMod(t, "module example.com/app\n\ngo 1.24\n\nrequire github.com/DonaldMurillo/gofastr v0.95.0\n")
	got := VersionMismatch(dir)
	if !strings.Contains(got, "v0.95.0") || !strings.Contains(got, "v0.94.1") || !strings.Contains(got, "go install github.com/DonaldMurillo/gofastr/cmd/gofastr@v0.95.0") {
		t.Fatalf("VersionMismatch = %q; want both versions and the install command", got)
	}
}

func TestVersionMismatchQuiet(t *testing.T) {
	t.Setenv(EnvNoVersionCheck, "")
	same := writeGoMod(t, "module example.com/app\n\nrequire github.com/DonaldMurillo/gofastr v0.95.0\n")
	// The replaced module asks for another version, so only the replace
	// rule can keep this quiet.
	replaced := writeGoMod(t, "module example.com/app\n\nrequire github.com/DonaldMurillo/gofastr v0.90.0\n\nreplace github.com/DonaldMurillo/gofastr => ../gofastr\n")
	other := writeGoMod(t, "module example.com/app\n\nrequire example.com/x v1.0.0\n")
	self := writeGoMod(t, "module github.com/DonaldMurillo/gofastr\n")
	submodule := writeGoMod(t, "module github.com/DonaldMurillo/gofastr/sqlite\n\nrequire github.com/DonaldMurillo/gofastr v0.90.0\n")

	withCLIVersion(t, "v0.95.0")
	for name, dir := range map[string]string{"same version": same, "replace": replaced, "no gofastr": other, "the framework itself": self, "a framework submodule": submodule} {
		if got := VersionMismatch(dir); got != "" {
			t.Errorf("%s: VersionMismatch = %q; want quiet", name, got)
		}
	}
	withCLIVersion(t, "dev")
	if got := VersionMismatch(same); got != "" {
		t.Errorf("dev CLI: VersionMismatch = %q; want quiet", got)
	}
	withCLIVersion(t, "v0.94.1")
	t.Setenv(EnvNoVersionCheck, "1")
	if got := VersionMismatch(same); got != "" {
		t.Errorf("opted out: VersionMismatch = %q; want quiet", got)
	}
}

func TestValidWindowsFileName(t *testing.T) {
	for _, bad := range []string{
		"bad<name", "bad>name", "bad:name", `bad"name`, "bad|name",
		"bad?name", "bad*name", "bad/name", `bad\name`, "bad\nname",
		"NUL.foo", "NUL .txt", "con.txt", "COM1.exe", "LPT9.log",
		"PRN", "aux.exe", "CONIN$", "conout$.txt",
		"COM¹", "COM².txt", "COM³.exe", "LPT¹", "LPT².log", "LPT³",
		"name.", "name ", ".", "..",
	} {
		if ValidWindowsFileName(bad) {
			t.Errorf("ValidWindowsFileName(%q) = true, want false", bad)
		}
	}
	for _, good := range []string{"notes", "Notes & Co", "COM10", "LPT0", "ordinary.exe", ".NET Notes", ".notes", ".exe"} {
		if !ValidWindowsFileName(good) {
			t.Errorf("ValidWindowsFileName(%q) = false, want true", good)
		}
	}
}
