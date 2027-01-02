package axecov

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/importcheck"
)

func TestRecordMergesPathsAndSchemes(t *testing.T) {
	dir := t.TempDir()
	if err := Record(dir, "/docs", "dark"); err != nil {
		t.Fatalf("record: %v", err)
	}
	if err := Record(dir, "/docs", "light"); err != nil {
		t.Fatalf("record: %v", err)
	}
	if err := Record(dir, "/docs", "dark"); err != nil { // duplicate stays deduped
		t.Fatalf("record: %v", err)
	}
	if err := Record(dir, "/", "dark"); err != nil {
		t.Fatalf("record: %v", err)
	}

	m, err := Read(dir)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if m.Version != Version {
		t.Fatalf("version = %d, want %d", m.Version, Version)
	}
	if got := m.Pages["/docs"]; len(got) != 2 {
		t.Fatalf("/docs schemes = %v, want [dark light]", got)
	}
	if _, ok := m.Pages["/"]; !ok {
		t.Fatalf("missing / entry: %v", m.Pages)
	}
}

func TestRecordBatchMergesAndPreservesExisting(t *testing.T) {
	dir := t.TempDir()
	if err := Record(dir, "/prior", "dark"); err != nil {
		t.Fatalf("record prior: %v", err)
	}
	if err := RecordBatch(dir, map[string][]string{
		"/docs?tab=1": {"light", "dark", "dark"},
		"":            {"light"},
	}); err != nil {
		t.Fatalf("record batch: %v", err)
	}
	if err := RecordBatch(dir, nil); err != nil {
		t.Fatalf("empty batch: %v", err)
	}
	m, err := Read(dir)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if !slices.Equal(m.Pages["/prior"], []string{"dark"}) ||
		!slices.Equal(m.Pages["/docs"], []string{"dark", "light"}) ||
		!slices.Equal(m.Pages["/"], []string{"light"}) {
		t.Fatalf("unexpected pages after batch: %v", m.Pages)
	}
}

func TestReadMissingManifestReturnsNotExist(t *testing.T) {
	_, err := Read(t.TempDir())
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("err = %v, want fs.ErrNotExist", err)
	}
}

func TestRecordNormalizesPath(t *testing.T) {
	dir := t.TempDir()
	// Query strings and fragments identify the same screen; empty paths
	// are the root.
	if err := Record(dir, "/pricing?tab=teams", "dark"); err != nil {
		t.Fatalf("record: %v", err)
	}
	if err := Record(dir, "", "dark"); err != nil {
		t.Fatalf("record: %v", err)
	}
	m, err := Read(dir)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if _, ok := m.Pages["/pricing"]; !ok {
		t.Fatalf("query string not stripped: %v", m.Pages)
	}
	if _, ok := m.Pages["/"]; !ok {
		t.Fatalf("empty path not normalized to /: %v", m.Pages)
	}
}

