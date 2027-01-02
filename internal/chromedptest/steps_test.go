package chromedptest

import (
	"errors"
	"fmt"
	goruntime "runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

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

// TestMustDoStopsOnTheFirstError: MustDo and MustDof run their actions
// and, when one fails, stop the test with its error, MustDof with what it
// was doing in front.
func TestMustDoStopsOnTheFirstError(t *testing.T) {
	ctx := Context(t)
	var ran bool
	MustDo(t, ctx, EvalInto(`true`, &ran))
	if !ran {
		t.Fatal("MustDo did not run its action")
	}
	fail := EvalInto(`(() => { throw new Error("boom") })()`, nil)
	for name, run := range map[string]func(testing.TB){
		"MustDo":  func(tb testing.TB) { MustDo(tb, ctx, fail) },
		"MustDof": func(tb testing.TB) { MustDof(tb, ctx, "clicking save", fail) },
	} {
		rec := &fatalRecorder{TB: t}
		done := make(chan struct{})
		go func() { defer close(done); run(rec) }()
		<-done
		wantPrefix := map[string]string{"MustDo": "", "MustDof": "clicking save: "}[name]
		if !rec.failed || !strings.Contains(rec.msg, "boom") || !strings.HasPrefix(rec.msg, wantPrefix) {
			t.Errorf("%s on a failing action: failed=%v msg=%q", name, rec.failed, rec.msg)
		}
	}
}

// fatalRecorder records Fatal and Fatalf and ends its goroutine, as
// testing.T does, without failing the real test.
type fatalRecorder struct {
	testing.TB
	failed bool
	msg    string
}

func (r *fatalRecorder) Helper() {}

func (r *fatalRecorder) Fatal(args ...any) {
	r.failed, r.msg = true, fmt.Sprint(args...)
	goruntime.Goexit()
}

func (r *fatalRecorder) Fatalf(format string, args ...any) {
	r.failed, r.msg = true, fmt.Sprintf(format, args...)
	goruntime.Goexit()
}

// TestPressEnterObeysACancelledKeydown presses Enter in a form's input, first
// left alone and then with its keydown cancelled.
func TestPressEnterObeysACancelledKeydown(t *testing.T) {
	ctx := Context(t)
	var left, cancelled int
	MustDo(t, ctx,
		EvalInto(`document.body.innerHTML = '<form><input></form>'; window.sent = 0; document.forms[0].onsubmit = () => (window.sent++, false); document.querySelector('input').focus()`, nil),
		PressEnter(),
		EvalInto(`window.sent`, &left),
		EvalInto(`document.querySelector('input').onkeydown = () => false; 0`, nil),
		PressEnter(),
		EvalInto(`window.sent`, &cancelled),
	)
	if left != 1 || cancelled != 1 {
		t.Errorf("the form was sent %d times, and %d after the cancelled one, want 1 and 1", left, cancelled)
	}
}

func TestWorkerWindowAndPool(t *testing.T) {
	base := Context(t)
	bcID, dispose, err := NewBrowserContext(base, 10*time.Second, 5*time.Second)
	if err != nil {
		t.Fatalf("NewBrowserContext: %v", err)
	}
	defer dispose()
	tab, closeWin, err := OpenWorkerWindow(base, bcID, 800, 600, 10*time.Second, 5*time.Second, "window.__preloaded = 42;")
	if err != nil {
		t.Fatalf("OpenWorkerWindow: %v", err)
	}
	defer closeWin()
	var got int
	MustDo(t, tab, chromedp.Navigate("about:blank"), EvalInto(`window.__preloaded || 0`, &got))
	if got != 42 {
		t.Errorf("preloaded value = %d, want 42", got)
	}
	var sum atomic.Int64
	RunPool(0, 2, func(jobs <-chan int) { sum.Add(100) })
	RunPool(4, 2, func(jobs <-chan int) {
		for i := range jobs {
			sum.Add(int64(i + 1))
		}
	})
	if sum.Load() != 10 {
		t.Errorf("RunPool sum = %d, want 10", sum.Load())
	}
}
