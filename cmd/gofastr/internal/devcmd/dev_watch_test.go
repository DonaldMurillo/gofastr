//gofastr:test-reads /framework/mcp_contracts_analyzers.go
//gofastr:test-reads /scripts/dev-watch.sh

package devcmd

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/treetest"
)

func watched(root string, w *Watch) []string {
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved
	}
	var got []string
	for p := range w.Scan() {
		rel, _ := filepath.Rel(root, p)
		got = append(got, filepath.ToSlash(rel))
	}
	slices.Sort(got)
	return got
}

func TestWatcherKeepsGenSourcePackages(t *testing.T) {
	root := t.TempDir()
	treetest.Write(t, root, map[string]string{
		"go.mod":     "module example.com/w\n\ngo 1.22\n",
		"main.go":    "package main\n\nimport (\n\t_ \"example.com/w/gen\"\n\t_ \"example.com/w/internal/gen\"\n)\n\nfunc main() {}\n",
		"gen/api.go": "package gen\n", "internal/gen/m.go": "package gen\n",
		"web/dist/app.js": "x", "dist/bundle.js": "x", "tmp/scratch.go": "package scratch\n",
		"node_modules/x/i.js": "x", ".gofastr/state.md": "x",
	})
	want := []string{"gen/api.go", "internal/gen/m.go", "main.go", "web/dist/app.js"}
	if got := watched(root, NewWatch(context.Background(), root, ".", nil)); !slices.Equal(got, want) {
		t.Fatalf("watched %v, want %v", got, want)
	}
}

func TestWatcherWalksPkgGen(t *testing.T) {
	root := t.TempDir()
	treetest.Write(t, root, map[string]string{"go.mod": "module example.com/w\n\ngo 1.22\n", "gen/main.go": "package main\n\nfunc main() {}\n"})
	want := []string{"gen/main.go"}
	if got := watched(root, NewWatch(context.Background(), root, "./gen", nil)); !slices.Equal(got, want) {
		t.Fatalf("watched %v, want %v", got, want)
	}
	noErr(t, os.Remove(filepath.Join(root, "go.mod")))
	if got := watched(root, NewWatch(context.Background(), root, "./gen", nil)); !slices.Equal(got, want) {
		t.Fatalf("watched %v with go list failing, want %v", got, want)
	}
}

func TestWatcherKeepsGraphOnBrokenSave(t *testing.T) {
	root := t.TempDir()
	treetest.Write(t, root, map[string]string{
		"go.mod": "module example.com/w\n\ngo 1.22\n", "main.go": "package main\n\nimport _ \"example.com/w/gen\"\n\nfunc main() {}\n", "gen/api.go": "package gen\n",
	})
	w := NewWatch(context.Background(), root, ".", nil)
	treetest.Write(t, root, map[string]string{"main.go": "package main\n\nimport _ \"example.com/w/gen\n\nfunc main() {}\n"})
	w.Refresh()
	if got := watched(root, w); !slices.Contains(got, "gen/api.go") {
		t.Fatalf("watched %v after half-typed import", got)
	}
	treetest.Write(t, root, map[string]string{"go.mod": "not a go.mod"})
	w.Refresh()
	if got := watched(root, w); !slices.Contains(got, "gen/api.go") {
		t.Fatalf("watched %v after broken save", got)
	}
}

func TestRebaseKeepsRealChanges(t *testing.T) {
	since, dir := time.Now(), t.TempDir()
	fresh, gone := filepath.Join(dir, "fresh.go"), filepath.Join(dir, "gone.go")
	curr := map[string]time.Time{fresh: since.Add(time.Minute)}
	if next := rebase(map[string]time.Time{}, curr, since); !Changed(next, curr) {
		t.Errorf("fresh file joined as baseline: %v", next)
	}
	prev := map[string]time.Time{gone: since.Add(-time.Hour)}
	if next := rebase(prev, map[string]time.Time{}, since); !Changed(next, map[string]time.Time{}) {
		t.Errorf("gone file dropped from snapshot: %v", next)
	}
}

func TestRefreshKeepsNewestGraph(t *testing.T) {
	root := t.TempDir()
	treetest.Write(t, root, map[string]string{"gen/a.go": "package gen\n", "main.go": "package main\n"})
	release := make(chan struct{})
	var calls int
	var mu sync.Mutex
	prev := listDeps
	listDeps = func(context.Context, string, string, []string) ([]string, error) {
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		switch n {
		case 1:
			return []string{root}, nil
		case 2:
			<-release
			return []string{root}, nil
		default:
			return []string{root, filepath.Join(root, "gen")}, nil
		}
	}
	t.Cleanup(func() { listDeps = prev })
	w := NewWatch(context.Background(), root, ".", nil)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); w.Refresh() }()
	time.Sleep(50 * time.Millisecond)
	go func() { defer wg.Done(); w.Refresh() }()
	time.Sleep(50 * time.Millisecond)
	close(release)
	wg.Wait()
	if got := watched(root, w); !slices.Contains(got, "gen/a.go") {
		t.Fatalf("older graph overwrote newer: %v", got)
	}
}