func TestReplacePublishesOnlyCurrentScans(t *testing.T) {
	dir, source := t.TempDir(), t.TempDir()
	if err := Record(dir, "/removed", "light"); err != nil {
		t.Fatal(err)
	}
	if err := Record(source, "/current", "dark"); err != nil {
		t.Fatal(err)
	}
	if err := Replace(dir, source); err != nil {
		t.Fatal(err)
	}
	m, err := Read(dir)
	if err != nil || len(m.Pages) != 1 || !slices.Equal(m.Pages["/current"], []string{"dark"}) {
		t.Fatalf("replacement: %+v, %v", m, err)
	}
	if err := Replace(dir, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if m, err := Read(dir); err != nil || len(m.Pages) != 0 {
		t.Fatalf("empty run retained stale proof: %+v, %v", m, err)
	}
}

func TestReplacePreservesLastRunOnError(t *testing.T) {
	dir := t.TempDir()
	if err := Record(dir, "/prior", "light"); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []string{"{corrupt", `{"version":1}`, `{"version":99}`} {
		if err := Replace(dir, sweepWriteManifest(t, invalid)); err == nil {
			t.Errorf("accepted %s", invalid)
		}
	}
	if m, err := Read(dir); err != nil || !slices.Equal(m.Pages["/prior"], []string{"light"}) {
		t.Fatalf("lost prior run: %+v, %v", m, err)
	}
	if err := Replace(filepath.Join(dir, FileName), dir); err == nil {
		t.Fatal("published through a regular file")
	}
}

func TestEscapedPathRequiresFreshScan(t *testing.T) {
	dir := sweepWriteManifest(t, `{"version":1,"pages":{"/my/article":["dark"]}}`)
	if _, err := Read(dir); err == nil {
		t.Fatal("decoded paths cannot prove coverage of escaped URLs")
	}
	for _, path := range []string{"/my%20article", "/my%2Farticle"} {
		if err := Record(dir, "https://example.org"+path, "dark"); err != nil {
			t.Fatal(err)
		}
	}
	m, err := Read(dir)
	if err != nil || len(m.Pages["/my/article"]) != 0 || len(m.Pages["/my%20article"]) != 1 || len(m.Pages["/my%2Farticle"]) != 1 {
		t.Fatalf("escaped coverage %v %v", m, err)
	}
}

func TestRecordConcurrentLosesNothing(t *testing.T) {
	dir := t.TempDir()
	var wg sync.WaitGroup
	paths := []string{"/a", "/b", "/c", "/d", "/e", "/f", "/g", "/h"}
	for _, p := range paths {
		wg.Add(1)
		go func(p string) {
			defer wg.Done()
			if err := Record(dir, p, "dark"); err != nil {
				t.Errorf("record %s: %v", p, err)
			}
		}(p)
	}
	wg.Wait()
	m, err := Read(dir)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	for _, p := range paths {
		if _, ok := m.Pages[p]; !ok {
			t.Fatalf("lost %s under concurrency: %v", p, m.Pages)
		}
	}
}

func TestManifestLandsAtDocumentedLocation(t *testing.T) {
	dir := t.TempDir()
	if err := Record(dir, "/", "dark"); err != nil {
		t.Fatalf("record: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, FileName)); err != nil {
		t.Fatalf("manifest not at %s: %v", FileName, err)
	}
}

func TestNormalizePathDropsBareHost(t *testing.T) {
	dir := t.TempDir()
	// A scan of the bare origin (no trailing slash) is a scan of "/".
	if err := Record(dir, "http://localhost:8080", "dark"); err != nil {
		t.Fatalf("record: %v", err)
	}
	m, err := Read(dir)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if _, ok := m.Pages["/"]; !ok {
		t.Fatalf("bare-host URL not normalized to /: %v", m.Pages)
	}
}

func TestReadCorruptManifestIsNotNotExist(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".gofastr"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte("{corrupt"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := Read(dir)
	if err == nil {
		t.Fatal("corrupt manifest read did not error")
	}
	if errors.Is(err, fs.ErrNotExist) {
		t.Fatal("corrupt manifest must not read as absent — absence relaxes enforcement, corruption must not")
	}
}

func TestDefaultDirPrefersEnvThenModuleRoot(t *testing.T) {
	t.Setenv("GOFASTR_AXE_COVERAGE_DIR", "") // cmd/affected sets it; this test resolves from cwd
	root := t.TempDir()
	sub := filepath.Join(root, "cmd", "app")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.com/x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(sub)
	if got := DirFor(sub); got != sub {
		t.Fatalf("explicit project root = %q, want %q", got, sub)
	}
	// macOS tempdirs live behind /private symlinks; compare resolved paths.
	wantRoot, _ := filepath.EvalSymlinks(root)
	if got, _ := filepath.EvalSymlinks(DefaultDir()); got != wantRoot {
		t.Fatalf("DefaultDir from %s = %q, want module root %q", sub, got, wantRoot)
	}
	override := t.TempDir()
	t.Setenv("GOFASTR_AXE_COVERAGE_DIR", override)
	if got := DirFor(sub); got != override {
		t.Fatalf("overridden project root = %q, want %q", got, override)
	}
	if got := DefaultDir(); got != override {
		t.Fatalf("env override ignored: got %q want %q", got, override)
	}
}

func TestDefaultDirFallsBackToCwdWithoutModule(t *testing.T) {
	t.Setenv("GOFASTR_AXE_COVERAGE_DIR", "") // cmd/affected sets it; this test resolves from cwd
	dir := t.TempDir()
	t.Chdir(dir)
	got := DefaultDir()
	// macOS tempdirs resolve through /private symlinks, compare resolved.
	wd, _ := os.Getwd()
	if got != wd && got != dir {
		t.Fatalf("DefaultDir without go.mod = %q, want cwd %q", got, wd)
	}
}

func TestDefaultDirResolvesOutermostWorkspaceRoot(t *testing.T) {
	t.Setenv("GOFASTR_AXE_COVERAGE_DIR", "") // cmd/affected sets it; this test resolves from cwd
	// A workspace root (go.work) above a nested module (go.mod): the
	// test binary in the nested module and a dev server at the
	// workspace root must resolve the SAME directory, the outermost.
	root := t.TempDir()
	nested := filepath.Join(root, "apps", "shop", "cmd", "app")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "go.work"), []byte("go 1.26\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "apps", "shop", "go.mod"), []byte("module example.com/shop\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wantRoot, _ := filepath.EvalSymlinks(root)
	t.Chdir(nested)
	if got, _ := filepath.EvalSymlinks(DefaultDir()); got != wantRoot {
		t.Fatalf("from nested module: DefaultDir = %q, want workspace root %q", got, wantRoot)
	}
	t.Chdir(root)
	if got, _ := filepath.EvalSymlinks(DefaultDir()); got != wantRoot {
		t.Fatalf("from workspace root: DefaultDir = %q, want %q", got, wantRoot)
	}
}

// The manifest lives at the module root, so `go test ./...` runs every
// package's axe suite as a separate binary writing the same file at
// once. The in-process mutex cannot serialize those. A shared temp name
// once let one writer rename another's freshly truncated temp file into
// place: a zero-byte manifest that strict mode then refused to parse,
// taking down every strict app in the run. Read-merge-write across
// processes also dropped pages.
func TestRecordAcrossProcessesKeepsEveryPage(t *testing.T) {
	if dir := os.Getenv("AXECOV_CHILD_DIR"); dir != "" {
		id := os.Getenv("AXECOV_CHILD_ID")
		n, _ := strconv.Atoi(os.Getenv("AXECOV_CHILD_N"))
		for i := range n {
			if err := Record(dir, fmt.Sprintf("/p%s-%d", id, i), "light"); err != nil {
				t.Fatalf("child %s record %d: %v", id, i, err)
			}
		}
		return
	}
	const procs, per = 8, 25
	dir := t.TempDir()
	var wg sync.WaitGroup
	for p := range procs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cmd := exec.Command(os.Args[0], "-test.run=^TestRecordAcrossProcessesKeepsEveryPage$", "-test.count=1")
			cmd.Env = append(os.Environ(),
				"AXECOV_CHILD_DIR="+dir,
				"AXECOV_CHILD_ID="+strconv.Itoa(p),
				"AXECOV_CHILD_N="+strconv.Itoa(per))
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Errorf("child %d: %v\n%s", p, err, out)
			}
		}()
	}
	wg.Wait()
	m, err := Read(dir)
	if err != nil {
		t.Fatalf("manifest unreadable after concurrent writers: %v", err)
	}
	if got := len(m.Pages); got != procs*per {
		t.Fatalf("manifest holds %d pages, want %d: concurrent writers dropped pages", got, procs*per)
	}
}

