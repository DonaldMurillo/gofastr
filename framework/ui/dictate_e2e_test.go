package ui_test

import (
	"encoding/json"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"

	"github.com/chromedp/chromedp"

	coreapp "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/compute"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	gofastrruntime "github.com/DonaldMurillo/gofastr/core-ui/runtime"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/ui/icons"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

const stubDictateWorkerJS = `
self.onmessage = async (event) => {
  const { id, fn, payload } = event.data;
  if (fn !== 'transcribe') {
    self.postMessage({ id, ok: false, error: 'unexpected fn' });
    return;
  }
  if (payload.model === 'broken-model') {
    self.postMessage({ id, progress: { status: 'download', file: 'config.json', progress: 10 } });
    await new Promise((r) => setTimeout(r, 25));
    self.postMessage({ id, ok: false, error: 'model failed to load: 404' });
    return;
  }
  self.postMessage({ id, progress: { status: 'download', file: 'model.onnx', progress: 50 } });
  await new Promise((r) => setTimeout(r, 30));
  self.postMessage({ id, progress: { status: 'transcribing' } });
  await new Promise((r) => setTimeout(r, 30));
  const samples = payload.audio instanceof ArrayBuffer ? new Float32Array(payload.audio) : null;
  if (!samples || samples.length === 0) {
    self.postMessage({ id, ok: false, error: 'empty audio buffer' });
    return;
  }
  let suffix = '';
  if (payload.config && payload.config.modelsBase) {
    const res = await fetch(payload.config.modelsBase + payload.model + '/config.json');
    if (!res.ok) {
      self.postMessage({ id, ok: false, error: 'model config missing: ' + res.status });
      return;
    }
    const cfg = await res.json();
    suffix = cfg.tag ? ' ' + cfg.tag : '';
  }
  self.postMessage({ id, ok: true, result: { text: 'spoken words' + suffix } });
};`

var (
	dictateTestDataBlock atomic.Pointer[[]byte]
	dictateStubModelsFS  = fstest.MapFS{
		"demo-model/config.json": {Data: []byte(`{"tag":"ok"}`)},
	}
)

func init() {
	registry.RegisterDataBlock("gofastr-dictate", func() []byte {
		p := dictateTestDataBlock.Load()
		if p == nil {
			return nil
		}
		return *p
	})
}

type dictateScreen struct {
	body func() render.HTML
}

func (s dictateScreen) Render() render.HTML {
	return html.Main(html.MainConfig{}, s.body())
}

var _ component.Component = dictateScreen{}

// useFakeMicrophone makes the page ask for one of Chrome's fake microphones
// by its id. Chrome reads {audio: true} as the system's default microphone
// and opens the real one for its format, fake device or not, so on a Mac the
// call hangs until someone answers the microphone prompt.
func useFakeMicrophone() chromedp.Action[chromedp.Void] {
	return chromedp.Evaluate[chromedp.Void](`(async () => {
  const media = navigator.mediaDevices;
  const open = media.getUserMedia.bind(media);
  const mic = (await media.enumerateDevices()).find((d) => d.kind === 'audioinput' && d.label === 'Fake Audio Input 1');
  if (!mic) throw new Error('Chrome has no fake microphone');
  media.getUserMedia = (want) => open({ ...want, audio: want.audio === true ? { deviceId: { exact: mic.deviceId } } : want.audio });
})()`, chromedp.EvalAwaitPromise)
}

func TestDictatePreloadsComputeAndDictate(t *testing.T) {
	got := gofastrruntime.NeededModules(`<textarea data-cui-dictate></textarea>`)
	if want := []string{"compute", "dictate", "dictate-audio", "dictate-ui"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("NeededModules=%v want %v", got, want)
	}
}

func TestDictateBehaviorAndPluginSeamE2E(t *testing.T) {
	compute.RegisterWorkerWithOptions("dictate-stub", []byte(stubDictateWorkerJS), compute.WorkerOptions{
		Module:  true,
		Timeout: compute.NoTimeout,
	})
	compute.RegisterFS("dictate-stub-models", dictateStubModelsFS)

	block := []byte(`{"worker":"dictate-stub","model":"demo-model","config":{"modelsBase":"/__gofastr/compute/dictate-stub-models/"}}`)
	dictateTestDataBlock.Store(&block)
	t.Cleanup(func() { dictateTestDataBlock.Store(nil) })

	coreApp := coreapp.NewApp("DictateTest")
	coreApp.RegisterScreen(coreapp.NewScreen("/", dictateScreen{body: func() render.HTML {
		return render.Join(
			html.Div(html.DivConfig{},
				html.TextArea(html.TextAreaConfig{
					ID:         "note",
					Name:       "note",
					Content:    "Hello world",
					ExtraAttrs: html.Attrs{"data-cui-dictate": ""},
				}),
			),
			html.Div(html.DivConfig{},
				ui.TextField(ui.TextFieldConfig{
					ID:      "explicit-input",
					Name:    "explicit",
					Label:   "Explicit field",
					Dictate: true,
				}),
				ui.Button(ui.ButtonConfig{
					ID:       "explicit-btn",
					Label:    "Dictate explicit",
					Icon:     icons.Mic,
					IconOnly: true,
					Variant:  ui.ButtonGhost,
					ExtraAttrs: html.Attrs{
						"data-cui-dictate-trigger": "explicit-input",
					},
				}),
			),
			html.Div(html.DivConfig{},
				html.Input(html.InputConfig{
					ID:   "broken",
					Name: "broken",
					Type: "text",
					ExtraAttrs: html.Attrs{
						"data-cui-dictate":        "broken-model",
						"data-cui-dictate-worker": "dictate-stub",
					},
				}),
			),
		)
	}}).WithTitle("Dictate"), nil)

	host := uihost.New(coreApp)
	r := router.New()
	host.Mount(r)
	handler := middleware.SecurityHeaders(middleware.SecurityHeadersConfig{
		PermissionsPolicy: "geolocation=(), microphone=(self), camera=()",
	})(r)
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.AllocatorOptions(
		chromedp.Flag("use-fake-ui-for-media-stream", true),
		chromedp.Flag("use-fake-device-for-media-stream", true),
		chromedp.Flag("autoplay-policy", "no-user-gesture-required"),
	))

	var raw string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.Poll[chromedp.Void](`window.__gofastr && window.__gofastr.loadedModules && window.__gofastr.loadedModules.dictate`),
		useFakeMicrophone(),
		chromedp.Evaluate[chromedp.Void](`window.__dictateResult = 'pending'; (async () => {
  const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
  const waitFor = async (pred, tries = 120, ms = 50) => {
    for (let i = 0; i < tries; i++) {
      if (pred()) return;
      await sleep(ms);
    }
    if (!pred()) throw new Error('waitFor timed out');
  };
  const liveText = () => (document.getElementById('cui-dictate-status') || {}).textContent || '';
  const field = document.getElementById('note');
  const btn = document.querySelector('[data-cui-dictate-trigger="note"]');
  const explicitCount = document.querySelectorAll('[data-cui-dictate-trigger="explicit-input"]').length;
  const tplButtonComp = btn ? btn.getAttribute('data-cui-comp') : '';

  let inputFired = 0;
  field.addEventListener('input', () => { inputFired++; });
  field.focus();
  field.setSelectionRange(5, 5);

  const states = [];
  const busies = [];
  const obs = new MutationObserver(() => {
    states.push(field.getAttribute('data-state'));
    busies.push(field.getAttribute('aria-busy'));
  });
  obs.observe(field, { attributes: true, attributeFilter: ['data-state', 'aria-busy'] });

  const initialState = field.getAttribute('data-state');
  btn.click();
  await waitFor(() => field.getAttribute('data-state') === 'recording');
  const recState = field.getAttribute('data-state');
  const recPressed = btn.getAttribute('aria-pressed');
  await sleep(200);
  btn.click();
  await waitFor(() => field.getAttribute('data-state') === 'idle' || field.getAttribute('data-state') === 'error');
  await waitFor(() => liveText().includes('spoken words'));
  const okValue = field.value;
  const okLive = liveText();
  const liveRole = (document.getElementById('cui-dictate-status') || {}).getAttribute('role') || '';
  const livePolite = (document.getElementById('cui-dictate-status') || {}).getAttribute('aria-live') || '';
  obs.disconnect();

  const broken = document.getElementById('broken');
  const brokenBtn = document.querySelector('[data-cui-dictate-trigger="broken"]');
  brokenBtn.click();
  await waitFor(() => broken.getAttribute('data-state') === 'recording');
  await sleep(200);
  brokenBtn.click();
  await waitFor(() => broken.getAttribute('data-state') === 'error');
  await waitFor(() => liveText().includes('model failed to load'));
  const brokenState = broken.getAttribute('data-state');
  const brokenBusy = broken.getAttribute('aria-busy');
  const brokenLive = liveText();

  const origGUM = navigator.mediaDevices.getUserMedia.bind(navigator.mediaDevices);
  navigator.mediaDevices.getUserMedia = async () => {
    const e = new Error('Permission denied');
    e.name = 'NotAllowedError';
    throw e;
  };
  btn.click();
  await waitFor(() => field.getAttribute('data-state') === 'error');
  await waitFor(() => liveText().includes('permission denied'));
  const deniedState = field.getAttribute('data-state');
  const deniedLive = liveText();

  navigator.mediaDevices.getUserMedia = async () => {
    const e = new Error('Device not found');
    e.name = 'NotFoundError';
    throw e;
  };
  btn.click();
  await waitFor(() => liveText().includes('No microphone'));
  const noMicState = field.getAttribute('data-state');
  const noMicLive = liveText();
  navigator.mediaDevices.getUserMedia = origGUM;

  return JSON.stringify({
    explicitCount, tplButtonComp, initialState, recState, recPressed,
    states, busies, inputFired, okValue, okLive, liveRole, livePolite,
    brokenState, brokenBusy, brokenLive, deniedState, deniedLive, noMicState, noMicLive,
  });
})().then((r) => { window.__dictateResult = r; }, (e) => { window.__dictateResult = 'ERROR:' + e.message; });`),
		chromedp.Poll[chromedp.Void](`window.__dictateResult !== 'pending'`),
		chromedptest.EvalInto(`window.__dictateResult`, &raw),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}

	var got dictateE2EResult
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatalf("result JSON %q: %v", raw, err)
	}
	assertDictateE2EResult(t, got)
}

