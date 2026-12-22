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

// stubGH answers the script's calls from files beside it: labels holds
// the current labels, head the pull request's head commit and posts the
// posted "commit:state" pairs. labels.next replaces labels after the
// first post, churn flips ready-to-merge after every post, and
// delete.fail holds how many removals still fail.
const stubGH = `#!/usr/bin/env bash
dir=$(dirname "$0")
case "$*" in
  *"-X DELETE"*issues/7/labels/ready-to-merge*)
    n=$(cat "$dir/delete.fail" 2>/dev/null || echo 0)
    if [ "$n" -gt 0 ]; then echo $((n-1)) > "$dir/delete.fail"; exit 1; fi
    grep -vxF ready-to-merge "$dir/labels" > "$dir/l"; mv "$dir/l" "$dir/labels" ;;
  *"-X POST"*statuses/*'context=merge labels'*)
    sha=${4##*/}
    for a in "$@"; do case "$a" in state=*) echo "$sha:${a#state=}" >> "$dir/posts";; esac; done
    if [ -f "$dir/labels.next" ]; then mv "$dir/labels.next" "$dir/labels"; fi
    if [ -f "$dir/churn" ]; then
      if grep -q ready "$dir/labels"; then echo bug > "$dir/labels"; else echo ready-to-merge > "$dir/labels"; fi
    fi ;;
  *issues/7/labels*) [ ! -f "$dir/fail" ] || exit 1; cat "$dir/labels" ;;
  *pulls/7*) cat "$dir/head" ;;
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
	write("head", "abc123\n")
	for name, body := range files {
		write(name, body)
	}
	cmd := exec.Command("bash", filepath.Join(dir, "merge-labels.sh"), "7", "abc123", action)
	cmd.Env = append(os.Environ(), "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"), "GITHUB_REPOSITORY=o/r", "RETRY_DELAY=0")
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
			if got.err != nil || got.posts != "abc123:"+c.want {
				t.Errorf("posted %q (err %v), want %q", got.posts, got.err, c.want)
			}
		})
	}
}

func TestAPushTakesReadyOff(t *testing.T) {
	for _, action := range []string{"synchronize", "reopened"} {
		got := run(t, action, map[string]string{"labels": "bug\nready-to-merge\n"})
		if got.err != nil || got.posts != "abc123:pending" || got.labels != "bug" {
			t.Errorf("%s: posted %q, labels %q, err %v; want pending, bug", action, got.posts, got.labels, got.err)
		}
	}
}

func TestLabelsChangedWhilePostingAreReread(t *testing.T) {
	for _, c := range []struct{ name, before, after, want string }{
		{"ready lost", "ready-to-merge\n", "bug\n", "abc123:success abc123:pending"},
		{"ready gained", "bug\n", "ready-to-merge\n", "abc123:pending abc123:success"},
		{"swapped for ready", "agent-working\n", "ready-to-merge\n", "abc123:pending abc123:success"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := run(t, "labeled", map[string]string{"labels": c.before, "labels.next": c.after})
			if got.err != nil || got.posts != c.want {
				t.Errorf("posted %q (err %v), want %q", got.posts, got.err, c.want)
			}
		})
	}
}

func TestALatePushRunCoversTheNewerCommit(t *testing.T) {
	got := run(t, "synchronize", map[string]string{"labels": "ready-to-merge\n", "head": "def456\n"})
	if got.err != nil || got.labels != "" || got.posts != "abc123:pending def456:pending" {
		t.Errorf("posted %q, labels %q, err %v; want pending on both commits", got.posts, got.labels, got.err)
	}
}

func TestAFailedRemovalNeverPasses(t *testing.T) {
	got := run(t, "synchronize", map[string]string{"labels": "ready-to-merge\n", "delete.fail": "1\n"})
	if got.err != nil || got.labels != "" || got.posts != "abc123:pending" {
		t.Errorf("one failure: posted %q, labels %q, err %v; want a retry, then pending", got.posts, got.labels, got.err)
	}
	got = run(t, "synchronize", map[string]string{"labels": "ready-to-merge\n", "delete.fail": "9\n"})
	if got.err == nil || got.posts != "" {
		t.Errorf("every try failed: posted %q (err %v), want a failure and no status", got.posts, got.err)
	}
}

func TestLabelsThatNeverSettleFail(t *testing.T) {
	if got := run(t, "labeled", map[string]string{"churn": ""}); got.err == nil {
		t.Errorf("posted %q and passed, want a failure", got.posts)
	}
}

func TestUnreadableLabelsNeverPass(t *testing.T) {
	got := run(t, "labeled", map[string]string{"labels": "ready-to-merge\n", "fail": ""})
	if got.err == nil || got.posts != "" {
		t.Errorf("posted %q (err %v), want a failure and no status", got.posts, got.err)
	}
}

func workflow(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "merge-labels.yml"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.ReplaceAll(string(b), "\r\n", "\n")
}

func requireAll(t *testing.T, src string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(src, w) {
			t.Errorf("the workflow lacks:\n%s", w)
		}
	}
}

func TestWorkflowNeverRunsPullRequestCode(t *testing.T) {
	src := workflow(t)
	if u, r := strings.Count(src, " uses:"), strings.Count(src, " run:"); u != 1 || r != 2 {
		t.Errorf("%d actions and %d run steps, want 1 and 2: a new step must not run the pull request's code", u, r)
	}
	requireAll(t, src,
		"- uses: actions/checkout@",
		"          ref: ${{ github.event.repository.default_branch }}\n          persist-credentials: false\n",
		"        run: ./scripts/merge-labels.sh \"$PR\" \"$SHA\" \"$ACTION\"\n      #",
		"\npermissions: {}\n",
		"    permissions:\n      contents: read\n      pull-requests: write\n      statuses: write\n    env:\n",
	)
}

func TestWorkflowReportsEveryChange(t *testing.T) {
	src := workflow(t)
	requireAll(t, src,
		"  pull_request_target:\n    types: [opened, reopened, synchronize, labeled, unlabeled]\n  merge_group:\n",
		"PR: ${{ github.event.pull_request.number }}\n",
		"SHA: ${{ github.event.pull_request.head.sha }}\n",
		"ACTION: ${{ github.event.action }}\n",
		"SHA: ${{ github.event.merge_group.head_sha }}\n",
	)
	queued := `        run: >-
          gh api -X POST "repos/$GITHUB_REPOSITORY/statuses/$SHA"
          -f context="merge labels" -f state=success
          -f description="Checked before queueing"
`
	if !strings.HasSuffix(src, queued) {
		t.Error("the merge queue step changed")
	}
}
