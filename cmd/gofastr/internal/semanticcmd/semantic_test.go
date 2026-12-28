package semanticcmd

import (
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/semantic"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
)

// covT_unwritableHome points HOME at a regular file so the snapshot dir
// (HOME/.gofastr/semantic/...) can't be created → semantic.Open fails.
func covT_unwritableHome(t *testing.T) {
	t.Helper()
	f := filepath.Join(t.TempDir(), "homefile")
	if err := os.WriteFile(f, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", f)
	t.Setenv("USERPROFILE", f)
	t.Setenv("XDG_STATE_HOME", "")
	t.Setenv("GOFASTR_URL", "")
	t.Setenv("EMBED_BACKEND", "")
}

func TestEmbedIndexOpenErrorExits(t *testing.T) {
	covT_unwritableHome(t)
	clitest.CovT_chdir(t, t.TempDir())
	code := clitest.CovT_capExit(t, func() {
		clitest.CovT_capStdout(t, func() { embedIndex([]string{"."}, false) })
	})
	if code != 1 {
		t.Fatalf("want 1 got %d", code)
	}
}

func TestEmbedQueryOpenErrorExits(t *testing.T) {
	covT_unwritableHome(t)
	code := clitest.CovT_capExit(t, func() {
		clitest.CovT_capStdout(t, func() { embedQuery([]string{"text"}) })
	})
	if code != 1 {
		t.Fatalf("want 1 got %d", code)
	}
}

func TestEmbedStatsOpenErrorExits(t *testing.T) {
	covT_unwritableHome(t)
	code := clitest.CovT_capExit(t, func() {
		clitest.CovT_capStdout(t, func() { embedStats() })
	})
	if code != 1 {
		t.Fatalf("want 1 got %d", code)
	}
}

func TestEmbedClearSucceedsOnMissing(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_STATE_HOME", "")
	clitest.CovT_chdir(t, t.TempDir())
	// No snapshot exists yet → RemoveAll is a no-op success.
	clitest.CovT_capStdout(t, func() { embedClear() })
}

func TestEmbedRemoteQueryStatsConnError(t *testing.T) {
	// Nothing is listening on this loopback port → connection refused.
	const dead = "http://127.0.0.1:1"
	clitest.CovT_chdir(t, t.TempDir())
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GOFASTR_URL", dead)
	code := clitest.CovT_capExit(t, func() {
		clitest.CovT_capStdout(t, func() { embedQuery([]string{"q"}) })
	})
	if code != 1 {
		t.Fatalf("remote query conn-error want 1 got %d", code)
	}
	code = clitest.CovT_capExit(t, func() {
		clitest.CovT_capStdout(t, func() { embedStats() })
	})
	if code != 1 {
		t.Fatalf("remote stats conn-error want 1 got %d", code)
	}
	if _, err := remoteQuery(dead, semantic.Query{Text: "x"}); err == nil {
		t.Fatal("remoteQuery should error on dead host")
	}
	if _, err := remoteGet(dead + "/semantic/stats"); err == nil {
		t.Fatal("remoteGet should error on dead host")
	}
}

// covT_embedSandbox isolates HOME (snapshot dir) and cwd so embed tests
// neither read the real index nor reach any external server.
func covT_embedSandbox(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	// os.UserHomeDir reads USERPROFILE on Windows; HOME alone only isolates
	// Unix. Keep both pointed at the test sandbox so snapshot/WAL files never
	// touch the developer's real index (or collide with another process).
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_STATE_HOME", "")
	if got, err := os.UserHomeDir(); err != nil || filepath.Clean(got) != filepath.Clean(home) {
		t.Fatalf("embed sandbox did not isolate user home: got=%q err=%v want=%q", got, err, home)
	}
	t.Setenv("GOFASTR_URL", "")
	t.Setenv("EMBED_BACKEND", "")
	work := t.TempDir()
	clitest.CovT_chdir(t, work)
	if err := os.WriteFile(filepath.Join(work, "doc.md"), []byte("# Title\nauthentication middleware here\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return work
}

func TestRunEmbedHelpAndUnknown(t *testing.T) {
	covT_embedSandbox(t)
	out := clitest.CovT_capStdout(t, func() { RunSemantic(nil) })
	if !strings.Contains(out, "semantic search") {
		t.Fatalf("help: %s", out)
	}
	out = clitest.CovT_capStdout(t, func() { RunSemantic([]string{"help"}) })
	if !strings.Contains(out, "Subcommands") {
		t.Fatalf("help sub: %s", out)
	}
	code := clitest.CovT_capExit(t, func() {
		clitest.CovT_capStdout(t, func() { RunSemantic([]string{"bogus"}) })
	})
	if code != 2 {
		t.Fatalf("want 2 got %d", code)
	}
}

func TestEmbedIndexQueryStatsClear(t *testing.T) {
	covT_embedSandbox(t)
	var indexOut string
	code := clitest.CovT_capExit(t, func() {
		indexOut = clitest.CovT_capStdout(t, func() { RunSemantic([]string{"index", "."}) })
	})
	if code != -1 {
		t.Fatalf("embed index exited %d: %s", code, indexOut)
	}
	out := clitest.CovT_capStdout(t, func() { RunSemantic([]string{"query", "authentication", "-k", "3", "--hybrid"}) })
	if !strings.HasPrefix(strings.TrimSpace(out), "[") {
		t.Fatalf("query should print JSON array: %s", out)
	}
	clitest.CovT_capStdout(t, func() { RunSemantic([]string{"stats"}) })
	clitest.CovT_capStdout(t, func() { RunSemantic([]string{"clear"}) })
}

func TestEmbedQueryNoArgsExits(t *testing.T) {
	covT_embedSandbox(t)
	code := clitest.CovT_capExit(t, func() {
		clitest.CovT_capStdout(t, func() { embedQuery(nil) })
	})
	if code != 2 {
		t.Fatalf("want 2 got %d", code)
	}
}

func TestEmbedQueryFlagParsing(t *testing.T) {
	covT_embedSandbox(t)
	clitest.CovT_capStdout(t, func() { RunSemantic([]string{"index", "."}) })
	// --mmr value
	clitest.CovT_capStdout(t, func() { embedQuery([]string{"auth", "--mmr", "0.4"}) })
	// bad k
	code := clitest.CovT_capExit(t, func() {
		clitest.CovT_capStdout(t, func() { embedQuery([]string{"auth", "-k", "notnum"}) })
	})
	if code != 2 {
		t.Fatalf("bad k want 2 got %d", code)
	}
	// missing k value
	code = clitest.CovT_capExit(t, func() {
		clitest.CovT_capStdout(t, func() { embedQuery([]string{"auth", "-k"}) })
	})
	if code != 2 {
		t.Fatalf("missing k want 2 got %d", code)
	}
	// missing mmr value
	code = clitest.CovT_capExit(t, func() {
		clitest.CovT_capStdout(t, func() { embedQuery([]string{"auth", "--mmr"}) })
	})
	if code != 2 {
		t.Fatalf("missing mmr want 2 got %d", code)
	}
	// bad mmr
	code = clitest.CovT_capExit(t, func() {
		clitest.CovT_capStdout(t, func() { embedQuery([]string{"auth", "--mmr", "nope"}) })
	})
	if code != 2 {
		t.Fatalf("bad mmr want 2 got %d", code)
	}
	// unknown flag
	code = clitest.CovT_capExit(t, func() {
		clitest.CovT_capStdout(t, func() { embedQuery([]string{"auth", "--zzz"}) })
	})
	if code != 2 {
		t.Fatalf("unknown flag want 2 got %d", code)
	}
}

// `semantic query -k 3 auth` took "-k" as the query and failed on "3"
// as an unknown flag; `-k=3` was an unknown flag; `-k 0` and `-k -5`
// ran with the default; `query ""` printed null; and an unquoted
// `query auth middleware` failed with "unknown flag: middleware". Flags
// go anywhere, in either spelling, and the rest is refused by name.
func TestParseQueryArgs(t *testing.T) {
	for _, args := range [][]string{
		{"auth", "-k", "3"},
		{"-k", "3", "auth"},
		{"-k=3", "auth"},
		{"--k=3", "auth", "--hybrid"},
		{"--mmr=0.4", "-k", "3", "auth"},
		{"-k", "3", "--", "auth"},
	} {
		q, err := parseQueryArgs(args)
		if err != nil {
			t.Errorf("parseQueryArgs(%q): %v", args, err)
			continue
		}
		if q.Text != "auth" || q.K != 3 {
			t.Errorf("parseQueryArgs(%q) = text %q k %d, want auth 3", args, q.Text, q.K)
		}
	}
	if q, err := parseQueryArgs([]string{"--", "-dash"}); err != nil || q.Text != "-dash" {
		t.Errorf("parseQueryArgs(-- -dash) = %+v, %v", q, err)
	}
	for _, args := range [][]string{
		{"auth", "-k", "0"},
		{"auth", "-k", "-5"},
		{""},
		{"  "},
		{"auth", "middleware"},
		{"-k", "3"},
		{"auth", "--zzz"},
		{"auth", "--hybrid=yes"},
	} {
		if q, err := parseQueryArgs(args); err == nil {
			t.Errorf("parseQueryArgs(%q) = %+v, want an error", args, q)
		}
	}
}

func TestChooseEmbedderOllama(t *testing.T) {
	t.Setenv("EMBED_BACKEND", "ollama")
	if _, ok := chooseEmbedder().(*semantic.OllamaEmbedder); !ok {
		t.Fatal("expected OllamaEmbedder when EMBED_BACKEND=ollama")
	}
	t.Setenv("EMBED_BACKEND", "")
	if chooseEmbedder() == nil {
		t.Fatal("stub embedder nil")
	}
}

func TestLocalSnapshotDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_STATE_HOME", "")
	dir := localSnapshotDir()
	if !strings.Contains(dir, filepath.Join(".local", "state", "gofastr", "semantic")) {
		t.Fatalf("snapshot dir = %q", dir)
	}
	t.Chdir(t.TempDir())
	if other := localSnapshotDir(); other == dir {
		t.Fatalf("two working directories share the snapshot dir %q", dir)
	}
}

// Changing the name format orphans every index already on disk; new indexes
// live under $XDG_STATE_HOME/gofastr/semantic/<tag> (or ~/.local/state/...)
// while read-only operations fall back to an existing ~/.gofastr/semantic/<tag>.
func TestLocalSnapshotDirNameIsPinned(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the pinned cwd is the Unix root")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", "")
	t.Chdir("/")
	wantDefault := filepath.Join(home, ".local", "state", "gofastr", "semantic", "42099b4af021")
	assertSnapshotDir(t, false, wantDefault, "default /")
	assertLegacySnapshotFallback(t, home, wantDefault)
	assertXDGSnapshotOverrides(t, wantDefault)
	assertReadSnapshotStatErrors(t)
	assertUnsetHomeSnapshotError(t)
}

func assertReadSnapshotStatErrors(t *testing.T) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(t.TempDir(), "absent")
	if _, err := resolveWithLegacySnapshotDir(filepath.Join(file, "child"), missing, true); err == nil {
		t.Fatal("non-NotExist error on XDG stat was swallowed")
	}
	if _, err := resolveWithLegacySnapshotDir(missing, filepath.Join(file, "child"), true); err == nil {
		t.Fatal("non-NotExist error on legacy stat was swallowed")
	}
	legacyDir := t.TempDir()
	if _, err := resolveWithLegacySnapshotDir(filepath.Join(file, "sub", "tag"), legacyDir, false); err == nil {
		t.Fatal("migration MkdirAll error was swallowed")
	}
	// Renaming a directory into its own descendant fails with EINVAL, proving Rename error propagation.
	if _, err := resolveWithLegacySnapshotDir(filepath.Join(legacyDir, "child"), legacyDir, false); err == nil {
		t.Fatal("migration Rename error was swallowed")
	}
}

