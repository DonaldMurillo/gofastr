//gofastr:test-reads /.github/workflows/release.yml

package docscmd

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/framework/isolation"
)

// Property: CLI text formatting never slices a string mid-rune.
//
// Not an attacker surface: `gofastr docs --grep <term>` takes the
// operator's own argv against embedded first-party markdown, but the
// failure mode was a hard panic of the shipped binary on ordinary Unicode
// input, so the invariant is worth pinning where the code lives.

// TestHighlightSurvivesFoldingRunes pins that highlight neither panics nor
// emits invalid UTF-8 when strings.ToLower changes a rune's byte width.
// U+0130 'İ' lowers to a one-byte 'i' (2 bytes -> 1), so locating the match
// in the lowered copy and slicing the original ran past the end.
func TestHighlightSurvivesFoldingRunes(t *testing.T) {
	for _, tc := range []struct{ s, term string }{
		{"I", "İ"},                   // shrinking fold, match at end
		{"the letter I", "İ"},        // shrinking fold, mid-string
		{"İx", "x"},                  // wide rune before the match
		{"İabc", "abc"},              // wide rune before a long match
		{"straße STRASSE", "straße"}, // multi-byte term
	} {
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("highlight(%q, %q) panicked: %v", tc.s, tc.term, r)
				}
			}()
			out := highlight(tc.s, tc.term)
			if !utf8.ValidString(out) {
				t.Errorf("highlight(%q, %q) = %q, not valid UTF-8", tc.s, tc.term, out)
			}
			// bold() is a no-op off a TTY, so under `go test` highlight
			// must return the input byte-for-byte. That is exactly the
			// invariant that failed: the old slicing corrupted the text.
			if out != tc.s {
				t.Errorf("highlight(%q, %q) altered the text: %q", tc.s, tc.term, out)
			}
		}()
	}
}

// TestFoldMatchStillFindsTerms guards against a fix that stops matching.
// bold() is TTY-gated, so the match itself is asserted on the folding
// helper rather than on highlight's (uncolored) output.
func TestFoldMatchStillFindsTerms(t *testing.T) {
	for _, tc := range []struct {
		s, term string
		want    int
	}{
		{"Entity declaration", "entity", 6},
		{"ENTITY", "entity", 6},
		{"straße", "STRASSE", 0}, // fold is per-rune, not full case-folding
		{"İx", "i", 2},           // wide rune folds to a one-byte match
		{"other", "entity", 0},
	} {
		got, ok := foldPrefixLen(tc.s, tc.term)
		if tc.want == 0 {
			if ok {
				t.Errorf("foldPrefixLen(%q, %q) matched %d, want no match", tc.s, tc.term, got)
			}
			continue
		}
		if !ok || got != tc.want {
			t.Errorf("foldPrefixLen(%q, %q) = %d,%v; want %d,true", tc.s, tc.term, got, ok, tc.want)
		}
	}
}

func TestRunDocsNoArgsLists(t *testing.T) {
	out := clitest.CovT_capStdout(t, func() { RunDocs(nil) })
	if !strings.Contains(out, "framework docs") {
		t.Fatalf("docs list: %s", out)
	}
}

// `gofastr docs --grep=migrate` read the whole flag as a topic name and
// failed with `topic "--grep=migrate" not found`; the = spelling every
// other gofastr command takes searches like the space one.
func TestRunDocsGrepEqualsSpelling(t *testing.T) {
	for _, flag := range []string{"--grep=architecture", "-g=architecture"} {
		code := clitest.CovT_capExit(t, func() {
			out := clitest.CovT_capStdout(t, func() { RunDocs([]string{flag}) })
			if !strings.Contains(out, "for \"architecture\"") {
				t.Errorf("docs %s did not search: %s", flag, out)
			}
		})
		if code != -1 {
			t.Errorf("docs %s exited %d", flag, code)
		}
	}
	code := clitest.CovT_capExit(t, func() {
		clitest.CovT_capStdout(t, func() { RunDocs([]string{"--grep="}) })
	})
	if code != 2 {
		t.Errorf("docs --grep= exited %d, want 2 (usage)", code)
	}
}

func TestRunDocsGrepShortFlag(t *testing.T) {
	out := clitest.CovT_capStdout(t, func() { RunDocs([]string{"-g", "architecture"}) })
	if out == "" {
		t.Fatal("expected grep output")
	}
}

// ── docs.go ───────────────────────────────────────────────────────────

func TestPrintDocsHelp(t *testing.T) {
	out := clitest.CovT_capStdout(t, func() { RunDocs([]string{"--help"}) })
	if !strings.Contains(out, "browse framework docs") {
		t.Fatalf("docs help: %s", out)
	}
}

func TestRunDocsUnknownTopicExits(t *testing.T) {
	code := clitest.CovT_capExit(t, func() {
		clitest.CovT_capStdout(t, func() { RunDocs([]string{"no-such-topic-xyz"}) })
	})
	if code != 2 {
		t.Fatalf("want 2 got %d", code)
	}
}

