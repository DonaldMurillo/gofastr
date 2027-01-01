package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/outputtest"
)

//gofastr:test-reads /scripts/merge-gate.sh /.claude/settings.json /.codex/hooks.json /.agents/hooks.json

const (
	here   = "DonaldMurillo/gofastr"
	native = "DonaldMurillo/gofastr-native"
)

// origins answers for the directories the tests use.
func origins(dir string) string {
	return map[string]string{
		"/w/gofastr": here, "/w/gofastr-native": native, "/w/tally": "DonaldMurillo/tally",
	}[filepath.ToSlash(dir)]
}

func shellEvent(cmd string) event {
	return event{CWD: "/w/gofastr", ToolName: "Bash", ToolInput: input{"command": cmd}}
}

func TestWhatACommandMerges(t *testing.T) {
	t.Setenv("GH_REPO", "")
	t.Setenv("GOFASTR_REPO", "")
	five := []merge{{repo: here, number: "5"}}
	nativeFive := []merge{{repo: native, number: "5"}}
	noRepo := []merge{{number: "5"}}
	noNumber := []merge{{repo: here}}
	stack := []merge{{repo: here, number: "5", stack: true}}
	for cmd, want := range map[string][]merge{
		"gh pr merge 5 --squash":                                                                   five,
		"gh pr merge --squash --subject 'Fix 12 things' '#5'":                                      five,
		"gh pr merge 5 --body 'see --help'":                                                        five,
		"GH_DEBUG=1 timeout -k 5 60 /usr/bin/gh pr merge --auto 5":                                 five,
		`GH_TOKEN="$(cat tok)" gh pr merge 5`:                                                      five, // not-a-secret: synthetic shell command fixture for parser test
		"if gh pr merge 5; then echo ok; fi":                                                       five,
		"until gh pr merge 5; do sleep 30; done":                                                   five,
		"while ! gh pr merge 5; do sleep 30; done":                                                 five,
		"sh -c 'gh pr merge 5'":                                                                    five,
		"bash -euc 'sleep 1; gh pr merge 5'":                                                       five,
		"bash <<'EOF'\ngh pr merge 5\nEOF":                                                         five,
		"out=$(gh pr merge 5 2>&1)":                                                                five,
		"echo \"$(gh pr merge 5)\"":                                                                five,
		"gh pr merge \\\n  5":                                                                      five,
		"gh pr merge 5 # done":                                                                     five,
		"gh pr merge 5; gh pr merge 6":                                                             {{repo: here, number: "5"}, {repo: here, number: "6"}},
		"gh pr merge 5 -R " + native:                                                               nativeFive,
		"gh pr merge 5 --repo=github.com/" + native:                                                nativeFive,
		"gh -R " + native + " pr merge 5":                                                          nativeFive,
		"gh pr -R https://github.com/" + native + " merge 5":                                       nativeFive,
		"gh pr merge https://github.com/" + native + "/pull/5 --merge":                             nativeFive,
		"gh pr merge 5 --body MERGE_PERMISSION=approved":                                           five,
		"gh pr merge 5 --body GH_REPO=x/y":                                                         five,
		"GH_REPO=x/y; gh pr merge 5":                                                               noRepo,
		"export GH_REPO=x/y; unset GH_REPO; gh pr merge 5":                                         noRepo,
		"if true; then export GH_REPO=x/y; fi; gh pr merge 5":                                      {{repo: "x/y", number: "5"}},
		"FOO=1; gh pr merge 5":                                                                     five,
		"(export GH_REPO=x/y); gh pr merge 5":                                                      five,
		"export A=1; (export GH_REPO=x/y); gh pr merge 5":                                          five,
		"GH_REPO=" + native + " bash -c 'gh pr merge 5'":                                           nativeFive,
		"bash -c 'cd /w/tally'; gh pr merge 5":                                                     five,
		"bash <<'EOF'\ncd /w/tally\nEOF\ngh pr merge 5":                                            five,
		"eval 'cd ../gofastr-native'; gh pr merge 5":                                               nativeFive,
		"cat <<E\"O\"F\n$(gh pr merge 6)\nEOF\ngh pr merge 5":                                      five,
		"cat <<'THE END'\n$(gh pr merge 6)\nTHE END\ngh pr merge 5":                                five,
		"cat <<\\EOF\n$(gh pr merge 6)\nEOF\ngh pr merge 5":                                        five,
		"cat <<EOF|cat\ntext\nEOF\ngh pr merge 5":                                                  five,
		"cat <<FÍN\ntext\nFÍN\ngh pr merge 5":                                                      five,
		"cat <<EOF\nIt's $(gh pr merge 5) \"done\nEOF":                                             five,
		"cat <<EOF\nrun \\$(gh pr merge 5) \\`gh pr merge 6\\`\nEOF":                               nil,
		"cat <<'EOF'\n$(gh pr merge 5)\nEOF":                                                       nil,
		"export GOFASTR_REPO=" + native + "; scripts/stack.sh merge 5":                             {{repo: native, number: "5", stack: true}},
		"GH_REPO=" + native + " gh pr merge 5":                                                     nativeFive,
		"export GH_REPO=" + native + "\ngh pr merge 5":                                             nativeFive,
		"git commit -m \"$(cat <<'EOF'\nfix: don't lose state\n1) a (b\nEOF\n)\" && gh pr merge 5": five,
		"gh pr comment 5 --body \"$(cat <<'EOF'\nIt isn't \\` blocked\nEOF\n)\"\ngh pr merge 5":    five,
		"(cd /w/tally && git status); gh pr merge 5":                                               five,
		"x=$(cd /w/tally; pwd); gh pr merge 5":                                                     five,
		"(cd ../gofastr-native && gh pr merge 5)":                                                  nativeFive,
		"case $x in a) gh pr merge 5;; esac":                                                       five,
		"cat <<'EOF' | bash\ngh pr merge 5\nEOF":                                                   five,
		"cd ../gofastr-native && gh pr merge 5":                                                    nativeFive,
		"cd /w/gofastr-native; gh pr merge 5":                                                      nativeFive,

		`cd "$dir" && gh pr merge 5`:            noRepo,
		"cd /w && gh pr merge 5":                noRepo,
		`R=x/y; gh pr merge 5 -R "$R"`:          noRepo,
		"for n in 5 6; do gh pr merge $n; done": noNumber,
		"echo 5 | xargs gh pr merge --squash":   noNumber,
		"gh pr merge some-branch":               noNumber,
		"gh pr merge":                           noNumber,

		"gh api -X PUT repos/" + native + "/pulls/5/merge -f sha=abc":         nativeFive,
		"gh api repos/{owner}/{repo}/pulls/5/merge --method=put":              five,
		"gh api -XPUT /repos/" + here + "/pulls/5/ccr/auto_merge":             five,
		"gh api --method PUT 'repos/" + here + "/pulls/5/merge-async'":        stack,
		"curl -X PUT https://api.github.com/repos/" + here + "/pulls/5/merge": five,
		"gh api -X PUT $R/pulls/5/merge":                                      noRepo,
		"gh api -X PUT repos/" + here + "/pulls/$n/merge":                     noNumber,
		"gh api graphql -f query='mutation { mergePullRequest }'":             {{}},
		"cd /w/tally && ./scripts/stack.sh merge 5 squash":                    stack,
		"bash scripts/stack.sh merge 5":                                       stack,
		"gh stack merge 5":                                                    stack,

		"gh api repos/" + here + "/pulls/5/merge":                            nil,
		"gh api -X DELETE repos/" + here + "/pulls/5/ccr/auto_merge":         nil,
		"gh api -X PUT repos/" + here + "/pulls/5/update-branch":             nil,
		"gh pr merge 5 --disable-auto":                                       nil,
		"gh pr merge --help":                                                 nil,
		"gh pr view 5 --json mergeable":                                      nil,
		"git merge origin/main":                                              nil,
		"git commit -m \"stop (gh pr merge 5) by hand\"":                     nil,
		"git commit -F - <<'EOF'\ngh pr merge 5 is refused\nEOF\nls":         nil,
		"cat > notes <<EOF\ngh pr merge 5\nEOF":                              nil,
		"gh api repos/x/y/issues/5/comments -f body='uses mergePullRequest'": nil,
		`grep -rn "gh pr merge" docs`:                                        nil,
		"ls # gh pr merge 5":                                                 nil,
		"./scripts/stack.sh view 5":                                          nil,
	} {
		if got := merges(shellEvent(cmd), origins); fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("%s\n got %v\nwant %v", cmd, got, want)
		}
	}
}