func assertSnapshotDir(t *testing.T, readOnly bool, want, label string) {
	t.Helper()
	if got, err := resolveSnapshotDir(readOnly); err != nil || got != want {
		t.Fatalf("%s (readOnly=%v) = %q (%v), want %q", label, readOnly, got, err, want)
	}
}

func assertLegacySnapshotFallback(t *testing.T, home, wantDefault string) {
	t.Helper()
	legacy := filepath.Join(home, ".gofastr", "semantic", "42099b4af021")
	if err := os.MkdirAll(filepath.Dir(legacy), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacy, []byte("not-a-dir"), 0o600); err != nil {
		t.Fatal(err)
	}
	assertSnapshotDir(t, true, wantDefault, "non-dir legacy ignored")
	if err := os.Remove(legacy); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(legacy, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacy, "marker"), []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}
	assertSnapshotDir(t, true, legacy, "read-only legacy fallback")
	xdg := t.TempDir()
	t.Setenv("XDG_STATE_HOME", xdg)
	wantXDG := filepath.Join(xdg, "gofastr", "semantic", "42099b4af021")
	assertSnapshotDir(t, false, wantXDG, "explicit XDG_STATE_HOME write with legacy")
	assertSnapshotDir(t, true, wantXDG, "explicit XDG_STATE_HOME read with legacy")
	t.Setenv("XDG_STATE_HOME", "")

	// An active legacy writer (semantic watch) blocks migration without moving the directory.
	active, err := semantic.Open(semantic.Options{
		Embedder: semantic.NewStubEmbedder(16),
		Keyword:  semantic.NewMemoryKeyword(),
		Path:     legacy,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := resolveSnapshotDir(false); err == nil {
		_ = active.Close()
		t.Fatal("writable open migrated legacy dir while an active writer held its lock")
	}
	if _, err := os.Stat(legacy); err != nil {
		_ = active.Close()
		t.Fatalf("legacy dir disappeared while active writer held its lock: %v", err)
	}
	if err := active.Close(); err != nil {
		t.Fatal(err)
	}

	// Writable open migrates legacy into XDG once unlocked, preserving existing files.
	assertSnapshotDir(t, false, wantDefault, "write migrates legacy to XDG")
	if _, err := os.Stat(filepath.Join(wantDefault, "marker")); err != nil {
		t.Fatalf("migrated XDG dir missing legacy contents: %v", err)
	}
	if _, err := os.Stat(legacy); !os.IsNotExist(err) {
		t.Fatalf("legacy dir still present after migration: %v", err)
	}
}

func assertXDGSnapshotOverrides(t *testing.T, wantDefault string) {
	t.Helper()
	t.Setenv("XDG_STATE_HOME", "relative/state")
	assertSnapshotDir(t, false, wantDefault, "relative XDG_STATE_HOME ignored")

	t.Setenv("XDG_STATE_HOME", "")
	assertSnapshotDir(t, true, wantDefault, "XDG dir wins once present")
}

func assertUnsetHomeSnapshotError(t *testing.T) {
	t.Helper()
	t.Setenv("HOME", "")
	t.Setenv("XDG_STATE_HOME", "")
	if got, err := resolveSnapshotDir(false); err == nil {
		t.Fatalf("unset HOME and XDG_STATE_HOME returned %q, want error", got)
	}
}

func TestEmbedRemoteQueryAndStats(t *testing.T) {
	covT_embedSandbox(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/semantic/query":
			w.Write([]byte(`{"hits":[{"chunk":{"doc_id":"a.go","text":"x"},"score":0.9}]}`))
		case "/semantic/stats":
			w.Write([]byte(`{"docs":1,"chunks":2}`))
		default:
			http.Error(w, "no", http.StatusNotFound)
		}
	}))
	defer srv.Close()
	t.Setenv("GOFASTR_URL", srv.URL)

	out := clitest.CovT_capStdout(t, func() { RunSemantic([]string{"query", "x"}) })
	if !strings.Contains(out, "a.go") {
		t.Fatalf("remote query: %s", out)
	}
	out = clitest.CovT_capStdout(t, func() { RunSemantic([]string{"stats"}) })
	if !strings.Contains(out, "docs") {
		t.Fatalf("remote stats: %s", out)
	}
}