type dictateE2EResult struct {
	ExplicitCount int      `json:"explicitCount"`
	TplButtonComp string   `json:"tplButtonComp"`
	InitialState  string   `json:"initialState"`
	RecState      string   `json:"recState"`
	RecPressed    string   `json:"recPressed"`
	States        []string `json:"states"`
	Busies        []string `json:"busies"`
	InputFired    int      `json:"inputFired"`
	OkValue       string   `json:"okValue"`
	OkLive        string   `json:"okLive"`
	LiveRole      string   `json:"liveRole"`
	LivePolite    string   `json:"livePolite"`
	BrokenState   string   `json:"brokenState"`
	BrokenBusy    string   `json:"brokenBusy"`
	BrokenLive    string   `json:"brokenLive"`
	DeniedState   string   `json:"deniedState"`
	DeniedLive    string   `json:"deniedLive"`
	NoMicState    string   `json:"noMicState"`
	NoMicLive     string   `json:"noMicLive"`
}

func assertDictateE2EResult(t *testing.T, got dictateE2EResult) {
	t.Helper()
	if got.ExplicitCount != 1 {
		t.Fatalf("explicit button duplicated: count=%d want 1", got.ExplicitCount)
	}
	if got.TplButtonComp != "ui-button" {
		t.Fatalf("cloned mic button data-cui-comp=%q want ui-button", got.TplButtonComp)
	}
	if got.InitialState != "idle" || got.RecState != "recording" || got.RecPressed != "true" {
		t.Fatalf("states initial=%q rec=%q pressed=%q", got.InitialState, got.RecState, got.RecPressed)
	}
	if !strings.Contains(strings.Join(got.States, ","), "transcribing") || !strings.Contains(strings.Join(got.Busies, ","), "true") {
		t.Fatalf("missing transcribing/busy states: states=%v busies=%v", got.States, got.Busies)
	}
	if got.OkValue != "Hello spoken words ok world" || got.InputFired != 1 {
		t.Fatalf("value=%q inputFired=%d live=%q states=%v", got.OkValue, got.InputFired, got.OkLive, got.States)
	}
	if got.LiveRole != "status" || got.LivePolite != "polite" || !strings.Contains(got.OkLive, "spoken words ok") {
		t.Fatalf("live region role=%q polite=%q text=%q", got.LiveRole, got.LivePolite, got.OkLive)
	}
	assertDictateE2EErrors(t, got)
}