func TestMergesReadsEveryEventShape(t *testing.T) {
	for payload, want := range map[string]merge{
		`{"cwd":"/w/gofastr","tool_name":"shell","tool_input":{"command":["bash","-lc","gh pr merge 5"]}}`:                                        {repo: here, number: "5"},
		`{"cwd":"/w/gofastr","toolCall":{"name":"run_command","args":{"CommandLine":"gh pr merge 5"}}}`:                                           {repo: here, number: "5"},
		`{"tool_name":"mcp__github__merge_pull_request","tool_input":{"owner":"DonaldMurillo","repo":"gofastr","pullNumber":5}}`:                  {repo: here, number: "5"},
		`{"tool_name":"mcp__github__enable_pr_auto_merge","tool_input":{"owner":"DonaldMurillo","repo":"gofastr","pullNumber":"5"}}`:              {repo: here, number: "5"},
		`{"tool_name":"mcp__x__github_merge_pull_request","tool_input":{"repository_full_name":"DonaldMurillo/gofastr","pr_number":5}}`:           {repo: here, number: "5"},
		`{"tool_name":"mcp__github__merge_pull_request","tool_input":{"repo":"gofastr","pullNumber":5}}`:                                          {number: "5"},
		`{"tool_name":"mcp__t3-code__pull_request_merge","tool_input":{"repository":"DonaldMurillo/gofastr","number":5,"expectedHeadSha":"abc"}}`: {repo: here, number: "5"},
		`{"tool_name":"mcp__t3-code__pull_request_merge","tool_input":{"repository":"DonaldMurillo/gofastr","expectedHeadSha":"abc"}}`:            {repo: here},
		`{"tool_name":"mcp__t3-code__pull_request_merge","tool_input":{"number":5,"stack":false}}`:                                                {number: "5"},
		`{"tool_name":"mcp__t3-code__pull_request_merge","tool_input":{"repository":"DonaldMurillo/gofastr","number":5,"stack":true}}`:            {repo: here, number: "5", stack: true, layered: true},
	} {
		ev, err := readEvent([]byte(payload))
		if err != nil {
			t.Fatal(err)
		}
		if got := fmt.Sprint(merges(ev, origins)); got != fmt.Sprint([]merge{want}) {
			t.Errorf("%s: got %s, want %v", payload, got, want)
		}
	}
}

func TestToolsThatOnlyReadAPullRequestPass(t *testing.T) {
	for _, name := range []string{"pull_request_read", "pull_request_update", "pull_request_merge_status"} {
		ev := event{ToolName: "mcp__t3-code__" + name, ToolInput: input{"number": 5}}
		if got := merges(ev, origins); got != nil {
			t.Errorf("%s: got %v", name, got)
		}
	}
}