func TestRefreshDropsRemovedImport(t *testing.T) {
	root := t.TempDir()
	treetest.Write(t, root, map[string]string{
		"go.mod": "module example.com/w\n\ngo 1.22\n", "main.go": "package main\n\nimport _ \"example.com/w/gen\"\n\nfunc main() {}\n", "gen/api.go": "package gen\n",
	})
	w := NewWatch(context.Background(), root, ".", nil)
	if !slices.Contains(watched(root, w), "gen/api.go") {
		t.Fatal("imported gen/ missing")
	}
	treetest.Write(t, root, map[string]string{"main.go": "package main\n\nfunc main() {}\n"})
	w.Refresh()
	if slices.Contains(watched(root, w), "gen/api.go") {
		t.Fatal("gen/ stayed watched after import dropped")
	}
}

func TestWatchQueryEndsOnCancel(t *testing.T) {
	ln := must(net.Listen("tcp", "127.0.0.1:0"))(t)
	defer ln.Close()
	var held []net.Conn
	var mu sync.Mutex
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			held = append(held, c)
			mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		mu.Lock()
		defer mu.Unlock()
		for _, c := range held {
			c.Close()
		}
	})
	root := t.TempDir()
	treetest.Write(t, root, map[string]string{
		"go.mod":  "module example.com/w\n\ngo 1.22\n\nrequire example.invalid/stall v1.0.0\n",
		"main.go": "package main\n\nimport _ \"example.invalid/stall\"\n\nfunc main() {}\n",
	})
	for k, v := range map[string]string{"GOPROXY": "http://" + ln.Addr().String(), "GOFLAGS": "-mod=mod", "GOSUMDB": "off", "GONOSUMDB": "", "GOPRIVATE": "", "GONOPROXY": "", "GOWORK": "off"} {
		t.Setenv(k, v)
	}
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(300*time.Millisecond, cancel)
	start := time.Now()
	NewWatch(ctx, root, ".", nil)
	if took := time.Since(start); took > 8*time.Second {
		t.Fatalf("dependency query ran %v past cancel", took)
	}
}

func TestWatchUsesBuildEnv(t *testing.T) {
	root := t.TempDir()
	treetest.Write(t, root, map[string]string{
		"go.mod": "module example.com/w\n\ngo 1.22\n", "main.go": "package main\n\nfunc main() {}\n",
		"nocgo.go": "//go:build !cgo\n\npackage main\n\nimport _ \"example.com/w/gen\"\n", "gen/api.go": "package gen\n",
	})
	if !slices.Contains(watched(root, NewWatch(context.Background(), root, ".", append(os.Environ(), "CGO_ENABLED=0"))), "gen/api.go") {
		t.Fatal("CGO_ENABLED=0 missed gen/api.go")
	}
	if slices.Contains(watched(root, NewWatch(context.Background(), root, ".", append(os.Environ(), "CGO_ENABLED=1"))), "gen/api.go") {
		t.Fatal("CGO_ENABLED=1 unexpectedly watched gen/api.go")
	}
}

func TestRefreshIsNotAChange(t *testing.T) {
	root := t.TempDir()
	treetest.Write(t, root, map[string]string{"main.go": "package main\n", "gen/api.go": "package gen\n"})
	old := time.Now().Add(-time.Hour)
	touch := func(f string, at time.Time) { noErr(t, os.Chtimes(filepath.Join(root, f), at, at)) }
	touch("main.go", old)
	touch("gen/api.go", old)
	var graph []string
	var mu sync.Mutex
	prev := listDeps
	listDeps = func(context.Context, string, string, []string) ([]string, error) {
		mu.Lock()
		defer mu.Unlock()
		return graph, nil
	}
	t.Cleanup(func() { listDeps = prev })
	setGraph := func(dirs ...string) { mu.Lock(); graph = dirs; mu.Unlock() }

	setGraph(root)
	poll := NewWatch(context.Background(), root, ".", nil).Poller(ScanModTimes(root), time.Now())
	if poll.Changed() {
		t.Fatal("untouched tree changed")
	}
	touch("main.go", time.Now())
	if !poll.Changed() {
		t.Fatal("save did not change")
	}
	w := poll.w
	setGraph(root, filepath.Join(root, "gen"))
	w.Refresh()
	if poll.Changed() {
		t.Fatal("gen/ entering walk restarted app")
	}
	touch("gen/api.go", time.Now().Add(time.Second))
	if !poll.Changed() {
		t.Fatal("save in gen/ did not change")
	}
	setGraph(root)
	w.Refresh()
	if poll.Changed() {
		t.Fatal("gen/ leaving walk restarted app")
	}
}

