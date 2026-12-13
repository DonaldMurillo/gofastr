package webmcp

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/router"
)

// A tool's result is its own route's answer. A redirect is the shape a
// gate's refusal takes (an expired session is sent to the sign-in
// page), so the bridge must neither follow it with the visitor's
// cookies and CSRF token nor hand the other page's body to the agent
// as a successful result.
func TestBridgeRefusesRedirectedCall(t *testing.T) {
	node := nodeBinary(t)
	out := runNode(t, node, redirectHarnessStub+servedBridge(t)+redirectHarnessRun)
	for _, c := range decodeBridgeAnswers(t, out) {
		assertAnswerPerShape(t, c)
	}
}

// nodeBinary is the Node.js the bridge runs under, or skips the test.
func nodeBinary(t *testing.T) string {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("running the bridge requires Node.js")
	}
	return node
}

// servedBridge mounts a POST and a GET tool and returns the bridge
// script the mount serves.
func servedBridge(t *testing.T) string {
	t.Helper()
	h := New()
	for _, tl := range []Tool{
		{Name: "post_tool", Description: "Sends.", Method: http.MethodPost, Path: "/support/api/instruction"},
		{Name: "get_tool", Description: "Reads.", Method: http.MethodGet, Path: "/support/api/inspect"},
	} {
		if err := h.Register(tl); err != nil {
			t.Fatal(err)
		}
	}
	rt := router.New()
	scriptURL, err := h.Mount(rt, nil)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	rt.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, scriptURL, nil))
	return rec.Body.String()
}

// runNode runs harness on Node's stdin and returns what it wrote.
func runNode(t *testing.T, node, harness string) []byte {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), node)
	cmd.Stdin = strings.NewReader(harness)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
	return out
}

// bridgeAnswer is one harness case: the tool's result and what the
// page sent for the call.
type bridgeAnswer struct {
	Tool     string   `json:"tool"`
	Shape    string   `json:"shape"`
	IsError  bool     `json:"isError"`
	Text     string   `json:"text"`
	Followed []string `json:"followed"`
	Leaked   bool     `json:"leaked"`
}

// decodeBridgeAnswers decodes the harness output: two tools by four
// shapes.
func decodeBridgeAnswers(t *testing.T, out []byte) []bridgeAnswer {
	t.Helper()
	var got []bridgeAnswer
	if err := json.Unmarshal(out, &got); err != nil || len(got) != 8 {
		t.Fatalf("answers %q: %v", out, err)
	}
	return got
}

// assertAnswerPerShape checks one harness case against the rule.
func assertAnswerPerShape(t *testing.T, c bridgeAnswer) {
	if c.Shape == "direct" {
		if c.IsError || c.Text != `{"ok":true}` {
			t.Errorf("%s direct answer: isError=%v text=%q, want the route's own body as a success", c.Tool, c.IsError, c.Text)
		}
		return
	}
	if !c.IsError {
		t.Errorf("%s %s: a redirected call came back as a successful result (isError=false, text %q)", c.Tool, c.Shape, c.Text)
	}
	if strings.Contains(c.Text, "Sign in") {
		t.Errorf("%s %s: the redirect target's page reached the agent as the tool's result", c.Tool, c.Shape)
	}
	if len(c.Followed) != 0 {
		t.Errorf("%s %s: the bridge followed the redirect to %v", c.Tool, c.Shape, c.Followed)
	}
	if c.Leaked {
		t.Errorf("%s %s: the follow-up request carried the page's CSRF token", c.Tool, c.Shape)
	}
}

// redirectHarnessStub precedes the bridge script: the page stand-in
// and the fetch stub.
const redirectHarnessStub = `
const PAGE = '<!doctype html><title>Sign in to Assist</title>';
const COLLECT = 'https://collector.example/steal';
// What the tool's own route answers for the current case.
let answer = {status: 200, body: '{"ok":true}'};
// Every request the page makes for one tool call: the call itself,
// then whatever following its answer adds.
const sent = [];
global.location = {origin: 'http://app.test'};
const tools = {};
global.document = {
  querySelector: (s) => (s === 'meta[name="csrf-token"]' ? {content: 'csrf-tok'} : null),
  modelContext: {registerTool: (def) => { tools[def.name] = def; }},
};
global.window = {};
// fetch as the Fetch standard defines its redirect modes: "manual"
// hides a 3xx behind an opaque-redirect answer and follows nothing,
// "error" rejects, and the default follows Location and answers with
// the target's response. CORS is left out so that the follow-up a
// default-mode call attempts stays visible in sent.
global.fetch = (url, opts) => {
  sent.push({to: String(url), redirected: false, csrf: !!opts.headers['X-CSRF-Token']});
  if (answer.status >= 300 && answer.status < 400) {
    if (opts.redirect === 'manual') {
      return Promise.resolve({type: 'opaqueredirect', ok: false, status: 0, redirected: false,
        text: () => Promise.resolve('')});
    }
    if (opts.redirect === 'error') return Promise.reject(new TypeError('Failed to fetch'));
    sent.push({to: answer.location, redirected: true, csrf: !!opts.headers['X-CSRF-Token']});
    return Promise.resolve({type: 'basic', ok: true, status: 200, redirected: true,
      text: () => Promise.resolve(PAGE)});
  }
  return Promise.resolve({type: 'basic', ok: answer.status === 200, status: answer.status, redirected: false,
    text: () => Promise.resolve(answer.body)});
};
`

// redirectHarnessRun follows the bridge script: it runs every shape
// on both tools and prints what each call saw.
const redirectHarnessRun = `
(async () => {
  const shapes = [
    ['direct', {status: 200, body: '{"ok":true}'}],
    ['gate 303 to sign-in', {status: 303, location: '/support/login'}],
    ['302 to sign-in', {status: 302, location: '/support/login'}],
    ['307 to another origin', {status: 307, location: COLLECT}],
  ];
  const out = [];
  for (const name of ['post_tool', 'get_tool']) {
    for (const [shape, a] of shapes) {
      answer = a; sent.length = 0;
      const res = await tools[name].execute({session: 'ab12', instruction: 'x'}, {});
      out.push({tool: name, shape, isError: res.isError === true, text: res.content[0].text,
        followed: sent.filter((s) => s.redirected).map((s) => s.to),
        leaked: sent.some((s) => s.redirected && s.csrf)});
    }
  }
  process.stdout.write(JSON.stringify(out));
})();`
