package webmcp

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/runtime"
	"github.com/DonaldMurillo/gofastr/core/router"
)

func TestBridgeCSRFHeaderMatchesRuntime(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("running the bridge and the rpc module requires Node.js")
	}
	rpc, ok := runtime.Module("rpc")
	if !ok {
		t.Fatal("missing rpc module")
	}
	bridge := unsafeMethodBridge(t)
	tokens := []any{"tok-1", "m1.abc_DEF-", "", nil}
	in, _ := json.Marshal(tokens)
	harness := `
const tokens = ` + string(in) + `;
let meta = null, sent = null;
const tools = {};
global.location = {origin: 'http://app.test'};
global.document = {
  querySelector: (s) => s === 'meta[name="csrf-token"]' ? meta : null,
  modelContext: {registerTool: (def) => { tools[def.name] = def; }},
};
global.window = {__gofastr: {}};
global.fetch = (url, opts) => { sent = opts.headers; return Promise.resolve({ok: true, status: 200, text: () => Promise.resolve('')}); };
` + rpc + `
` + bridge + `
(async () => {
  const out = [];
  for (const tok of tokens) {
    meta = tok === null ? null : {content: tok};
    const runtime = window.__gofastr._csrf({})['X-CSRF-Token'] ?? null;
    for (const name of Object.keys(tools)) {
      sent = null;
      await tools[name].execute({}, {});
      out.push([runtime, sent['X-CSRF-Token'] ?? null]);
    }
  }
  process.stdout.write(JSON.stringify(out));
})();`
	cmd := exec.CommandContext(t.Context(), node)
	cmd.Stdin = strings.NewReader(harness)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
	assertCSRFParity(t, tokens, out)
}

// unsafeMethods are the methods whose tool calls carry the CSRF token.
var unsafeMethods = []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete}

// unsafeMethodBridge mounts one tool per unsafe method and returns the
// bridge script the mount serves.
func unsafeMethodBridge(t *testing.T) string {
	t.Helper()
	h := New()
	for _, method := range unsafeMethods {
		tl := validTool()
		tl.Name = "call_" + strings.ToLower(method)
		tl.Method = method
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

// assertCSRFParity checks, for every token and every unsafe method, that
// the bridge sent what the runtime's _csrf sends, and a filled meta's
// token on each method.
func assertCSRFParity(t *testing.T, tokens []any, out []byte) {
	t.Helper()
	var got [][2]*string
	if err := json.Unmarshal(out, &got); err != nil || len(got) != len(tokens)*len(unsafeMethods) {
		t.Fatalf("answers %q: %v", out, err)
	}
	for i, pair := range got {
		if (pair[0] == nil) != (pair[1] == nil) || (pair[0] != nil && *pair[0] != *pair[1]) {
			t.Errorf("meta %v, %s tool: runtime sends %v, bridge sends %v", tokens[i/len(unsafeMethods)], unsafeMethods[i%len(unsafeMethods)], deref(pair[0]), deref(pair[1]))
		}
	}
	for i, pair := range got[:len(unsafeMethods)] {
		if pair[1] == nil || *pair[1] != "tok-1" {
			t.Errorf("%s tool sent %v from a filled meta, want tok-1", unsafeMethods[i], deref(pair[1]))
		}
	}
}

func deref(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}