func assertDictateE2EErrors(t *testing.T, got dictateE2EResult) {
	t.Helper()
	if got.BrokenState != "error" || got.BrokenBusy != "false" || !strings.Contains(got.BrokenLive, "model failed to load") {
		t.Fatalf("broken state=%q busy=%q live=%q", got.BrokenState, got.BrokenBusy, got.BrokenLive)
	}
	if got.DeniedState != "error" || !strings.Contains(got.DeniedLive, "permission denied") {
		t.Fatalf("denied state=%q live=%q", got.DeniedState, got.DeniedLive)
	}
	if got.NoMicState != "error" || !strings.Contains(got.NoMicLive, "No microphone") {
		t.Fatalf("noMic state=%q live=%q", got.NoMicState, got.NoMicLive)
	}
}

func TestDictateConcurrencyNavigationAndTemplateE2E(t *testing.T) {
	compute.RegisterWorkerWithOptions("dictate-stub", []byte(stubDictateWorkerJS), compute.WorkerOptions{
		Module:  true,
		Timeout: compute.NoTimeout,
	})
	compute.RegisterFS("dictate-stub-models", dictateStubModelsFS)

	block := []byte(`{"worker":"dictate-stub","model":"demo-model","config":{"modelsBase":"/__gofastr/compute/dictate-stub-models/"}}`)
	dictateTestDataBlock.Store(&block)
	t.Cleanup(func() { dictateTestDataBlock.Store(nil) })

	coreApp := coreapp.NewApp("DictateNavTest")
	coreApp.RegisterScreen(coreapp.NewScreen("/", dictateScreen{body: func() render.HTML {
		return html.Link(html.LinkConfig{ID: "go-dictate", Href: "/write", Text: "Write"})
	}}).WithTitle("Home"), nil)
	coreApp.RegisterScreen(coreapp.NewScreen("/write", dictateScreen{body: func() render.HTML {
		return ui.TextArea(ui.TextAreaConfig{ID: "nav-note", Name: "note", Label: "Note", Dictate: true})
	}}).WithTitle("Write"), nil)

	host := uihost.New(coreApp)
	r := router.New()
	host.Mount(r)
	handler := middleware.SecurityHeaders(middleware.SecurityHeadersConfig{
		PermissionsPolicy: "geolocation=(), microphone=(self), camera=()",
	})(r)
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.AllocatorOptions(
		chromedp.Flag("use-fake-ui-for-media-stream", true),
		chromedp.Flag("use-fake-device-for-media-stream", true),
		chromedp.Flag("autoplay-policy", "no-user-gesture-required"),
	))

	var raw string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.Poll[chromedp.Void](`!!document.getElementById('go-dictate')`),
		chromedp.Evaluate[chromedp.Void](`window.__dictateHomeLoaded = !!(window.__gofastr && window.__gofastr.loadedModules && window.__gofastr.loadedModules.dictate); document.getElementById('go-dictate').click();`),
		chromedp.Poll[chromedp.Void](`window.__gofastr && window.__gofastr.loadedModules && window.__gofastr.loadedModules.dictate && !!document.querySelector('[data-cui-dictate-trigger="nav-note"]')`),
		useFakeMicrophone(),
		chromedp.Evaluate[chromedp.Void](`window.__dictateEdge = 'pending'; (async () => {
  const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
  const waitFor = async (pred, tries = 120, ms = 50) => {
    for (let i = 0; i < tries; i++) {
      if (pred()) return;
      await sleep(ms);
    }
    if (!pred()) throw new Error('waitFor timed out');
  };
  const field = document.getElementById('nav-note');
  const btn = document.querySelector('[data-cui-dictate-trigger="nav-note"]');
  const spaBtnComp = btn ? btn.getAttribute('data-cui-comp') : '';
  const origGUM = navigator.mediaDevices.getUserMedia.bind(navigator.mediaDevices);
  const OrigMR = window.MediaRecorder;

  // 1) Re-entrant click during pending getUserMedia only calls getUserMedia once.
  let gumCalls = 0;
  let resolveGUM;
  navigator.mediaDevices.getUserMedia = () => {
    gumCalls++;
    return new Promise((r) => { resolveGUM = r; });
  };
  btn.click();
  btn.click();
  await waitFor(() => gumCalls > 0);
  await sleep(30);
  const reentrantCalls = gumCalls;

  // 2) Navigate while getUserMedia is pending stops the later-resolved stream.
  let stoppedPending = 0;
  window.dispatchEvent(new CustomEvent('gofastr:navigate'));
  resolveGUM({ getTracks: () => [{ stop: () => { stoppedPending++; } }] });
  await waitFor(() => stoppedPending > 0);
  const afterPendingNavState = field.getAttribute('data-state');

  // 3) MediaRecorder construction failure stops stream tracks.
  let stoppedOnMRFail = 0;
  navigator.mediaDevices.getUserMedia = async () => ({ getTracks: () => [{ stop: () => { stoppedOnMRFail++; } }] });
  window.MediaRecorder = function() { throw new Error('recorder unsupported'); };
  btn.click();
  await waitFor(() => stoppedOnMRFail > 0 && field.getAttribute('data-state') === 'error');
  const mrFailState = field.getAttribute('data-state');
  window.MediaRecorder = OrigMR;
  navigator.mediaDevices.getUserMedia = origGUM;

  // 4) Navigate during active recording resets state to idle and allows a fresh capture.
  btn.click();
  await waitFor(() => field.getAttribute('data-state') === 'recording');
  const beforeNavState = field.getAttribute('data-state');
  window.dispatchEvent(new CustomEvent('gofastr:navigate'));
  await waitFor(() => field.getAttribute('data-state') === 'idle');
  const afterRecNavState = field.getAttribute('data-state');
  const afterRecNavPressed = btn.getAttribute('aria-pressed');
  btn.click();
  await waitFor(() => field.getAttribute('data-state') === 'recording');
  const freshRecState = field.getAttribute('data-state');
  await sleep(200);
  btn.click();
  await waitFor(() => field.getAttribute('data-state') === 'idle' || field.getAttribute('data-state') === 'error');
  const freshVal = field.value;

  // 5) Detaching a recording field from the DOM aborts its microphone stream.
  let stoppedOnDetach = 0;
  navigator.mediaDevices.getUserMedia = async () => {
    const s = await origGUM({ audio: true });
    for (const tr of s.getTracks()) {
      const origStop = tr.stop.bind(tr);
      tr.stop = () => { stoppedOnDetach++; origStop(); };
    }
    return s;
  };
  const detachWrap = document.createElement('div');
  const detachInput = document.createElement('input');
  detachInput.setAttribute('data-cui-dictate', '');
  detachWrap.append(detachInput);
  document.body.append(detachWrap);
  window.__gofastr._moduleScanners.dictate(detachWrap);
  // Re-scanning an ID-less field must not inject a second auto button.
  window.__gofastr._moduleScanners.dictate(detachWrap);
  const idlessAutoCount = detachWrap.querySelectorAll('[data-cui-dictate-auto]').length;
  detachWrap.querySelector('[data-cui-dictate-auto]').click();
  await waitFor(() => detachInput.getAttribute('data-state') === 'recording');
  if (stoppedOnDetach !== 0) stoppedOnDetach = -100;
  detachWrap.remove();
  await waitFor(() => stoppedOnDetach > 0);

  // 6) Replacing a field sharing an explicit trigger does not stack click listeners.
  let rebindCalls = 0;
  navigator.mediaDevices.getUserMedia = async () => {
    rebindCalls++;
    return { getTracks: () => [{ stop: () => {} }] };
  };
  const expWrap = document.createElement('div');
  const expBtn = document.createElement('button');
  expBtn.type = 'button';
  expBtn.setAttribute('data-cui-dictate-trigger', 'rebind-field');
  const expA = document.createElement('input');
  expA.id = 'rebind-field';
  expA.setAttribute('data-cui-dictate', '');
  expWrap.append(expA, expBtn);
  document.body.append(expWrap);
  window.__gofastr._moduleScanners.dictate(expWrap);
  expA.remove();
  const expB = document.createElement('input');
  expB.id = 'rebind-field';
  expB.setAttribute('data-cui-dictate', '');
  expWrap.prepend(expB);
  window.__gofastr._moduleScanners.dictate(expWrap);
  expBtn.click();
  await waitFor(() => rebindCalls > 0);
  await sleep(30);
  window.dispatchEvent(new CustomEvent('gofastr:navigate'));
  expWrap.remove();

  // 7) Locking a field (readOnly, disabled, fieldset disabled, or while getUserMedia is pending) aborts capture.
  const spyStream = async (counter) => {
    const s = await origGUM({ audio: true });
    for (const tr of s.getTracks()) {
      const origStop = tr.stop.bind(tr);
      tr.stop = () => { counter.n++; origStop(); };
    }
    return s;
  };
  const lockFS = document.createElement('fieldset');
  lockFS.disabled = true;
  const lockInput = document.createElement('input');
  lockInput.setAttribute('data-cui-dictate', '');
  lockFS.append(lockInput);
  document.body.append(lockFS);
  window.__gofastr._moduleScanners.dictate(lockFS);
  const lockBtn = lockFS.querySelector('[data-cui-dictate-auto]');
  lockFS.disabled = false;
  if (lockBtn.disabled) throw new Error('auto button retained inherited fieldset disabled');

  const roStop = { n: 0 };
  navigator.mediaDevices.getUserMedia = () => spyStream(roStop);
  lockBtn.click();
  await waitFor(() => lockInput.getAttribute('data-state') === 'recording');
  lockInput.readOnly = true;
  await waitFor(() => roStop.n > 0 && lockInput.getAttribute('data-state') === 'idle');
  await sleep(40);
  if (((document.getElementById('cui-dictate-status') || {}).textContent || '') !== '') {
    throw new Error('aborted recording still announced status');
  }
  const roLocked = roStop.n > 0 && lockBtn.disabled && lockInput.getAttribute('data-state') === 'idle';
  lockInput.readOnly = false;
  await waitFor(() => !lockBtn.disabled);

  // MaxLength enforcement when inserting transcription.
  const maxInput = document.createElement('input');
  maxInput.maxLength = 5;
  window.__gofastr._dictateUI.insertText(maxInput, 'spoken words');
  if (maxInput.value !== 'spoke') throw new Error('maxLength not enforced: ' + maxInput.value);

  const fsStop = { n: 0 };
  navigator.mediaDevices.getUserMedia = () => spyStream(fsStop);
  lockBtn.click();
  await waitFor(() => lockInput.getAttribute('data-state') === 'recording');
  lockFS.disabled = true;
  await waitFor(() => fsStop.n > 0 && lockInput.getAttribute('data-state') === 'idle');
  const fsLocked = fsStop.n > 0 && lockInput.getAttribute('data-state') === 'idle';
  lockFS.disabled = false;

  let pendLockStopped = 0;
  let resolvePendLock;
  navigator.mediaDevices.getUserMedia = () => new Promise((r) => { resolvePendLock = r; });
  lockBtn.click();
  await waitFor(() => !!resolvePendLock);
  lockInput.disabled = true;
  resolvePendLock({ getTracks: () => [{ stop: () => { pendLockStopped++; } }] });
  await waitFor(() => pendLockStopped > 0 && lockInput.getAttribute('data-state') === 'idle');
  const pendingLocked = pendLockStopped === 1 && lockInput.getAttribute('data-state') === 'idle';
  lockFS.remove();

  // 8) Replacing only the explicit trigger (while idle and while recording) stops active capture and rewires.
  const trigStop = { n: 0 };
  navigator.mediaDevices.getUserMedia = () => spyStream(trigStop);
  const trigWrap = document.createElement('div');
  const trigField = document.createElement('input');
  trigField.id = 'swap-trig-field';
  trigField.setAttribute('data-cui-dictate', '');
  const trigBtn1 = document.createElement('button');
  trigBtn1.type = 'button';
  trigBtn1.setAttribute('data-cui-dictate-trigger', 'swap-trig-field');
  trigWrap.append(trigField, trigBtn1);
  document.body.append(trigWrap);
  window.__gofastr._moduleScanners.dictate(trigWrap);
  // Idle swap: replace trigger 1 -> trigger 2 and scan only the inserted button (as boot.js does).
  trigBtn1.remove();
  const trigBtn2 = document.createElement('button');
  trigBtn2.type = 'button';
  trigBtn2.setAttribute('data-cui-dictate-trigger', 'swap-trig-field');
  trigWrap.append(trigBtn2);
  window.__gofastr._moduleScanners.dictate(trigBtn2);
  trigBtn2.click();
  await waitFor(() => trigField.getAttribute('data-state') === 'recording');
  const triggerSwapIdleWorked = trigField.getAttribute('data-state') === 'recording';
  // Active swap: replace trigger 2 -> trigger 3 while recording, scanning only the inserted button.
  trigBtn2.remove();
  await waitFor(() => trigStop.n > 0 && trigField.getAttribute('data-state') === 'idle');
  const trigBtn3 = document.createElement('button');
  trigBtn3.type = 'button';
  trigBtn3.setAttribute('data-cui-dictate-trigger', 'swap-trig-field');
  trigWrap.append(trigBtn3);
  window.__gofastr._moduleScanners.dictate(trigBtn3);
  trigBtn3.click();
  await waitFor(() => trigField.getAttribute('data-state') === 'recording');
  const triggerSwapActiveWorked = trigStop.n > 0 && trigField.getAttribute('data-state') === 'recording';
  window.dispatchEvent(new CustomEvent('gofastr:navigate'));
  trigWrap.remove();

  // 9) Inserting field B between wired field A and A's auto button does not steal A's button;
  // detaching and reinserting a field preserves its lock-mirror observer.
  const ownWrap = document.createElement('div');
  const fieldA = document.createElement('input');
  fieldA.id = 'own-a';
  fieldA.setAttribute('data-cui-dictate', '');
  ownWrap.append(fieldA);
  document.body.append(ownWrap);
  window.__gofastr._moduleScanners.dictate(ownWrap);
  const btnA = fieldA.nextElementSibling;
  const fieldB = document.createElement('input');
  fieldB.id = 'own-b';
  fieldB.setAttribute('data-cui-dictate', '');
  fieldA.insertAdjacentElement('afterend', fieldB);
  window.__gofastr._moduleScanners.dictate(ownWrap);
  const btnB = fieldB.nextElementSibling;
  if (!btnA || !btnB || btnA === btnB || btnA.getAttribute('data-cui-dictate-trigger') !== 'own-a' || btnB.getAttribute('data-cui-dictate-trigger') !== 'own-b') {
    throw new Error('auto button ownership violated');
  }
  fieldA.remove();
  fieldA.disabled = true;
  await sleep(20);
  ownWrap.prepend(fieldA);
  window.__gofastr._moduleScanners.dictate(ownWrap);
  fieldA.disabled = false;
  await waitFor(() => !btnA.disabled);
  fieldA.disabled = true;
  await waitFor(() => btnA.disabled);
  ownWrap.remove();

  // 10) Custom status opt-out ("none"), custom slot ID, gofastr:dictate events, and preventDefault interception.
  const custWrap = document.createElement('div');
  const custField = document.createElement('input');
  custField.id = 'cust-none';
  custField.setAttribute('data-cui-dictate', '');
  custField.setAttribute('data-cui-dictate-status', 'none');
  const custBtn = document.createElement('button');
  custBtn.type = 'button';
  custBtn.setAttribute('data-cui-dictate-trigger', 'cust-none');
  const slotHost = document.createElement('div');
  slotHost.id = 'cust-slot-host';
  const slotField = document.createElement('input');
  slotField.id = 'cust-slot';
  slotField.setAttribute('data-cui-dictate', '');
  slotField.setAttribute('data-cui-dictate-status', 'cust-slot-host');
  custWrap.append(custField, custBtn, slotHost, slotField);
  document.body.append(custWrap);
  window.__gofastr._moduleScanners.dictate(custWrap);
  const evStates = [];
  let sawTrigger = false;
  let sawProgressProp = '';
  let intercepted = '';
  custField.addEventListener('gofastr:dictate', (e) => {
    evStates.push(e.detail.state);
    if (e.detail.trigger === custBtn) sawTrigger = true;
    if (e.detail.state === 'loading') sawProgressProp = custField.style.getPropertyValue('--fui-dictate-progress');
    if (e.detail.text) {
      e.preventDefault();
      intercepted = '[custom] ' + e.detail.text;
    }
  });
  navigator.mediaDevices.getUserMedia = origGUM;
  custBtn.click();
  await waitFor(() => custField.getAttribute('data-state') === 'recording');
  if (custWrap.querySelector('.fui-dictate-status')) throw new Error('status pill created despite status=none');
  await sleep(200);
  custBtn.click();
  await waitFor(() => custField.getAttribute('data-state') === 'idle' && intercepted !== '');
  await sleep(40);
  const preventSkippedAnnounce = !((document.getElementById('cui-dictate-status') || {}).textContent || '').includes('Dictated:');
  const customOptOutWorked = !custWrap.querySelector('.fui-dictate-status') &&
    custField.value === '' &&
    intercepted === '[custom] spoken words ok' &&
    preventSkippedAnnounce &&
    sawTrigger &&
    sawProgressProp === '50%' &&
    evStates.includes('recording') &&
    evStates.includes('loading');

  // Shared slot shows at most one visible pill even when prior field ended in error; missing slot skips inline mounting.
  const slotBtn = slotField.nextElementSibling;
  const slotField2 = document.createElement('input');
  slotField2.id = 'cust-slot-2';
  slotField2.setAttribute('data-cui-dictate', '');
  slotField2.setAttribute('data-cui-dictate-status', 'cust-slot-host');
  const missingSlotField = document.createElement('input');
  missingSlotField.id = 'cust-slot-missing';
  missingSlotField.setAttribute('data-cui-dictate', '');
  missingSlotField.setAttribute('data-cui-dictate-status', 'does-not-exist');
  custWrap.append(slotField2, missingSlotField);
  window.__gofastr._moduleScanners.dictate(custWrap);
  const slotBtn2 = slotField2.nextElementSibling;
  const missingBtn = missingSlotField.nextElementSibling;
  navigator.mediaDevices.getUserMedia = () => Promise.reject(Object.assign(new Error('denied'), { name: 'NotAllowedError' }));
  slotBtn.click();
  await waitFor(() => slotField.getAttribute('data-state') === 'error');
  navigator.mediaDevices.getUserMedia = origGUM;
  slotBtn2.click();
  await waitFor(() => slotField2.getAttribute('data-state') === 'recording');
  const visibleInSlot = [...slotHost.querySelectorAll('.fui-dictate-status')].filter((n) => !n.hidden).length;
  // Detached failed field's error pill in persistent slot is pruned on navigation.
  navigator.mediaDevices.getUserMedia = () => Promise.reject(Object.assign(new Error('denied'), { name: 'NotAllowedError' }));
  slotBtn.click();
  await waitFor(() => slotField.getAttribute('data-state') === 'error');
  slotField.remove();
  slotBtn.remove();
  window.dispatchEvent(new CustomEvent('gofastr:navigate'));
  const detachedErrCleaned = !slotHost.querySelector('.fui-dictate-status[data-state="error"]');
  navigator.mediaDevices.getUserMedia = origGUM;
  missingBtn.click();
  await waitFor(() => missingSlotField.getAttribute('data-state') === 'recording');
  const missingSlotClean = !missingBtn.nextElementSibling || !missingBtn.nextElementSibling.classList.contains('fui-dictate-status');
  const customSlotWorked = visibleInSlot === 1 && detachedErrCleaned && missingSlotClean;

  // 11) SPA cached stale pill cleanup on wire, reentrant recording switch without pill resurrection,
  //     and synchronous stop inside level event stopping rAF cleanly.
  const spaWrap = document.createElement('div');
  const spaField = document.createElement('input');
  spaField.id = 'spa-cached-field';
  spaField.setAttribute('data-cui-dictate', '');
  const spaBtn = document.createElement('button');
  spaBtn.type = 'button';
  spaBtn.setAttribute('data-cui-dictate-trigger', 'spa-cached-field');
  const stalePill = document.createElement('span');
  stalePill.className = 'fui-dictate-status';
  stalePill.setAttribute('data-state', 'recording');
  spaWrap.append(spaField, spaBtn, stalePill);
  document.body.append(spaWrap);
  window.__gofastr._moduleScanners.dictate(spaWrap);
  const cachedPillCleaned = !stalePill.isConnected;

  // Reentrant switch from field A's recording event to field B must not leave A's pill visible.
  const reWrap = document.createElement('div');
  const reA = document.createElement('input');
  reA.id = 're-a';
  reA.setAttribute('data-cui-dictate', '');
  const reB = document.createElement('input');
  reB.id = 're-b';
  reB.setAttribute('data-cui-dictate', '');
  reWrap.append(reA, reB);
  document.body.append(reWrap);
  window.__gofastr._moduleScanners.dictate(reWrap);
  const reBtnA = reA.nextElementSibling;
  const reBtnB = reB.nextElementSibling;
  reA.addEventListener('gofastr:dictate', (e) => {
    if (e.detail.state === 'recording' && e.detail.level === 0) reBtnB.click();
  }, { once: true });
  reBtnA.click();
  await waitFor(() => reB.getAttribute('data-state') === 'recording');
  const reAPill = reBtnA.nextElementSibling;
  const reentrantClean = reA.getAttribute('data-state') === 'idle' && (!reAPill || !reAPill.classList.contains('fui-dictate-status') || reAPill.hidden);

  // Stopping synchronously inside a level event stops analyser reads and rAF scheduling directly.
  let levelAborted = false;
  let readsAfterStop = 0;
  const origGetByte = AnalyserNode.prototype.getByteTimeDomainData;
  AnalyserNode.prototype.getByteTimeDomainData = function(arr) {
    if (levelAborted) readsAfterStop++;
    return origGetByte.call(this, arr);
  };
  reB.addEventListener('gofastr:dictate', (e) => {
    if (e.detail.state === 'recording' && typeof e.detail.level === 'number' && !levelAborted) {
      levelAborted = true;
      window.dispatchEvent(new CustomEvent('gofastr:navigate'));
    }
  });
  await waitFor(() => levelAborted && reB.getAttribute('data-state') === 'idle');
  await sleep(100);
  AnalyserNode.prototype.getByteTimeDomainData = origGetByte;
  // Synchronous restart from idle(text) listener preserves transcript insertion.
  let syncRestarted = false;
  reA.addEventListener('gofastr:dictate', (e) => {
    if (e.detail.state === 'idle' && e.detail.text && !syncRestarted) {
      syncRestarted = true;
      reBtnA.click();
    }
  });
  reBtnA.click();
  await waitFor(() => reA.getAttribute('data-state') === 'recording');
  await sleep(200);
  reBtnA.click();
  await waitFor(() => syncRestarted && reA.getAttribute('data-state') === 'recording');
  const levelStopClean = readsAfterStop === 0 && reA.value === 'spoken words ok';

  window.dispatchEvent(new CustomEvent('gofastr:navigate'));
  custWrap.remove();
  spaWrap.remove();
  reWrap.remove();
  navigator.mediaDevices.getUserMedia = origGUM;

  return JSON.stringify({
    homeLoaded: window.__dictateHomeLoaded,
    spaBtnComp, reentrantCalls, stoppedPending, afterPendingNavState,
    stoppedOnMRFail, mrFailState, beforeNavState, afterRecNavState, afterRecNavPressed,
    freshRecState, freshVal, stoppedOnDetach, idlessAutoCount, rebindCalls,
    roLocked, fsLocked, pendingLocked, triggerSwapIdleWorked, triggerSwapActiveWorked,
    customOptOutWorked, customSlotWorked, cachedPillCleaned, reentrantClean, levelStopClean,
  });
})().then((r) => { window.__dictateEdge = r; }, (e) => { window.__dictateEdge = 'ERROR:' + e.message; });`),
		chromedp.Poll[chromedp.Void](`window.__dictateEdge !== 'pending'`),
		chromedptest.EvalInto(`window.__dictateEdge`, &raw),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}

	var got dictateEdgeResult
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatalf("edge JSON %q: %v", raw, err)
	}
	assertDictateEdgeResult(t, got)
}