func TestRemoteURLMayEndInASlash(t *testing.T) {
	covT_embedSandbox(t)
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		w.Write([]byte(`{"hits":[]}`))
	}))
	defer srv.Close()
	t.Setenv("GOFASTR_URL", srv.URL+"/")
	clitest.CovT_capStdout(t, func() {
		RunSemantic([]string{"query", "x"})
		RunSemantic([]string{"stats"})
	})
	if got := strings.Join(paths, " "); got != "/semantic/query /semantic/stats" {
		t.Errorf("requests with a trailing slash in GOFASTR_URL went to %q", got)
	}
}

// A remote hit's metadata past 2^53 prints with its digits: decoding the
// peer's response into map[string]any read it as a float64 and printed
// 9007199254740992.
func TestRemoteQueryKeepsBigIntegers(t *testing.T) {
	covT_embedSandbox(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"hits":[{"chunk":{"doc_id":"a.go","text":"x","metadata":{"row_id":9007199254740993,"line":12}},"score":0.9}]}`))
	}))
	defer srv.Close()
	t.Setenv("GOFASTR_URL", srv.URL)
	out := clitest.CovT_capStdout(t, func() { RunSemantic([]string{"query", "x"}) })
	if !strings.Contains(out, `"row_id": 9007199254740993`) || !strings.Contains(out, `"line": 12`) {
		t.Fatalf("remote query printed:\n%s", out)
	}
}

func TestRemoteQueryHTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "bad", http.StatusInternalServerError)
	}))
	defer srv.Close()
	if _, err := remoteQuery(srv.URL, semantic.Query{Text: "x"}); err == nil {
		t.Fatal("expected HTTP error from remoteQuery")
	}
	if _, err := remoteGet(srv.URL + "/semantic/stats"); err == nil {
		t.Fatal("expected HTTP error from remoteGet")
	}
}

func TestPrintHits(t *testing.T) {
	out := clitest.CovT_capStdout(t, func() {
		printHits([]semantic.Hit{{Chunk: semantic.Chunk{DocID: "x.go", Text: "hi"}, Score: 0.5}})
	})
	if !strings.Contains(out, "x.go") {
		t.Fatalf("printHits: %s", out)
	}
}

func TestSemanticEncodeFailureExits(t *testing.T) {
	output := clitest.CovT_capStdout(t, func() {
		defer cli.BeginJSON()()
		code := clitest.CovT_capExit(t, func() {
			printHits([]semantic.Hit{{Score: math.NaN()}})
		})
		if code != 1 {
			t.Fatalf("encode failure exit = %d, want 1", code)
		}
	})
	var document struct{ Error string }
	if err := json.Unmarshal([]byte(output), &document); err != nil || document.Error == "" {
		t.Fatalf("encode failure = %q, error = %v", output, err)
	}
}

func TestSemanticFailuresAreJSON(t *testing.T) {
	// A mistake in the command line is bad usage, exit 2; a failing
	// index or remote is an operational error, exit 1.
	for _, tc := range []struct {
		args     []string
		wantCode int
	}{
		{[]string{"query", "x", "-k", "abc"}, 2},
		{[]string{"query", "x", "--mmr", "invalid"}, 2},
		{[]string{"query"}, 2},
		{[]string{"query", "x"}, 1},
		{[]string{"stats"}, 1},
	} {
		t.Run("local", func(t *testing.T) {
			covT_unwritableHome(t)
			assertSemanticJSONError(t, tc.args, tc.wantCode)
		})
	}
	for _, status := range []int{http.StatusBadGateway, http.StatusOK} {
		t.Run("remote", func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(status)
				w.Write([]byte("not a JSON response"))
			}))
			defer srv.Close()
			t.Setenv("GOFASTR_URL", srv.URL)
			for _, args := range [][]string{{"query", "x"}, {"stats"}} {
				assertSemanticJSONError(t, args, 1)
			}
		})
	}
}

func assertSemanticJSONError(t *testing.T, args []string, wantCode int) {
	t.Helper()
	code := 0
	output := clitest.CovT_capStdout(t, func() {
		code = clitest.CovT_capExit(t, func() { RunSemantic(args) })
	})
	var document struct{ Error string }
	if err := json.Unmarshal([]byte(output), &document); err != nil || document.Error == "" || code != wantCode {
		t.Errorf("args=%v exit=%d want=%d error=%v stdout=%s", args, code, wantCode, err, output)
	}
}

// `semantic clear` ran os.RemoveAll on the index directory while a
// `semantic watch` held its writer lock: the lock file was unlinked, so a
// second watcher locked a fresh inode and two writers shared one WAL
// (2026-10-31 bug hunt S62). Clear now refuses while the lock is held.
func TestClearRefusesWhileWatcherRuns(t *testing.T) {
	covT_embedSandbox(t)
	w, err := openLocalIndex(false)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	if err := w.Add(context.Background(), semantic.Document{ID: "d", Text: "held"}); err != nil {
		t.Fatal(err)
	}
	dir := localSnapshotDir()
	lock := filepath.Join(dir, "lock")
	before, err := os.Stat(lock)
	if err != nil {
		t.Fatal(err)
	}
	code := clitest.CovT_capExit(t, func() {
		clitest.CovT_capStdout(t, func() { embedClear() })
	})
	if code != 1 {
		t.Fatalf("clear beside a running writer exited %d, want 1", code)
	}
	after, err := os.Stat(lock)
	if err != nil {
		t.Fatalf("clear removed the lock a running writer holds: %v", err)
	}
	if !os.SameFile(before, after) {
		t.Fatal("clear replaced the lock file a running writer holds")
	}
	if _, err := os.Stat(filepath.Join(dir, "store.wal")); err != nil {
		t.Fatalf("clear removed the running writer's WAL: %v", err)
	}
}

// With no writer, clear empties the index but keeps the lock file, so a
// watcher that starts mid-clear contends for the same lock.
func TestClearKeepsLockFile(t *testing.T) {
	covT_embedSandbox(t)
	w, err := openLocalIndex(false)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Add(context.Background(), semantic.Document{ID: "d", Text: "gone"}); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	dir := localSnapshotDir()
	clitest.CovT_capStdout(t, func() { embedClear() })
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "lock" {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("after clear the index dir holds %v, want only the lock file", names)
	}
	r, err := openLocalIndex(false)
	if err != nil {
		t.Fatalf("writer open after clear: %v", err)
	}
	defer r.Close()
	if s := r.Stats(); s.Docs != 0 {
		t.Fatalf("index after clear has %d docs, want 0", s.Docs)
	}
}

func TestClearAndStatsRefuseArguments(t *testing.T) {
	covT_embedSandbox(t)
	clitest.CovT_capStdout(t, func() { RunSemantic([]string{"index", "."}) })
	code, stderr := clitest.CovT_capUsage(t, func() { RunSemantic([]string{"clear", "../other"}) })
	if code != 2 || !strings.Contains(stderr, "../other") {
		t.Errorf("clear ../other: exit %d, stderr %q; want exit 2 naming the argument", code, stderr)
	}
	if out := clitest.CovT_capStdout(t, func() { RunSemantic([]string{"stats"}) }); !strings.Contains(out, `"docs": 1`) {
		t.Errorf("clear ../other emptied the index of the current directory: %s", out)
	}
	if out := clitest.CovT_capStdout(t, func() { RunSemantic([]string{"stats", "--json"}) }); !strings.Contains(out, `"docs": 1`) {
		t.Errorf("stats --json printed %q, want the index's numbers", out)
	}
	assertSemanticJSONError(t, []string{"stats", "../other"}, 2)
	assertSemanticJSONError(t, []string{"stats", "--json", "../other"}, 2)
}

// Pins: the CLI's remote semantic helpers are bounded per attempt (deadline).
// (family enumeration; tier T3).
// Family: every outbound probe carries an operative per-attempt deadline.
// Pinned sibling (green today): TestBootProbeClientTimesOut
// (cmd/gofastr/examples_appspec_test.go:684) pins bootProbeClient
// (&http.Client{Timeout: 5s}, :522). The byte-cap arm for these same two
// helpers landed as TestSemanticRemoteRedBodyCapped
// (semantic_remote_red_test.go); the time arm is the unpinned half.
// Property: the CLI's remote semantic helpers are bounded per attempt — a
// GOFASTR_URL peer that accepts the connection but never responds must
// fail the call, not hang it.
// Surfaces: cmd/gofastr/internal/semanticcmd/semantic.go::remoteQuery :306
// (http.Post, default client) and ::remoteGet :329 (http.Get, default
// client) — zero timeout
// on either; embedStats/embedClear dispatch runs them straight from flag
// handling.
// Finding: a wedged remote peer (frozen dev box, black-holing proxy)
// stalls the gofastr CLI forever — no error, no deadline, the process has
// to be killed by hand. Probe-verified below: a peer that never writes
// headers holds both helpers past a 3s watchdog.
// Fix direction: one package-level client with an operative Timeout (the
// bootProbeClient shape) shared by both helpers; a timed-out peer then
// surfaces as the transport error the callers already print.

func TestSemanticRemoteRedDeadline(t *testing.T) {
	t.Run("query", func(t *testing.T) {
		srv := newSemanticRemoteRedWedgedPeer(t)
		done := make(chan struct{}, 1)
		go func() {
			_, _ = remoteQuery(srv.URL, semantic.Query{Text: "x"})
			done <- struct{}{}
		}()
		select {
		case <-done:
			// bounded: the call failed fast on its own
		case <-time.After(3 * time.Second):
			t.Errorf("SECURITY: [semantic-remote-deadline] remoteQuery still blocked 3s into a peer that accepts the connection and never responds — semantic.go:299 http.Post runs on the default client with zero timeout, so a wedged GOFASTR_URL peer hangs the CLI forever; the byte-cap arm of this property already landed (semantic_remote_red_test.go), the deadline arm needs a Timeout-bearing client")
		}
	})

	t.Run("get", func(t *testing.T) {
		srv := newSemanticRemoteRedWedgedPeer(t)
		done := make(chan struct{}, 1)
		go func() {
			_, _ = remoteGet(srv.URL + "/semantic/stats")
			done <- struct{}{}
		}()
		select {
		case <-done:
			// bounded: the call failed fast on its own
		case <-time.After(3 * time.Second):
			t.Errorf("SECURITY: [semantic-remote-deadline] remoteGet still blocked 3s into a peer that accepts the connection and never responds — semantic.go:318 http.Get runs on the default client with zero timeout, so a wedged GOFASTR_URL peer hangs the CLI forever; the byte-cap arm of this property already landed (semantic_remote_red_test.go), the deadline arm needs a Timeout-bearing client")
		}
	})
}

// newSemanticRemoteRedWedgedPeer mirrors newSemanticRemoteRedPeer's shape
// (same fixture family, one file over) for the time arm: it accepts every
// request and never writes a byte until the test releases it. Cleanup
// releases the handler before closing the server so srv.Close cannot
// block on the wedged request.
func newSemanticRemoteRedWedgedPeer(t *testing.T) *httptest.Server {
	t.Helper()
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) })
	return srv
}

// A local query or stats beside a running `semantic watch` snapshotted
// and truncated the watcher's WAL on Close (2026-10-27 bug bash B37).
// Both open the index read-only now: they see the writer's records and
// leave its files alone.
func TestLocalQueryBesideWriter(t *testing.T) {
	covT_embedSandbox(t)
	w, err := openLocalIndex(false)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	if err := w.Add(context.Background(), semantic.Document{ID: "d", Text: "authentication middleware"}); err != nil {
		t.Fatal(err)
	}
	walPath := filepath.Join(localSnapshotDir(), "store.wal")
	before, err := os.ReadFile(walPath)
	if err != nil {
		t.Fatal(err)
	}
	out := clitest.CovT_capStdout(t, func() { embedQuery([]string{"authentication"}) })
	if !strings.Contains(out, `"doc_id": "d"`) {
		t.Errorf("query beside the writer missed its document: %s", out)
	}
	out = clitest.CovT_capStdout(t, func() { embedStats() })
	if !strings.Contains(out, `"docs": 1`) {
		t.Errorf("stats beside the writer: %s", out)
	}
	after, err := os.ReadFile(walPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatalf("query/stats changed the writer's WAL: %d bytes -> %d", len(before), len(after))
	}
}

// A mount with a token answered 401 to every remote query and stats call:
// the CLI read no token and sent no Authorization header (2026-10-27 bug
// bash B39).
func TestRemoteCallsSendToken(t *testing.T) {
	t.Setenv("GOFASTR_SEMANTIC_TOKEN", "tok-1") // not-a-secret: test fixture
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok-1" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"hits":[]}`))
	}))
	defer srv.Close()
	if _, err := remoteQuery(srv.URL, semantic.Query{Text: "x"}); err != nil {
		t.Fatalf("remoteQuery: %v", err)
	}
	if _, err := remoteGet(srv.URL + "/semantic/stats"); err != nil {
		t.Fatalf("remoteGet: %v", err)
	}
}