func FuzzParseShell(f *testing.F) {
	for _, s := range []string{"a 'b", `"$(`, "x <<", "<<E\n", "`", "$((1))", "\\"} {
		f.Add(s)
	}
	f.Fuzz(func(_ *testing.T, s string) { parseShell(s) })
}

func TestRepoFromURL(t *testing.T) {
	for _, url := range []string{
		"https://github.com/DonaldMurillo/gofastr", "https://github.com/DonaldMurillo/gofastr.git",
		"git@github.com:DonaldMurillo/gofastr.git", "http://proxy@127.0.0.1:1/git/DonaldMurillo/gofastr",
	} {
		if got := repoFromURL(url); got != here {
			t.Errorf("%s: got %q", url, got)
		}
	}
	if got := repoFromURL("gofastr"); got != "" {
		t.Errorf("a remote with no owner: got %q", got)
	}
}

const activity = "repos/someone/fork/activity?per_page=100&ref=refs%2Fheads%2Fa%2Fb"

// fake answers gh calls by path; a path it does not hold fails.
type fake map[string]string

func ready5() fake {
	const base = "repos/" + here
	return fake{
		base + "/pulls/5": `{"labels":[{"name":"ready-to-merge"}],"head":{"sha":"abc","ref":"a/b","repo":{"full_name":"someone/fork"}}}`,
		activity:          `[{"after":"new","timestamp":"2026-01-02T11:00:00Z"},{"after":"abc","timestamp":"2026-01-02T10:00:00Z"},{"after":"abc","timestamp":"2026-01-02T09:00:00Z"}]`,
		base + "/issues/5/events?per_page=100&page=1": `[{"event":"labeled","label":{"name":"ready-to-merge"},"created_at":"2026-01-02T10:01:00Z"}]`,
		base + "/pulls/5/reviews?per_page=100&page=1": `[]`,
		"graphql": "",
	}
}

func (f fake) check(command string) string {
	return f.call("Bash", map[string]any{"command": command})
}

func (f fake) call(tool string, in map[string]any) string {
	g, payload := f.event(tool, in)
	return strings.Join(g.check(payload), "\n")
}

func (f fake) gate(command string) (gate, []byte) {
	return f.event("Bash", map[string]any{"command": command})
}

func (f fake) event(tool string, in map[string]any) (gate, []byte) {
	g := gate{
		gh: func(args ...string) ([]byte, error) {
			out, ok := f[args[1]]
			if !ok {
				return nil, errors.New("no answer for " + args[1])
			}
			return []byte(out), nil
		},
		origin: func(string) string { return here },
	}
	payload, _ := json.Marshal(map[string]any{"cwd": ".", "tool_name": tool, "tool_input": in})
	return g, payload
}

func TestAdviceNamesAnUnfinishedReview(t *testing.T) {
	const status = "repos/" + here + "/commits/abc/status?per_page=100"
	of := func(state string) string {
		return `{"statuses":[{"context":"other","state":"success"},{"context":"GoFastr Agent Review","state":"` + state + `","description":"Why"}]}`
	}
	for _, c := range []struct{ name, command, status, want string }{
		{"approved", "gh pr merge 5", of("success"), ""},
		{"pending", "gh pr merge 5", of("pending"), "has not finished"},
		{"not finished", "gh pr merge 5", `{"statuses":[{"context":"other","state":"success"}]}`, "has not finished"},
		{"broke off", "gh pr merge 5", of("error"), `comment "@gofastr-agent-review review"`},
		{"not approved", "gh pr merge 5", of("failure"), "did not approve this commit"},
		{"with permission", "MERGE_PERMISSION='merge it' gh pr merge 5", of("error"), "broke off"},
		{"a stack", "scripts/stack.sh merge 5", of("error"), "#4: the GoFastr Agent Review"},
		{"unreadable", "gh pr merge 5", "", ""},
		{"no merge", "gh pr view 5", of("error"), ""},
		{"no review there", "gh pr merge 5 -R " + native, of("error"), ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := ready5()
			f["repos/"+here+"/stacks?pull_request=5"] = `[{"pull_requests":[{"number":4,"state":"open"},{"number":5,"state":"open"}]}]`
			f["repos/"+here+"/pulls/4"] = f["repos/"+here+"/pulls/5"]
			f["repos/"+native+"/pulls/5"] = f["repos/"+here+"/pulls/5"]
			if c.status != "" {
				f[status] = c.status
				f["repos/"+native+"/commits/abc/status?per_page=100"] = c.status
			}
			g, payload := f.gate(c.command)
			got := strings.Join(g.advice(payload), "\n")
			if (got == "") != (c.want == "") || !strings.Contains(got, c.want) {
				t.Errorf("got %q, want %q", got, c.want)
			}
			if strings.Contains(got, "Why") {
				t.Errorf("the advice repeats the status's own text: %q", got)
			}
		})
	}
}