func TestRunDocsGrepEmptyTermExits(t *testing.T) {
	code := clitest.CovT_capExit(t, func() {
		clitest.CovT_capStdout(t, func() { RunDocs([]string{"--grep"}) })
	})
	if code != 2 {
		t.Fatalf("want 2 got %d", code)
	}
}

func TestRunDocsGrepNoMatch(t *testing.T) {
	out := clitest.CovT_capStdout(t, func() { RunDocs([]string{"--grep", "zzzznevermatchqqq"}) })
	if !strings.Contains(out, "No matches") {
		t.Fatalf("expected no matches: %s", out)
	}
}

func TestPluralSAndHighlight(t *testing.T) {
	if pluralS(1) != "" || pluralS(2) != "es" {
		t.Fatal("pluralS")
	}
	if highlight("hello world", "") != "hello world" {
		t.Fatal("highlight empty term")
	}
	got := highlight("Foo foo FOO", "foo")
	if !strings.Contains(got, "Foo") {
		t.Fatalf("highlight: %s", got)
	}
}

// TestRunDocsGrepRefusesFlagTerm: `--grep --serve` searched for the
// literal "--serve" and exited 0. A dash term still works as --grep=-x.
func TestRunDocsGrepRefusesFlagTerm(t *testing.T) {
	code := clitest.CovT_capExit(t, func() {
		clitest.CovT_capStdout(t, func() { RunDocs([]string{"--grep", "--serve"}) })
	})
	if code != 2 {
		t.Fatalf("--grep --serve: want exit 2, got %d", code)
	}
	var out string
	code = clitest.CovT_capExit(t, func() {
		out = clitest.CovT_capStdout(t, func() { RunDocs([]string{"--grep=--serve"}) })
	})
	if code != -1 {
		t.Fatalf("--grep=--serve: want no exit, got %d", code)
	}
	if !strings.Contains(out, "--serve") {
		t.Fatalf("--grep=--serve must search: %.200s", out)
	}
}

// firstGrepTopic returns the first topic header line ("─ name") of a
// --grep output, "" when none.
func firstGrepTopic(out string) string {
	for _, ln := range strings.Split(out, "\n") {
		if after, ok := strings.CutPrefix(ln, "─ "); ok {
			return strings.TrimSpace(after)
		}
	}
	return ""
}

func TestDocsCommandListsGrepsAndReads(t *testing.T) {
	list := clitest.CovT_capStdout(t, func() {
		RunDocs([]string{"--list"})
	})
	if !strings.Contains(list, "entity-declarations") {
		t.Fatalf("docs list missing entity-declarations topic:\n%s", list)
	}
	if !strings.Contains(list, "ui-capability-map") {
		t.Fatalf("docs list missing task-oriented UI capability map:\n%s", list)
	}
	grep := clitest.CovT_capStdout(t, func() {
		RunDocs([]string{"--grep", "owner scoping"})
	})
	if !strings.Contains(grep, "entity-declarations") {
		t.Fatalf("docs grep did not find owner scoping:\n%s", grep)
	}

	// Relevance routing (ranked by title, lede, headings, then body
	// count): each term leads with the topic that owns it — the one
	// NAMED after the concept when there is one, the capability map for
	// the capability questions.
	for term, want := range map[string]string{
		"optimistic":     "optimistic-ui",     // titled "Optimistic UI"
		"realtime":       "ui-capability-map", // the capability ladder
		"live dashboard": "live-dashboards",   // titled "Live dashboards"
		"reactive state": "ui-capability-map",
		"rollback":       "optimistic-ui", // the rollback section
		"reconciliation": "optimistic-ui",
		"owner scoping":  "a2a", // the "Auth and owner scoping" section
	} {
		result := clitest.CovT_capStdout(t, func() { RunDocs([]string{"--grep", term}) })
		first := firstGrepTopic(result)
		if first != want {
			t.Fatalf("docs grep %q routed to %q, want %q:\n%s", term, first, want, result)
		}
	}

	capabilityMap := clitest.CovT_capStdout(t, func() {
		RunDocs([]string{"ui-capability-map"})
	})
	for _, want := range []string{"The state boundary", "Live dashboards", "Stateless and affinity-bound islands", "Common mistakes"} {
		if !strings.Contains(capabilityMap, want) {
			t.Fatalf("ui-capability-map doc missing %q:\n%s", want, capabilityMap)
		}
	}
	body := clitest.CovT_capStdout(t, func() {
		RunDocs([]string{"entity-declarations"})
	})
	for _, want := range []string{
		"EntityConfig",
		"Common mistakes",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("entity-declarations doc missing %q:\n%s", want, body)
		}
	}
}

// grepHitLine matches the line number a hit's heading and excerpt lines
// both start with, ANSI colour included.
var grepHitLine = regexp.MustCompile(`^  (?:\x1b\[[0-9;]*m)?L(\d+)`)

