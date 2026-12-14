//go:build chromium

//gofastr:test-reads /core/mcp/openai/testdata/

package mcp_test

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/mcp/openai"
	"github.com/DonaldMurillo/gofastr/internal/browserpath"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// fileInputCase is one row of core/mcp/openai/testdata/file_inputs.json,
// which openai.TestFileInputOpaque also runs through ParseFileInput.
type fileInputCase struct {
	Label string `json:"label"`
	OK    bool   `json:"ok"`
	Args  any    `json:"args"`
}

func TestOpenAIFileBridgeGuards(t *testing.T) {
	path, ok := browserpath.Find()
	if !ok {
		t.Skip("OpenAI file bridge test requires Chromium")
	}
	raw, err := os.ReadFile("openai/testdata/file_inputs.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []fileInputCase
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	alloc, cancelAlloc := chromedp.NewExecAllocator(context.Background(),
		append(chromedp.DefaultExecAllocatorOptions[:], chromedp.ExecPath(path), chromedp.NoSandbox, chromedp.WSURLReadTimeout(90*time.Second), chromedp.StartTimeout(90*time.Second))...)
	defer cancelAlloc()
	tab, cancelTab := chromedp.NewContext(alloc)
	defer cancelTab()
	ctx, cancel := context.WithTimeout(tab, 60*time.Second)
	defer cancel()
	var outcome string
	var verdicts []bool
	if err := chromedp.Do(ctx, chromedp.Navigate("about:blank"),
		chromedp.Evaluate[chromedp.Void](openai.BridgeJS()+"\n"+openai.FileBridgeJS()),
		chromedp.Evaluate[chromedp.Void]("window.__fileCases = "+string(raw)),
		chromedp.Evaluate[chromedp.Void](fileBridgeAssertions),
		chromedptest.PollInto("window.__fileOutcome || false", &outcome),
		chromedptest.EvalInto("window.__fileVerdicts", &verdicts)); err != nil {
		t.Fatal(err)
	}
	if outcome != "ok" {
		t.Fatal(outcome)
	}
	if len(verdicts) != len(cases) {
		t.Fatalf("got %d verdicts for %d cases", len(verdicts), len(cases))
	}
	for i, c := range cases {
		args, _ := c.Args.(map[string]any)
		_, err := openai.ParseFileInput(args)
		if verdicts[i] != c.OK || (err == nil) != c.OK {
			t.Fatalf("%s: filebridge.js ok = %v, ParseFileInput ok = %v, want %v", c.Label, verdicts[i], err == nil, c.OK)
		}
	}
}

const fileBridgeAssertions = `
void (async function () {
  function check(ok, message) { if (!ok) throw new Error(message); }
  async function rejects(fn, label) {
    let refused = false;
    try { await fn(); } catch (_) { refused = true; }
    check(refused, "expected refusal: " + label);
  }
  const uri = "host-resource://opaque%2Ftoken";
  const input = {file:{name:"notes.txt",resourceUri:uri}};
  const calls = [];
  let writable = false, version = "v1", outcome = "saved", savedEtag = "v2", actualURI = uri;
  let duringRead = null, duringWrite = null, gate = null;
  const listeners = {};
  const updated = u => listeners["notifications/resources/updated"]({uri:u});
  const app = {
    readResource: async p => {
      calls.push(p);
      if (gate) await gate;
      if (duringRead) duringRead();
      return {contents:[{uri:actualURI,text:"original",_meta:{"openai/resource":{writable,etag:version}}}]};
    },
    request: async (method,p) => {
      calls.push({method,p});
      if (duringWrite) duringWrite();
      return {outcome,etag:savedEtag};
    },
    on: (method,fn) => { listeners[method] = fn; },
    callTool: async p => { calls.push(p); return {content:[]}; }
  };
  const host = {hostCapabilities:{experimental:{"openai/resource":{}}}};
  const accepts = args => { try { window.__gofastrOpenAIFile(app, host, args); return true; } catch (_) { return false; } };
  window.__fileVerdicts = window.__fileCases.map(c => accepts(c.args));

  const named = name => ({file:{name,resourceUri:uri}});
  const at = u => ({file:{name:"notes.md",resourceUri:u}});
  check(accepts(named("a".repeat(1024))) && !accepts(named("a".repeat(1025))), "name byte cap");
  check(!accepts(named("é".repeat(513))), "name cap counts UTF-8 bytes");
  check(accepts(at("xy:" + "a".repeat(8189))) && !accepts(at("xy:" + "a".repeat(8190))), "URI byte cap");
  check(!accepts(at("xy:" + "é".repeat(4095))), "URI cap counts UTF-8 bytes");
  check(accepts(named("😀.md")), "surrogate pair refused");
  check(!accepts(named("\ud800.md")) && !accepts(named("a\udc00.md")), "lone surrogate name");
  check(!accepts(at("host-resource://\ud800")), "lone surrogate URI");
  check(!accepts({file:Object.assign([], {name:"notes.md",resourceUri:uri})}), "array-shaped file");

  await rejects(() => window.__gofastrOpenAIFile(app, {}, input), "missing openai/resource");
  const file = window.__gofastrOpenAIFile(app, host, input);
  await rejects(() => file.save({text:"x"}, true), "write before read");
  check(calls.length === 0, "write before read reached host");
  await file.read("text");
  await rejects(() => file.save({text:"x"}, true), "read-only version");
  writable = true;
  await file.read("text");
  await rejects(() => file.save({text:"x"}, false), "unconfirmed save");
  await rejects(() => file.save({text:"x",uri:"other"}, true), "extra replacement key");
  await file.save({text:"x"}, true);
  const write = calls[calls.length-1];
  check(write.method === "openai/resources/write" && write.p.uri === uri && write.p.ifMatch === "v1", "write contract");
  outcome = "conflict";
  await file.save({text:"x"}, true);
  await rejects(() => file.save({text:"x"}, true), "save after conflict");
  actualURI = "other";
  await rejects(() => file.read("text"), "read of another URI");
  await rejects(() => file.save({text:"x"}, true), "save after foreign read");
  actualURI = uri;
  await file.read("text");
  let updates = 0;
  file.onUpdated(() => updates++);
  updated("other");
  check(updates === 0, "wrong URI notification");
  updated(uri);
  check(updates === 1, "missing notification");
  await rejects(() => file.save({text:"x"}, true), "save after update");

  outcome = "saved";
  duringRead = () => updated(uri);
  await rejects(() => file.read("text"), "read raced an update");
  duringRead = null;
  await rejects(() => file.save({text:"x"}, true), "save after raced read");
  await file.read("text");
  duringWrite = () => updated(uri);
  check((await file.save({text:"x"}, true)).outcome === "saved", "raced save outcome");
  duringWrite = null;
  await rejects(() => file.save({text:"y"}, true), "save after raced save");
  for (const [o, e] of [["weird", "v2"], ["saved", ""], [undefined, "v2"]]) {
    outcome = o; savedEtag = e;
    await file.read("text");
    await rejects(() => file.save({text:"x"}, true), "unknown outcome " + o + "/" + e);
  }
  outcome = "saved"; savedEtag = "v2";

  let release;
  gate = new Promise(r => { release = r; });
  const before = calls.length;
  const first = file.read("text");
  const second = file.read("text").then(() => "ok", () => "refused");
  release(); gate = null;
  await first;
  check(await second === "refused" && calls.length === before + 1, "busy single-flight");
  await file.read("text");

  const lookup = {name:"lookup",description:"lookup",inputSchema:{type:"object"},readOnly:true};
  delete document.modelContext;
  check(await window.__gofastrOpenAIWebMCP(app, [lookup]) === null, "absent modelContext");
  const registrations = [];
  Object.defineProperty(document,"modelContext",{configurable:true,value:{
    registerTool: async (tool,options) => { registrations.push({tool, signal: options.signal}); }
  }});
  for (const bad of [{...lookup, readOnly:false}, {...lookup, name:" lookup"}, {...lookup, description:""},
      {...lookup, inputSchema:[]}, null]) {
    await rejects(() => window.__gofastrOpenAIWebMCP(app, [bad]), "WebMCP tool " + JSON.stringify(bad));
  }
  await rejects(() => window.__gofastrOpenAIWebMCP(app, new Set([lookup])), "non-array allowlist");
  registrations.length = 0;
  await rejects(() => window.__gofastrOpenAIWebMCP(app, [lookup, lookup]), "duplicate WebMCP name");
  check(registrations.length === 1 && registrations[0].signal.aborted, "partial registration not aborted");
  registrations.length = 0;
  const dispose = await window.__gofastrOpenAIWebMCP(app, [lookup]);
  const registered = registrations[0].tool;
  await registered.execute({id:1});
  check(calls[calls.length-1].name === "lookup", "WebMCP bypassed MCP");
  const tools = calls.length;
  await rejects(() => registered.execute([1]), "array WebMCP args");
  await rejects(() => registered.execute(null), "null WebMCP args");
  check(calls.length === tools, "invalid WebMCP args reached MCP");
  dispose();
  check(registrations[0].signal.aborted, "WebMCP not disposed");
  await rejects(() => registered.execute({id:1}), "execute after dispose");
  window.__fileOutcome = "ok";
})().catch(error => { window.__fileOutcome = String(error); });
`