func TestPullRequestState(t *testing.T) {
	const base = "repos/" + here
	threads := base + "/pulls/5/ccr/review_threads"
	events := base + "/issues/5/events?per_page=100&page="
	labels := func(names string) string {
		return `{"labels":[{"name":"` + strings.ReplaceAll(names, " ", `"},{"name":"`) + `"}],"head":{"sha":"abc","ref":"a/b","repo":{"full_name":"someone/fork"}}}`
	}
	marked := func(at string) string {
		return `[{"event":"labeled","label":{"name":"ready-to-merge"},"created_at":"` + at + `"}]`
	}
	for _, c := range []struct {
		name string
		set  fake
		drop string
		want string
	}{
		{name: "ready"},
		{name: "resolved threads", set: fake{"graphql": "true\ntrue\n"}},
		{name: "not ready", set: fake{base + "/pulls/5": labels("bug not-ready-to-merge")}, want: "does not have the ready-to-merge label"},
		{name: "agent working", set: fake{base + "/pulls/5": labels("ready-to-merge agent-working")}, want: "agent-working"},
		{name: "changes needed", set: fake{base + "/pulls/5": labels("ready-to-merge changes-needed")}, want: "changes-needed"},
		{name: "needs owner", set: fake{base + "/pulls/5": labels("ready-to-merge needs-owner")}, want: "needs-owner"},
		{name: "pushed after ready", set: fake{events + "1": marked("2026-01-02T09:59:00Z")}, want: "pushed after"},
		{name: "marked again on page two", set: fake{
			events + "1": "[" + strings.Repeat(`{"event":"closed"},`, 99) + strings.Trim(marked("2026-01-02T09:59:00Z"), "[]") + "]",
			events + "2": marked("2026-01-02T10:09:00Z")}},
		{name: "pushed again after ready", set: fake{activity: `[{"after":"abc","timestamp":"2026-01-02T10:02:00Z"},{"after":"abc","timestamp":"2026-01-02T09:00:00Z"}]`}, want: "pushed after"},
		{name: "push not listed", set: fake{activity: `[{"after":"old","timestamp":"2026-01-02T09:00:00Z"}]`}, want: "lists no push"},
		{name: "open threads", set: fake{"graphql": "false\ntrue\nfalse\n"}, want: "2 review threads"},
		{name: "open thread over REST", drop: "graphql", set: fake{threads: "true\nfalse\n"}, want: "1 review threads"},
		{name: "resolved over REST", drop: "graphql", set: fake{threads: "true\n"}},
		{name: "active changes requested", set: fake{base + "/pulls/5/reviews?per_page=100&page=1": `[{"state":"CHANGES_REQUESTED","user":{"login":"codex"}},{"state":"COMMENTED","user":{"login":"codex"}}]`}, want: "active CHANGES_REQUESTED review from codex"},
		{name: "changes requested cleared by approval", set: fake{base + "/pulls/5/reviews?per_page=100&page=1": `[{"state":"CHANGES_REQUESTED","user":{"login":"codex"}},{"state":"APPROVED","user":{"login":"codex"}}]`}},
		{name: "changes requested cleared by dismissal", set: fake{base + "/pulls/5/reviews?per_page=100&page=1": `[{"state":"CHANGES_REQUESTED","user":{"login":"codex"}},{"state":"DISMISSED","user":{"login":"codex"}}]`}},
		{name: "active changes requested on page two", set: fake{
			base + "/pulls/5/reviews?per_page=100&page=1": "[" + strings.Repeat(`{"state":"COMMENTED","user":{"login":"other"}},`, 99) + `{"state":"COMMENTED","user":{"login":"other"}}]`,
			base + "/pulls/5/reviews?per_page=100&page=2": `[{"state":"CHANGES_REQUESTED","user":{"login":"codex"}}]`,
		}, want: "active CHANGES_REQUESTED review from codex"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := ready5()
			for k, v := range c.set {
				f[k] = v
			}
			delete(f, c.drop)
			got := f.check("gh pr merge 5")
			if (got == "") != (c.want == "") || !strings.Contains(got, c.want) {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
}

func TestAnUnreadableStateIsRefused(t *testing.T) {
	for path := range ready5() {
		f := ready5()
		delete(f, path)
		if got := f.check("gh pr merge 5"); !strings.Contains(got, "cannot be read") {
			t.Errorf("without %s: got %q", path, got)
		}
	}
	if got := (gate{}).check([]byte("{")); len(got) != 1 {
		t.Errorf("broken event: got %q", got)
	}
	if got := ready5().check("gh pr merge $n"); !strings.Contains(got, "without variables") {
		t.Errorf("hidden number: got %q", got)
	}
}

func TestAStackMergeChecksEveryLayer(t *testing.T) {
	f := ready5()
	f["repos/"+here+"/stacks?pull_request=5"] = `[{"pull_requests":[{"number":3,"state":"closed"},{"number":4,"state":"open"},{"number":5,"state":"open"},{"number":6,"state":"open"}]}]`
	f["repos/"+here+"/pulls/4"] = `{"labels":[{"name":"agent-working"}],"head":{"sha":"abc","ref":"a/b","repo":{"full_name":"someone/fork"}}}`
	got := f.check("./scripts/stack.sh merge 5")
	if !strings.Contains(got, "#4: it has the agent-working label") || strings.Contains(got, "#3") || strings.Contains(got, "#5") || strings.Contains(got, "#6") {
		t.Errorf("got %q", got)
	}
}

func TestTheGateChecksT3Merges(t *testing.T) {
	const tool = "mcp__t3-code__pull_request_merge"
	stacks := "repos/" + here + "/stacks?pull_request=5"
	in := func(more ...any) map[string]any {
		m := map[string]any{"repository": here, "expectedHeadSha": "abc"}
		for i := 0; i < len(more); i += 2 {
			m[more[i].(string)] = more[i+1]
		}
		return m
	}
	for _, c := range []struct {
		name  string
		in    map[string]any
		stack string
		want  string
	}{
		{"ready", in("number", 5), "", ""},
		{"not ready", in("number", 4), "", "#4: it has the agent-working label"},
		{"no number", in(), "", "pull request number"},
		{"no repository", map[string]any{"number": 5}, "", "write the repository"},
		{"layer not ready", in("number", 5, "stack", true),
			`[{"pull_requests":[{"number":4,"state":"open"},{"number":5,"state":"open"}]}]`, "#4: it has the agent-working label"},
		{"layers unknown", in("number", 5, "stack", true), `[]`, "lists no stack"},
		{"stack of one", in("number", 5, "stack", true), `[{"pull_requests":[{"number":5,"state":"open"}]}]`, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := ready5()
			f["repos/"+here+"/pulls/4"] = `{"labels":[{"name":"agent-working"}],"head":{"sha":"abc","ref":"a/b","repo":{"full_name":"someone/fork"}}}`
			f[stacks] = c.stack
			got := f.call(tool, c.in)
			if (got == "") != (c.want == "") || !strings.Contains(got, c.want) {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
}

func TestTheUserCanPermitAMerge(t *testing.T) {
	const api = " gh api -X PUT repos/" + here + "/pulls/5/merge"
	f := ready5()
	f["repos/"+here+"/pulls/5"] = `{"labels":[{"name":"agent-working"}],"head":{"sha":"abc","ref":"a/b","repo":{"full_name":"someone/fork"}}}`
	for cmd, allowed := range map[string]bool{
		`MERGE_PERMISSION="Ok, merge it; I'm sure" gh pr merge 5`: true,
		"MERGE_PERMISSION='yes merge 5'" + api:                    true,
		"cd x && MERGE_PERMISSION='yes merge 5'" + api:            true,
		"gh pr merge 5":                                                           false,
		"MERGE_PERMISSION=1 gh pr merge 5":                                        false,
		`MERGE_PERMISSION="" gh pr merge 5`:                                       false,
		"MERGE_PERMISSION='<their words>' gh pr merge 5":                          false,
		`gh pr merge 5; MERGE_PERMISSION="merge 4" gh pr merge 4 -R someone/else`: false,
		"# MERGE_PERMISSION='merge it'\ngh pr merge 5":                            false,
		`MERGE_PERMISSION="ok merge" gh pr merge 5 -R "$R"`:                       false,
		`MERGE_PERMISSION="Merge!" gh pr merge 5`:                                 true,
		`MERGE_PERMISSION="yes" gh pr merge 5`:                                    true,
		`MERGE_PERMISSION="$a b" gh pr merge 5`:                                   false,
		`MERGE_PERMISSION="merge 4" gh pr merge 4 -R someone/else; gh pr merge 5`: false,
		`MERGE_PERMISSION="merge them" gh pr merge $n`:                            false,
		`NO_MERGE_PERMISSION="not yet given" gh pr merge 5`:                       false,
	} {
		if got := f.check(cmd); (got == "") != allowed {
			t.Errorf("%s: got %q, want allowed %v", cmd, got, allowed)
		}
	}
}

func TestOtherRepositoriesAreLeftAlone(t *testing.T) {
	if got := (fake{}).check("gh pr merge 5 -R someone/else"); got != "" {
		t.Errorf("got %q", got)
	}
	for _, repo := range []string{here, native, strings.ToLower(native)} {
		if got := (fake{}).check("gh pr merge 5 -R " + repo); got == "" {
			t.Errorf("%s is not gated", repo)
		}
	}
}

// runScript runs merge-gate.sh with a stand-in for go that runs goBody.
func runScript(t *testing.T, script, payload, goBody, flag string) (code int, stdout, stderr string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "scripts", "merge-gate.sh")
	if err := errors.Join(
		os.MkdirAll(filepath.Dir(path), 0o700),
		os.WriteFile(path, []byte(script), 0o700),
		os.WriteFile(filepath.Join(dir, "go"), []byte("#!/bin/sh\n"+goBody+"\n"), 0o700),
	); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", strings.Fields(path+" "+flag)...)
	cmd.Env = append(os.Environ(), "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	cmd.Stdin = strings.NewReader(payload)
	var out, errOut strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &errOut
	_ = cmd.Run()
	return cmd.ProcessState.ExitCode(), out.String(), errOut.String()
}

func TestScript(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the hook is a shell script")
	}
	script, err := os.ReadFile(filepath.Join("..", "..", "scripts", "merge-gate.sh"))
	if err != nil {
		t.Fatal(err)
	}
	const call = `{"tool_input":{"command":"gh pr merge 5"}}`
	for _, c := range []struct {
		name, payload, goBody, flag string
		exit                        int
		stdout, stderr              string
	}{
		{"no merge", `{"tool_input":{"command":"ls"}}`, "exit 1", "", 0, "", ""},
		{"allowed", call, "exit 0", "", 0, "", ""},
		{"refused", call, "echo why", "", 2, "", "why"},
		{"cannot run", call, "exit 1", "", 2, "", "failed to run"},
		{"cannot run, second line", `{"tool_input":{"command":"ls\ngh pr merge 5"}}`, "exit 1", "", 2, "", "failed to run"},
		{"cannot run, stack", `{"tool_input":{"command":"scripts/stack.sh merge 5"}}`, "exit 1", "", 2, "", "failed to run"},
		{"cannot run, merge tool", `{"tool_name":"mcp__github__merge_pull_request"}`, "exit 1", "", 2, "", "failed to run"},
		{"cannot run, auto-merge tool", `{"tool_name":"mcp__github__enable_pr_auto_merge"}`, "exit 1", "", 2, "", "failed to run"},
		{"cannot run, T3 merge tool", `{"tool_name":"mcp__t3-code__pull_request_merge"}`, "exit 1", "", 2, "", "failed to run"},
		{"cannot run, git merge", `{"tool_input":{"command":"git merge --abort"}}`, "exit 1", "", 0, "", ""},
		{"cannot run, building the check", `{"tool_input":{"command":"go build ./cmd/mergegate"}}`, "exit 1", "", 0, "", ""},
		{"advice", call, `echo '{"hookSpecificOutput":{}}'`, "", 0, `{"hookSpecificOutput":{}}`, ""},
		{"refused as json", call, "echo why", "-json", 0, "why", ""},
		{"cannot run as json", call, "exit 1", "-json", 0, `{"decision":"deny"`, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			code, stdout, stderr := runScript(t, string(script), c.payload, c.goBody, c.flag)
			if code != c.exit {
				t.Errorf("exit %d, want %d", code, c.exit)
			}
			for _, out := range [][3]string{{"stdout", stdout, c.stdout}, {"stderr", stderr, c.stderr}} {
				if !strings.Contains(out[1], out[2]) || (out[1] == "") != (out[2] == "") {
					t.Errorf("%s %q, want %q", out[0], out[1], out[2])
				}
			}
		})
	}
}

// TestCommand runs the built program the way the script does, with a stub gh.
func TestCommand(t *testing.T) {
	dir := t.TempDir()
	name := func(s string) string {
		if runtime.GOOS == "windows" {
			s += ".exe"
		}
		return filepath.Join(dir, s)
	}
	stub := filepath.Join(dir, "stub.go")
	if err := os.WriteFile(stub, []byte(`package main

import ("fmt"; "os"; "strings")

func main() {
	switch a := strings.Join(os.Args[1:], " "); {
	case a == "api repos/DonaldMurillo/gofastr/pulls/5":
		fmt.Print("{\"labels\":[{\"name\":\"agent-working\"}],\"head\":{\"sha\":\"abc\"}}")
	case a == "api repos/DonaldMurillo/gofastr/pulls/5/reviews?per_page=100&page=1":
		fmt.Print("[]")
	case a == "api repos/DonaldMurillo/gofastr/commits/abc/status?per_page=100":
		fmt.Print("{\"statuses\":[]}")
	case !strings.HasPrefix(a, "api graphql"):
		os.Exit(1)
	}
}
`), 0o600); err != nil {
		t.Fatal(err)
	}
	for out, src := range map[string]string{name("gh"): stub, name("mergegate"): "."} {
		if b, err := exec.Command("go", "build", "-o", out, src).CombinedOutput(); err != nil {
			t.Fatalf("%v\n%s", err, b)
		}
	}
	run := func(command string, args ...string) string {
		cmd := exec.Command(name("mergegate"), args...)
		cmd.Env = append(os.Environ(), "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"))
		cmd.Stdin = strings.NewReader(`{"tool_name":"Bash","tool_input":{"command":"` + command + `"}}`)
		out, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	checkSkippedStop(t, name("mergegate"))
	const cmd = "gh pr merge 5 -R " + here
	if got := run(cmd); !strings.Contains(got, "#5: it has the agent-working label") || !strings.Contains(got, "MERGE_PERMISSION=") {
		t.Errorf("got %q", got)
	}
	var answer struct{ Decision, Reason string }
	if err := json.Unmarshal([]byte(run(cmd, "-json")), &answer); err != nil || answer.Decision != "deny" || !strings.Contains(answer.Reason, "agent-working") {
		t.Errorf("json: %+v, %v", answer, err)
	}
	const permitted = "MERGE_PERMISSION='yes merge it' " + cmd
	if got := run(permitted, "-json"); got != "" {
		t.Errorf("permitted, json: got %q", got)
	}
	var advice struct {
		HookSpecificOutput struct{ HookEventName, AdditionalContext string }
	}
	err := json.Unmarshal([]byte(run(permitted)), &advice)
	if got := advice.HookSpecificOutput; err != nil || got.HookEventName != "PreToolUse" || !strings.Contains(got.AdditionalContext, "#5: the GoFastr Agent Review of this commit has not finished") {
		t.Errorf("permitted: %+v, %v", got, err)
	}
}

func checkSkippedStop(t *testing.T, binary string) {
	t.Helper()
	stop := exec.Command(binary, "-stop")
	stop.Stdin = strings.NewReader(`{"hookEventName":"Stop","fullyIdle":false}`)
	if out, err := stop.Output(); err != nil || strings.TrimSpace(string(out)) != "{}" {
		t.Errorf("idle check returned %q, %v", out, err)
	}
}

func TestEveryHarnessRunsTheGate(t *testing.T) {
	const shellAndTools = "Bash|mcp__.*(merge_pull_request|pull_request_merge|enable_(pr_)?auto_merge)"
	const top = `top=$(git rev-parse --show-toplevel) && "$top/scripts/merge-gate.sh"`
	root := filepath.Join("..", "..")
	checkReachesMergeTools(t, shellAndTools)
	for _, c := range []struct{ path, key, matcher, command string }{
		{".claude/settings.json", "hooks", shellAndTools, `"$CLAUDE_PROJECT_DIR"/scripts/merge-gate.sh`},
		{".codex/hooks.json", "hooks", shellAndTools, top},
		{".agents/hooks.json", "merge-gate", "run_command", top + " -json"},
	} {
		b, err := os.ReadFile(filepath.Join(root, c.path))
		if err != nil {
			t.Error(err)
			continue
		}
		var all map[string]json.RawMessage
		type entry struct {
			Matcher string
			Hooks   []struct {
				Type, Command string
				Timeout       int
			}
		}
		var events struct{ PreToolUse []entry }
		if err := errors.Join(json.Unmarshal(b, &all), json.Unmarshal(all[c.key], &events)); err != nil {
			t.Errorf("%s: %v", c.path, err)
			continue
		}
		// Another pre-tool hook may stand beside the gate, in an entry of its own.
		events.PreToolUse = slices.DeleteFunc(events.PreToolUse, func(e entry) bool {
			return !strings.Contains(fmt.Sprint(e.Hooks), "merge-gate.sh")
		})
		if len(events.PreToolUse) != 1 || len(events.PreToolUse[0].Hooks) != 1 {
			t.Errorf("%s: want one merge gate hook, got %+v", c.path, events)
			continue
		}
		e, h := events.PreToolUse[0], events.PreToolUse[0].Hooks[0]
		if e.Matcher != c.matcher || h.Type != "command" || h.Command != c.command || h.Timeout != 120 {
			t.Errorf("%s: got %+v", c.path, e)
		}
	}
	hooksAreWired(t, root)
}

// hooksAreWired checks that both scripts can run and that each config with
// Stop hooks runs the review nudge there.
func hooksAreWired(t *testing.T, root string) {
	t.Helper()
	for _, script := range []string{"merge-gate.sh", "review-nudge.sh"} {
		if info, err := os.Stat(filepath.Join(root, "scripts", script)); err != nil || runtime.GOOS != "windows" && info.Mode()&0o100 == 0 {
			t.Errorf("scripts/%s is not executable: %v", script, err)
		}
	}
	for _, path := range []string{".claude/settings.json", ".codex/hooks.json", ".agents/hooks.json"} {
		b, err := os.ReadFile(filepath.Join(root, path))
		if err != nil {
			t.Error(err)
			continue
		}
		stop := string(b[max(bytes.Index(b, []byte(`"Stop"`)), 0):])
		if !strings.Contains(stop, "scripts/review-nudge.sh") {
			t.Errorf("%s: its Stop hooks do not run scripts/review-nudge.sh", path)
		}
	}
}

func checkReachesMergeTools(t *testing.T, matcher string) {
	t.Helper()
	for _, tool := range []string{"mcp__github__merge_pull_request", "mcp__github__enable_pr_auto_merge", "mcp__t3-code__pull_request_merge"} {
		if !regexp.MustCompile("^(?:" + matcher + ")$").MatchString(tool) {
			t.Errorf("the matcher %s does not reach %s", matcher, tool)
		}
	}
}

func TestAnAmbiguousEventIsRefused(t *testing.T) {
	got := gate{}.check([]byte(`{"tool_name":"Bash","tool_input":{"command":"gh pr merge 5","command":"ls"}}`))
	if len(got) != 1 || !strings.Contains(got[0], "duplicate key") {
		t.Errorf("got %q", got)
	}
}

func TestTheInheritedEnvironmentPicksTheRepository(t *testing.T) {
	t.Setenv("GH_REPO", native)
	t.Setenv("GOFASTR_REPO", native)
	for cmd, want := range map[string]string{
		"gh pr merge 5":                       native,
		"GH_REPO=" + here + " gh pr merge 5":  here,
		"scripts/stack.sh merge 5":            native,
		"GOFASTR_REPO=x/y ./stack.sh merge 5": "x/y",
		"export GH_REPO=x/y && gh pr merge 5": "x/y",
	} {
		if got := merges(shellEvent(cmd), origins); len(got) != 1 || got[0].repo != want {
			t.Errorf("%s: got %v, want %s", cmd, got, want)
		}
	}
}

func TestStopNudge(t *testing.T) {
	const base = "repos/" + here
	const pulls = base + "/pulls?state=open&head=DonaldMurillo%3Aa%2Fb"
	const runs = base + "/commits/abc/check-runs?per_page=100"
	const statuses = base + "/commits/abc/status?per_page=100"
	pull := func(labels string) string {
		return `[{"number":5,"labels":[{"name":"` + strings.ReplaceAll(labels, " ", `"},{"name":"`) + `"}],"head":{"sha":"abc"}}]`
	}
	full := `{"total_count":101,"check_runs":[` + strings.Repeat(`{"status":"completed","conclusion":"success"},`, 99) + `{"status":"completed","conclusion":"success"}]}`
	green := `{"check_runs":[{"status":"completed","conclusion":"success"},{"status":"completed","conclusion":"skipped"}]}`
	for _, c := range []struct {
		name   string
		set    fake
		branch string
		want   string
	}{
		{name: "green and never handed over", want: "--remove-label agent-working --add-label ready-to-merge"},
		{name: "draft", set: fake{pulls: `[{"number":5,"draft":true,"head":{"sha":"abc"}}]`}},
		{name: "later check running", set: fake{runs: full, runs + "&page=2": `{"total_count":101,"check_runs":[{"status":"queued"}]}`}},
		{name: "later check failed", set: fake{runs: full, runs + "&page=2": `{"total_count":101,"check_runs":[{"status":"completed","conclusion":"failure"}]}`}},
		{name: "all pages passed", set: fake{runs: full, runs + "&page=2": green}, want: "ready-to-merge"},
		{name: "missing page", set: fake{runs: full}},
		{name: "already ready", set: fake{pulls: pull("ready-to-merge")}},
		{name: "changes needed", set: fake{pulls: pull("agent-working changes-needed")}},
		{name: "waits for the owner", set: fake{pulls: pull("needs-owner")}},
		{name: "no pull request", set: fake{pulls: `[]`}},
		{name: "commits not pushed", set: fake{pulls: `[{"number":5,"head":{"sha":"old"}}]`}},
		{name: "checks running", set: fake{runs: `{"check_runs":[{"status":"in_progress"}]}`}},
		{name: "a check failed", set: fake{runs: `{"check_runs":[{"status":"completed","conclusion":"failure"}]}`}},
		{name: "no checks yet", set: fake{runs: `{"check_runs":[]}`}},
		{name: "review already read it", set: fake{statuses: `{"statuses":[{"context":"GoFastr Agent Review","state":"failure"}]}`}},
		{name: "state cannot be read", set: fake{runs: `{`}},
		{name: "detached head", branch: "HEAD"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := fake{pulls: pull("agent-working"), runs: green, statuses: `{"statuses":[]}`}
			maps.Copy(f, c.set)
			g, _ := f.gate("")
			key, got := g.nudge(here, cmp.Or(c.branch, "a/b"), "abc")
			if (got == "") != (c.want == "") || !strings.Contains(got, c.want) || (key == "") != (got == "") {
				t.Errorf("got %q (key %q), want %q", got, key, c.want)
			}
		})
	}
	if _, got := (gate{}).nudge("someone/else", "a/b", "abc"); got != "" {
		t.Errorf("a repository without the review app: got %q", got)
	}
	dir := t.TempDir()
	if !firstTime(dir, "k") || firstTime(dir, "k") || !firstTime(dir, "other") {
		t.Error("a nudge is told once for each key")
	}
}

func TestAdvisePrintsHookOutputOnlyWhenThereIsAdvice(t *testing.T) {
	if out := outputtest.Stdout(t, func() { advise(nil) }); out != "" {
		t.Fatalf("no advice printed %q", out)
	}
	var got struct {
		Hook struct {
			Event   string `json:"hookEventName"`
			Context string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
	}
	out := outputtest.Stdout(t, func() { advise([]string{"wait for the review", "read what it found"}) })
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("%q: %v", out, err)
	}
	if got.Hook.Event != "PreToolUse" || got.Hook.Context != "The merge may go ahead. Afterwards:\n- wait for the review\n- read what it found" {
		t.Fatalf("hook output = %+v", got.Hook)
	}
}

func TestStopNudgeSpeaksOncePerPushedCommit(t *testing.T) {
	for _, key := range []string{"XDG_CACHE_HOME", "HOME", "LocalAppData"} {
		t.Setenv(key, t.TempDir())
	}
	g, _ := fake{
		"repos/" + here + "/pulls?state=open&head=DonaldMurillo%3Aa%2Fb": `[{"number":5,"labels":[{"name":"agent-working"}],"head":{"sha":"abc"}}]`,
		"repos/" + here + "/commits/abc/check-runs?per_page=100":         `{"check_runs":[{"status":"completed","conclusion":"success"}]}`,
		"repos/" + here + "/commits/abc/status?per_page=100":             `{"statuses":[]}`,
	}.gate("")
	git := func(_ string, args ...string) ([]byte, error) {
		switch args[len(args)-2] {
		case "status":
			return nil, nil
		case "--abbrev-ref":
			return []byte("a/b\n"), nil
		}
		return []byte("abc\n"), nil
	}
	noGit := func(string, ...string) ([]byte, error) { return nil, errors.New("no git") }
	for _, tc := range []struct {
		name, payload string
		run           func(string, ...string) ([]byte, error)
		want          string
	}{
		{"a stop hook that is already running", `{"stop_hook_active":true}`, git, ""},
		{"an unreadable event", `{`, git, ""},
		{"a checkout git cannot read", `{}`, noGit, ""},
		{"a green pull request", `{}`, git, "gh pr edit 5 -R " + here + " --remove-label agent-working --add-label ready-to-merge"},
		{"the same commit again", `{}`, git, ""},
	} {
		var code int
		out := outputtest.Stdout(t, func() { code = stopNudge(g, []byte(tc.payload), tc.run) })
		if code != 0 || (out == "") != (tc.want == "") || !strings.Contains(out, tc.want) {
			t.Errorf("%s: exit %d, stdout %q, want %q", tc.name, code, out, tc.want)
		}
	}
	if told, err := os.ReadDir(nudgeDir()); err != nil || len(told) != 1 || filepath.Base(nudgeDir()) != "review-nudge" {
		t.Errorf("%s holds %d records (%v), want the one nudge", nudgeDir(), len(told), err)
	}
}

func TestMainRefusesAMergeItCannotCheck(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	oldIn, oldArgs := os.Stdin, os.Args
	t.Cleanup(func() { os.Stdin, os.Args = oldIn, oldArgs })
	run := func(command string, args ...string) string {
		payload, _ := json.Marshal(map[string]any{"cwd": ".", "tool_name": "Bash", "tool_input": map[string]any{"command": command}})
		path := filepath.Join(t.TempDir(), "event.json")
		if err := os.WriteFile(path, payload, 0o600); err != nil {
			t.Fatal(err)
		}
		in, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer in.Close()
		os.Stdin, os.Args = in, append([]string{"mergegate"}, args...)
		return outputtest.Stdout(t, main)
	}
	if out := run("ls"); out != "" {
		t.Errorf("a command that merges nothing printed %q", out)
	}
	refused := run("gh pr merge 5")
	if !strings.HasPrefix(refused, "Merge refused:\n- ") || !strings.Contains(refused, "Do not work around this check.") {
		t.Errorf("merge with no gh or git on PATH: %q", refused)
	}
	var deny map[string]string
	if err := json.Unmarshal([]byte(run("gh pr merge 5", "-json")), &deny); err != nil || deny["decision"] != "deny" || deny["reason"]+"\n" != refused {
		t.Errorf("-json answer = %v (%v), want a deny carrying the same reason", deny, err)
	}
}

func TestStopNudgeNeedsCleanTree(t *testing.T) {
	g := gate{origin: func(string) string {
		t.Error("looked up a pull request with unverified local changes")
		return ""
	}}
	for _, err := range []error{nil, errors.New("status failed")} {
		stopNudge(g, []byte(`{"hook_event_name":"Stop"}`), func(_ string, args ...string) ([]byte, error) {
			if err != nil || !slices.Equal(args, []string{"status", "--porcelain"}) {
				return nil, err
			}
			return []byte("?? local.go"), nil
		})
	}
}