// countGrepHits counts the hits in --grep output: a hit prints one or two
// lines (its heading, then its excerpt) under its topic, all with its
// line number, so a hit is one distinct (topic, line) pair.
func countGrepHits(out string) int {
	type hit struct{ topic, line string }
	seen := map[hit]bool{}
	topic := ""
	for ln := range strings.SplitSeq(out, "\n") {
		if strings.Contains(ln, "─") {
			topic = ln
			continue
		}
		if m := grepHitLine.FindStringSubmatch(ln); m != nil {
			seen[hit{topic, m[1]}] = true
		}
	}
	return len(seen)
}

// A term with more hits than --grep prints says the list was cut,
// instead of printing the cap as the match total.
func TestDocsGrepSaysWhenCut(t *testing.T) {
	out := clitest.CovT_capStdout(t, func() { RunDocs([]string{"--grep", "the"}) })
	if !strings.Contains(out, `More than 50 matches for "the"`) {
		t.Fatalf("a cut list must say so:\n%.400s", out)
	}
	if n := countGrepHits(out); n != grepHitCap {
		t.Fatalf("printed %d hits, want the cap, %d", n, grepHitCap)
	}
}

// A term with fewer hits than the cap prints its exact count.
func TestDocsGrepCountsAnUncutList(t *testing.T) {
	out := clitest.CovT_capStdout(t, func() { RunDocs([]string{"--grep", "owner scoping"}) })
	n := countGrepHits(out)
	if n == 0 || n >= grepHitCap {
		t.Fatalf("precondition: want a term with 1..%d hits, got %d", grepHitCap-1, n)
	}
	if strings.Contains(out, "More than") {
		t.Fatalf("an uncut list said it was cut:\n%s", out)
	}
	if !strings.HasPrefix(out, strconv.Itoa(n)+" match") {
		t.Fatalf("the header does not state the %d hits printed:\n%.300s", n, out)
	}
}

// A term under three characters is refused, not answered "No matches".
func TestDocsGrepShortTermExits(t *testing.T) {
	code := clitest.CovT_capExit(t, func() {
		clitest.CovT_capStdout(t, func() { RunDocs([]string{"--grep", "ab"}) })
	})
	if code != 1 {
		t.Fatalf("want exit 1, got %d", code)
	}
}

func TestDocsSiteRefreshReplacesTheCachedCopy(t *testing.T) {
	cache := t.TempDir()
	stubRelease(t, "v1.2.3", buildSiteTarball(t, []tarEntry{{name: "index.html", body: "old"}}), "")
	if _, err := ensureDocsSite(context.Background(), cache, "v1.2.3", false); err != nil {
		t.Fatal(err)
	}
	stubRelease(t, "v1.2.3", buildSiteTarball(t, []tarEntry{{name: "index.html", body: "new"}}), "")
	dir, err := ensureDocsSite(context.Background(), cache, "v1.2.3", true)
	if err != nil {
		t.Fatal(err)
	}
	if body, _ := os.ReadFile(filepath.Join(dir, "index.html")); string(body) != "new" {
		t.Fatalf("--refresh kept %q, want the new copy", body)
	}
}

func TestSwapIntoPlaceKeepsAConcurrentCopy(t *testing.T) {
	cache := t.TempDir()
	root, err := openCacheRoot(cache)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	for _, d := range []string{"v1/x", ".tmp/x"} {
		if err := root.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := swapIntoPlace(root, ".tmp", "v1", false); err != nil {
		t.Fatalf("a copy that appeared meanwhile is as good: %v", err)
	}
	if _, err := root.Stat(".tmp"); err == nil {
		t.Fatal("the losing temp copy was left behind")
	}
}

func TestDocsSiteArchiveCaps(t *testing.T) {
	if docsSiteMaxEntries != 50_000 || docsSiteMaxExtract != 512<<20 {
		t.Fatalf("caps = %d entries, %d bytes; the rule says 50,000 entries and 512 MiB", docsSiteMaxEntries, docsSiteMaxExtract)
	}
	many := make([]tarEntry, docsSiteMaxEntries+1)
	for i := range many {
		many[i] = tarEntry{name: "./", typeflag: tar.TypeDir}
	}
	var huge bytes.Buffer
	gz := gzip.NewWriter(&huge)
	tw := tar.NewWriter(gz)
	_ = tw.WriteHeader(&tar.Header{Name: "index.html", Typeflag: tar.TypeReg, Size: docsSiteMaxExtract + 1, Mode: 0o644})
	_ = tw.Flush()
	_ = gz.Close()
	for name, tc := range map[string]struct {
		archive []byte
		want    string
	}{
		"entries": {buildSiteTarball(t, many), "more than"},
		"size":    {huge.Bytes(), "exceeds"},
	} {
		t.Run(name, func(t *testing.T) {
			cache := t.TempDir()
			root, err := openCacheRoot(cache)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			if err := root.Mkdir("x", 0o700); err != nil {
				t.Fatal(err)
			}
			if err := extractDocsSite(tc.archive, root, "x"); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("extract = %v, want an error naming the cap (%q)", err, tc.want)
			}
		})
	}
}