func TestDevTagLinksTheContractAnalyzers(t *testing.T) {
	const analyzers = "github.com/DonaldMurillo/gofastr/framework/contracts/analyzers"
	links := func(args ...string) bool {
		t.Helper()
		out := must(exec.Command("go", append(append([]string{"list", "-buildvcs=false", "-deps"}, args...), "github.com/DonaldMurillo/gofastr/framework")...).Output())(t)
		return strings.Contains(string(out), analyzers+"\n")
	}
	t.Setenv("GOENV", "off")
	t.Setenv("GOFLAGS", "")
	if links() || !links(devTagsFlag()) {
		t.Errorf("contract analyzers tag mismatch for %s", devTagsFlag())
	}
}

var goflagsTags = map[string]string{
	"":                                       "-tags=gofastr_dev",
	"-mod=mod":                               "-tags=gofastr_dev",
	"-tags=":                                 "-tags=gofastr_dev",
	"-tags=fts5":                             "-tags=fts5,gofastr_dev",
	"-mod=mod --tags=fts5,json1":             "-tags=fts5,json1,gofastr_dev",
	"-tags=old -tags=new":                    "-tags=new,gofastr_dev",
	`'-tags=fts5' "-ldflags=-s -w"`:          "-tags=fts5,gofastr_dev",
	`"-ldflags=-X=main.v=1" -trimpath`:       "-tags=gofastr_dev",
	`-ldflags=-X=main.v=O'Reilly -tags=fts5`: "-tags=fts5,gofastr_dev",
	`-ldflags=-X=main.v=it's -tags=fts5 -gcflags=x's`: "-tags=fts5,gofastr_dev",
	`"-tags=fts5 json1"`:                              "-tags=fts5,json1,gofastr_dev",
	`"-tags='a' 'b'"`:                                 "-tags=a,b,gofastr_dev",
	`-tags='a'`:                                       "-tags=a,gofastr_dev",
	`-tags=a "-ldflags=-X main.v=x -tags=zz"`:         "-tags=a,gofastr_dev",
}

func TestDevBuildKeepsTheTagsInGoflags(t *testing.T) {
	t.Setenv("GOENV", "off")
	for goflags, want := range goflagsTags {
		t.Setenv("GOFLAGS", goflags)
		if got := devTagsFlag(); got != want {
			t.Errorf("GOFLAGS=%s: %s, want %s", goflags, got, want)
		}
	}
	root := t.TempDir()
	treetest.Write(t, root, map[string]string{
		"go.mod": "module example.com/tags\n\ngo 1.22\n", "main.go": "package main\n\nfunc main() { both() }\n",
		"both.go": "//go:build mine && gofastr_dev\n\npackage main\n\nfunc both() {}\n",
	})
	for _, goflags := range []string{"-tags=mine", `"-tags=other mine"`} {
		t.Setenv("GOFLAGS", goflags)
		build := BuildCommand(filepath.Join(t.TempDir(), "app"), ".")
		build.Dir = root
		if out, err := build.CombinedOutput(); err != nil {
			t.Errorf("GOFLAGS=%s lost tag: %v\n%s", goflags, err, out)
		}
	}
}

func TestDevBuildKeepsTheTagsGoEnvSaved(t *testing.T) {
	saved := filepath.Join(t.TempDir(), "env")
	noErr(t, os.WriteFile(saved, []byte("GOFLAGS=-tags=fts5\n"), 0o600))
	t.Setenv("GOENV", saved)
	t.Setenv("GOFLAGS", "")
	if got := devTagsFlag(); got != "-tags=fts5,gofastr_dev" {
		t.Errorf("%s, want -tags=fts5,gofastr_dev", got)
	}
}

func TestReadingGoflagsDownloadsNoToolchain(t *testing.T) {
	var asked atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked.Add(1)
		http.Error(w, "no such toolchain", http.StatusNotFound)
	}))
	defer proxy.Close()
	root := t.TempDir()
	treetest.Write(t, root, map[string]string{"go.mod": "module example.com/newer\n\ngo 1.22\n\ntoolchain go1.999.0\n"})
	t.Chdir(root)
	for k, v := range map[string]string{"GOENV": "off", "GOTOOLCHAIN": "auto", "GOPROXY": proxy.URL, "GOSUMDB": "off", "GOFLAGS": "-tags=fts5"} {
		t.Setenv(k, v)
	}
	if got := devTagsFlag(); got != "-tags=fts5,gofastr_dev" || asked.Load() != 0 {
		t.Errorf("got %s, proxy asked %d times", got, asked.Load())
	}
}