// Without the variable no Authorization header goes out.
func TestRemoteCallsOmitUnsetToken(t *testing.T) {
	t.Setenv("GOFASTR_SEMANTIC_TOKEN", "")
	var sent atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := r.Header["Authorization"]; ok {
			sent.Store(true)
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	if _, err := remoteGet(srv.URL + "/semantic/stats"); err != nil {
		t.Fatalf("remoteGet: %v", err)
	}
	if sent.Load() {
		t.Fatal("an Authorization header went out with no token set")
	}
}

// The token goes to GOFASTR_URL only: a redirect is refused, so a peer
// cannot forward the credential to a host the user never named.
func TestRemoteCallsRefuseRedirect(t *testing.T) {
	t.Setenv("GOFASTR_SEMANTIC_TOKEN", "tok-1") // not-a-secret: test fixture
	var reached atomic.Bool
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached.Store(true)
		_, _ = w.Write([]byte(`{"hits":[]}`))
	}))
	defer other.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	if _, err := remoteQuery(srv.URL, semantic.Query{Text: "x"}); err == nil {
		t.Error("remoteQuery followed a redirect")
	}
	if _, err := remoteGet(srv.URL + "/semantic/stats"); err == nil {
		t.Error("remoteGet followed a redirect")
	}
	if reached.Load() {
		t.Fatal("a redirect reached another host")
	}
}

