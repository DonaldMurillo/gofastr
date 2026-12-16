//go:build chromium

package mcp_test

import (
	"context"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/mcp/openai"
	"github.com/DonaldMurillo/gofastr/internal/browserpath"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

func TestOpenAIBridgeHostGuards(t *testing.T) {
	path, ok := browserpath.Find()
	if !ok {
		t.Skip("OpenAI bridge browser test requires Chromium")
	}
	alloc, cancelAlloc := chromedp.NewExecAllocator(context.Background(),
		append(chromedp.DefaultExecAllocatorOptions[:], chromedp.ExecPath(path), chromedp.NoSandbox, chromedp.WSURLReadTimeout(90*time.Second), chromedp.StartTimeout(90*time.Second))...)
	defer cancelAlloc()
	tab, cancelTab := chromedp.NewContext(alloc)
	defer cancelTab()
	ctx, cancel := context.WithTimeout(tab, 60*time.Second)
	defer cancel()
	var outcome string
	if err := chromedp.Do(ctx, chromedp.Navigate("about:blank"),
		chromedp.Evaluate[chromedp.Void](openai.BridgeJS()),
		chromedp.Evaluate[chromedp.Void](bridgeAssertions),
		chromedptest.PollInto("window.__bridgeOutcome || false", &outcome)); err != nil {
		t.Fatal(err)
	}
	if outcome != "ok" {
		t.Fatal(outcome)
	}
}

const bridgeAssertions = `
void (async function () {
  const calls = [];
  let link = {};
  const app = {
    message: async p => { calls.push(p); },
    updateModelContext: async p => { calls.push(p); },
    hostContext: () => ({"openai/deepLink": link})
  };
  function check(ok, message) { if (!ok) throw new Error(message); }
  async function rejects(call) {
    const before = calls.length;
    let refused = false;
    try { await call(); } catch (_) { refused = true; }
    check(refused && before === calls.length, "unsupported action reached host");
  }
  const make = caps => window.__gofastrOpenAI(app, {hostCapabilities: caps});
  await rejects(() => make({message:{text:{}}}).draft("hello", "new"));
  await rejects(() => make({experimental:{"openai/message":{}}}).draft("hello", "new"));
  const bridge = make({extensions:{"openai/message":{}, "openai/modelContext":{}},
    message:{text:{}}, updateModelContext:{text:{}}});
  await bridge.draft("hello", "new");
  await bridge.draft("hello", "active");
  for (let i=0;i<2;i++) {
    const options = calls[i]._meta["openai/message"];
    check(options.send === false && options.target === ["new","active"][i], "draft contract");
  }
  await rejects(() => bridge.draft("hello", "invalid"));
  await rejects(() => make({updateModelContext:{text:{}}}).context("hello"));
  await rejects(() => make({experimental:{"openai/modelContext":{}}}).context("hello"));
  await bridge.context("hello", "label");
  check(calls[2].content[0]._meta["openai/title"] === "label", "context title");
  await bridge.context("");
  check(calls[3].content.length === 0, "context clear");
  await bridge.context("hello", "  ");
  check(!calls[4].content[0]._meta, "blank context title sent");
  await rejects(() => bridge.context(42));
  await rejects(() => bridge.draft(42, "new"));
  await rejects(() => bridge.draft("  ", "new"));
  await rejects(() => make({extensions:{"openai/message":[]}, message:{text:{}}}).draft("hello", "new"));
  for (const url of ["//host", "/\\x", "javascript:alert(1)", "https://x", "/a#b", "/a\nb", "/a\u0000"]) {
    link = {url};
    check(bridge.deepLink() === null, "accepted unsafe deep link " + url);
  }
  link = {url:"/ok?q=1"};
  check(bridge.deepLink() === "/ok?q=1", "lost valid deep link");
  window.__bridgeOutcome = "ok";
})().catch(error => { window.__bridgeOutcome = String(error); });
`
