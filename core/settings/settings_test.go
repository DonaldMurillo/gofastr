package settings

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/bom"
)

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func mustRead(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func assertAbsent(t *testing.T, path, msg string) {
	t.Helper()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("%s: %v", msg, err)
	}
}

func mustLoad(t *testing.T, path string) File {
	t.Helper()
	f, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func authCopy() Unmounted {
	return Unmounted{
		Source:  "github.com/DonaldMurillo/gofastr/battery/auth",
		Version: "v0.91.0",
		Path:    "unmounted/battery/auth",
		Date:    "2026-10-19",
	}
}

func TestFindWalksUpToProjectRoot(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "go.mod"), "module example.com/app\n")
	writeFile(t, filepath.Join(root, FileName), "codegen:\n  output: gen\n")
	f, ok, err := Find(filepath.Join(root, "a", "b"), "codegen")
	if err != nil || !ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	if f.Section("codegen") == nil || f.Section("contracts") != nil {
		t.Fatalf("sections: codegen=%v contracts=%v", f.Section("codegen"), f.Section("contracts"))
	}
	if f.Dir != root {
		t.Fatalf("dir = %s, want %s", f.Dir, root)
	}
}

func TestFindStopsAtProjectRoot(t *testing.T) {
	outer := t.TempDir()
	writeFile(t, filepath.Join(outer, FileName), "codegen:\n  output: gen\n")
	inner := filepath.Join(outer, "app")
	writeFile(t, filepath.Join(inner, "go.mod"), "module example.com/app\n")
	if _, ok, err := Find(inner, "codegen"); err != nil || ok {
		t.Fatalf("found the parent's settings: ok=%v err=%v", ok, err)
	}
}

func TestFindUnmarkedTreeSearchesStartOnly(t *testing.T) {
	start := t.TempDir()
	for d := start; filepath.Dir(d) != d; d = filepath.Dir(d) {
		if IsProjectRoot(d) {
			t.Skipf("the temp dir sits under the project root %s", d)
		}
	}
	dirs, err := SearchDirs(start)
	if err != nil {
		t.Fatal(err)
	}
	if len(dirs) != 1 || dirs[0] != start {
		t.Fatalf("dirs = %v, want [%s]", dirs, start)
	}
}

func TestParseRefusesUnknownSection(t *testing.T) {
	_, err := Parse("s.yml", []byte("codegen:\n  output: gen\nentities:\n  - name: x\n"))
	if err == nil || !strings.Contains(err.Error(), `unknown section "entities"`) ||
		!strings.Contains(err.Error(), "code_audit, codegen, contracts, endpoints, isolation, plugins, primitives, ui_audit, unmounted") {
		t.Fatalf("err = %v", err)
	}
}

func TestParseVersion(t *testing.T) {
	if _, err := Parse("s.yml", []byte("version: 1\n")); err != nil {
		t.Fatalf("version 1: %v", err)
	}
	for _, v := range []string{"2", "\"1\"", "one"} {
		if _, err := Parse("s.yml", []byte("version: "+v+"\n")); err == nil {
			t.Errorf("version %s accepted", v)
		}
	}
}

func TestParseEmptyAndNonMap(t *testing.T) {
	f, err := Parse("s.yml", nil)
	if err != nil || f.Section("codegen") != nil {
		t.Fatalf("empty: %v", err)
	}
	if _, err := Parse("s.yml", []byte("- a\n")); err == nil {
		t.Fatal("a list accepted as settings")
	}
}

func TestFindRefusesRetiredFile(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "go.mod"), "module example.com/app\n")
	writeFile(t, filepath.Join(root, "gofastr.codegen.yml"), "version: 1\ncodegen:\n  output: gen\n")
	_, _, err := Find(root, "codegen")
	if err == nil || !strings.Contains(err.Error(), "gofastr.codegen.yml is no longer read") ||
		!strings.Contains(err.Error(), `"codegen:"`) || !strings.Contains(err.Error(), FileName) {
		t.Fatalf("err = %v", err)
	}
	if _, ok, err := Find(root, "isolation"); err != nil || ok {
		t.Fatalf("isolation reader: ok=%v err=%v", ok, err)
	}
}

