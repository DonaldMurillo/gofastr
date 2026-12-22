package mergelabels

//gofastr:test-reads scripts/merge-labels.sh
//gofastr:test-reads /.github/workflows/merge-labels.yml

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// stubGH answers the script's three calls from files beside it: labels
// holds the current labels, posts collects the posted states, and a
// labels.next file replaces labels after the first post.
const stubGH = `#!/usr/bin/env bash
dir=$(dirname "$0")
case "$*" in
  *"-X DELETE"*) grep -vxF ready-to-merge "$dir/labels" > "$dir/l"; mv "$dir/l" "$dir/labels" ;;
  *"-X POST"*statuses/abc123*)
    for a in "$@"; do case "$a" in state=*) echo "${a#state=}" >> "$dir/posts";; esac; done
    if [ -f "$dir/labels.next" ]; then mv "$dir/labels.next" "$dir/labels"; fi ;;
  *issues/7/labels*) [ ! -f "$dir/fail" ] || exit 1; cat "$dir/labels" ;;
  *) echo "unexpected: $*" >&2; exit 1 ;;
esac
`

type result struct {
	posts, labels string
	err           error
}

func run(t *testing.T, action string, files map[string]string) result {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the stub gh is a shell script")
	}
	script, err := os.ReadFile(filepath.Join("..", "..", "scripts", "merge-labels.sh"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	write("merge-labels.sh", string(script))
	write("gh", stubGH)
	write("labels", "")
	write("posts", "")
	for name, body := range files {
		write(name, body)
	}
	cmd := exec.Command("bash", filepath.Join(dir, "merge-labels.sh"), "7", "abc123", action)
	cmd.Env = append(os.Environ(), "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"), "GITHUB_REPOSITORY=o/r")
	out, err := cmd.CombinedOutput()
	t.Logf("%s", out)
	read := func(name string) string {
		b, readErr := os.ReadFile(filepath.Join(dir, name))
		if readErr != nil {
			t.Fatal(readErr)
		}
		return strings.Join(strings.Fields(string(b)), " ")
	}
	return result{posts: read("posts"), labels: read("labels"), err: err}
}

func TestOnlyReadyWithoutABlockerPasses(t *testing.T) {
	for _, c := range []struct{ name, labels, want string }{
		{"no labels", "", "pending"},
		{"unrelated label", "bug\n", "pending"},
		{"ready", "bug\nready-to-merge\n", "success"},
		{"longer name is not ready", "not-ready-to-merge\n", "pending"},
		{"agent working", "ready-to-merge\nagent-working\n", "pending"},
		{"changes needed", "ready-to-merge\nchanges-needed\n", "pending"},
		{"needs owner", "ready-to-merge\nneeds-owner\n", "pending"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := run(t, "labeled", map[string]string{"labels": c.labels})
			if got.err != nil || got.posts != c.want {
				t.Errorf("posted %q (err %v), want %q", got.posts, got.err, c.want)
			}
		})
	}
}

func TestAPushTakesReadyOff(t *testing.T) {
	for _, action := range []string{"synchronize", "reopened"} {
		got := run(t, action, map[string]string{"labels": "bug\nready-to-merge\n"})
		if got.err != nil || got.posts != "pending" || got.labels != "bug" {
			t.Errorf("%s: posted %q, labels %q, err %v; want pending, bug", action, got.posts, got.labels, got.err)
		}
	}
}

func TestLabelsChangedWhilePostingAreReread(t *testing.T) {
	for _, c := range []struct{ name, before, after, want string }{
		{"ready lost", "ready-to-merge\n", "bug\n", "success pending"},
		{"ready gained", "bug\n", "ready-to-merge\n", "pending success"},
		{"swapped for ready", "agent-working\n", "ready-to-merge\n", "pending success"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := run(t, "labeled", map[string]string{"labels": c.before, "labels.next": c.after})
			if got.err != nil || got.posts != c.want {
				t.Errorf("posted %q (err %v), want %q", got.posts, got.err, c.want)
			}
		})
	}
}

func TestUnreadableLabelsNeverPass(t *testing.T) {
	got := run(t, "labeled", map[string]string{"labels": "ready-to-merge\n", "fail": ""})
	if got.err == nil || got.posts != "" {
		t.Errorf("posted %q (err %v), want a failure and no status", got.posts, got.err)
	}
}

func TestWorkflowNeverRunsPullRequestCode(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "merge-labels.yml"))
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	if n := strings.Count(src, "actions/checkout@"); n != 1 {
		t.Errorf("%d checkouts, want 1", n)
	}
	if n := strings.Count(src, "ref: ${{ github.event.repository.default_branch }}"); n != 1 {
		t.Error("the checkout does not name the default branch")
	}
}
