package semanticcmd

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/battery/semantic"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
)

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
// while an existing ~/.gofastr/semantic/<tag> continues to resolve.
func TestLocalSnapshotDirNameIsPinned(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the pinned cwd is the Unix root")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", "")
	t.Chdir("/")
	wantDefault := filepath.Join(home, ".local", "state", "gofastr", "semantic", "42099b4af021")
	if got := localSnapshotDir(); got != wantDefault {
		t.Fatalf("snapshot dir for / = %q, want %q (first 12 hex of sha1(\"/\"))", got, wantDefault)
	}

	// Absolute XDG_STATE_HOME overrides ~/.local/state; relative XDG_STATE_HOME is ignored.
	xdg := t.TempDir()
	t.Setenv("XDG_STATE_HOME", xdg)
	wantXDG := filepath.Join(xdg, "gofastr", "semantic", "42099b4af021")
	if got := localSnapshotDir(); got != wantXDG {
		t.Fatalf("XDG_STATE_HOME snapshot dir = %q, want %q", got, wantXDG)
	}
	t.Setenv("XDG_STATE_HOME", "relative/state")
	if got := localSnapshotDir(); got != wantDefault {
		t.Fatalf("relative XDG_STATE_HOME snapshot dir = %q, want %q", got, wantDefault)
	}

	// Pre-existing legacy ~/.gofastr/semantic/<tag> is kept when no XDG dir exists yet.
	t.Setenv("XDG_STATE_HOME", "")
	legacy := filepath.Join(home, ".gofastr", "semantic", "42099b4af021")
	if err := os.MkdirAll(legacy, 0o700); err != nil {
		t.Fatal(err)
	}
	if got := localSnapshotDir(); got != legacy {
		t.Fatalf("existing legacy snapshot dir = %q, want %q", got, legacy)
	}

	// Once the XDG dir exists, it takes precedence over the legacy dir.
	if err := os.MkdirAll(wantDefault, 0o700); err != nil {
		t.Fatal(err)
	}
	if got := localSnapshotDir(); got != wantDefault {
		t.Fatalf("XDG dir should win once present: got %q, want %q", got, wantDefault)
	}

	// With HOME unset and XDG_STATE_HOME set, no relative .gofastr fallback is consulted.
	cwd := t.TempDir()
	t.Chdir(cwd)
	t.Setenv("HOME", "")
	t.Setenv("XDG_STATE_HOME", xdg)
	relLegacy := filepath.Join(cwd, ".gofastr", "semantic", filepath.Base(localSnapshotDir()))
	if err := os.MkdirAll(relLegacy, 0o700); err != nil {
		t.Fatal(err)
	}
	if got := localSnapshotDir(); !strings.HasPrefix(got, xdg) {
		t.Fatalf("unset HOME must not fall back to relative .gofastr: got %q", got)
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