func TestSectionWritersKeepBothSections(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" && runtime.GOOS != "windows" {
		t.Skip("OS file locks unavailable")
	}
	p := filepath.Join(t.TempDir(), "gofastr.settings.yml")
	entered, release := make(chan struct{}), make(chan struct{})
	first, second := make(chan error, 1), make(chan error, 1)
	go func() {
		first <- setSection(p, "endpoints", "# endpoints", "endpoints: []\n", func(File) error { close(entered); <-release; return nil })
	}()
	<-entered
	go func() {
		second <- setSection(p, "unmounted", "# copies", "unmounted: []\n", func(File) error { return nil })
	}()
	var secondErr error
	early := false
	select {
	case secondErr = <-second:
		early = true
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	if !early {
		secondErr = <-second
	}
	if secondErr != nil {
		t.Fatal(secondErr)
	}
	got := mustRead(t, p)
	if !strings.Contains(got, "endpoints:") || !strings.Contains(got, "unmounted:") {
		t.Fatalf("concurrent writer lost a section: %s", got)
	}
}

func TestSectionLockStaysInStateDir(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "gofastr.settings.yml")
	if err := setSection(p, "endpoints", "# endpoints", "endpoints: []\n", func(File) error { return nil }); err != nil {
		t.Fatal(err)
	}
	assertAbsent(t, p+".lock", "lock file beside the settings file")
	if _, err := os.Stat(filepath.Join(dir, ".gofastr", "gofastr.settings.yml.lock")); err != nil {
		t.Errorf("lock file not under .gofastr/: %v", err)
	}
}

func TestSweepSettingsIsSectionLeavesOutVersion(t *testing.T) {
	for name, want := range map[string]bool{"version": false, "code_audit": true, "codegen": true, "endpoints": true, "plugins": true, "primitives": true, "ui_audit": true, "unmounted": true, "nope": false} {
		if got := IsSection(name); got != want {
			t.Errorf("IsSection(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestSweepSettingsWriteIsOwnerOnly(t *testing.T) {
	p := filepath.Join(t.TempDir(), FileName)
	if err := SetUnmounted(p, []Unmounted{{Source: "github.com/DonaldMurillo/gofastr/battery/auth", Version: "dev", Path: "unmounted/auth", Date: "2026-11-19"}}); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		t.Skip("Windows reports no Unix permission bits")
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("settings file mode = %o, want 600", perm)
	}
}

func TestSweepSettingsUnmountedWrittenSorted(t *testing.T) {
	p := filepath.Join(t.TempDir(), FileName)
	in := []Unmounted{
		{Source: "github.com/x/b", Version: "dev", Path: "a", Date: "2026-11-19"},
		{Source: "github.com/x/a", Version: "dev", Path: "z", Date: "2026-11-19"},
		{Source: "github.com/x/a", Version: "dev", Path: "y", Date: "2026-11-19"},
	}
	if err := SetUnmounted(p, in); err != nil {
		t.Fatal(err)
	}
	s := mustRead(t, p)
	y, z, a := strings.Index(s, `"y"`), strings.Index(s, `"z"`), strings.Index(s, `"a"`)
	if y < 0 || z < 0 || a < 0 || !(y < z && z < a) {
		t.Fatalf("entries missing or unsorted:\n%s", s)
	}
	if in[0].Path != "a" {
		t.Fatal("SetUnmounted reordered the caller's slice")
	}
}

func TestSweepSettingsEmptySectionRemovesFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), FileName)
	if err := SetUnmounted(p, []Unmounted{{Source: "github.com/x/a", Version: "dev", Path: "a", Date: "2026-11-19"}}); err != nil {
		t.Fatal(err)
	}
	if err := SetUnmounted(p, nil); err != nil {
		t.Fatal(err)
	}
	assertAbsent(t, p, "a settings file left with no sections still exists")
	if err := SetUnmounted(p, nil); err != nil {
		t.Fatalf("an empty write with no file: %v", err)
	}
	assertAbsent(t, p, "an empty write created the file")
}