func TestDocsSiteRefusesAnInnerParentSegment(t *testing.T) {
	cache := t.TempDir()
	stubRelease(t, "v1.2.3", buildSiteTarball(t, []tarEntry{{name: "index.html", body: "x"}, {name: "docs/../other.html", body: "x"}}), "")
	if _, err := ensureDocsSite(context.Background(), cache, "v1.2.3", false); err == nil {
		t.Fatal("an entry with a parent segment was extracted")
	}
}

func TestDocsSiteCacheIsOwnerOnly(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX modes")
	}
	cache := filepath.Join(t.TempDir(), "cache")
	root, err := openCacheRoot(cache)
	if err != nil {
		t.Fatal(err)
	}
	_ = root.Close()
	if st, err := os.Stat(cache); err != nil || st.Mode().Perm() != 0o700 {
		t.Fatalf("cache dir mode = %v, %v; want 0700", st.Mode().Perm(), err)
	}
}

func TestFetchCappedRefusesALargerBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "0123456789")
	}))
	defer srv.Close()
	if _, err := fetchCapped(context.Background(), srv.Client(), srv.URL, 9); err == nil || !strings.Contains(err.Error(), "larger than 9") {
		t.Fatalf("fetchCapped over the cap = %v", err)
	}
	if body, err := fetchCapped(context.Background(), srv.Client(), srv.URL, 10); err != nil || string(body) != "0123456789" {
		t.Fatalf("fetchCapped at the cap = %q, %v", body, err)
	}
}

func TestDocsServeFullRefusesAnInstallWithoutTheBinary(t *testing.T) {
	prev := goInstallSite
	goInstallSite = func(context.Context, string, string) error { return nil }
	t.Cleanup(func() { goInstallSite = prev })
	cache := t.TempDir()
	root, err := openCacheRoot(cache)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := installFullDocsSite(context.Background(), root, cache, "v1.2.3", "site", false); err == nil || !strings.Contains(err.Error(), "produced no") {
		t.Fatalf("install with no binary = %v", err)
	}
	if _, err := root.Stat("full/v1.2.3"); err == nil {
		t.Fatal("an empty install was put in place")
	}
}

func TestDocsListenAddrIsLoopback(t *testing.T) {
	if got := loopbackAddr(8083); got != "127.0.0.1:8083" {
		t.Fatalf("loopbackAddr = %q", got)
	}
}

