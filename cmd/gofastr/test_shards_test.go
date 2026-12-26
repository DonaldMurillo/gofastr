package main

import (
	"archive/tar"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestTestJobFailsClosedOnShardFailure pins the branch-protection invariant for
// sharded deterministic tests: because GitHub treats a skipped required check
// as passing, `test` (build · vet · test (blocking)) must run under
// `!cancelled()` and fail closed whenever a prerequisite did not succeed.
//
//gofastr:test-reads /.github/workflows/ci.yml
func TestTestJobFailsClosedOnShardFailure(t *testing.T) {
	t.Parallel()
	job, ok := ciJobs(t)["test"]
	if !ok {
		t.Fatal("ci.yml has no test job")
	}
	if !strings.Contains(job.If, "!cancelled()") {
		t.Fatalf("test job if = %q; must include !cancelled() so a failed shard does not skip build · vet · test (blocking)", job.If)
	}
	if len(job.Steps) == 0 {
		t.Fatal("test job has no steps")
	}
	first := job.Steps[0]
	needs, _ := job.Needs.([]any)
	bash := findCoverageBash(t)
	for dependency, variable := range map[string]string{"test-shards": "SHARDS_RESULT", "test-prep": "PREP_RESULT"} {
		if !slices.Contains(needs, any(dependency)) || first.Env[variable] != "${{ needs."+dependency+".result }}" {
			t.Fatalf("test must depend on %s and check its result in %s", dependency, variable)
		}
		for _, result := range []string{"success", "failure", "skipped", "cancelled", ""} {
			cmd := exec.Command(bash, "-e", "-c", first.Run)
			cmd.Env = append(os.Environ(), "SHARDS_RESULT=success", "PREP_RESULT=success", variable+"="+result)
			out, err := cmd.CombinedOutput()
			if (err == nil) != (result == "success") {
				t.Errorf("%s=%q: gate returned %v, output %s", dependency, result, err, out)
			}
		}
	}
}

//gofastr:test-reads /.github/workflows/ci.yml scripts/merge-test-shards.sh
func TestMergeRequiresEveryShardMarker(t *testing.T) {
	bash := findCoverageBash(t)
	steps := ciJobs(t)["test"].Steps
	i := slices.IndexFunc(steps, func(s ciStep) bool { return s.Name == "Merge shard outputs" })
	if i < 0 {
		t.Fatal("missing shard merge")
	}
	count := steps[i].Env["TEST_SHARDS"]
	n, err := strconv.Atoi(count)
	if err != nil || n < 1 {
		t.Fatalf("invalid TEST_SHARDS %q", count)
	}
	root := t.TempDir()
	check := func(wantOK bool) {
		t.Helper()
		cmd := exec.Command(bash, "-e", "-c", steps[i].Run)
		cmd.Dir = filepath.Join("..", "..")
		cmd.Env = append(os.Environ(), "GITHUB_REF=refs/pull/1/merge", "HOME="+root, "RUNNER_TEMP="+root, "TEST_SHARDS="+count)
		if out, err := cmd.CombinedOutput(); (err == nil) != wantOK {
			t.Fatalf("merge with wantOK=%t: %v, %s", wantOK, err, out)
		}
	}
	for shard := range n {
		id := strconv.Itoa(shard)
		dir := filepath.Join(root, "shards", "test-shard-"+id)
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
		marker := filepath.Join(dir, "meta.txt")
		if shard == n-1 {
			check(false)
			if err := os.WriteFile(marker, []byte("shard="+count+"\n"), 0644); err != nil {
				t.Fatal(err)
			}
			check(false)
		}
		if err := os.WriteFile(marker, []byte("shard="+id+"\n"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	check(true)
}

//gofastr:test-reads scripts/go-pkg-shard.sh scripts/merge-test-shards.sh
func TestGoPkgShardPartitionAndFastPath(t *testing.T) {
	t.Parallel()
	script := filepath.ToSlash(filepath.Join("..", "..", "scripts", "go-pkg-shard.sh"))

	pkgs := sampleShardPackages()
	seen := collectShardAssignments(t, script, pkgs, 4)
	if len(seen) != len(pkgs) {
		t.Fatalf("union has %d packages, want %d", len(seen), len(pkgs))
	}
	top4 := []string{
		"github.com/DonaldMurillo/gofastr/framework/dev",
		"github.com/DonaldMurillo/gofastr/cmd/gofastr",
		"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/initcmd",
		"github.com/DonaldMurillo/gofastr/framework",
	}
	used := map[int]string{}
	for _, p := range top4 {
		s := seen[p]
		if prev, dup := used[s]; dup {
			t.Errorf("heavy packages %s and %s collided on shard %d", prev, p, s)
		}
		used[s] = p
	}

	assertSmallPRFastPath(t, script)
	assertWrappedShardMode(t, script)
}

func sampleShardPackages() []string {
	pkgs := []string{
		"github.com/DonaldMurillo/gofastr/framework/dev",
		"github.com/DonaldMurillo/gofastr/framework/ui",
		"github.com/DonaldMurillo/gofastr/cmd/gofastr",
		"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/initcmd",
		"github.com/DonaldMurillo/gofastr/framework",
		"github.com/DonaldMurillo/gofastr/core-ui/live",
		"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appgen",
		"github.com/DonaldMurillo/gofastr/framework/uihost",
	}
	for i := range 20 {
		pkgs = append(pkgs, "github.com/DonaldMurillo/gofastr/pkg/p"+string(rune('a'+i)))
	}
	slices.Sort(pkgs)
	return pkgs
}

func collectShardAssignments(t *testing.T, script string, pkgs []string, n int) map[string]int {
	t.Helper()
	seen := map[string]int{}
	input := strings.Join(pkgs, "\n") + "\n"
	for k := range n {
		got := runPkgShardList(t, script, k, n, input)
		if len(got) == 0 {
			t.Errorf("shard %d/%d got 0 packages", k, n)
		}
		for _, p := range got {
			if prev, dup := seen[p]; dup {
				t.Fatalf("package %s assigned to both shard %d and shard %d", p, prev, k)
			}
			seen[p] = k
		}
	}
	return seen
}

func runPkgShardList(t *testing.T, script string, k, n int, stdin string) []string {
	t.Helper()
	cmd := exec.Command("bash", script, "--list", strconv.Itoa(k)+"/"+strconv.Itoa(n))
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("shard %d/%d failed: %v\n%s", k, n, err, out)
	}
	return strings.Fields(string(out))
}

func assertSmallPRFastPath(t *testing.T, script string) {
	t.Helper()
	small := "github.com/DonaldMurillo/gofastr/core/dotenv\ngithub.com/DonaldMurillo/gofastr/core/fuzzy\n"
	if got := runPkgShardList(t, script, 0, 3, small); len(got) != 2 {
		t.Fatalf("small shard 0/3 got %v, want 2 packages", got)
	}
	for _, k := range []int{1, 2} {
		if got := runPkgShardList(t, script, k, 3, small); len(got) != 0 {
			t.Fatalf("small shard %d/3 got %v, want empty fast path", k, got)
		}
	}
}

func assertWrappedShardMode(t *testing.T, script string) {
	t.Helper()
	cmd := exec.Command("bash", script, "0/3", "printf", "%s\\n", "--",
		"github.com/DonaldMurillo/gofastr/core/dotenv",
		"github.com/DonaldMurillo/gofastr/core/fuzzy")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("wrapped mode failed: %v", err)
	}
	if got := strings.Fields(string(out)); len(got) != 2 {
		t.Fatalf("wrapped shard 0/3 printed %v, want 2 packages", got)
	}
}

func TestMergeTestShardsCombinesCoverageManifestsAndCache(t *testing.T) {
	t.Parallel()
	script := filepath.ToSlash(filepath.Join("..", "..", "scripts", "merge-test-shards.sh"))
	root := t.TempDir()
	shardsDir := filepath.Join(root, "shards")
	covDir := filepath.Join(root, "cov")
	cacheDir := filepath.Join(root, "go-build")
	outCover := filepath.Join(root, "cover.out")

	replayedPath := seedTestShardFixtures(t, shardsDir, cacheDir)

	cmd := exec.Command("bash", script, shardsDir, outCover, covDir, "--merge-go-cache", cacheDir)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("merge-test-shards failed: %v\n%s", err, out)
	}

	assertMergedCoverAndManifests(t, outCover, covDir)
	assertMergedGoCache(t, replayedPath, cacheDir)
	assertMergeRejectsModeMismatch(t, script, root, covDir)
}

func seedTestShardFixtures(t *testing.T, shardsDir, cacheDir string) string {
	t.Helper()
	writeShardFile(t, filepath.Join(shardsDir, "test-shard-0", "cover.out"),
		"mode: set\ngithub.com/DonaldMurillo/gofastr/a/a.go:1.1,2.1 1 1\n")
	writeShardFile(t, filepath.Join(shardsDir, "test-shard-1", "cover.out"),
		"mode: set\ngithub.com/DonaldMurillo/gofastr/b/b.go:1.1,2.1 2 0\n")
	writeShardFile(t, filepath.Join(shardsDir, "test-shard-2", "meta.txt"), "shard=2\n")

	writeShardFile(t, filepath.Join(shardsDir, "test-shard-0", "gofastr-coverage", ".gofastr", "axe-coverage.json"),
		`{"version":1,"pages":{"/a":["dark"]}}`)
	writeShardFile(t, filepath.Join(shardsDir, "test-shard-1", "gofastr-coverage", ".gofastr", "axe-coverage.json"),
		`{"version":1,"pages":{"/a":["light"],"/b":["dark"]}}`)
	writeShardFile(t, filepath.Join(shardsDir, "test-shard-0", "gofastr-coverage", ".gofastr", "semantic-coverage.json"),
		`{"version":1,"routes":{"/items":["GET"]},"permissions":["items.read"],"entities":{"item":["list"]}}`)
	writeShardFile(t, filepath.Join(shardsDir, "test-shard-1", "gofastr-coverage", ".gofastr", "semantic-coverage.json"),
		`{"version":1,"routes":{"/items":["POST"]},"permissions":["items.write"],"entities":{"item":["create"]},"roles":["admin"]}`)

	replayedRel := filepath.Join("aa", "1111-a")
	replayedPath := filepath.Join(cacheDir, replayedRel)
	writeShardFile(t, replayedPath, "old-entry")
	oldTime := time.Now().Add(-3 * time.Hour)
	if err := os.Chtimes(replayedPath, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	writeShardFile(t, filepath.Join(shardsDir, "test-shard-0", "replayed.txt"), filepath.ToSlash(replayedRel)+"\n")
	writeSingleFileTar(t, filepath.Join(shardsDir, "test-shard-1", "go-build-delta.tar"), "bb/2222-d", "new-entry")
	return replayedPath
}

func assertMergedCoverAndManifests(t *testing.T, outCover, covDir string) {
	t.Helper()
	gotCover, err := os.ReadFile(outCover)
	if err != nil {
		t.Fatal(err)
	}
	wantCover := "mode: set\ngithub.com/DonaldMurillo/gofastr/a/a.go:1.1,2.1 1 1\ngithub.com/DonaldMurillo/gofastr/b/b.go:1.1,2.1 2 0\n"
	if string(gotCover) != wantCover {
		t.Fatalf("merged cover.out =\n%s\nwant:\n%s", gotCover, wantCover)
	}

	var axe struct {
		Pages map[string][]string `json:"pages"`
	}
	readShardJSON(t, filepath.Join(covDir, ".gofastr", "axe-coverage.json"), &axe)
	if !slices.Equal(axe.Pages["/a"], []string{"dark", "light"}) || !slices.Equal(axe.Pages["/b"], []string{"dark"}) {
		t.Fatalf("merged axe pages = %+v", axe.Pages)
	}

	var sem struct {
		Routes map[string][]string `json:"routes"`
		Roles  []string            `json:"roles"`
	}
	readShardJSON(t, filepath.Join(covDir, ".gofastr", "semantic-coverage.json"), &sem)
	if !slices.Equal(sem.Routes["/items"], []string{"GET", "POST"}) || !slices.Equal(sem.Roles, []string{"admin"}) {
		t.Fatalf("merged sem = %+v", sem)
	}
}

func assertMergedGoCache(t *testing.T, replayedPath, cacheDir string) {
	t.Helper()
	info, err := os.Stat(replayedPath)
	if err != nil {
		t.Fatal(err)
	}
	if time.Since(info.ModTime()) > time.Minute {
		t.Fatalf("replayed cache entry mtime was not refreshed: %v", info.ModTime())
	}
	if got, err := os.ReadFile(filepath.Join(cacheDir, "bb", "2222-d")); err != nil || string(got) != "new-entry" {
		t.Fatalf("delta cache entry missing or wrong: %q, %v", got, err)
	}
}

func assertMergeRejectsModeMismatch(t *testing.T, script, root, covDir string) {
	t.Helper()
	badDir := filepath.Join(root, "bad-shards")
	writeShardFile(t, filepath.Join(badDir, "s0", "cover.out"), "mode: set\na.go:1.1,2.1 1 1\n")
	writeShardFile(t, filepath.Join(badDir, "s1", "cover.out"), "mode: count\nb.go:1.1,2.1 1 1\n")
	if out, err := exec.Command("bash", script, badDir, filepath.Join(root, "bad.out"), covDir).CombinedOutput(); err == nil {
		t.Fatalf("expected mode mismatch to fail, succeeded:\n%s", out)
	}
}

func readShardJSON(t *testing.T, path string, dst any) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, dst); err != nil {
		t.Fatal(err)
	}
}

func writeShardFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func writeSingleFileTar(t *testing.T, tarPath, name, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(tarPath), 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(tarPath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	tw := tar.NewWriter(f)
	if err := tw.WriteHeader(&tar.Header{
		Name:    name,
		Mode:    0o644,
		Size:    int64(len(body)),
		ModTime: time.Now().Add(-3 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte(body)); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
}
