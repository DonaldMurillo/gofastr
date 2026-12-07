package chromedptest

import (
	"errors"
	"testing"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
)

// TestEvalIntoKeepsNullSemantics: EvalInto decodes like chromedp.Evaluate,
// except that a JavaScript null into a destination that cannot hold nil
// leaves it unchanged instead of failing, and undefined still fails.
func TestEvalIntoKeepsNullSemantics(t *testing.T) {
	ctx := Context(t)
	n, s, ok := 7, "kept", true
	var m map[string]int
	var raw []byte
	var obj *runtime.RemoteObject
	if err := chromedp.Do(ctx,
		EvalInto(`null`, &n),
		EvalInto(`null`, &s),
		EvalInto(`({"a": 1})`, &m),
		EvalInto(`[1, 2]`, &raw),
		EvalInto(`document`, &obj),
		EvalInto(`false`, &ok),
		EvalInto(`window.__set = 1`, nil),
	); err != nil {
		t.Fatal(err)
	}
	if n != 7 || s != "kept" {
		t.Errorf("null changed the destination: n=%d s=%q", n, s)
	}
	if m["a"] != 1 || string(raw) != "[1,2]" || ok {
		t.Errorf("values not decoded: m=%v raw=%s ok=%v", m, raw, ok)
	}
	if obj == nil || obj.Type != runtime.RemoteObjectTypeObject {
		t.Errorf("a *runtime.RemoteObject destination did not get the object: %+v", obj)
	}
	m = map[string]int{"x": 1}
	if err := chromedp.Do(ctx, EvalInto(`null`, &m)); err != nil || m != nil {
		t.Errorf("null into a map gave m=%v err=%v, want nil, nil", m, err)
	}
	if err := chromedp.Do(ctx, EvalInto(`undefined`, &n)); !errors.Is(err, chromedp.ErrJSUndefined) {
		t.Errorf("undefined into an int gave %v, want ErrJSUndefined", err)
	}
}

// TestStepHelpersStoreValues: Into, PollInto and AttrInto store the value
// of their action, AttrInto only when the attribute exists, and Send runs
// the command.
func TestStepHelpersStoreValues(t *testing.T) {
	ctx := Context(t)
	var text, attr, missing, polled, agent string
	missing = "kept"
	if err := chromedp.Do(ctx,
		chromedp.Navigate(`data:text/html,<p id="p" data-x="y">hello</p>`),
		Into(&text, chromedp.Text(chromedp.ID(`p`))),
		AttrInto(&attr, chromedp.AttributeValue(chromedp.ID(`p`), "data-x")),
		AttrInto(&missing, chromedp.AttributeValue(chromedp.ID(`p`), "data-none")),
		PollInto(`document.getElementById("p").dataset.x`, &polled),
		Send(emulation.SetUserAgentOverride, emulation.SetUserAgentOverrideParams{UserAgent: "steps-test"}),
		EvalInto(`navigator.userAgent`, &agent),
	); err != nil {
		t.Fatal(err)
	}
	if text != "hello" || attr != "y" || polled != "y" {
		t.Errorf("text=%q attr=%q polled=%q, want hello, y, y", text, attr, polled)
	}
	if agent != "steps-test" {
		t.Errorf("Send did not run the command: user agent %q", agent)
	}
	if missing != "kept" {
		t.Errorf("a missing attribute changed the destination to %q", missing)
	}
}