// The static server is started under forced worktree isolation, so it must
// both turn isolation off and bind 127.0.0.1 at the port asked for.
func TestStaticDocsServerListensOnLoopbackAtPort(t *testing.T) {
	project := t.TempDir()
	if err := os.WriteFile(filepath.Join(project, "gofastr.settings.yml"), []byte("isolation:\n  mode: always\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(project)
	t.Setenv(isolation.EnvIsolation, "")
	export := t.TempDir()
	if err := os.WriteFile(filepath.Join(export, "index.html"), []byte("<h1>home</h1>"), 0o600); err != nil {
		t.Fatal(err)
	}
	for attempt := 1; ; attempt++ {
		err := startStaticDocsSiteOnce(t, export, freePort(t))
		if err == nil {
			return
		}
		if errors.Is(err, syscall.EADDRINUSE) && attempt < 5 {
			continue
		}
		t.Fatalf("static docs server exited before listening: %v", err)
	}
}

// startStaticDocsSiteOnce returns the error startDocsSite gave before it
// listened, and fails the test on any other wrong outcome.
func startStaticDocsSiteOnce(t *testing.T, export string, port int) error {
	t.Helper()
	app, err := newDocsSiteApp(export)
	if err != nil {
		t.Fatal(err)
	}
	bound := make(chan string, 1)
	app.OnReady(func(addr string) {
		bound <- addr
		go func() { _ = app.Shutdown(context.Background()) }()
	})
	done := make(chan error, 1)
	go func() { done <- startDocsSite(app, docsServeOptions{port: port}) }()
	var addr string
	select {
	case addr = <-bound:
	case err := <-done:
		select {
		case addr = <-bound:
			done <- err
		default:
			if err == nil {
				t.Fatal("static docs server returned without listening")
			}
			return err
		}
	case <-time.After(30 * time.Second):
		t.Fatal("static docs server never listened")
	}
	if want := net.JoinHostPort("127.0.0.1", strconv.Itoa(port)); addr != want {
		t.Fatalf("static docs server listened on %s, want %s", addr, want)
	}
	if err := <-done; err != nil {
		t.Fatalf("startDocsSite = %v", err)
	}
	return nil
}

type tarEntry struct {
	name     string
	body     string
	typeflag byte
	linkname string
}

func buildSiteTarball(t *testing.T, entries []tarEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		hdr := &tar.Header{Name: e.name, Mode: 0o644, Typeflag: e.typeflag, Linkname: e.linkname}
		if hdr.Typeflag == 0 {
			hdr.Typeflag = tar.TypeReg
		}
		if hdr.Typeflag == tar.TypeReg {
			hdr.Size = int64(len(e.body))
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if hdr.Typeflag == tar.TypeReg {
			if _, err := io.WriteString(tw, e.body); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// stubRelease serves the archive and its checksum the way a GitHub release
// does, and points the CLI at it. sum overrides the published checksum.
func stubRelease(t *testing.T, tag string, archive []byte, sum string) *atomic.Int32 {
	t.Helper()
	if sum == "" {
		h := sha256.Sum256(archive)
		sum = hex.EncodeToString(h[:])
	}
	var hits atomic.Int32
	asset := "/" + tag + "/gofastr-site-" + tag + ".tar.gz"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		switch r.URL.Path {
		case asset:
			_, _ = w.Write(archive)
		case asset + ".sha256":
			_, _ = io.WriteString(w, sum+"  gofastr-site-"+tag+".tar.gz\n")
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	prev := docsSiteReleaseURL
	docsSiteReleaseURL = srv.URL
	t.Cleanup(func() { docsSiteReleaseURL = prev })
	return &hits
}

var siteEntries = []tarEntry{
	{name: "./", typeflag: tar.TypeDir},
	{name: "./index.html", body: "<h1>home</h1>"},
	{name: "./docs/cli/index.html", body: "<h1>cli</h1>"},
	{name: "./__gofastr/runtime.js", body: "// rt"},
}

func TestDocsSiteDownloadsOnceThenCaches(t *testing.T) {
	cache := t.TempDir()
	hits := stubRelease(t, "v1.2.3", buildSiteTarball(t, siteEntries), "")

	dir, err := ensureDocsSite(context.Background(), cache, "v1.2.3", false)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "docs", "cli", "index.html"))
	if err != nil || string(got) != "<h1>cli</h1>" {
		t.Fatalf("docs/cli/index.html = %q, %v", got, err)
	}
	first := hits.Load()

	if _, err := ensureDocsSite(context.Background(), cache, "v1.2.3", false); err != nil {
		t.Fatal(err)
	}
	if hits.Load() != first {
		t.Fatalf("cached run fetched again: %d requests, want %d", hits.Load(), first)
	}
	if _, err := ensureDocsSite(context.Background(), cache, "v1.2.3", true); err != nil {
		t.Fatal(err)
	}
	if hits.Load() == first {
		t.Fatal("--refresh did not download again")
	}
}

func TestDocsSiteChecksumMismatchRefused(t *testing.T) {
	cache := t.TempDir()
	stubRelease(t, "v1.2.3", buildSiteTarball(t, siteEntries), strings.Repeat("ab", 32))

	_, err := ensureDocsSite(context.Background(), cache, "v1.2.3", false)
	if err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("err = %v, want checksum mismatch", err)
	}
	assertNoCachedSite(t, cache, "v1.2.3")
}

func TestDocsSiteMissingAssetNamesFull(t *testing.T) {
	cache := t.TempDir()
	stubRelease(t, "v1.2.3", nil, "")

	_, err := ensureDocsSite(context.Background(), cache, "v0.90.0", false)
	if err == nil || !strings.Contains(err.Error(), "--full") {
		t.Fatalf("err = %v, want a pointer to --full", err)
	}
	// Below the --full floor the hint must not send the user to a mode
	// that refuses the tag.
	_, err = ensureDocsSite(context.Background(), cache, "v0.81.0", false)
	if err == nil || strings.Contains(err.Error(), "--full") || !strings.Contains(err.Error(), "gofastr docs") {
		t.Fatalf("err = %v, want the markdown pointer and no --full", err)
	}
}

func TestDocsSiteRefusesUnsafeEntries(t *testing.T) {
	cases := map[string][]tarEntry{
		"parent segment": {{name: "index.html", body: "x"}, {name: "../escape.html", body: "x"}},
		"nested parent":  {{name: "index.html", body: "x"}, {name: "docs/../../escape.html", body: "x"}},
		"absolute":       {{name: "index.html", body: "x"}, {name: "/tmp/escape.html", body: "x"}},
		"backslash":      {{name: "index.html", body: "x"}, {name: `..\escape.html`, body: "x"}},
		"symlink":        {{name: "index.html", body: "x"}, {name: "link", typeflag: tar.TypeSymlink, linkname: "/etc/passwd"}},
		"hardlink":       {{name: "index.html", body: "x"}, {name: "link", typeflag: tar.TypeLink, linkname: "index.html"}},
		"duplicate":      {{name: "index.html", body: "x"}, {name: "index.html", body: "y"}},
		"no index":       {{name: "docs/index.html", body: "x"}},
	}
	for name, entries := range cases {
		t.Run(name, func(t *testing.T) {
			cache := t.TempDir()
			stubRelease(t, "v1.2.3", buildSiteTarball(t, entries), "")
			if _, err := ensureDocsSite(context.Background(), cache, "v1.2.3", false); err == nil {
				t.Fatal("unsafe archive extracted")
			}
			assertNoCachedSite(t, cache, "v1.2.3")
			// Extraction runs in cache/.<tag>-<nonce>/, so one parent
			// segment lands in cache and two land beside it.
			for _, dir := range []string{cache, filepath.Dir(cache)} {
				if _, err := os.Stat(filepath.Join(dir, "escape.html")); err == nil {
					t.Fatalf("entry escaped the extraction root into %s", dir)
				}
			}
		})
	}
}

func TestDocsSiteFilesOwnerOnly(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX modes")
	}
	cache := t.TempDir()
	stubRelease(t, "v1.2.3", buildSiteTarball(t, siteEntries), "")
	dir, err := ensureDocsSite(context.Background(), cache, "v1.2.3", false)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"index.html", "docs"} {
		st, err := os.Stat(filepath.Join(dir, p))
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode().Perm()&0o077 != 0 {
			t.Fatalf("%s mode %v, want no group/other bits", p, st.Mode().Perm())
		}
	}
}

// assertNoCachedSite checks a failed download left neither the final
// directory nor a temp extraction behind.
func assertNoCachedSite(t *testing.T, cache, tag string) {
	t.Helper()
	ents, err := os.ReadDir(cache)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		if strings.Contains(e.Name(), tag) {
			t.Fatalf("failed download left %s in the cache", e.Name())
		}
	}
}

