package sessionlinks

//gofastr:test-reads /scripts/session-links.sh /.githooks/commit-msg /.githooks/pre-push /internal/hookenv/strip-git-path.sh /.claude/settings.json /.github/workflows/ci.yml

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const link = "https://claude.ai/code/session_01AbCdEf"

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", path))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o700); err != nil {
		t.Fatal(err)
	}
}

type clone struct {
	t   *testing.T
	dir string
	env []string
}

func newClone(t *testing.T) clone {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the hooks run under sh")
	}
	for _, tool := range []string{"git", "bash"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip("no " + tool)
		}
	}
	root := t.TempDir()
	c := clone{t: t, dir: filepath.Join(root, "work")}
	for _, f := range []string{".githooks/commit-msg", ".githooks/pre-push", "scripts/session-links.sh", "internal/hookenv/strip-git-path.sh"} {
		write(t, filepath.Join(c.dir, f), read(t, f))
	}
	write(t, filepath.Join(root, "bin", "go"), "#!/bin/sh\n")
	write(t, filepath.Join(root, "bin", "govulncheck"), "#!/bin/sh\n")
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "GIT_") && !strings.HasPrefix(kv, "PATH=") {
			c.env = append(c.env, kv)
		}
	}
	c.env = append(c.env, "PATH="+filepath.Join(root, "bin")+string(os.PathListSeparator)+os.Getenv("PATH"),
		"GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1", "GOFASTR_SKIP_PUSH_TESTS=1",
		"GIT_AUTHOR_NAME=a", "GIT_AUTHOR_EMAIL=a@example.com", "GIT_COMMITTER_NAME=a", "GIT_COMMITTER_EMAIL=a@example.com")
	c.must("git", "init", "-q", "-b", "main")
	c.must("git", "init", "-q", "--bare", filepath.Join(root, "remote"))
	c.must("git", "remote", "add", "origin", filepath.Join(root, "remote"))
	c.must("git", "config", "core.hooksPath", ".githooks")
	return c
}

