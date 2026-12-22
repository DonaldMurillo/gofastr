package mergelabels

//gofastr:test-reads scripts/merge-labels.sh
//gofastr:test-reads /.github/workflows/merge-labels.yml

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

// stubGH answers the script's calls from files beside it: labels holds
// the current labels, head the pull request's head commit and posts the
// posted "commit:state" pairs. labels.next replaces labels after the
// first post, head.next replaces head at the removal, churn flips
// ready-to-merge after every post, and NAME.fail holds how many of those
// calls still fail; post.refuse names a commit that takes no status. Like
// the real gh, a failed call prints the response body.
const stubGH = `#!/usr/bin/env bash
dir=$(dirname "$0")
flaky() {
  local n
  n=$(cat "$dir/$1.fail" 2>/dev/null || echo 0)
  if [ "$n" -gt 0 ]; then echo $((n-1)) > "$dir/$1.fail"; echo '{"message":"ready-to-merge"}'; exit 1; fi
}
case "$*" in
  *"-X DELETE"*issues/7/labels/ready-to-merge*)
    flaky delete
    if [ -f "$dir/head.next" ]; then mv "$dir/head.next" "$dir/head"; fi
    grep -vxF ready-to-merge "$dir/labels" > "$dir/l"; mv "$dir/l" "$dir/labels" ;;
  *"-X POST"*statuses/*'context=merge labels'*)
    sha=${4##*/}
    flaky post
    if [ "$sha" = "$(cat "$dir/post.refuse" 2>/dev/null)" ]; then exit 1; fi
    for a in "$@"; do case "$a" in state=*) echo "$sha:${a#state=}" >> "$dir/posts";; esac; done
    if [ -f "$dir/labels.next" ]; then mv "$dir/labels.next" "$dir/labels"; fi
    if [ -f "$dir/churn" ]; then
      if grep -q ready "$dir/labels"; then echo bug > "$dir/labels"; else echo ready-to-merge > "$dir/labels"; fi
    fi ;;
  *issues/7/labels*) flaky labels; cat "$dir/labels" ;;
  *pulls/7*)
    flaky head
    cat "$dir/head" ;;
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
		if got.err != nil || got.posts != "abc123:pending abc123:pending" || got.labels != "bug" {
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
	if got.err != nil || got.labels != "" || got.posts != "def456:pending abc123:pending def456:pending abc123:pending" {
		t.Errorf("posted %q, labels %q, err %v; want pending on both commits", got.posts, got.labels, got.err)
	}
}

func TestAPushDuringTheRemovalIsCovered(t *testing.T) {
	got := run(t, "synchronize", map[string]string{"labels": "ready-to-merge\n", "head.next": "def456\n"})
	if got.err != nil || got.labels != "" || got.posts != "abc123:pending def456:pending abc123:pending" {
		t.Errorf("posted %q, labels %q, err %v; want pending on the new head too", got.posts, got.labels, got.err)
	}
}

// A step that keeps failing stops the run either before anything changed or
// after the current head, def456, went pending.
func TestAFailedStepNeverLeavesASuccess(t *testing.T) {
	const ready, both = "ready-to-merge", "def456:pending abc123:pending"
	for _, c := range []struct {
		name, file, body, posts, labels string
		fails                           bool
	}{
		{"removal fails once", "delete.fail", "1", both + " " + both, "", false},
		{"removal keeps failing", "delete.fail", "9", both, ready, true},
		{"head read fails once", "head.fail", "1", both + " " + both, "", false},
		{"label read fails once", "labels.fail", "1", both + " " + both, "", false},
		{"post fails once", "post.fail", "1", both + " " + both, "", false},
		{"head read keeps failing", "head.fail", "9", "", ready, true},
		{"older commit takes no status", "post.refuse", "abc123", "def456:pending", ready, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := run(t, "synchronize", map[string]string{"labels": ready + "\n", "head": "def456\n", c.file: c.body})
			if (got.err != nil) != c.fails || got.posts != c.posts || got.labels != c.labels {
				t.Errorf("posted %q, labels %q, err %v; want %q, %q, failure %v", got.posts, got.labels, got.err, c.posts, c.labels, c.fails)
			}
		})
	}
}

func TestLabelsThatNeverSettleFail(t *testing.T) {
	if got := run(t, "labeled", map[string]string{"churn": ""}); got.err == nil {
		t.Errorf("posted %q and passed, want a failure", got.posts)
	}
}

func TestUnreadableLabelsNeverPass(t *testing.T) {
	got := run(t, "labeled", map[string]string{"labels": "ready-to-merge\n", "labels.fail": "9"})
	if got.err == nil || got.posts != "" {
		t.Errorf("posted %q (err %v), want a failure and no status", got.posts, got.err)
	}
}

// workflow is merge-labels.yml without comments, blank lines and the
// checkout version. The job holds a write token on every pull request, so any
// other edit has to be made here too: never check out or run the pull
// request's code, and add no concurrency group, which would drop push runs.
const workflow = `name: Merge labels
on:
  pull_request_target:
    types: [opened, reopened, synchronize, labeled, unlabeled]
  merge_group:
permissions: {}
jobs:
  labels:
    name: post merge labels status
    runs-on: ubuntu-latest
    timeout-minutes: 5
    permissions:
      contents: read
      pull-requests: write
      statuses: write
    env:
      GH_TOKEN: ${{ github.token }}
    steps:
      - uses: actions/checkout@VERSION
        if: github.event_name == 'pull_request_target'
        with:
          ref: ${{ github.event.repository.default_branch }}
          persist-credentials: false
      - name: Post the status
        if: github.event_name == 'pull_request_target'
        env:
          PR: ${{ github.event.pull_request.number }}
          SHA: ${{ github.event.pull_request.head.sha }}
          ACTION: ${{ github.event.action }}
        run: ./scripts/merge-labels.sh "$PR" "$SHA" "$ACTION"
      - name: Pass the queued commit
        if: github.event_name == 'merge_group'
        env:
          SHA: ${{ github.event.merge_group.head_sha }}
        run: >-
          gh api -X POST "repos/$GITHUB_REPOSITORY/statuses/$SHA"
          -f context="merge labels" -f state=success
          -f description="Checked before queueing"
`

var checkoutVersion = regexp.MustCompile(`actions/checkout@.*`)

func TestWorkflowIsTheReviewedOne(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "merge-labels.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var got strings.Builder
	for line := range strings.Lines(strings.ReplaceAll(string(b), "\r\n", "\n")) {
		if text := strings.TrimSpace(line); text != "" && !strings.HasPrefix(text, "#") {
			got.WriteString(checkoutVersion.ReplaceAllString(line, "actions/checkout@VERSION"))
		}
	}
	if got.String() != workflow {
		t.Errorf("merge-labels.yml changed; review it, then update the copy in this test. It is now:\n%s", got.String())
	}
}