func TestDocsSiteTagResolution(t *testing.T) {
	if got, err := docsSiteTag("0.86.0"); err != nil || got != "v0.86.0" {
		t.Fatalf("docsSiteTag(0.86.0) = %q, %v", got, err)
	}
	for _, bad := range []string{"../v1.0.0", "v1", "latest", "v1.0.0/../../x"} {
		if _, err := docsSiteTag(bad); err == nil {
			t.Fatalf("docsSiteTag(%q) accepted", bad)
		}
	}
	if _, err := docsSiteTag("v0.86.1-0.20261004153330-8e9c2aee62f5"); err == nil {
		t.Fatal("--release accepted a pseudo-version")
	}

	prev := docsSiteInstalledVersion
	t.Cleanup(func() { docsSiteInstalledVersion = prev })
	docsSiteInstalledVersion = func() string { return "v0.86.0" }
	if got, err := docsSiteTag(""); err != nil || got != "v0.86.0" {
		t.Fatalf("installed release: %q, %v", got, err)
	}
	for _, built := range []string{
		"",
		"v0.86.1-0.20261004153330-8e9c2aee62f5",
		"v0.86.1-0.20261004153330-8e9c2aee62f5+dirty",
		"v0.86.0+dirty",
	} {
		docsSiteInstalledVersion = func() string { return built }
		if _, err := docsSiteTag(""); err == nil || !strings.Contains(err.Error(), "--release") {
			t.Fatalf("installed %q: err = %v, want a pointer to --release", built, err)
		}
	}
}

func TestDocsSiteAppServesExport(t *testing.T) {
	dir := t.TempDir()
	for p, body := range map[string]string{
		"index.html":           "<h1>home</h1>",
		"docs/cli/index.html":  "<h1>cli</h1>",
		"__gofastr/runtime.js": "// rt",
		"404.html":             "<h1>lost</h1>",
	} {
		full := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	app, err := newDocsSiteApp(dir)
	if err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{
		"/":                     "<h1>home</h1>",
		"/docs/cli/":            "<h1>cli</h1>",
		"/__gofastr/runtime.js": "// rt",
	} {
		rec := httptest.NewRecorder()
		app.Router().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK || rec.Body.String() != want {
			t.Fatalf("GET %s = %d %q, want 200 %q", path, rec.Code, rec.Body.String(), want)
		}
	}
	rec := httptest.NewRecorder()
	app.Router().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/no/such/page/", nil))
	if rec.Code != http.StatusNotFound || rec.Body.String() != "<h1>lost</h1>" {
		t.Fatalf("miss = %d %q, want 404 with the export's 404.html", rec.Code, rec.Body.String())
	}
	if _, err := newDocsSiteApp(t.TempDir()); err == nil {
		t.Fatal("a directory with no index.html was accepted as an export")
	}
}

// stubGoInstall replaces go install with a shell-script "site" that
// records its environment to the returned path and exits.
func stubGoInstall(t *testing.T) (envOut string, installs *atomic.Int32) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("stub site binary is a shell script")
	}
	envOut = filepath.Join(t.TempDir(), "env")
	installs = new(atomic.Int32)
	prev := goInstallSite
	goInstallSite = func(_ context.Context, tag, gobin string) error {
		installs.Add(1)
		script := "#!/bin/sh\nenv > '" + envOut + "'\nexit 0\n"
		return os.WriteFile(filepath.Join(gobin, "site"), []byte(script), 0o700)
	}
	t.Cleanup(func() { goInstallSite = prev })
	return envOut, installs
}

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	return ln.Addr().(*net.TCPAddr).Port
}