func TestNormalizeQueryOrFragmentOnlyUsesRoot(t *testing.T) {
	for _, raw := range []string{"?lang=en", "#main"} {
		if got := NormalizePath(raw); got != "/" {
			t.Errorf("normalizePath(%q) = %q, want root", raw, got)
		}
	}
}

func TestSweepSchemesAreSorted(t *testing.T) {
	dir := t.TempDir()
	for _, s := range []string{"light", "dark"} {
		if err := Record(dir, "/", s); err != nil {
			t.Fatal(err)
		}
	}
	m, err := Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := m.Pages["/"]; !slices.Equal(got, []string{"dark", "light"}) {
		t.Errorf("schemes = %v, want [dark light]", got)
	}
}

func sweepWriteManifest(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".gofastr"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestSweepRecordRefusesToOverwriteACorruptManifest(t *testing.T) {
	dir := sweepWriteManifest(t, "{corrupt")
	if err := Record(dir, "/", "dark"); err == nil {
		t.Fatal("Record replaced a corrupt manifest instead of reporting it")
	}
	if b, _ := os.ReadFile(filepath.Join(dir, FileName)); string(b) != "{corrupt" {
		t.Errorf("corrupt manifest was rewritten: %q", b)
	}
}

func TestSweepRecordIntoAManifestWithoutPages(t *testing.T) {
	dir := sweepWriteManifest(t, `{"version":1}`)
	if err := Record(dir, "/a", "dark"); err != nil {
		t.Fatal(err)
	}
	if m, err := Read(dir); err != nil || len(m.Pages["/a"]) != 1 {
		t.Errorf("Read = %v, %v; want /a recorded", m, err)
	}
}

func TestSweepAxecovLinksNoBrowser(t *testing.T) {
	importcheck.Run(t, importcheck.Ban{
		Deny:      "github.com/chromedp/chromedp",
		Primitive: "testkit.axe.coverage",
		Why:       "uihost strict mode reads the manifest in every app, which must not link a headless browser driver.",
		Instead:   "Keep browser code in framework/testkit/axetest.",
	})
}