func TestSweepSettingsProjectRootMarkers(t *testing.T) {
	for _, marker := range []string{"go.work", "go.mod", ".git"} {
		dir := t.TempDir()
		if err := os.Mkdir(filepath.Join(dir, marker), 0o700); err != nil {
			t.Fatal(err)
		}
		if !IsProjectRoot(dir) {
			t.Errorf("a directory holding %s is not a project root", marker)
		}
	}
	if IsProjectRoot(t.TempDir()) {
		t.Error("an empty directory is a project root")
	}
}

func TestSweepSettingsEndpointsQuotedKeyRefused(t *testing.T) {
	p := filepath.Join(t.TempDir(), FileName)
	body := "\"endpoints\":\n  - name: \"ping\"\n    entity: \"orders\"\n    method: GET\n    path: \"ping\"\n    handler: \"entities/refunds.go#Ping\"\n"
	writeFile(t, p, body)
	if err := SetEndpoints(p, nil); err == nil {
		t.Fatal("removal reported success with the entry still there")
	}
	if got := mustRead(t, p); got != body {
		t.Errorf("file changed:\n%s", got)
	}
}

func TestSetUnmountedKeepsTheRestOfTheFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), FileName)
	head := "# project settings\nversion: 1\n\ncontracts:\n  # perf is fine here\n  performance: warn\n"
	writeFile(t, p, head+"\nunmounted:\n  - source: \"old\"\n\nisolation:\n  enabled: true\n")
	if err := SetUnmounted(p, []Unmounted{authCopy()}); err != nil {
		t.Fatal(err)
	}
	got := mustRead(t, p)
	if !strings.HasPrefix(got, head) || !strings.Contains(got, "isolation:\n  enabled: true\n") {
		t.Fatalf("other sections changed:\n%s", got)
	}
	entries, err := mustLoad(t, p).Unmounted()
	if err != nil || len(entries) != 1 || entries[0] != authCopy() {
		t.Fatalf("entries = %+v, err = %v", entries, err)
	}
	if err := SetUnmounted(p, nil); err != nil {
		t.Fatal(err)
	}
	got = mustRead(t, p)
	if strings.Contains(got, "unmounted") || !strings.Contains(got, "performance: warn") {
		t.Fatalf("after removal:\n%s", got)
	}
}

func TestSetUnmountedLeadingBOM(t *testing.T) {
	p := filepath.Join(t.TempDir(), FileName)
	entry := "unmounted:\n  - source: github.com/x/auth\n    version: dev\n    path: lib/auth\n    date: 2026-10-19\n"
	writeFile(t, p, bom.UTF8+entry+"version: 1\n")
	if err := SetUnmounted(p, nil); err != nil {
		t.Fatal(err)
	}
	if got := mustRead(t, p); got != bom.UTF8+"version: 1\n" {
		t.Fatalf("remaining settings = %q", got)
	}
	writeFile(t, p, bom.UTF8+unmountedHeader+"\n"+entry)
	if err := SetUnmounted(p, nil); err != nil {
		t.Fatal(err)
	}
	assertAbsent(t, p, "removing the last section left a file")
}

func TestSetUnmountedCreatesTheFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), FileName)
	if err := SetUnmounted(p, nil); err != nil {
		t.Fatal(err)
	}
	assertAbsent(t, p, "an empty registry wrote a file")
	if err := SetUnmounted(p, []Unmounted{authCopy()}); err != nil {
		t.Fatal(err)
	}
	if entries, err := mustLoad(t, p).Unmounted(); err != nil || len(entries) != 1 {
		t.Fatalf("entries = %+v, err = %v", entries, err)
	}
	if got := mustRead(t, p); !strings.HasPrefix(got, "# Written by gofastr unmount") {
		t.Errorf("a new file does not start with the section:\n%q", got)
	}
	if err := SetUnmounted(p, nil); err != nil {
		t.Fatal(err)
	}
	assertAbsent(t, p, "removing the last entry left an empty file")
}