type dictateEdgeResult struct {
	HomeLoaded              bool   `json:"homeLoaded"`
	SpaBtnComp              string `json:"spaBtnComp"`
	ReentrantCalls          int    `json:"reentrantCalls"`
	StoppedPending          int    `json:"stoppedPending"`
	AfterPendingNavState    string `json:"afterPendingNavState"`
	StoppedOnMRFail         int    `json:"stoppedOnMRFail"`
	MRFailState             string `json:"mrFailState"`
	BeforeNavState          string `json:"beforeNavState"`
	AfterRecNavState        string `json:"afterRecNavState"`
	AfterRecNavPressed      string `json:"afterRecNavPressed"`
	FreshRecState           string `json:"freshRecState"`
	FreshVal                string `json:"freshVal"`
	StoppedOnDetach         int    `json:"stoppedOnDetach"`
	IDLessAutoCount         int    `json:"idlessAutoCount"`
	RebindCalls             int    `json:"rebindCalls"`
	RoLocked                bool   `json:"roLocked"`
	FsLocked                bool   `json:"fsLocked"`
	PendingLocked           bool   `json:"pendingLocked"`
	TriggerSwapIdleWorked   bool   `json:"triggerSwapIdleWorked"`
	TriggerSwapActiveWorked bool   `json:"triggerSwapActiveWorked"`
	CustomOptOutWorked      bool   `json:"customOptOutWorked"`
	CustomSlotWorked        bool   `json:"customSlotWorked"`
	CachedPillCleaned       bool   `json:"cachedPillCleaned"`
	ReentrantClean          bool   `json:"reentrantClean"`
	LevelStopClean          bool   `json:"levelStopClean"`
}

