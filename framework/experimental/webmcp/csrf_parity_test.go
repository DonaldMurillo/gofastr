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
	h := New()
	if err := h.Register(validTool()); err != nil {
		t.Fatal(err)
	}
	rt := router.New()
	scriptURL, err := h.Mount(rt, nil)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	rt.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, scriptURL, nil))
	bridge := rec.Body.String()
	tokens := []any{"tok-1", "m1.abc_DEF-", "", nil}
	in, _ := json.Marshal(tokens)
	harness := `
const tokens = ` + string(in) + `;
let meta = null, tool = null, sent = null;
global.location = {origin: 'http://app.test'};
global.document = {
  querySelector: (s) => s === 'meta[name="csrf-token"]' ? meta : null,
  modelContext: {registerTool: (def) => { tool = def; }},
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
    await tool.execute({}, {});
    out.push([runtime, sent['X-CSRF-Token'] ?? null]);
  }
  process.stdout.write(JSON.stringify(out));
})();`
	cmd := exec.CommandContext(t.Context(), node)
	cmd.Stdin = strings.NewReader(harness)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
	var got [][2]*string
	if err := json.Unmarshal(out, &got); err != nil || len(got) != len(tokens) {
		t.Fatalf("answers %q: %v", out, err)
	}
	for i, pair := range got {
		if (pair[0] == nil) != (pair[1] == nil) || (pair[0] != nil && *pair[0] != *pair[1]) {
			t.Errorf("meta %v: runtime sends %v, bridge sends %v", tokens[i], deref(pair[0]), deref(pair[1]))
		}
	}
	if got[0][1] == nil || *got[0][1] != "tok-1" {
		t.Errorf("the bridge sent no token from a filled meta: %v", deref(got[0][1]))
	}
}

func deref(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}