// TestSemanticRemoteRedBodyCapped points the CLI's remote semantic helpers
// at a paced peer that serves more than the conventional 1 MiB cap and
// counts every body byte the CLI reads. Both helpers must stop pulling
// bytes once past the cap (error or truncation at the cap), not drain the
// peer's whole stream into heap.
//
// The count is taken where the helpers read the response body, not at the
// peer's Write calls: loopback socket buffers on a CI runner absorb a
// megabyte or more the client never reads, so a server-side count read
// 2.1 MiB against a correctly capped client and flaked the gate.
func TestSemanticRemoteRedBodyCapped(t *testing.T) {
	const bodyTotal = 4 << 20 // peer sends 4 MiB; cap convention is 1 MiB
	const maxDelivered = 2 << 20

	t.Run("query", func(t *testing.T) {
		var delivered atomic.Int64
		srv := newSemanticRemoteRedPeer(t, bodyTotal)
		defer srv.Close()
		countRemoteReads(t, &delivered)

		_, err := remoteQuery(srv.URL, semantic.Query{Text: "x"})
		if d := delivered.Load(); d > maxDelivered {
			t.Errorf("SECURITY: [semantic-remote-unbounded] remoteQuery pulled %d bytes from the peer before returning (err=%v) — the response reads in semantic.go (remoteQuery :305/:311, remoteGet :324/:327) carry no byte cap; repo convention is io.LimitReader(resp.Body, 1 MiB) on peer responses so a dribbling peer errors at the cap instead of being buffered whole", d, err)
		}
	})

	t.Run("get", func(t *testing.T) {
		var delivered atomic.Int64
		srv := newSemanticRemoteRedPeer(t, bodyTotal)
		defer srv.Close()
		countRemoteReads(t, &delivered)

		_, _ = remoteGet(srv.URL + "/semantic/stats")
		if d := delivered.Load(); d > maxDelivered {
			t.Errorf("SECURITY: [semantic-remote-unbounded] remoteGet pulled %d bytes from the peer (err=nil expected: ReadAll succeeds) — the response reads in semantic.go (remoteQuery :305/:311, remoteGet :324/:327) carry no byte cap; repo convention is io.LimitReader(resp.Body, 1 MiB) on peer responses so a dribbling peer errors at the cap instead of being buffered whole", d)
		}
	})
}