func TestWatchListsWhatTheDevTagAdds(t *testing.T) {
	t.Setenv("GOENV", "off")
	t.Setenv("GOFLAGS", "")
	root := must(filepath.EvalSymlinks(t.TempDir()))(t)
	treetest.Write(t, root, map[string]string{
		"go.mod": "module example.com/watched\n\ngo 1.22\n", "main.go": "package main\n\nfunc main() {}\n",
		"dev.go": "//go:build gofastr_dev\n\npackage main\n\nimport _ \"example.com/watched/devonly\"\n", "devonly/tools.go": "package devonly\n",
	})
	if dirs := must(listDeps(t.Context(), root, ".", os.Environ()))(t); !slices.Contains(dirs, filepath.Join(root, "devonly")) {
		t.Errorf("watch lists %v without devonly", dirs)
	}
}

const fakeGo = `#!/bin/sh
case $1 in
env) printf '%s\n' "$GOFLAGS" ;;
build)
	echo "$3" >> "$BUILDS"
	while [ "$1" != -o ]; do shift; done
	printf '#!/bin/sh\necho "$PORT" > "$BUILDS.port"\nexec sleep 60\n' > "$2"
	chmod +x "$2" ;;
esac
`

type devWatch struct {
	t           *testing.T
	root, build string
}

func startDevWatch(t *testing.T, goflags string, env ...string) devWatch {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("dev-watch.sh is a bash script for macOS and Linux")
	}
	script := must(os.ReadFile(filepath.Join("..", "..", "..", "..", "scripts", "dev-watch.sh")))(t)
	w := devWatch{t: t, root: t.TempDir(), build: filepath.Join(t.TempDir(), "builds")}
	name := "dev-watch-test-" + filepath.Base(filepath.Dir(w.root)) + filepath.Base(w.root)
	treetest.Write(t, w.root, map[string]string{"scripts/dev-watch.sh": string(script), "bin/go": fakeGo, name + "/main.go": "package main\n"})
	noErr(t, os.Chmod(filepath.Join(w.root, "bin", "go"), 0o755))
	t.Cleanup(func() { _ = os.Remove("/tmp/" + name + "-live"); _ = os.Remove("/tmp/" + name + "-live.log") })
	cmd := exec.Command("bash", filepath.Join(w.root, "scripts", "dev-watch.sh"))
	cmd.Env = append(append(os.Environ(), "PATH="+filepath.Join(w.root, "bin")+":"+os.Getenv("PATH"), "TARGET="+name, "GOFLAGS="+goflags, "BUILDS="+w.build), env...)
	noErr(t, cmd.Start())
	t.Cleanup(func() { _ = cmd.Process.Signal(syscall.SIGTERM); _ = cmd.Wait() })
	return w
}

func (w devWatch) builds(n int) []string { return w.lines(w.build, n) }

func (w devWatch) lines(file string, n int) []string {
	w.t.Helper()
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		log, _ := os.ReadFile(file)
		if lines := strings.Fields(string(log)); len(lines) >= n {
			return lines
		}
		if time.Now().After(deadline) {
			w.t.Fatalf("%s has fewer than %d lines: %s", filepath.Base(file), n, log)
		}
	}
}

func TestDevWatchScriptKeepsTheTagsInGoflags(t *testing.T) {
	for goflags, want := range goflagsTags {
		t.Run(goflags, func(t *testing.T) {
			t.Parallel()
			if got := "-tags=" + startDevWatch(t, goflags).builds(1)[0]; got != want {
				t.Errorf("GOFLAGS=%s: %s, want %s", goflags, got, want)
			}
		})
	}
}

func TestDevWatchScriptListensOnLocalhost(t *testing.T) {
	for port, want := range map[string]string{"8391": "localhost:8391", "0.0.0.0:8391": "0.0.0.0:8391"} {
		w := startDevWatch(t, "", "PORT="+port)
		if got := w.lines(w.build+".port", 1)[0]; got != want {
			t.Errorf("PORT=%s: got %s, want %s", port, got, want)
		}
	}
}

