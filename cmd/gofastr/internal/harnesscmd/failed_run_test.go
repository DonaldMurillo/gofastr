package harnesscmd

import (
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
)

type cannedModel struct{ answers []string }

func (m *cannedModel) RoundTrip(req *http.Request) (*http.Response, error) {
	answer, status := "", http.StatusUnauthorized
	if len(m.answers) > 0 {
		answer, m.answers = m.answers[0], m.answers[1:]
	}
	if answer != "" {
		status = http.StatusOK
	}
	return &http.Response{StatusCode: status, Header: http.Header{}, Request: req, Body: io.NopCloser(strings.NewReader(answer))}, nil
}

const (
	refused = ""
	cutOff  = `data: {"choices":[{"delta":{"content":"half an ans"}}]}` + "\n\n"
)

func says(text string) string {
	return `data: {"choices":[{"delta":{"content":"` + text + `"},"finish_reason":"stop"}]}` + "\n\ndata: [DONE]\n\n"
}

// harnessRun boots the real command in an empty home with a model that gives answers in turn and no network.
func harnessRun(t *testing.T, args []string, answers ...string) (code int, stdout, stderr string) {
	t.Helper()
	home := credsHome(t)
	t.Setenv("ZAI_API_KEY", "test-key")
	t.Setenv("OPENROUTER_API_KEY", "")
	t.Chdir(home)
	saved := http.DefaultTransport
	http.DefaultTransport = &cannedModel{answers: answers}
	t.Cleanup(func() { http.DefaultTransport = saved })
	stdout = clitest.CovT_capStdout(t, func() {
		stderr = clitest.CovT_capStderr(t, func() { code = clitest.CovT_capExit(t, func() { RunHarness(args) }) })
	})
	return code, stdout, stderr
}

func credsHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "cfg"))
	t.Setenv("GOFASTR_HARNESS_PASSPHRASE", "failed-run-pass")
	t.Setenv("GOFASTR_HARNESS_MACHINE_KEY", "")
	t.Setenv("GOFASTR_HARNESS_SECRET", "")
	return home
}

func TestPromptExitsOneWhenTheTurnFails(t *testing.T) {
	for _, tc := range []struct {
		name, answer, stdout string
		code                 int
	}{
		{"answered", says("pong"), "pong\n", -1},
		{"key refused", refused, "", 1},
		{"stream cut off", cutOff, "half an ans", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, stdout, stderr := harnessRun(t, []string{"--prompt", "ping"}, tc.answer)
			if code != tc.code || stdout != tc.stdout || strings.Contains(stderr, "[error]") != (tc.code == 1) {
				t.Errorf("exit %d, stdout %q, stderr %q; want exit %d, stdout %q", code, stdout, stderr, tc.code, tc.stdout)
			}
		})
	}
}

func TestAnswerAfterAToolErrorIsPrinted(t *testing.T) {
	const callsAMissingTool = `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"nope","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}` + "\n\ndata: [DONE]\n\n"
	for _, args := range [][]string{{"--prompt", "ping"}, nil} {
		withStdin(t, "ping\n")
		code, stdout, stderr := harnessRun(t, args, callsAMissingTool, says("answer without the tool"))
		if code != -1 || !strings.Contains(stdout, "answer without the tool") || !strings.Contains(stderr, "[error]") {
			t.Errorf("%q: exit %d, stdout %q, stderr %q; want the tool's error and then the answer", args, code, stdout, stderr)
		}
	}
}

func TestREPLAnswersThePromptAfterAFailedOne(t *testing.T) {
	withStdin(t, "first\nsecond\n")
	_, stdout, stderr := harnessRun(t, nil, refused, says("answer to second"))
	if !strings.Contains(stderr, "[error]") || !strings.Contains(stdout, "answer to second") {
		t.Errorf("stdout %q, stderr %q: want the first prompt's error and the second's answer", stdout, stderr)
	}
}

func TestREPLStartsAnAnswerOnItsOwnLine(t *testing.T) {
	withStdin(t, "first\nsecond\n")
	_, stdout, _ := harnessRun(t, nil, cutOff, says("answer to second"))
	if stdout != "half an ans\nanswer to second\n" {
		t.Errorf("stdout %q: want the answer on a line of its own, after the text of the turn that broke off", stdout)
	}
}

func TestHarnessRefusesExtraWords(t *testing.T) {
	for _, line := range []string{
		"serve", "--no-web mcp", "mcp serve",
		"creds add zai default sk one-more", "creds list zai", "creds delete zai default one-more",
	} {
		t.Run(line, func(t *testing.T) {
			withStdin(t, "")
			code, stdout, stderr := harnessRun(t, strings.Fields(line))
			if code != 2 || strings.Contains(stdout+stderr, "one-more") {
				t.Errorf("exit %d, want 2 without repeating part of a secret; stdout %q, stderr %q", code, stdout, stderr)
			}
		})
	}
}

func TestCredsAddKeepsTheKeyWhenTheNewOneIsEmpty(t *testing.T) {
	credsHome(t)
	run := func(args ...string) int {
		code, _ := clitest.CovT_capUsage(t, func() { runHarnessCreds(args) })
		return code
	}
	if code := run("add", "zai", "default", "sk-good"); code != -1 {
		t.Fatalf("storing a key exited %d", code)
	}
	t.Setenv("GOFASTR_HARNESS_SECRET", " ")
	withStdin(t, "")
	for _, empty := range []string{"", " \n", "-"} {
		if code := run("add", "zai", "default", empty); code != 1 {
			t.Errorf("secret %q: exit %d, want 1", empty, code)
		}
	}
	store, err := openCredstore()
	if err != nil {
		t.Fatal(err)
	}
	if got, err := store.Get("zai", "default"); err != nil || got != "sk-good" {
		t.Errorf("stored key is %q, %v; want the earlier one", got, err)
	}
}

func TestCredsDeleteOfAMissingCredentialFails(t *testing.T) {
	credsHome(t)
	run := func(args ...string) (code int, out string) {
		out = clitest.CovT_capOutput(t, func() { code = clitest.CovT_capExit(t, func() { runHarnessCreds(args) }) })
		return code, out
	}
	run("add", "zai", "default", "sk-good")
	if code, out := run("delete", "zai", "defualt"); code != 1 || strings.Contains(out, "Deleted") {
		t.Errorf("deleting a credential that is not stored: exit %d, output %q", code, out)
	}
	if code, out := run("delete", "zai", "default"); code != -1 || !strings.Contains(out, "Deleted") {
		t.Errorf("deleting the stored one: exit %d, output %q", code, out)
	}
}