func TestDocsServeFullInstallsOnce(t *testing.T) {
	envOut, installs := stubGoInstall(t)
	cache := t.TempDir()
	port := freePort(t)
	opts := docsServeOptions{port: port}
	for range 2 {
		if err := runFullDocsSite(context.Background(), cache, "v1.2.3", opts); err != nil {
			t.Fatal(err)
		}
	}
	if installs.Load() != 1 {
		t.Fatalf("go install ran %d times, want 1", installs.Load())
	}
	env, err := os.ReadFile(envOut)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"PORT=127.0.0.1:" + strconv.Itoa(port) + "\n", "GOFASTR_ISOLATION=off\n"} {
		if !strings.Contains(string(env), want) {
			t.Errorf("site env lacks %q", strings.TrimSpace(want))
		}
	}

	opts.refresh = true
	if err := runFullDocsSite(context.Background(), cache, "v1.2.3", opts); err != nil {
		t.Fatal(err)
	}
	if installs.Load() != 2 {
		t.Fatalf("--refresh --full ran go install %d times in total, want 2", installs.Load())
	}
	assertNoCachedSite(t, filepath.Join(cache, "full"), ".v1.2.3")
}

func TestDocsServeFullRefusesBusyPort(t *testing.T) {
	envOut, installs := stubGoInstall(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	port := ln.Addr().(*net.TCPAddr).Port

	err = runFullDocsSite(context.Background(), t.TempDir(), "v1.2.3", docsServeOptions{port: port})
	if err == nil || !strings.Contains(err.Error(), "in use") {
		t.Fatalf("err = %v, want port in use", err)
	}
	if _, err := os.Stat(envOut); err == nil {
		t.Fatal("the site started although the port was taken")
	}
	if installs.Load() != 0 {
		t.Fatal("go install ran before the busy port was reported")
	}
}

func TestDocsServeFullRechecksThePortAfterInstall(t *testing.T) {
	envOut, _ := stubGoInstall(t)
	install := goInstallSite
	t.Cleanup(func() { goInstallSite = install })
	for attempt := 1; ; attempt++ {
		port := freePort(t)
		var took atomic.Bool
		goInstallSite = func(ctx context.Context, tag, gobin string) error {
			ln, err := net.Listen("tcp", loopbackAddr(port))
			if err != nil {
				return err
			}
			took.Store(true)
			t.Cleanup(func() { _ = ln.Close() })
			return install(ctx, tag, gobin)
		}
		err := runFullDocsSite(context.Background(), t.TempDir(), "v1.2.3", docsServeOptions{port: port})
		if !took.Load() {
			if errors.Is(err, syscall.EADDRINUSE) && attempt < 5 {
				continue
			}
			t.Fatalf("the install never took port %d: err = %v", port, err)
		}
		if err == nil || !strings.Contains(err.Error(), "in use") {
			t.Fatalf("err = %v, want port in use once the install finished", err)
		}
		if _, err := os.Stat(envOut); err == nil {
			t.Fatal("the site started on a port taken during the install")
		}
		return
	}
}

func TestDocsServeFullRefusesOldRelease(t *testing.T) {
	_, installs := stubGoInstall(t)
	prev := docsSiteCacheRoot
	cache := t.TempDir()
	docsSiteCacheRoot = func() (string, error) { return cache, nil }
	t.Cleanup(func() { docsSiteCacheRoot = prev })
	opts := docsServeOptions{port: freePort(t), full: true, version: "v0.81.9"}
	err := docsServe(context.Background(), opts)
	if err == nil || !strings.Contains(err.Error(), docsFullMinRelease) {
		t.Fatalf("err = %v, want the %s floor named", err, docsFullMinRelease)
	}
	if installs.Load() != 0 {
		t.Fatal("go install ran for a release below the floor")
	}
}

func TestDocsServeFullNeedsFixedPort(t *testing.T) {
	prev := docsSiteCacheRoot
	cache := t.TempDir()
	docsSiteCacheRoot = func() (string, error) { return cache, nil }
	t.Cleanup(func() { docsSiteCacheRoot = prev })
	err := docsServe(context.Background(), docsServeOptions{port: 0, full: true, version: "v1.2.3"})
	if err == nil || !strings.Contains(err.Error(), "--port") {
		t.Fatalf("err = %v, want a fixed --port demanded", err)
	}
}

func TestDocsSiteFailedRefreshKeepsCache(t *testing.T) {
	cache := t.TempDir()
	stubRelease(t, "v1.2.3", buildSiteTarball(t, siteEntries), "")
	dir, err := ensureDocsSite(context.Background(), cache, "v1.2.3", false)
	if err != nil {
		t.Fatal(err)
	}
	stubRelease(t, "v1.2.3", buildSiteTarball(t, siteEntries), strings.Repeat("ab", 32))
	if _, err := ensureDocsSite(context.Background(), cache, "v1.2.3", true); err == nil {
		t.Fatal("refresh with a bad checksum succeeded")
	}
	if _, err := os.Stat(filepath.Join(dir, "index.html")); err != nil {
		t.Fatalf("a failed --refresh discarded the cached copy: %v", err)
	}
}

func TestDocsServeDirRejectsDownloadFlags(t *testing.T) {
	err := docsServe(context.Background(), docsServeOptions{port: 8083, dir: t.TempDir(), full: true})
	if err == nil || !strings.Contains(err.Error(), "--dir") {
		t.Fatalf("err = %v", err)
	}
	if err := docsServe(context.Background(), docsServeOptions{port: 70000}); err == nil {
		t.Fatal("out-of-range port accepted")
	}
}

func TestReleaseAttachesDocsSite(t *testing.T) {
	body, err := os.ReadFile(filepath.Join("..", "..", "..", "..", ".github", "workflows", "release.yml"))
	if err != nil {
		t.Fatal(err)
	}
	rel := string(body)
	asset := docsSiteAsset("${TAG}")
	for _, want := range []string{
		"--export /tmp/docs-site",
		`sha256sum "$asset" > "$asset.sha256"`,
		`"/tmp/` + asset + `" "/tmp/` + asset + `.sha256"`,
	} {
		if !strings.Contains(rel, want) {
			t.Errorf("release.yml lacks %q: docs serve would download nothing", want)
		}
	}
	if !strings.Contains(rel, `asset="`+asset+`"`) {
		t.Errorf("release.yml builds an asset not named %s", asset)
	}
	// The build takes minutes; it must finish before the re-verify that
	// closes the tag-still-main-head window, never inside it.
	gate := strings.Index(rel, "name: Run the publish gate")
	build := strings.Index(rel, "name: Build the docs-site archive")
	reverify := strings.Index(rel, "name: Re-verify the tag is still main head")
	if gate < 0 || build < 0 || reverify < 0 || !(gate < build && build < reverify) {
		t.Errorf("release.yml step order gate=%d build=%d reverify=%d; want gate < build < reverify", gate, build, reverify)
	}
}

// `docs serve --help` is a help request like every other: it prints on
// stdout and exits 0, so `gofastr docs serve --help | less` shows the
// flags. It used to be the one help that went to stderr.
func TestDocsServeHelpPrintsToStdout(t *testing.T) {
	var out, errOut string
	out = clitest.CovT_capStdout(t, func() {
		errOut = clitest.CovT_capStderr(t, func() { RunDocs([]string{"serve", "--help"}) })
	})
	if !strings.Contains(out, "gofastr docs serve") {
		t.Fatalf("docs serve --help missing on stdout:\n%s", out)
	}
	if strings.TrimSpace(errOut) != "" {
		t.Fatalf("docs serve --help wrote to stderr:\n%s", errOut)
	}
}

func TestDocsServeUsageErrorsWriteOnlyToStderr(t *testing.T) {
	for _, arg := range []string{"--bogus", "extra", "--port=bad"} {
		t.Run(arg, func(t *testing.T) {
			var code int
			var errOut string
			out := clitest.CovT_capStdout(t, func() {
				errOut = clitest.CovT_capStderr(t, func() {
					code = clitest.CovT_capExit(t, func() { RunDocs([]string{"serve", arg}) })
				})
			})
			if code != 2 || out != "" || !strings.Contains(errOut, "Usage:") {
				t.Errorf("exit %d, stdout %q, stderr %q; want usage on stderr and exit 2", code, out, errOut)
			}
		})
	}
}

func TestExtractDocsSiteRejectsDirectoryIndex(t *testing.T) {
	cache, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer cache.Close()
	if err := cache.Mkdir("site", 0o700); err != nil {
		t.Fatal(err)
	}
	data := buildSiteTarball(t, []tarEntry{{name: "index.html", typeflag: tar.TypeDir}})
	if err := extractDocsSite(data, cache, "site"); err == nil {
		t.Fatal("accepted an index directory")
	}
}

func TestWaitForListenerDoesNotReportReadyAfterExit(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	exited := make(chan error, 1)
	exited <- io.EOF
	if waitForListener(t.Context(), ln.Addr().String(), exited) {
		t.Fatal("reported ready after child exited")
	}
	if err := <-exited; err != io.EOF {
		t.Fatalf("lost exit result: %v", err)
	}
}

func TestEnsureDocsSiteRepairsMissingCachedIndex(t *testing.T) {
	const tag = "v0.96.0"
	cache := t.TempDir()
	if err := os.MkdirAll(filepath.Join(cache, tag, "assets"), 0o700); err != nil {
		t.Fatal(err)
	}
	stubRelease(t, tag, buildSiteTarball(t, siteEntries), "")
	dir, err := ensureDocsSite(t.Context(), cache, tag, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "index.html")); err != nil {
		t.Fatal(err)
	}
}