func TestDevWatchScriptRebuildsOnlyForAWatchedFile(t *testing.T) {
	w := startDevWatch(t, "")
	w.builds(1)
	noErr(t, os.WriteFile(filepath.Join(w.root, "unwatched"), make([]byte, 32<<20), 0o600))
	time.Sleep(2500 * time.Millisecond)
	if n := len(w.builds(1)); n != 1 {
		t.Fatalf("%d builds after unwatched write, want 1", n)
	}
	main := must(filepath.Glob(filepath.Join(w.root, "*", "main.go")))(t)
	saved := time.Now().Add(time.Minute)
	noErr(t, os.Chtimes(main[0], saved, saved))
	w.builds(2)
}

func makeDevSymlink(t *testing.T, target, path string) {
	t.Helper()
	if err := os.Symlink(target, path); err != nil {
		if symlinkPermissionDenied(runtime.GOOS, err) {
			t.Skipf("symlink creation is not permitted: %v", err)
		}
		t.Fatal(err)
	}
}

func symlinkPermissionDenied(goos string, err error) bool {
	return goos == "windows" && (errors.Is(err, os.ErrPermission) || errors.Is(err, syscall.Errno(1314)))
}

func TestSymlinkPermissionDenied(t *testing.T) {
	for _, tc := range []struct {
		name, goos string
		err        error
		want       bool
	}{
		{"windows privilege", "windows", &os.LinkError{Op: "symlink", Err: syscall.Errno(1314)}, true},
		{"windows permission", "windows", &os.LinkError{Op: "symlink", Err: os.ErrPermission}, true},
		{"windows permission wrapped", "windows", errors.Join(errors.New("fixture"), os.ErrPermission), true},
		{"windows missing path", "windows", &os.LinkError{Op: "symlink", Err: os.ErrNotExist}, false},
		{"windows unexpected failure", "windows", errors.New("unexpected failure"), false},
		{"windows successful creation", "windows", nil, false},
		{"unix permission", "linux", os.ErrPermission, false},
		{"mac permission", "darwin", os.ErrPermission, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := symlinkPermissionDenied(tc.goos, tc.err); got != tc.want {
				t.Errorf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestWatchDetectsRootSymlinkRetarget(t *testing.T) {
	dir, stamp := t.TempDir(), time.Unix(1700000000, 0)
	first, second := filepath.Join(dir, "first"), filepath.Join(dir, "second")
	for _, root := range []string{first, second} {
		p := filepath.Join(root, "main.go")
		writeDevFile(t, p, "package main")
		noErr(t, os.Chtimes(p, stamp, stamp))
	}
	link := filepath.Join(dir, "project")
	makeDevSymlink(t, first, link)
	before := ScanModTimes(link)
	noErr(t, os.Remove(link))
	makeDevSymlink(t, second, link)
	after := ScanModTimes(link)
	if len(before) != 1 || len(after) != 1 || !Changed(before, after) || Changed(after, ScanModTimes(link)) {
		t.Fatalf("retarget mismatch: before=%v after=%v", before, after)
	}
}

func TestWatchFollowsRootSymlink(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "project")
	writeDevFile(t, filepath.Join(root, "main.go"), "package main")
	writeDevFile(t, filepath.Join(root, "dist", "output.go"), "package main")
	link := filepath.Join(dir, "link")
	makeDevSymlink(t, root, link)
	before := ScanModTimes(link)
	stamp := time.Now().Add(time.Hour)
	noErr(t, os.Chtimes(filepath.Join(root, "main.go"), stamp, stamp))
	if len(before) != 1 || !Changed(before, ScanModTimes(link)) {
		t.Fatalf("root symlink edit missed: before=%v", before)
	}
}

func TestWatchFollowsFileSymlink(t *testing.T) {
	dir := t.TempDir()
	root, target := filepath.Join(dir, "project"), filepath.Join(dir, "source.go")
	writeDevFile(t, target, "package main")
	noErr(t, os.MkdirAll(root, 0o700))
	makeDevSymlink(t, target, filepath.Join(root, "main.go"))
	before := ScanModTimes(root)
	stamp := time.Now().Add(time.Hour)
	noErr(t, os.Chtimes(target, stamp, stamp))
	if !Changed(before, ScanModTimes(root)) {
		t.Fatal("linked source edit missed")
	}
}

func TestWatchFollowsOnlySourceFiles(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "project")
	writeDevFile(t, filepath.Join(root, "main.go"), "package main")
	for name, target := range map[string]string{"missing.go": filepath.Join(dir, "missing"), "folder.go": dir} {
		makeDevSymlink(t, target, filepath.Join(root, name))
	}
	if got := ScanModTimes(root); len(got) != 1 {
		t.Fatalf("snapshot = %v; want regular source only", got)
	}
}