func (c clone) run(stdin string, args ...string) (string, error) {
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Dir, cmd.Env, cmd.Stdin = c.dir, c.env, strings.NewReader(stdin)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (c clone) must(args ...string) {
	c.t.Helper()
	if out, err := c.run("", args...); err != nil {
		c.t.Fatalf("%v: %v\n%s", args, err, out)
	}
}

func (c clone) refused(args ...string) {
	c.t.Helper()
	out, err := c.run("", args...)
	if err == nil || !strings.Contains(out, "Claude session link") {
		c.t.Fatalf("%v = %v, want a refusal that names the link\n%s", args, err, out)
	}
}

func (c clone) commit(message string, flags ...string) {
	c.t.Helper()
	c.must(append([]string{"git", "commit", "-q", "--allow-empty", "-m", message}, flags...)...)
}

func TestWhatCountsAsALink(t *testing.T) {
	c := newClone(t)
	for body, refused := range map[string]bool{
		"Text\n\n" + link + "\n":                         true,
		"_By [Claude Code](" + link + ")_":               true,
		"Claude-Session: elsewhere":                      true,
		"https://claude.ai/code/cse_01AbCdEf":            true,
		"https://claude.ai/code/cshk_01AbCdEf":           true,
		"_By [Claude Code](https://claude.ai/code)_":     false,
		"Co-Authored-By: Claude <noreply@anthropic.com>": false,
		"": false,
	} {
		out, err := c.run(body, "scripts/session-links.sh", "body")
		if (err != nil) != refused {
			t.Errorf("%q: %v, want refused = %v\n%s", body, err, refused, out)
		}
	}
}

func TestCommitHookRefusesALink(t *testing.T) {
	c := newClone(t)
	c.refused("git", "commit", "--allow-empty", "-m", "fix: a thing\n\nClaude-Session: "+link)
	c.commit("fix: a thing\n\nCo-Authored-By: Claude <noreply@anthropic.com>")

	write(t, filepath.Join(c.dir, "msg"), "fix: a thing\n# ------------------------ >8 ------------------------\n+"+link+"\n")
	c.refused("git", "commit", "--allow-empty", "--cleanup=verbatim", "-F", "msg")

	write(t, filepath.Join(c.dir, "diff.txt"), link+"\n")
	c.must("git", "add", "diff.txt")
	c.env = append(c.env, "GIT_EDITOR=sh -c 'grep -q session_ \"$1\" && { echo fix: a file; cat \"$1\"; } >m && mv m \"$1\"' -")
	c.must("git", "commit", "-q", "-v")
}

func TestPushHookRefusesALink(t *testing.T) {
	c := newClone(t)
	c.commit("fix: old\n\n"+link, "--no-verify")
	c.must("git", "push", "-q", "--no-verify", "origin", "main")

	c.commit("fix: clean")
	c.must("git", "push", "-q", "origin", "main") // the published link is not this push's

	c.commit("fix: clean, pushed by address")
	c.must("git", "push", "-q", filepath.Join(c.dir, "..", "remote"), "main")

	mirror := filepath.Join(c.dir, "..", "mirror")
	c.must("git", "init", "-q", "--bare", mirror)
	c.must("git", "remote", "add", "mirror", mirror)
	c.refused("git", "push", mirror, "main") // on origin, and new to the mirror
	c.must("git", "push", "-q", "--no-verify", "mirror", "main")
	c.must("git", "checkout", "-q", "-b", "second")
	c.commit("fix: a link the mirror has\n\n"+link, "--no-verify")
	c.must("git", "push", "-q", "--no-verify", "mirror", "second:first")
	c.must("git", "remote", "set-url", "--add", "--push", "mirror", "elsewhere")
	c.must("git", "remote", "set-url", "--add", "--push", "mirror", mirror)
	c.commit("fix: clean, pushed to the mirror by its second address")
	c.must("git", "push", "-q", mirror, "second")
	c.must("git", "checkout", "-q", "main")

	c.must("git", "remote", "remove", "mirror")
	c.must("git", "checkout", "-q", "-b", "fork")
	c.commit("fix: a link the fork has\n\n"+link, "--no-verify")
	c.must("git", "push", "-q", "--no-verify", mirror, "fork")
	c.commit("fix: clean, on top of what the fork has")
	c.must("git", "push", "-q", mirror, "fork")
	c.must("git", "checkout", "-q", "main")

	c.must("git", "checkout", "-q", "-b", "topic")
	c.commit("fix: leak\n\nClaude-Session: "+link, "--no-verify")
	c.commit("fix: on top")
	c.refused("git", "push", "origin", "topic")
	c.refused("git", "push", "origin", "main", "topic")
	c.refused("git", "push", filepath.Join(c.dir, "..", "remote"), "topic")

	c.must("git", "update-ref", "refs/remotes/private/topic", "topic")
	c.must("git", "remote", "add", "private", "elsewhere")
	c.refused("git", "push", "origin", "topic")
	c.refused("git", "push", filepath.Join(c.dir, "..", "remote"), "topic")

	c.must("git", "reset", "-q", "--soft", "main")
	c.commit("fix: reworded")
	c.must("git", "push", "-q", "origin", "topic")
	c.must("git", "push", "-q", "origin", "--delete", "topic")
}

func TestClaudeHookChecksFilesWithoutTheSessionsFolder(t *testing.T) {
	c := newClone(t)
	pr := filepath.Join(c.dir, "pr.md")
	write(t, pr, link)
	event := `{"cwd":"` + c.dir + `/gone","tool_name":"Bash","tool_input":{"command":"gh pr edit 7 --body-file ` + pr + `"}}`
	if out, err := c.run(event, "scripts/session-links.sh", "hook"); err == nil {
		t.Errorf("passed when the folder is gone\n%s", out)
	}
	write(t, filepath.Join(c.dir, "..", "bin", "jq"), "#!/bin/sh\nexit 127\n")
	if out, err := c.run(event, "scripts/session-links.sh", "hook"); err == nil {
		t.Errorf("passed without jq\n%s", out)
	}
}

func TestAnUncheckedMessageIsNotPassed(t *testing.T) {
	c := newClone(t)
	for _, args := range [][]string{{"message", "missing"}, {"commits", "no-such-ref"}, {"commits"}, {"message"}, {}, {"other"}} {
		if out, err := c.run("", append([]string{"scripts/session-links.sh"}, args...)...); err == nil {
			t.Errorf("%q passed\n%s", args, out)
		}
	}
}

func TestClaudeHookRefusesToPublishALink(t *testing.T) {
	c := newClone(t)
	write(t, filepath.Join(c.dir, "pr.md"), "Text\n\n"+link+"\n")
	write(t, filepath.Join(c.dir, "sub", "body.md"), "By [Claude]("+link+")\n")
	write(t, filepath.Join(c.dir, "clean.md"), "Text\n")
	write(t, filepath.Join(c.dir, "release notes.md"), link+"\n")
	write(t, filepath.Join(c.dir, "notes.sh"), link+"\n")
	var long strings.Builder
	for i := range 3000 {
		fmt.Fprintf(&long, "a%d ", i)
	}
	for _, tc := range []struct {
		tool, command string
		refused       bool
	}{
		{"Bash", "git commit -m \"fix: a\n\nClaude-Session: " + link + "\"", true},
		{"Bash", "git -C ../x commit -m 'fix: a\n\n" + link + "'", true},
		{"Bash", "gh pr create --title a --body \"$(cat <<'EOF'\nText; more\n" + link + "\nEOF\n)\"", true},
		{"Bash", "gh pr edit 7 --body-file pr.md", true},
		{"Bash", "gh api -X PATCH repos/o/r/pulls/7 -F body=@pr.md --jq .body", true},
		{"Bash", "gh api -X PATCH repos/o/r/pulls/7 -F body=@" + c.dir + "/pr.md", true},
		{"Bash", "cd sub && gh issue comment 7 --body-file body.md", true},
		{"Bash", `gh pr edit 7 --body-file "release notes.md"`, true},
		{"Bash", `gh api -X PATCH repos/o/r/pulls/7 -F "body=@release notes.md"`, true},
		{"Bash", "echo '" + long.String() + "'; gh pr edit 7 --body-file pr.md", true},
		{"Bash", `gh pr edit 7 --body-file=release\ notes.md`, true},
		{"Bash", `gh pr edit 7 -Frelease\ notes.md`, true},
		{"Bash", "gh issue comment 7 --body-file notes.sh", true},
		{"Bash", "gh pr create -t a -Fpr.md", true},
		{"Bash", "gh pr new -t a -F pr.md", true},
		{"Bash", "gh pr close 7 -c " + link, true},
		{"Bash", "gh api repos/o/r/issues/7/comments -fbody=" + link, true},
		{"Bash", "gh api repos/o/r/issues/7/comments -iFbody=@pr.md", true},
		{"Bash", "gh api -XPATCH repos/o/r/pulls/7 --input pr.md", true},
		{"mcp__github__create_pull_request", "Text\n\n" + link, true},

		{"Bash", "gh pr edit 7 --body-file clean.md", false},
		{"Bash", "git commit -m 'fix: a\n\nCo-Authored-By: Claude <noreply@anthropic.com>'", false},
		{"Bash", "grep -rn " + link + " pr.md", false},
		{"Bash", "gh pr view 7 --json body", false},
		{"Bash", "git add scripts/session-links.sh && git commit -m 'fix: a'", false},
		{"mcp__github__create_pull_request", "By [Claude Code](https://claude.ai/code)", false},
	} {
		input := map[string]string{"command": tc.command}
		if tc.tool != "Bash" {
			input = map[string]string{"body": tc.command}
		}
		event, err := json.Marshal(map[string]any{"cwd": c.dir, "tool_name": tc.tool, "tool_input": input})
		if err != nil {
			t.Fatal(err)
		}
		out, err := c.run(string(event), "scripts/session-links.sh", "hook")
		var exit *exec.ExitError
		if got := errors.As(err, &exit) && exit.ExitCode() == 2; got != tc.refused || (err != nil && !got) {
			t.Errorf("%s %q: %v, want refused = %v\n%s", tc.tool, tc.command, err, tc.refused, out)
		}
	}
}

func TestClaudeSettings(t *testing.T) {
	var s struct {
		Attribution struct{ SessionURL *bool }
		Hooks       struct {
			PreToolUse []struct {
				Matcher string
				Hooks   []struct{ Command string }
			}
		}
	}
	if err := json.Unmarshal([]byte(read(t, ".claude/settings.json")), &s); err != nil {
		t.Fatal(err)
	}
	if s.Attribution.SessionURL == nil || *s.Attribution.SessionURL {
		t.Error("attribution.sessionUrl is not false in .claude/settings.json")
	}
	for _, entry := range s.Hooks.PreToolUse {
		for _, h := range entry.Hooks {
			if strings.HasSuffix(h.Command, "/scripts/session-links.sh hook") && strings.HasPrefix(entry.Matcher, "Bash|mcp__") {
				return
			}
		}
	}
	t.Error("no PreToolUse hook runs session-links.sh")
}

func TestCIChecksCommitsAndDescription(t *testing.T) {
	ci := read(t, ".github/workflows/ci.yml")
	_, job, _ := strings.Cut(ci, "\n  security:\n")
	job, _, _ = strings.Cut(job, "\n  sandbox-conformance:\n")
	for _, want := range []string{
		`./scripts/session-links.sh commits "$GITHUB_SHA^1..$GITHUB_SHA^2"`,
		`| ./scripts/session-links.sh body`,
	} {
		if !strings.Contains(job, want) {
			t.Errorf("the security job does not run %s", want)
		}
	}
}