func assertDictateEdgeResult(t *testing.T, got dictateEdgeResult) {
	t.Helper()
	if got.HomeLoaded || got.SpaBtnComp != "ui-button" {
		t.Fatalf("SPA template check failed: homeLoaded=%v spaBtnComp=%q", got.HomeLoaded, got.SpaBtnComp)
	}
	if got.ReentrantCalls != 1 || got.StoppedPending != 1 || got.AfterPendingNavState != "idle" {
		t.Fatalf("reentrant/pending-nav failed: %+v", got)
	}
	if got.StoppedOnMRFail != 1 || got.MRFailState != "error" {
		t.Fatalf("MediaRecorder failure cleanup failed: %+v", got)
	}
	if got.BeforeNavState != "recording" || got.AfterRecNavState != "idle" || got.AfterRecNavPressed != "false" {
		t.Fatalf("recording nav reset failed: %+v", got)
	}
	if got.FreshRecState != "recording" || got.FreshVal != "spoken words ok" {
		t.Fatalf("fresh capture after nav failed: %+v", got)
	}
	if got.StoppedOnDetach != 1 || got.IDLessAutoCount != 1 || got.RebindCalls != 1 {
		t.Fatalf("detach/idless/rebind failed: %+v", got)
	}
	assertDictateLockAndTriggerSwap(t, got)
}

func assertDictateLockAndTriggerSwap(t *testing.T, got dictateEdgeResult) {
	t.Helper()
	if !got.RoLocked || !got.FsLocked || !got.PendingLocked {
		t.Fatalf("lock abort failed: ro=%v fs=%v pending=%v", got.RoLocked, got.FsLocked, got.PendingLocked)
	}
	if !got.TriggerSwapIdleWorked || !got.TriggerSwapActiveWorked {
		t.Fatalf("trigger swap failed: idle=%v active=%v", got.TriggerSwapIdleWorked, got.TriggerSwapActiveWorked)
	}
	if !got.CustomOptOutWorked || !got.CustomSlotWorked {
		t.Fatalf("custom status/event hook failed: optOut=%v slot=%v", got.CustomOptOutWorked, got.CustomSlotWorked)
	}
	assertDictateLifecycleGuards(t, got)
}

func assertDictateLifecycleGuards(t *testing.T, got dictateEdgeResult) {
	t.Helper()
	if !got.CachedPillCleaned || !got.ReentrantClean || !got.LevelStopClean {
		t.Fatalf("lifecycle guards failed: cached=%v reentrant=%v levelStop=%v", got.CachedPillCleaned, got.ReentrantClean, got.LevelStopClean)
	}
}