func TestUnmountedRefusesBadEntries(t *testing.T) {
	for name, mutate := range map[string]func(*Unmounted){
		"source with a quote":  func(u *Unmounted) { u.Source = `github.com/x/"y` },
		"version with a space": func(u *Unmounted) { u.Version = "v1 x" },
		"absolute path":        func(u *Unmounted) { u.Path = "/etc/auth" },
		"escaping path":        func(u *Unmounted) { u.Path = "../auth" },
		"unclean path":         func(u *Unmounted) { u.Path = "a//b" },
		"vendored path":        func(u *Unmounted) { u.Path = "lib/vendor/auth" },
		"bad date":             func(u *Unmounted) { u.Date = "yesterday" },
	} {
		u := authCopy()
		mutate(&u)
		if err := SetUnmounted(filepath.Join(t.TempDir(), FileName), []Unmounted{u}); err == nil {
			t.Errorf("%s: written", name)
		}
	}
	for name, body := range map[string]string{
		"not a list":    "unmounted:\n  source: x\n",
		"unknown key":   "unmounted:\n  - source: \"github.com/a/b\"\n    version: \"dev\"\n    path: \"u/b\"\n    date: \"2026-10-19\"\n    note: \"x\"\n",
		"missing field": "unmounted:\n  - source: \"github.com/a/b\"\n    version: \"dev\"\n    path: \"u/b\"\n",
		"listed twice": "unmounted:\n  - source: \"github.com/a/b\"\n    version: \"dev\"\n    path: \"u/b\"\n    date: \"2026-10-19\"\n" +
			"  - source: \"github.com/a/c\"\n    version: \"dev\"\n    path: \"u/b\"\n    date: \"2026-10-19\"\n",
	} {
		f, err := Parse("s.yml", []byte(body))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if _, err := f.Unmounted(); err == nil {
			t.Errorf("%s: read", name)
		}
	}
}

func TestSetUnmountedRefusesSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "elsewhere.yml")
	writeFile(t, target, "version: 1\n")
	p := filepath.Join(dir, FileName)
	if err := os.Symlink(target, p); err != nil {
		t.Skip(err)
	}
	if err := SetUnmounted(p, []Unmounted{authCopy()}); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("err = %v", err)
	}
	if got := mustRead(t, target); got != "version: 1\n" {
		t.Errorf("the link's target changed:\n%s", got)
	}
}

func TestSetUnmountedQuotedKeyRefused(t *testing.T) {
	p := filepath.Join(t.TempDir(), FileName)
	body := "\"unmounted\":\n  - source: \"github.com/DonaldMurillo/gofastr/battery/auth\"\n    version: \"v0.91.0\"\n    path: \"unmounted/battery/auth\"\n    date: \"2026-10-19\"\n"
	writeFile(t, p, body)
	if err := SetUnmounted(p, nil); err == nil {
		t.Fatal("removal reported success with the entry still there")
	}
	if got := mustRead(t, p); got != body {
		t.Errorf("file changed:\n%s", got)
	}
}

func TestSetUnmountedReplacesFile(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, FileName)
	body := "contracts:\n  performance: warn\n"
	writeFile(t, p, body)
	alias := filepath.Join(dir, "alias.yml")
	if err := os.Link(p, alias); err != nil {
		t.Skip(err)
	}
	if err := SetUnmounted(p, []Unmounted{authCopy()}); err != nil {
		t.Fatal(err)
	}
	if got := mustRead(t, alias); got != body {
		t.Errorf("the old file was rewritten in place:\n%s", got)
	}
	if matches, _ := filepath.Glob(filepath.Join(dir, ".*tmp-*")); len(matches) > 0 {
		t.Errorf("temporary files left: %v", matches)
	}
}

func TestUnmountedSameSourceTwoPaths(t *testing.T) {
	p := filepath.Join(t.TempDir(), FileName)
	alpha, beta := authCopy(), authCopy()
	alpha.Path, beta.Path = "alpha/auth", "beta/auth"
	if err := SetUnmounted(p, []Unmounted{beta, alpha}); err != nil {
		t.Fatal(err)
	}
	if got, err := mustLoad(t, p).Unmounted(); err != nil || len(got) != 2 || got[0] != alpha {
		t.Fatalf("entries = %+v, err = %v", got, err)
	}
}

