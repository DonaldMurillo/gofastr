//go:build chromium

package mcp_test

import (
	"context"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/mcp/openai"
	"github.com/DonaldMurillo/gofastr/internal/browserpath"
	"github.com/chromedp/chromedp"
)

func TestOpenAIFileBridgeGuards(t *testing.T) {
	path, ok := browserpath.Find()
	if !ok {
		t.Skip("OpenAI file bridge test requires Chromium")
	}
	alloc, cancelAlloc := chromedp.NewExecAllocator(context.Background(),
		append(chromedp.DefaultExecAllocatorOptions[:], chromedp.ExecPath(path), chromedp.NoSandbox, chromedp.WSURLReadTimeout(90*time.Second))...)
	defer cancelAlloc()
	tab, cancelTab := chromedp.NewContext(alloc, chromedp.WithBrowserOption(chromedp.WithDialTimeout(90*time.Second)))
	defer cancelTab()
	ctx, cancel := context.WithTimeout(tab, 60*time.Second)
	defer cancel()
	var outcome string
	if err := chromedp.Run(ctx, chromedp.Navigate("about:blank"),
		chromedp.Evaluate(openai.BridgeJS()+"\n"+openai.FileBridgeJS(), nil),
		chromedp.Evaluate(fileBridgeAssertions, nil),
		chromedp.Poll("window.__fileOutcome || false", &outcome)); err != nil {
		t.Fatal(err)
	}
	if outcome != "ok" {
		t.Fatal(outcome)
	}
}

const fileBridgeAssertions = `
void (async function () {
  function check(ok, message) { if (!ok) throw new Error(message); }
  async function rejects(fn) {
    let refused = false;
    try { await fn(); } catch (_) { refused = true; }
    check(refused, "expected refusal");
  }
  const uri = "host-resource://opaque%2Ftoken";
  const input = {file:{name:"notes.txt",resourceUri:uri}};
  const calls = [];
  let writable = false, version = "v1", outcome = "saved", actualURI = uri;
  const listeners = {};
  const app = {
    readResource: async p => {
      calls.push(p);
      return {contents:[{uri:actualURI,text:"original",_meta:{"openai/resource":{writable,etag:version}}}]};
    },
    request: async (method,p) => { calls.push({method,p}); return {outcome,etag:"v2"}; },
    on: (method,fn) => { listeners[method] = fn; },
    callTool: async p => { calls.push(p); return {content:[]}; }
  };
  const host = {hostCapabilities:{experimental:{"openai/resource":{}}}};
  await rejects(() => window.__gofastrOpenAIFile(app, {}, input));
  await rejects(() => window.__gofastrOpenAIFile(app, host, {file:{name:"../notes",resourceUri:uri}}));
  const file = window.__gofastrOpenAIFile(app, host, input);
  await rejects(() => file.save({text:"x"}, true));
  check(calls.length === 0, "write before read");
  await file.read("text");
  await rejects(() => file.save({text:"x"}, true));
  writable = true;
  await file.read("text");
  await rejects(() => file.save({text:"x"}, false));
  await rejects(() => file.save({text:"x",uri:"other"}, true));
  await file.save({text:"x"}, true);
  const write = calls[calls.length-1];
  check(write.method === "openai/resources/write" && write.p.uri === uri && write.p.ifMatch === "v1", "write contract");
  outcome = "conflict";
  await file.save({text:"x"}, true);
  await rejects(() => file.save({text:"x"}, true));
  actualURI = "other";
  await rejects(() => file.read("text"));
  await rejects(() => file.save({text:"x"}, true));
  actualURI = uri;
  await file.read("text");
  let updated = 0;
  file.onUpdated(() => updated++);
  listeners["notifications/resources/updated"]({uri:"other"});
  check(updated === 0, "wrong URI notification");
  listeners["notifications/resources/updated"]({uri});
  check(updated === 1, "missing notification");
  await rejects(() => file.save({text:"x"}, true));
  let registered, signal;
  Object.defineProperty(document,"modelContext",{configurable:true,value:{
    registerTool: async (tool,options) => { registered = tool; signal = options.signal; }
  }});
  await rejects(() => window.__gofastrOpenAIWebMCP(app,[{name:"write",description:"write",inputSchema:{},readOnly:false}]));
  const dispose = await window.__gofastrOpenAIWebMCP(app,[{name:"lookup",description:"lookup",inputSchema:{type:"object"},readOnly:true}]);
  await registered.execute({id:1});
  check(calls[calls.length-1].name === "lookup", "WebMCP bypassed MCP");
  dispose();
  check(signal.aborted, "WebMCP not disposed");
  await rejects(() => registered.execute({id:1}));
  window.__fileOutcome = "ok";
})().catch(error => { window.__fileOutcome = String(error); });
`