// countRemoteReads swaps remoteHTTPClient for one whose response bodies
// add every byte read through them to delivered, restoring the original
// client when the test ends. The timeout is kept, so the client under test
// differs only in the counting.
func countRemoteReads(t *testing.T, delivered *atomic.Int64) {
	t.Helper()
	orig := remoteHTTPClient
	remoteHTTPClient = &http.Client{
		Timeout:   orig.Timeout,
		Transport: countingTransport{delivered: delivered},
	}
	t.Cleanup(func() { remoteHTTPClient = orig })
}

type countingTransport struct{ delivered *atomic.Int64 }

func (c countingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := http.DefaultTransport.RoundTrip(r)
	if err != nil {
		return nil, err
	}
	resp.Body = &countingBody{ReadCloser: resp.Body, delivered: c.delivered}
	return resp, nil
}

type countingBody struct {
	io.ReadCloser
	delivered *atomic.Int64
}

func (b *countingBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.delivered.Add(int64(n))
	return n, err
}

// newSemanticRemoteRedPeer serves /semantic/query and /semantic/stats with
// a JSON value that never terminates (`{"hits":[` + spaces), dribbled in
// 64 KiB chunks. A write deadline bounds the handler against a client
// that stops reading.
func newSemanticRemoteRedPeer(t *testing.T, total int) *httptest.Server {
	t.Helper()
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/semantic/query", "/semantic/stats":
		default:
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		chunk := make([]byte, 64<<10)
		for i := range chunk {
			chunk[i] = ' '
		}
		copy(chunk, `{"hits":[`) // legal JSON prefix: decoder keeps pulling
		sent := 0
		for sent < total {
			n, err := w.Write(chunk)
			sent += n
			if err != nil {
				return
			}
			time.Sleep(200 * time.Microsecond)
		}
	}))
	srv.Config.WriteTimeout = 5 * time.Second
	srv.Start()
	return srv
}

// An unknown subcommand or an unknown query flag is a usage error: the
// ✗ line goes to stderr and the exit status is 2, like every other
// gofastr command. Both used to exit 1.
func TestSemanticUsageErrorsExitTwoOnStderr(t *testing.T) {
	for name, args := range map[string][]string{
		"unknown subcommand": {"bogus-sub"},
		"unknown query flag": {"query", "--zzz-unknown-flag=1"},
		"missing query":      {"query"},
	} {
		var code int
		var errOut string
		clitest.CovT_capStdout(t, func() {
			errOut = clitest.CovT_capStderr(t, func() {
				code = clitest.CovT_capExit(t, func() { RunSemantic(args) })
			})
		})
		if code != 2 {
			t.Errorf("semantic %s: exit %d, want 2", name, code)
		}
		if !strings.Contains(errOut, "✗") {
			t.Errorf("semantic %s: diagnostic missing on stderr:\n%s", name, errOut)
		}
	}
}