func TestSetUnmountedCommentBetweenEntries(t *testing.T) {
	p := filepath.Join(t.TempDir(), FileName)
	writeFile(t, p, "unmounted:\n  - source: \"github.com/a/b\"\n    version: \"dev\"\n    path: \"u/b\"\n    date: \"2026-10-19\"\n"+
		"# the alpha copy\n  - source: \"github.com/a/c\"\n    version: \"dev\"\n    path: \"u/c\"\n    date: \"2026-10-19\"\n"+
		"\n# isolation settings\nisolation:\n  enabled: true\n")
	keep := Unmounted{Source: "github.com/a/c", Version: "dev", Path: "u/c", Date: "2026-10-19"}
	if err := SetUnmounted(p, []Unmounted{keep}); err != nil {
		t.Fatal(err)
	}
	got := mustRead(t, p)
	if strings.Contains(got, "u/b") || !strings.Contains(got, "# isolation settings\nisolation:") {
		t.Errorf("rewrite:\n%s", got)
	}
}

func TestUnmountedNamesFirstMissingField(t *testing.T) {
	f, err := Parse("s.yml", []byte("unmounted:\n  - version: \"dev\"\n    date: \"2026-10-19\"\n"))
	if err != nil {
		t.Fatal(err)
	}
	for range 32 {
		if _, err := f.Unmounted(); err == nil || !strings.Contains(err.Error(), "source is required") {
			t.Fatalf("err = %v, want source named first", err)
		}
	}
}

func checkUnmountedHeaderLineEnding(t *testing.T, ending string) {
	t.Helper()
	filename := filepath.Join(t.TempDir(), FileName)
	prefix := "# keep this comment" + ending + "version: 1" + ending
	writeFile(t, filename, prefix+unmountedHeader+ending+"unmounted:"+ending+"  - source: old"+ending)
	for range 3 {
		if err := SetUnmounted(filename, []Unmounted{authCopy()}); err != nil {
			t.Fatal(err)
		}
		got := mustRead(t, filename)
		if strings.Count(got, unmountedHeader) != 1 || !strings.HasPrefix(got, prefix) {
			t.Fatalf("rewrite duplicated its header or changed other bytes: %q", got)
		}
	}
	if err := SetUnmounted(filename, nil); err != nil {
		t.Fatal(err)
	}
	got := mustRead(t, filename)
	if strings.Contains(got, unmountedHeader) || !strings.HasPrefix(got, prefix) {
		t.Fatalf("removal left its header or changed other bytes: %q", got)
	}
}

func TestUnmountedHeaderLineEndings(t *testing.T) {
	for _, ending := range []string{"\n", "\r\n"} {
		t.Run(strings.ReplaceAll(ending, "\n", "LF"), func(t *testing.T) {
			checkUnmountedHeaderLineEnding(t, ending)
		})
	}
}

func TestLoadRefusesWhatItCannotParseWhole(t *testing.T) {
	dir := t.TempDir()
	if f, err := Load(dir); err == nil || f.Root() != nil || f.Section("codegen") != nil {
		t.Fatalf("Load(directory) = %+v, %v", f, err)
	}
	if _, err := Load(filepath.Join(dir, "absent.yml")); !os.IsNotExist(err) {
		t.Fatalf("Load(absent) err = %v, want not-exist", err)
	}
	big := filepath.Join(dir, FileName)
	writeFile(t, big, "version: 1\n#"+strings.Repeat("x", maxSettingsBytes))
	if _, err := Load(big); err == nil || !strings.Contains(err.Error(), "settings file exceeds 4194304 byte limit") {
		t.Fatalf("Load(oversized) err = %v", err)
	}
	writeFile(t, big, "version: 1\ncodegen:\n  output: gen\n")
	f := mustLoad(t, big)
	if f.Root() == nil || f.Root().Map["codegen"] != f.Section("codegen") || f.Section("codegen").Map["output"].Value != "gen" {
		t.Fatalf("Root and Section disagree: %+v", f)
	}
}
