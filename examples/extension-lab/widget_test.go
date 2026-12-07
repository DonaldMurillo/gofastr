package main

import (
	"encoding/json"
	"os/exec"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/mcp/openai"
)

func TestWidgetKeepsLastNoteOnBadResult(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("running widget.js requires Node.js")
	}
	harness := `
const results = [
  {structuredContent: {note: "hello"}},
  {structuredContent: {note: 12}},
  {structuredContent: {note: "sneaky"}, isError: true},
];
const els = {};
function el(id) {
  return els[id] || (els[id] = {
    id, value: "", textContent: "", disabled: false, attrs: {}, listeners: {},
    toggleAttribute(name, on) { if (on) this.attrs[name] = ""; else delete this.attrs[name]; },
    addEventListener(type, fn) { this.listeners[type] = fn; },
    focus() {},
  });
}
global.document = {getElementById: el, documentElement: {scrollHeight: 0}};
global.window = {__gofastrMcpApp: {
  connect: () => Promise.resolve({hostInfo: {}}),
  callTool: () => Promise.resolve(results.shift()),
  sizeChanged() {}, onResourceTeardown() {}, onHostContextChanged() {}, hostContext: () => ({}),
}};
` + openai.BridgeJS() + "\n" + widgetScript + `
const tick = () => new Promise((r) => setTimeout(r, 0));
(async () => {
  await tick();
  const out = [];
  for (const typed of ["hello", "bad", "sneaky"]) {
    el("note").value = typed;
    el("note-form").listeners.submit({preventDefault() {}});
    await tick();
    out.push({saved: el("saved-note").textContent, failed: "data-error" in el("status").attrs});
  }
  process.stdout.write(JSON.stringify(out));
})();`
	cmd := exec.CommandContext(t.Context(), node)
	cmd.Stdin = strings.NewReader(harness)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
	var got []struct {
		Saved  any  `json:"saved"`
		Failed bool `json:"failed"`
	}
	if err := json.Unmarshal(out, &got); err != nil || len(got) != 3 {
		t.Fatalf("answers %q: %v", out, err)
	}
	if got[0].Saved != "hello" || got[0].Failed {
		t.Errorf("valid note: got %+v, want saved hello and no error", got[0])
	}
	for i, name := range []string{"non-string note", "isError result"} {
		if r := got[i+1]; r.Saved != "hello" || !r.Failed {
			t.Errorf("%s: got %+v, want last note kept and an error shown", name, r)
		}
	}
}
