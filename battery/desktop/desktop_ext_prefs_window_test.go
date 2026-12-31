package desktop_test

//gofastr:test-reads battery/desktop/
//gofastr:test-reads /battery/desktop/windows/shell_windows.go

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/desktop"
	"github.com/DonaldMurillo/gofastr/battery/desktop/appstate"
	"github.com/DonaldMurillo/gofastr/battery/desktop/desktoptest"
	appui "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/DonaldMurillo/gofastr/internal/fileperm/filepermtest"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
)

func prefsDecls() []desktop.Preference {
	intPtr := func(n int) *int { return &n }
	return []desktop.Preference{
		{Key: "work_minutes", Label: testPhrase("Work minutes"), Kind: desktop.PreferenceInt, Default: 25, Min: intPtr(1), Max: intPtr(180), Help: testPhrase("Length of one work session.")},
		{Key: "break_minutes", Label: testPhrase("Break minutes"), Kind: desktop.PreferenceInt, Default: 5, Min: intPtr(1), Max: intPtr(60)},
		{Key: "notify_on_done", Label: testPhrase("Notify when a session ends"), Kind: desktop.PreferenceBool, Default: true},
		{Key: "sound", Label: testPhrase("Session sound"), Kind: desktop.PreferenceChoice, Default: "chime", Choices: []string{"none", "chime", "bell"}},
		{Key: "export_folder", Label: testPhrase("Export folder"), Kind: desktop.PreferenceString, Default: ""},
	}
}

func prefsApp(t *testing.T) (*framework.App, *desktop.Battery) {
	t.Helper()
	t.Setenv("GOFASTR_ISOLATION", "off")
	site := appui.NewApp("PrefsHarness")
	layout := containerLayout("app")
	site.SetDefaultLayout(layout)
	site.Register("/", uiScreen{"UI home"}, layout)
	app := framework.NewApp(framework.WithConfig(framework.AppConfig{Name: "prefsharness"}))
	app.Mount(uihost.New(site))
	d := desktop.New(desktop.Config{ID: "prefs.harness.test", Shell: desktoptest.NewShell(), Preferences: prefsDecls()})
	site.Register("/settings", desktop.PreferencesScreen(d, desktop.PreferencesScreenPath("/settings")), layout)
	app.RegisterBattery(d)
	return app, d
}

func prefsGet(t *testing.T, h *desktoptest.Harness) (map[string]any, []map[string]any) {
	t.Helper()
	var out struct {
		Values   map[string]any   `json:"values"`
		Declared []map[string]any `json:"declared"`
	}
	h.Call("preferences", "get", nil).MustResult(t, &out)
	return out.Values, out.Declared
}

func TestPreferencesGetAnswersValuesAndDeclarations(t *testing.T) {
	app, d := prefsApp(t)
	h := desktoptest.Run(t, app, d)
	values, declared := prefsGet(t, h)
	if v, _ := values["work_minutes"].(float64); v != 25 || values["sound"] != "chime" || len(declared) != 5 {
		t.Fatalf("values=%v declared=%d", values, len(declared))
	}
	if first := declared[0]; first["key"] != "work_minutes" || first["kind"] != "int" || first["label"] != "Work minutes" {
		t.Fatalf("declared[0] = %v", first)
	}
	var withBounds, withChoices bool
	for _, entry := range declared {
		if entry["key"] == "work_minutes" && entry["min"] == float64(1) && entry["max"] == float64(180) {
			withBounds = true
		}
		if choices, ok := entry["choices"].([]any); entry["key"] == "sound" && ok && len(choices) == 3 {
			withChoices = true
		}
	}
	if !withBounds || !withChoices {
		t.Fatalf("bounds/choices missing: %v", declared)
	}
}

func TestPreferencesSetAppliesAndEmits(t *testing.T) {
	app, d := prefsApp(t)
	h := desktoptest.Run(t, app, d)
	res := h.Call("preferences", "set", map[string]any{"values": map[string]any{"work_minutes": 50, "sound": "bell"}}).AssertOK(t)
	var out struct{ Values map[string]any }
	if err := json.Unmarshal(res.Result, &out); err != nil || out.Values["work_minutes"] != float64(50) {
		t.Fatalf("set result = %+v, %v", out, err)
	}
	if d.Preferences().Int("work_minutes") != 50 || d.Preferences().String("sound") != "bell" || !d.Preferences().Bool("notify_on_done") {
		t.Fatal("preferences did not apply cleanly")
	}
	var payload struct{ Keys []string }
	if err := h.WaitEvent("preferences_changed").Unmarshal(&payload); err != nil || len(payload.Keys) != 2 || payload.Keys[0] != "sound" || payload.Keys[1] != "work_minutes" {
		t.Fatalf("preferences_changed = %+v, %v", payload, err)
	}
}

func TestPreferencesSetRefusesWholeCall(t *testing.T) {
	app, d := prefsApp(t)
	h := desktoptest.Run(t, app, d)
	for key, vals := range map[string]map[string]any{
		"break_minutes": {"work_minutes": 40, "break_minutes": 999},
		"nope":          {"nope": true},
		"sound":         {"sound": 5},
	} {
		res := h.Call("preferences", "set", map[string]any{"values": vals}).AssertCode(t, desktop.CodeInvalidInput)
		if !strings.Contains(res.Message, key) {
			t.Fatalf("%s message = %q", key, res.Message)
		}
	}
	if d.Preferences().Int("work_minutes") != 25 {
		t.Fatalf("work_minutes = %d after refused batch", d.Preferences().Int("work_minutes"))
	}
	h.Call("preferences", "set", nil).AssertCode(t, desktop.CodeInvalidInput)
	h.Call("preferences", "set", map[string]any{"values": "not-an-object"}).AssertCode(t, desktop.CodeInvalidInput)
}

func TestPreferencesScreenRendersEveryDeclaredField(t *testing.T) {
	app, d := prefsApp(t)
	h := desktoptest.Run(t, app, d)
	body := h.Get("/settings").AssertStatus(t, http.StatusOK).Body
	for _, want := range []string{
		`id="f-work_minutes"`, `name="work_minutes"`, `min="1"`, `max="180"`, `value="25"`,
		`id="f-break_minutes"`, `id="f-notify_on_done"`, `type="hidden"`, `value="false"`, `type="checkbox"`, `checked`,
		`selected="" value="chime"`, `id="f-export_folder"`, "Work minutes", "Session sound", "Export folder",
		`data-cui-rpc="/__gofastr/desktop/preferences"`, `data-cui-rpc-navigate="/settings"`, `data-cui-comp`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("/settings missing %q", want)
		}
	}
	_, screen, _ := strings.Cut(body, "<body")
	if strings.Contains(screen, "<style") || strings.Contains(screen, `style="`) {
		t.Fatal("settings screen ships CSS")
	}
}

func TestPreferencesFormSavesThroughTheRoute(t *testing.T) {
	app, d := prefsApp(t)
	h := desktoptest.Run(t, app, d)
	h.Post("/__gofastr/desktop/preferences", map[string]any{
		"work_minutes": "40", "notify_on_done": "false", "sound": "bell", "export_folder": "/tmp/exports", "_csrf": "x",
	}).AssertStatus(t, http.StatusOK)
	p := d.Preferences()
	if p.Int("work_minutes") != 40 || p.Bool("notify_on_done") || p.String("sound") != "bell" || p.String("export_folder") != "/tmp/exports" {
		t.Fatal("form save did not persist all fields")
	}
	if values, _ := prefsGet(t, h); values["work_minutes"] != float64(40) {
		t.Fatalf("preferences.get = %v", values)
	}
	var payload struct{ Keys []string }
	if err := h.WaitEvent("preferences_changed").Unmarshal(&payload); err != nil || len(payload.Keys) != 4 {
		t.Fatalf("keys = %v, %v", payload.Keys, err)
	}
	body := h.Get("/settings").AssertStatus(t, http.StatusOK).Body
	box := body[strings.Index(body, `id="f-notify_on_done"`):]
	if !strings.Contains(body, `value="40"`) || strings.Contains(box[:strings.Index(box, ">")], "checked") {
		t.Fatal("re-rendered form did not reflect saved values")
	}
	assertStrangerStatus(t, h, http.MethodPost, "/__gofastr/desktop/preferences", `{}`, http.StatusForbidden)
}

func TestPreferencesFormBadIntAnswersTheEnvelope(t *testing.T) {
	app, d := prefsApp(t)
	h := desktoptest.Run(t, app, d)
	res := h.Post("/__gofastr/desktop/preferences", map[string]any{"work_minutes": "999", "sound": "bell"}).AssertStatus(t, http.StatusBadRequest)
	var env struct {
		Error  string              `json:"error"`
		Fields map[string][]string `json:"fields"`
	}
	if err := json.Unmarshal([]byte(res.Body), &env); err != nil || len(env.Fields["work_minutes"]) != 1 || !strings.Contains(env.Fields["work_minutes"][0], "at most 180") || !strings.Contains(env.Error, "work_minutes") || d.Preferences().String("sound") != "chime" {
		t.Fatalf("envelope=%+v err=%v sound=%q", env, err, d.Preferences().String("sound"))
	}
	res = h.Post("/__gofastr/desktop/preferences", map[string]any{"mystery": "1"}).AssertStatus(t, http.StatusBadRequest)
	if err := json.Unmarshal([]byte(res.Body), &env); err != nil || len(env.Fields["mystery"]) == 0 {
		t.Fatalf("undeclared envelope = %+v, %v", env, err)
	}
	h.Post("/__gofastr/desktop/preferences", "not-an-object").AssertStatus(t, http.StatusBadRequest)
}

func TestPreferencesFormBlankIntKeepsTheStoredValue(t *testing.T) {
	app, d := prefsApp(t)
	h := desktoptest.Run(t, app, d)
	if err := d.Preferences().Set("work_minutes", 60); err != nil {
		t.Fatal(err)
	}
	h.Post("/__gofastr/desktop/preferences", map[string]any{"work_minutes": "", "notify_on_done": "false"}).AssertStatus(t, http.StatusOK)
	if d.Preferences().Int("work_minutes") != 60 || d.Preferences().Bool("notify_on_done") {
		t.Fatalf("work_minutes=%d notify=%v", d.Preferences().Int("work_minutes"), d.Preferences().Bool("notify_on_done"))
	}
}

func TestPrefNullRefused(t *testing.T) {
	app, d := prefsApp(t)
	h := desktoptest.Run(t, app, d)
	for _, key := range []string{"notify_on_done", "export_folder", "work_minutes"} {
		h.Call("preferences", "set", map[string]any{"values": map[string]json.RawMessage{key: json.RawMessage(`null`)}}).AssertCode(t, desktop.CodeInvalidInput)
	}
	if !d.Preferences().Bool("notify_on_done") {
		t.Fatal("null zeroed notify_on_done via capability")
	}
	postRaw(t, h, "/__gofastr/desktop/preferences", `{"notify_on_done":null}`).AssertStatus(t, http.StatusBadRequest)
	if !d.Preferences().Bool("notify_on_done") {
		t.Fatal("null zeroed notify_on_done via form")
	}
	if res := postRaw(t, h, "/__gofastr/desktop/preferences", `{"work_minutes":null}`); res.Status != http.StatusBadRequest || !strings.Contains(res.Body, "null") {
		t.Fatalf("form work_minutes=null = %d %s", res.Status, res.Body)
	}
}

func TestPreferenceSizeRouteErrors(t *testing.T) {
	app, battery := prefsApp(t)
	h := desktoptest.Run(t, app, battery)
	if err := battery.Preferences().Set("export_folder", "kept"); err != nil {
		t.Fatal(err)
	}
	values := map[string]any{"export_folder": strings.Repeat("<", appstate.MaxValueBytes/6), "work_minutes": 40}
	if res := h.Call("preferences", "set", map[string]any{"values": values}).AssertCode(t, desktop.CodeInvalidInput); !strings.Contains(res.Message, "export_folder") {
		t.Fatalf("bridge message = %q", res.Message)
	}
	resp := h.Post("/__gofastr/desktop/preferences", values).AssertStatus(t, http.StatusBadRequest)
	var envelope struct{ Fields map[string][]string }
	if err := json.Unmarshal([]byte(resp.Body), &envelope); err != nil || len(envelope.Fields["export_folder"]) == 0 {
		t.Fatalf("form refusal = %s (%v)", resp.Body, err)
	}
	if battery.Preferences().String("export_folder") != "kept" || battery.Preferences().Int("work_minutes") != 25 {
		t.Fatal("oversized request partially changed preferences")
	}
}

func TestStringRoutesRefuseLineBreaks(t *testing.T) {
	app, battery := prefsApp(t)
	h := desktoptest.Run(t, app, battery)
	for _, text := range []string{"one\ntwo", "three\rfour", "five\r\nsix"} {
		values := map[string]any{"export_folder": text, "work_minutes": 40}
		if res := h.Call("preferences", "set", map[string]any{"values": values}).AssertCode(t, desktop.CodeInvalidInput); !strings.Contains(res.Message, "export_folder") {
			t.Errorf("bridge message = %s", res.Message)
		}
		resp := h.Post("/__gofastr/desktop/preferences", values).AssertStatus(t, http.StatusBadRequest)
		var env struct{ Fields map[string][]string }
		if err := json.Unmarshal([]byte(resp.Body), &env); err != nil || len(env.Fields["export_folder"]) == 0 {
			t.Errorf("form refusal = %s (%v)", resp.Body, err)
		}
		if battery.Preferences().String("export_folder") != "" || battery.Preferences().Int("work_minutes") != 25 {
			t.Error("refused request changed preferences")
		}
	}
}

func TestLegacyStringFormSave(t *testing.T) {
	for name, legacy := range map[string]string{"lf": "north\nsouth", "cr": "east\rwest", "crlf": "up\r\ndown"} {
		t.Run(name, func(t *testing.T) { legacyStringFormSave(t, name, legacy) })
	}
}

func legacyStringFormSave(t *testing.T, name, legacy string) {
	base := t.TempDir()
	t.Setenv("GOFASTR_DESKTOP_DATA_DIR", base)
	statePath := filepath.Join(base, "prefs.harness.test", "state.json")
	if err := os.MkdirAll(filepath.Dir(statePath), 0o700); err != nil {
		t.Fatal(err)
	}
	store := appstate.Open(statePath, nil)
	if err := store.Set("settings", map[string]any{"export_folder": legacy, "work_minutes": 25}); err != nil {
		t.Fatal(err)
	}
	if err := store.Flush(); err != nil {
		t.Fatal(err)
	}
	app, battery := prefsApp(t)
	h := desktoptest.Run(t, app, battery)
	if battery.Preferences().String("export_folder") != legacy {
		t.Fatal("legacy fixture did not load unchanged")
	}
	ctx := chromedptest.Context(t)
	cookie := h.SessionCookie()
	var displayed, message string
	var screenshot []byte
	if err := chromedp.Do(ctx,
		chromedptest.Send(network.SetCookie, network.SetCookieParams{Name: cookie.Name, Value: cookie.Value, URL: h.URL("/"), HTTPOnly: new(true)}),
		chromedp.Navigate(h.URL("/settings")),
		chromedp.WaitVisible(`#f-export_folder`),
		chromedptest.Into(&displayed, chromedp.Value(`#f-export_folder`)),
		chromedp.SetValue(`#f-work_minutes`, "40"),
		chromedp.Click(`form button[type="submit"]`),
	); err != nil {
		t.Fatal(err)
	}
	if displayed != strings.NewReplacer("\r", "", "\n", "").Replace(legacy) {
		t.Fatalf("browser sanitization = %q", displayed)
	}
	h.Wait("unrelated preference saved", func() bool { return battery.Preferences().Int("work_minutes") == 40 })
	if battery.Preferences().String("export_folder") != legacy {
		t.Fatal("saving another field stripped legacy line breaks")
	}
	if err := chromedp.Do(ctx,
		chromedp.Poll[chromedp.Void](`document.getElementById('f-work_minutes').getAttribute('value') === '40'`),
		chromedp.SetValue(`#f-export_folder`, "replacement"),
		chromedp.SetValue(`#f-work_minutes`, "55"),
		chromedp.Click(`form button[type="submit"]`),
		chromedp.Poll[chromedp.Void](`document.getElementById('f-export_folder').getAttribute('aria-invalid') === 'true'`, chromedp.WithPollingTimeout(5*time.Second)),
		chromedptest.Into(&message, chromedp.Text(`#f-export_folder-error`)),
		chromedptest.Into(&screenshot, chromedp.FullScreenshot(90)),
	); err != nil {
		t.Fatal(err)
	}
	if message == "" || battery.Preferences().String("export_folder") != legacy || battery.Preferences().Int("work_minutes") != 40 {
		t.Fatalf("legacy edit did not fail atomically: %q", message)
	}
	artifactDir := t.TempDir()
	if configured := os.Getenv("GOFASTR_TEST_ARTIFACT_DIR"); configured != "" {
		artifactDir = configured
	}
	if err := os.WriteFile(filepath.Join(artifactDir, fmt.Sprintf("preferences-%s.png", name)), screenshot, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := h.Quit(); err != nil {
		t.Fatal(err)
	}
	var saved map[string]any
	if _, err := appstate.Open(statePath, nil).Get("settings", &saved); err != nil || saved["export_folder"] != legacy || saved["work_minutes"] != float64(40) {
		t.Fatalf("legacy value changed on disk: %+v (%v)", saved, err)
	}
}

func stateGet(t *testing.T, h *desktoptest.Harness, key string) json.RawMessage {
	t.Helper()
	var got struct{ Value json.RawMessage }
	h.Call("state", "get", map[string]any{"key": key}).MustResult(t, &got)
	return got.Value
}

func TestStateRoundTripThroughPage(t *testing.T) {
	app, d := wsApp(t, desktop.Config{Title: "S"}, t.TempDir(), nil)
	h := desktoptest.Run(t, app, d)
	h.Call("state", "set", map[string]any{"key": "page.demo", "value": map[string]any{"n": 1}}).AssertOK(t)
	h.Call("state", "set", map[string]any{"key": "page.nil"}).AssertOK(t)
	var keys struct{ Keys []string }
	h.Call("state", "keys", map[string]any{"prefix": "demo"}).MustResult(t, &keys)
	if string(stateGet(t, h, "page.demo")) != `{"n":1}` || string(stateGet(t, h, "page.nil")) != "null" || len(keys.Keys) != 1 || keys.Keys[0] != "page.demo" {
		t.Fatalf("state roundtrip mismatch keys=%v", keys.Keys)
	}
	h.Call("state", "delete", map[string]any{"key": "page.demo"}).AssertOK(t)
	h.Call("state", "keys", map[string]any{"prefix": ""}).MustResult(t, &keys)
	if string(stateGet(t, h, "page.demo")) != "null" || len(keys.Keys) != 1 || keys.Keys[0] != "page.nil" {
		t.Fatalf("after delete keys=%v", keys.Keys)
	}
}

func TestStateKeysConfinedToPagePrefix(t *testing.T) {
	app, d := wsApp(t, desktop.Config{Title: "S"}, t.TempDir(), nil)
	h := desktoptest.Run(t, app, d)
	for _, key := range []string{"windows", "settings", "main", "page", "Page.demo", "page.Demo", "other.x"} {
		h.Call("state", "set", map[string]any{"key": key, "value": 1}).AssertCode(t, desktop.CodeInvalidInput)
		h.Call("state", "get", map[string]any{"key": key}).AssertCode(t, desktop.CodeInvalidInput)
		h.Call("state", "delete", map[string]any{"key": key}).AssertCode(t, desktop.CodeInvalidInput)
	}
	h.Call("state", "set", map[string]any{"key": "page.demo", "value": 1}).AssertOK(t)
	var keys struct{ Keys []string }
	h.Call("state", "keys", map[string]any{"prefix": ""}).MustResult(t, &keys)
	if len(keys.Keys) != 1 || keys.Keys[0] != "page.demo" {
		t.Fatalf("keys = %v", keys.Keys)
	}
}

func TestStateCapsValueSize(t *testing.T) {
	app, d := wsApp(t, desktop.Config{Title: "S"}, t.TempDir(), nil)
	h := desktoptest.Run(t, app, d)
	atCap := strings.Repeat("a", (64<<10)-len(`{"t":""}`))
	h.Call("state", "set", map[string]any{"key": "page.atcap", "value": map[string]any{"t": atCap}}).AssertOK(t)
	h.Call("state", "set", map[string]any{"key": "page.over", "value": map[string]any{"t": atCap + "a"}}).AssertCode(t, desktop.CodeInvalidInput)
	if got := string(stateGet(t, h, "page.over")); got != "null" {
		t.Fatalf("oversize stored: %s", got)
	}
}

func TestStateStrangerRefused(t *testing.T) {
	app, d := wsApp(t, desktop.Config{Title: "S"}, t.TempDir(), nil)
	h := desktoptest.Run(t, app, d)
	assertStrangerStatus(t, h, http.MethodPost, "/__gofastr/desktop/call/state/get", `{"key":"page.demo"}`, http.StatusForbidden)
}

func TestStateCompactLimitDoesNotEscapeHTML(t *testing.T) {
	app, d := wsApp(t, desktop.Config{Title: "S"}, t.TempDir(), nil)
	h := desktoptest.Run(t, app, d)
	value := strings.Repeat("<>&", 20000)
	postRaw(t, h, "/__gofastr/desktop/call/state/set", `{"key":"page.html","value":"`+value+`"}`).AssertStatus(t, http.StatusOK)
	if err := h.Quit(); err != nil {
		t.Fatal(err)
	}
	s := appstate.Open(d.State().Path(), nil)
	if got, found, err := appstate.Get[string](s, "page.html"); err != nil || !found || got != value {
		t.Fatalf("reopened len=%d found=%v err=%v", len(got), found, err)
	}
	if raw, _, err := appstate.Get[json.RawMessage](s, "page.html"); err != nil || len(raw) != len(value)+2 {
		t.Fatalf("raw len=%d err=%v", len(raw), err)
	}
}

func TestQuitFlushesStateWrittenByStopHook(t *testing.T) {
	app, d := wsApp(t, desktop.Config{Title: "S"}, t.TempDir(), nil)
	app.OnStop(func() error { return d.State().Set("page.late", "saved") })
	h := desktoptest.Run(t, app, d)
	if err := h.Quit(); err != nil {
		t.Fatal(err)
	}
	if got, found, err := appstate.Get[string](appstate.Open(d.State().Path(), nil), "page.late"); err != nil || !found || got != "saved" {
		t.Fatalf("state = %q %v %v", got, found, err)
	}
}

func TestQuitReportsFinalStateWriteFailure(t *testing.T) {
	app, d := wsApp(t, desktop.Config{Title: "S"}, t.TempDir(), nil)
	stopErr := errors.New("stop hook failed")
	app.OnStop(func() error {
		mustOK(t, os.Mkdir(d.State().Path(), 0o700))
		mustOK(t, d.State().Set("page.late", "saved"))
		return stopErr
	})
	d.Shell().Quit()
	if err := d.Run(app); !errors.Is(err, stopErr) || !strings.Contains(err.Error(), "flush app state") {
		t.Fatalf("Quit = %v", err)
	}
}

func TestStateChangedReachesSecondWindow(t *testing.T) {
	app, d := wsApp(t, desktop.Config{Title: "S"}, t.TempDir(), nil)
	h := desktoptest.Run(t, app, d)
	w2 := openPath(t, h, "/two")
	h.Call("state", "set", map[string]any{"key": "page.sync", "value": true}).AssertOK(t)
	var p struct{ Key string }
	if err := h.WaitEvent("state_changed").Unmarshal(&p); err != nil || p.Key != "page.sync" {
		t.Fatalf("event = %+v, %v", p, err)
	}
	if got := eventsNamed(h.Window(w2).Events(), "state_changed"); len(got) != 1 || string(got[0].Payload) != `{"key":"page.sync"}` {
		t.Fatalf("w2 events = %+v", got)
	}
	h.Call("state", "delete", map[string]any{"key": "page.sync"}).AssertOK(t)
	if err := h.WaitEvent("state_changed").Unmarshal(&p); err != nil || p.Key != "page.sync" {
		t.Fatalf("delete event = %+v, %v", p, err)
	}
}

func TestStateSurvivesSecondBattery(t *testing.T) {
	dir := t.TempDir()
	app, d := wsApp(t, desktop.Config{Title: "S"}, dir, nil)
	h := desktoptest.Run(t, app, d)
	h.Call("state", "set", map[string]any{"key": "page.keep", "value": map[string]any{"n": 7}}).AssertOK(t)
	if err := h.Quit(); err != nil {
		t.Fatal(err)
	}
	filepermtest.AssertOwnerOnly(t, filepath.Join(dir, "windowstate.test", "state.json"), 0o600)
	app2, d2 := wsApp(t, desktop.Config{Title: "S"}, dir, nil)
	if got := string(stateGet(t, desktoptest.Run(t, app2, d2), "page.keep")); got != `{"n":7}` {
		t.Fatalf("after relaunch = %s", got)
	}
}

func TestStateAccessorSharesTheStores(t *testing.T) {
	app, d := wsApp(t, desktop.Config{Title: "S"}, t.TempDir(), nil)
	if d.State() != nil {
		t.Fatal("State() before Run must be nil")
	}
	h := desktoptest.Run(t, app, d)
	if d.State() == nil || d.State().Set("page.go", 5) != nil || string(stateGet(t, h, "page.go")) != "5" {
		t.Fatal("State() did not share store")
	}
}

func TestStateInManifestAndBridge(t *testing.T) {
	app, d := wsApp(t, desktop.Config{Title: "S"}, t.TempDir(), nil)
	h := desktoptest.Run(t, app, d)
	var cap *desktop.CapabilityInfo
	for i := range h.Manifest().Capabilities {
		if h.Manifest().Capabilities[i].Name == "state" {
			cap = &h.Manifest().Capabilities[i]
		}
	}
	if cap == nil {
		t.Fatal("state capability missing from manifest")
	}
	var methods []string
	for _, mm := range cap.Methods {
		methods = append(methods, mm.Name)
		if mm.Permission != "" {
			t.Fatalf("state.%s gated (%q)", mm.Name, mm.Permission)
		}
	}
	if strings.Join(methods, ",") != "delete,get,keys,set" {
		t.Fatalf("state methods = %v", methods)
	}
	js := h.Get("/__gofastr/desktop/bridge.js").AssertStatus(t, http.StatusOK).Body
	for _, want := range []string{`D["state"]`, `"get": (input) => D.call("state", "get", input)`, `"set": (input) => D.call("state", "set", input)`} {
		if !strings.Contains(js, want) {
			t.Fatalf("bridge.js missing %q", want)
		}
	}
}

func TestClipboardReadByteLimit(t *testing.T) {
	app, battery := prefsApp(t)
	h := desktoptest.Run(t, app, battery)
	h.Answer(desktop.DecisionAllow)
	for name, text := range map[string]string{
		"empty": "", "ascii boundary": strings.Repeat("a", 1<<20),
		"unicode boundary": strings.Repeat("é", 1<<19),
		"ascii over":       strings.Repeat("b", (1<<20)+1),
		"unicode over":     strings.Repeat("界", (1<<20)/3+1),
	} {
		t.Run(name, func(t *testing.T) {
			h.Shell.SetClipboardText(text)
			res := h.Call("clipboard", "readText", nil)
			if len(text) > 1<<20 {
				res.AssertCode(t, desktop.CodeInvalidInput)
				if res.OK || (len(res.Result) != 0 && string(res.Result) != "null") {
					t.Fatalf("oversized clipboard accepted/leaked: ok=%v len=%d", res.OK, len(res.Result))
				}
				return
			}
			var out struct{ Text string }
			res.MustResult(t, &out)
			if out.Text != text {
				t.Fatal("clipboard text changed")
			}
		})
	}
}

func TestEventsReachOnlyTheAppOrigin(t *testing.T) {
	h, d := chromeApp(t, desktop.Config{Title: "Origin"})
	w2 := openPath(t, h, "/two")
	guard := "if (location.origin === " + strconv.Quote(h.URL("")) + ") { "
	if err := d.Emit("ping", map[string]any{"n": 1}); err != nil {
		t.Fatal(err)
	}
	if err := d.EmitTo(w2, "pong", nil); err != nil {
		t.Fatal(err)
	}
	h.CallFrom(w2, "windows", "broadcast", map[string]any{"name": "hello"}).AssertOK(t)
	h.CallFrom("main", "windows", "post", map[string]any{"to": w2, "name": "hi"}).AssertOK(t)
	for _, id := range []string{"main", w2} {
		evals := h.Window(id).Evals()
		if len(evals) == 0 {
			t.Fatalf("window %s received no evals", id)
		}
		for _, js := range evals {
			if !strings.HasPrefix(js, guard) {
				t.Errorf("window %s eval not origin-gated: %s", id, js)
			}
		}
	}
}

func checkEvalCall(t *testing.T, fset *token.FileSet, fnName string, n ast.Node) int {
	call, ok := n.(*ast.CallExpr)
	if !ok {
		return 0
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Eval" || len(call.Args) != 1 {
		return 0
	}
	if arg, ok := call.Args[0].(*ast.CallExpr); ok {
		if s, ok := arg.Fun.(*ast.SelectorExpr); ok && s.Sel.Name == "inAppJS" {
			return 1
		}
	}
	t.Errorf("%s: %s evaluates a script inAppJS did not wrap", fset.Position(call.Pos()), fnName)
	return 0
}

func scanEvalCallsInFile(t *testing.T, fset *token.FileSet, name string) int {
	t.Helper()
	src, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	f, err := parser.ParseFile(fset, name, src, 0)
	if err != nil {
		t.Fatal(err)
	}
	gated := 0
	for _, decl := range f.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Body != nil {
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				gated += checkEvalCall(t, fset, fn.Name.Name, n)
				return true
			})
		}
	}
	return gated
}

func TestEveryPageEvalIsOriginGated(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset, gated := token.NewFileSet(), 0
	for _, name := range files {
		if !strings.HasSuffix(name, "_test.go") {
			gated += scanEvalCallsInFile(t, fset, name)
		}
	}
	if gated < 5 {
		t.Fatalf("found %d gated Eval calls, want at least 5", gated)
	}
}

func TestWindowsStayOnTheAppOrigin(t *testing.T) {
	h, _ := chromeApp(t, desktop.Config{Title: "Nav"})
	for raw, want := range map[string]bool{
		h.URL("/"): true, h.URL("/notes?x=1#top"): true, "about:blank": true,
		"https://example.com/": false, "http://" + h.Addr() + ".evil/": false,
		"http://" + h.Addr() + "@evil.example/": false, "https://" + h.Addr() + "/": false,
		"http://localhost:1/": false, "file:///etc/passwd": false, "data:text/html,<p>x</p>": false,
		"javascript:alert(1)": false, "about:srcdoc": false, "": false, "http://[::1": false,
	} {
		if got := h.AllowsNavigation(raw); got != want {
			t.Errorf("AllowsNavigation(%q) = %v, want %v", raw, got, want)
		}
		cfg, _ := h.Shell.Config()
		if got := cfg.AppOrigin(raw); got != (want && raw != "about:blank") {
			t.Errorf("AppOrigin(%q) = %v", raw, got)
		}
	}
}

func TestForeignNavigationOptIn(t *testing.T) {
	h, _ := chromeApp(t, desktop.Config{Title: "Nav", DangerouslyAllowForeignNavigation: true})
	if !h.AllowsNavigation("https://example.com/") {
		t.Fatal("opt-in refused foreign navigation")
	}
	if cfg, _ := h.Shell.Config(); cfg.AppOrigin("https://example.com/") || !cfg.AppOrigin(h.URL("/")) {
		t.Fatal("opt-in changed which pages are the app's own")
	}
}

func TestWindowsShellRefusesNewWindows(t *testing.T) {
	src, err := os.ReadFile("windows/shell_windows.go")
	if err != nil {
		t.Fatal(err)
	}
	s := string(src)
	start := strings.Index(s, "func (s *winShell) installNavigationPolicy(")
	if start < 0 {
		t.Fatal("installNavigationPolicy not found")
	}
	policy := s[start:]
	policy = policy[:strings.Index(policy, "\n}\n")]
	if !strings.Contains(policy, "return installNewWindowPolicy(w)") {
		t.Error("installNavigationPolicy does not install new-window policy")
	}
	nw := s[strings.Index(s, "func installNewWindowPolicy("):]
	nw = nw[:strings.Index(nw, "\n}\n")]
	for _, want := range []string{"44 /* add_NewWindowRequested */", "iidNewWindowRequested"} {
		if !strings.Contains(nw, want) {
			t.Errorf("installNewWindowPolicy lacks %q", want)
		}
	}
	if handled := strings.Index(nw, "6 /* put_Handled */, 1)"); handled < 0 || handled > strings.Index(nw, "defer func()") || handled > strings.Index(nw, "get_Uri") {
		t.Error("handler does not set Handled first unconditionally")
	}
}

func TestWindowCapActsOnTheCaller(t *testing.T) {
	h, _ := chromeApp(t, desktop.Config{Title: "Main"})
	w2 := openPath(t, h, "/two")
	h.CallFrom(w2, "window", "setTitle", map[string]any{"title": "Two"}).AssertOK(t)
	var title struct{ Title string }
	h.CallFrom(w2, "window", "title", nil).MustResult(t, &title)
	if h.Window("main").Title() != "Main" || h.Window(w2).Title() != "Two" || title.Title != "Two" {
		t.Fatalf("titles main=%q w2=%q call=%q", h.Window("main").Title(), h.Window(w2).Title(), title.Title)
	}
	h.CallFrom("main", "window", "title", nil).MustResult(t, &title)
	if title.Title != "Main" {
		t.Fatalf("main title = %q", title.Title)
	}
	h.CallFrom("main", "windows", "close", map[string]any{"id": w2}).AssertOK(t)
	for _, method := range []string{"snapshot", "title", "setTitle"} {
		h.CallFrom(w2, "window", method, map[string]any{"title": "x"}).AssertCode(t, desktop.CodeNotFound)
	}
	h.CallFrom("main", "window", "snapshot", nil).AssertOK(t)
}

func assertOpenWindowFrames(t *testing.T, calls []desktoptest.OpenWindowCall, wantFrames map[string]*desktop.Frame) {
	t.Helper()
	for _, call := range calls {
		want, ok := wantFrames[call.ID]
		if !ok || (want == nil) != (call.Spec.Frame == nil) || (want != nil && *call.Spec.Frame != *want) {
			t.Errorf("%s frame = %+v, want %+v", call.ID, call.Spec.Frame, want)
		}
	}
}

func TestRelaunchDropsTransientFrames(t *testing.T) {
	dir := t.TempDir()
	cfg := desktop.Config{RememberWindows: true, Settings: &desktop.WindowSpec{Path: "/settings"}}
	app, battery := wsApp(t, cfg, dir, nil)
	h := desktoptest.Run(t, app, battery)
	main := desktop.Frame{X: 100, Y: 120, Width: 800, Height: 600}
	settings := desktop.Frame{X: 200, Y: 220, Width: 400, Height: 300}
	h.MoveWindow("main", main)
	h.OpenSettings()
	h.MoveWindow("settings", settings)
	for i := range 2 {
		w, err := battery.OpenWindow(desktop.WindowSpec{Path: fmt.Sprintf("/two?old=%d", i)})
		if err != nil {
			t.Fatal(err)
		}
		h.MoveWindow(w.ID(), desktop.Frame{X: 300 + i*50, Y: 320, Width: 500, Height: 400})
	}
	h.Wait("first-run frames persisted", func() bool {
		w := windowsJSON(t, dir, "windowstate.test")
		return w["main"].Frame != nil && w["settings"].Frame != nil && w["w2"].Frame != nil && w["w3"].Frame != nil
	})
	if err := h.Quit(); err != nil {
		t.Fatal(err)
	}
	app, battery = wsApp(t, cfg, dir, nil)
	h = desktoptest.Run(t, app, battery)
	if nc, _ := h.Shell.Config(); nc.Frame == nil || *nc.Frame != main {
		t.Fatalf("main frame lost: %+v", nc.Frame)
	}
	h.OpenSettings()
	for i := range 2 {
		if _, err := battery.OpenWindow(desktop.WindowSpec{Path: fmt.Sprintf("/two?new=%d", i)}); err != nil {
			t.Fatal(err)
		}
	}
	explicit := desktop.Frame{X: 30, Y: 40, Width: 450, Height: 350}
	if _, err := battery.OpenWindow(desktop.WindowSpec{Path: "/two?explicit", Frame: &explicit}); err != nil {
		t.Fatal(err)
	}
	assertOpenWindowFrames(t, h.Shell.OpenWindowCalls(), map[string]*desktop.Frame{"settings": &settings, "w2": nil, "w3": nil, "w4": &explicit})
}

func TestClosedSecondaryWindowFrameIsForgotten(t *testing.T) {
	dir := t.TempDir()
	app, d := wsApp(t, desktop.Config{Title: "WS", RememberWindows: true}, dir, nil)
	h := desktoptest.Run(t, app, d)
	w, err := d.OpenWindow(desktop.WindowSpec{Path: "/two", Title: "Two", Width: 300, Height: 200})
	if err != nil {
		t.Fatal(err)
	}
	id, moved := w.ID(), desktop.Frame{X: 10, Y: 20, Width: 300, Height: 200}
	h.Wait("secondary window", func() bool { return h.Window(id) != nil })
	h.MoveWindow(id, moved)
	h.Wait("secondary frame stored", func() bool {
		wins := windowsJSON(t, dir, "windowstate.test")
		return wins[id].Frame != nil && *wins[id].Frame == moved
	})
	h.CloseWindow(id)
	h.Wait("closed frame removed", func() bool {
		wins := windowsJSON(t, dir, "windowstate.test")
		_, still := wins[id]
		return wins != nil && !still
	})
}

func TestDelayedFrameDoesNotRestoreClosedWindow(t *testing.T) {
	app, d := wsApp(t, desktop.Config{RememberWindows: true}, t.TempDir(), nil)
	h := desktoptest.Run(t, app, d)
	id := openPath(t, h, "/two")
	cfg, _ := h.Shell.Config()
	h.CloseWindow(id)
	cfg.OnWindowFrame(id, desktop.Frame{X: 10, Y: 20, Width: 300, Height: 200})
	if entries, _, err := appstate.Get[map[string]any](d.State(), "windows"); err != nil || entries[id] != nil {
		t.Fatalf("late frame restored closed window: %v, %v", entries, err)
	}
}

func TestDelayedSettingsFrameDoesNotOverwriteReopenedWindow(t *testing.T) {
	app, d := wsApp(t, desktop.Config{RememberWindows: true, Settings: &desktop.WindowSpec{Path: "/settings"}}, t.TempDir(), nil)
	h := desktoptest.Run(t, app, d)
	first, err := d.OpenSettings(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	h.CloseWindow(first.ID())
	second, err := d.OpenSettings(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	cfg, _ := h.Shell.Config()
	report, want := cfg.WindowFrameReporter(), desktop.Frame{X: 10, Y: 20, Width: 300, Height: 200}
	report(second, want)
	report(first, desktop.Frame{X: 70, Y: 80, Width: 600, Height: 400})
	if entries, _, err := appstate.Get[map[string]struct{ Frame desktop.Frame }](d.State(), "windows"); err != nil || entries[second.ID()].Frame != want {
		t.Fatalf("frame = %+v, %v", entries, err)
	}
}

func TestRememberedFramesRestoreAcrossRuns(t *testing.T) {
	dir := t.TempDir()
	settings := &desktop.WindowSpec{Path: "/settings", Title: "Settings", Width: 420, Height: 320}
	cfg := desktop.Config{Title: "WS", Settings: settings, RememberWindows: true}
	app, d := wsApp(t, cfg, dir, nil)
	h := desktoptest.Run(t, app, d)
	main, sf := desktop.Frame{X: 140, Y: 90, Width: 800, Height: 600}, desktop.Frame{X: 40, Y: 300, Width: 500, Height: 400}
	h.MoveWindow("main", main)
	h.OpenSettings()
	h.Wait("settings window", func() bool { return h.Window("settings") != nil })
	h.MoveWindow("settings", sf)
	h.Wait("both frames stored", func() bool {
		w := windowsJSON(t, dir, "windowstate.test")
		return w["main"].Frame != nil && *w["main"].Frame == main && w["settings"].Frame != nil && *w["settings"].Frame == sf
	})
	if err := h.Quit(); err != nil {
		t.Fatal(err)
	}
	app2, d2 := wsApp(t, cfg, dir, nil)
	h2 := desktoptest.Run(t, app2, d2)
	if nc, ran := h2.Shell.Config(); !ran || nc.Frame == nil || *nc.Frame != main {
		t.Fatalf("second run cfg = %+v, %v", nc.Frame, ran)
	}
	h2.OpenSettings()
	if calls := h2.Shell.OpenWindowCalls(); len(calls) != 1 || calls[0].ID != "settings" || calls[0].Spec.Frame == nil || *calls[0].Spec.Frame != sf {
		t.Fatalf("second run settings = %+v", calls)
	}
}

func TestRememberedPathBecomesBootRedirect(t *testing.T) {
	dir := t.TempDir()
	app, d := wsApp(t, desktop.Config{Title: "WS", Settings: &desktop.WindowSpec{Path: "/settings", Title: "Settings", Width: 300, Height: 200}, RememberWindows: true}, dir, nil)
	h := desktoptest.Run(t, app, d)
	h.Get("/two").AssertStatus(t, http.StatusOK)
	h.Call("window", "setPath", map[string]any{"path": "/two"}).AssertOK(t)
	h.OpenSettings()
	h.Wait("settings window", func() bool { return h.Window("settings") != nil })
	h.CallFrom("settings", "window", "setPath", map[string]any{"path": "/settings"}).AssertOK(t)
	h.Call("window", "setPath", map[string]any{"path": "https://evil.example"}).AssertCode(t, desktop.CodeInvalidInput)
	h.Call("window", "setPath", map[string]any{"path": "//evilsite"}).AssertCode(t, desktop.CodeInvalidInput)
	if err := h.Quit(); err != nil {
		t.Fatal(err)
	}
	if wins := windowsJSON(t, dir, "windowstate.test"); wins["main"].Path != "/two" {
		t.Fatalf("stored main path = %q", wins["main"].Path)
	}
	app2, d2 := wsApp(t, desktop.Config{Title: "WS", RememberWindows: true}, dir, nil)
	if got := desktoptest.Run(t, app2, d2).BootRedirect(); got != "/two" {
		t.Fatalf("second run boot redirect = %q", got)
	}
	app3, d3 := wsApp(t, desktop.Config{Title: "WS", RememberWindows: true}, t.TempDir(), nil)
	if got := desktoptest.Run(t, app3, d3).BootRedirect(); got != "/" {
		t.Fatalf("fresh boot redirect = %q", got)
	}
}

func TestRememberWindowsOffWritesNothing(t *testing.T) {
	dir := t.TempDir()
	app, d := wsApp(t, desktop.Config{Title: "WS"}, dir, nil)
	h := desktoptest.Run(t, app, d)
	h.MoveWindow("main", desktop.Frame{X: 1, Y: 2, Width: 300, Height: 200})
	h.Call("window", "setPath", map[string]any{"path": "/two"}).AssertOK(t)
	time.Sleep(700 * time.Millisecond)
	if err := h.Quit(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "windowstate.test", "state.json")); !os.IsNotExist(err) {
		t.Fatalf("state.json exists: %v", err)
	}
	if cfg, _ := h.Shell.Config(); cfg.Frame != nil || cfg.OnWindowFrame != nil {
		t.Fatalf("cfg carries frame state: %+v", cfg.Frame)
	}
}

func TestWindowStateFileIsOwnerOnly(t *testing.T) {
	dir := t.TempDir()
	app, d := wsApp(t, desktop.Config{Title: "WS", RememberWindows: true}, dir, nil)
	h := desktoptest.Run(t, app, d)
	h.MoveWindow("main", desktop.Frame{X: 5, Y: 5, Width: 400, Height: 300})
	h.Wait("state.json", func() bool { return windowsJSON(t, dir, "windowstate.test") != nil })
	if err := h.Quit(); err != nil {
		t.Fatal(err)
	}
	filepermtest.AssertOwnerOnly(t, filepath.Join(dir, "windowstate.test", "state.json"), 0o600)
}

func TestCorruptWindowStateFileIgnored(t *testing.T) {
	dir := t.TempDir()
	mustOK(t, os.MkdirAll(filepath.Join(dir, "windowstate.test"), 0o700))
	mustOK(t, os.WriteFile(filepath.Join(dir, "windowstate.test", "state.json"), []byte(`{"windows": {"main": {"fr`), 0o600))
	var buf syncBuffer
	app, d := wsApp(t, desktop.Config{Title: "WS", RememberWindows: true}, dir, slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn})))
	h := desktoptest.Run(t, app, d)
	if cfg, ran := h.Shell.Config(); !ran || cfg.Frame != nil || h.BootRedirect() != "/" || !strings.Contains(buf.String(), "state file") {
		t.Fatalf("corrupt file handling: ran=%v frame=%+v redirect=%q log=%s", ran, cfg.Frame, h.BootRedirect(), buf.String())
	}
}

func TestTamperedStoredPathIsNotTheBootRedirect(t *testing.T) {
	for _, bad := range []string{"//evil.example", "https://evil.example/", "/a/../b"} {
		dir := t.TempDir()
		mustOK(t, os.MkdirAll(filepath.Join(dir, "windowstate.test"), 0o700))
		state, _ := json.Marshal(map[string]any{"entries": map[string]any{"windows": map[string]any{"main": map[string]any{"path": bad}}}})
		mustOK(t, os.WriteFile(filepath.Join(dir, "windowstate.test", "state.json"), state, 0o600))
		app, d := wsApp(t, desktop.Config{Title: "WS", RememberWindows: true}, dir, nil)
		if got := desktoptest.Run(t, app, d).BootRedirect(); got != "/" {
			t.Fatalf("stored path %q became %q", bad, got)
		}
	}
}

func TestWidgetHelperBuildsFloatingPanel(t *testing.T) {
	spec := desktop.Widget("/widget", 320, 200)
	s := spec.Style
	if spec.Path != "/widget" || spec.Width != 320 || spec.Height != 200 || s.Chrome != desktop.ChromeNone || !s.Panel || !s.Transparent || s.Resizable != nil {
		t.Fatalf("spec = %+v", spec)
	}
}

func TestWindowsOpenAppliesStyleObject(t *testing.T) {
	h, _ := chromeApp(t, desktop.Config{Title: "Style"})
	var opened struct{ ID string }
	h.Call("windows", "open", map[string]any{
		"path": "/two", "width": 260, "height": 140,
		"style": map[string]any{"chrome": "hiddenTitle", "float": true, "transparent": true, "resizable": false, "allSpaces": true, "x": 10, "y": 20},
	}).MustResult(t, &opened)
	calls := h.Shell.OpenWindowCalls()
	if opened.ID == "" || len(calls) != 1 {
		t.Fatalf("opened=%+v calls=%d", opened, len(calls))
	}
	got := calls[0].Spec
	s := got.Style
	if got.Width != 260 || got.Height != 140 || s.Chrome != desktop.ChromeHiddenTitle || !s.Float || !s.Transparent || !s.AllSpaces || s.Resizable == nil || *s.Resizable || s.X == nil || *s.X != 10 || s.Y == nil || *s.Y != 20 {
		t.Fatalf("spec = %+v", got)
	}
}

func TestWindowsOpenRefusesBadStyle(t *testing.T) {
	h, _ := chromeApp(t, desktop.Config{Title: "Style"})
	for _, style := range []any{
		map[string]any{"chrome": "frobnicate"}, map[string]any{"x": 5}, map[string]any{"y": 5},
		map[string]any{"x": 5, "y": 99999999}, "none",
	} {
		h.Call("windows", "open", map[string]any{"path": "/two", "style": style}).AssertCode(t, desktop.CodeInvalidInput)
	}
	if len(h.Shell.OpenWindowCalls()) != 0 {
		t.Fatal("refused style opened window")
	}
}

func TestConfigStyleFlowsToMainWindow(t *testing.T) {
	h, _ := chromeApp(t, desktop.Config{Title: "Styled", Style: desktop.WindowStyle{Chrome: desktop.ChromeHiddenTitle, Float: true}})
	if cfg, ok := h.Shell.Config(); !ok || cfg.Style.Chrome != desktop.ChromeHiddenTitle || !cfg.Style.Float {
		t.Fatalf("cfg = %+v, %v", cfg.Style, ok)
	}
}

func TestConfigWidgetsOpenAfterBoot(t *testing.T) {
	x, y := 8, 40
	h, _ := chromeApp(t, desktop.Config{
		Title: "Widgets",
		Widgets: []desktop.WindowSpec{
			desktop.Widget("/two", 320, 200),
			{Path: "/settings", Title: "Side", Width: 200, Height: 150, Style: desktop.WindowStyle{X: &x, Y: &y}},
		},
	})
	if len(h.Window("main").NavURLs()) == 0 {
		t.Fatal("main never received boot navigation")
	}
	h.Wait("widget windows", func() bool { return len(h.WindowIDs()) == 3 })
	calls := h.Shell.OpenWindowCalls()
	if len(calls) != 2 || calls[0].ID != "w2" || calls[1].ID != "w3" || calls[0].Spec.Style.Chrome != desktop.ChromeNone || !calls[0].Spec.Style.Panel || calls[0].URL != h.URL("/two") || calls[1].URL != h.URL("/settings") || calls[1].Spec.Style.X == nil || *calls[1].Spec.Style.X != 8 || calls[1].Spec.Style.Y == nil || *calls[1].Spec.Style.Y != 40 {
		t.Fatalf("widget calls = %+v", calls)
	}
}

func TestConfiguredWindowPathsUseOpenWindowGrammar(t *testing.T) {
	for _, path := range []string{"", "relative", "//other.test", "/two/../settings", "/two\n"} {
		for _, tc := range []struct {
			field string
			cfg   desktop.Config
		}{
			{"Config.Settings.Path", desktop.Config{ID: "bad.path.test", Settings: &desktop.WindowSpec{Path: path}}},
			{"Config.Widgets[1].Path", desktop.Config{ID: "bad.path.test", Widgets: []desktop.WindowSpec{{Path: "/one"}, {Path: path}}}},
		} {
			t.Run(tc.field+"/"+path, func(t *testing.T) {
				defer func() {
					if panicText, _ := recover().(string); !strings.Contains(panicText, tc.field) {
						t.Fatalf("New panic = %q, want %s", panicText, tc.field)
					}
				}()
				desktop.New(tc.cfg)
			})
		}
	}
}

func TestSidebarWidthUsesOneRangeDiagnostic(t *testing.T) {
	width := desktop.MaxSidebarWidth + 1
	want := fmt.Sprintf("sidebarWidth must be between 0 and %d", desktop.MaxSidebarWidth)
	h, d := chromeApp(t, desktop.Config{Title: "Chrome"})
	if got := h.Call("window", "setChrome", map[string]int{"sidebarWidth": width}).AssertCode(t, desktop.CodeInvalidInput).Message; got != want {
		t.Errorf("setChrome = %q, want %q", got, want)
	}
	if _, err := d.OpenWindow(desktop.WindowSpec{Path: "/two", SidebarWidth: width}); err == nil || err.(*desktop.Error).Code != desktop.CodeInvalidInput || err.(*desktop.Error).Message != want {
		t.Errorf("OpenWindow = %v", err)
	}
	defer func() {
		if msg, _ := recover().(string); !strings.Contains(msg, "Config.SidebarWidth") || !strings.Contains(msg, want) {
			t.Fatalf("New panic = %q", msg)
		}
	}()
	desktop.New(desktop.Config{ID: "bad.width.test", SidebarWidth: width})
}

func TestChromeConfigRoundTrip(t *testing.T) {
	h, d := chromeApp(t, desktop.Config{
		Title:        "Chrome",
		Style:        desktop.WindowStyle{Material: desktop.MaterialSidebar, Chrome: desktop.ChromeUnified, TrafficLightInset: &desktop.Inset{X: 12, Y: 8}},
		SidebarWidth: 220,
	})
	cfg, ok := h.Shell.Config()
	if !ok || cfg.Style.Material != desktop.MaterialSidebar || cfg.Style.Chrome != desktop.ChromeUnified || cfg.Style.TrafficLightInset == nil || *cfg.Style.TrafficLightInset != (desktop.Inset{X: 12, Y: 8}) || cfg.SidebarWidth != 220 || h.Shell.SidebarWidthOf("main") != 220 {
		t.Fatalf("main chrome = %+v (width %d)", cfg.Style, h.Shell.SidebarWidthOf("main"))
	}
	w, err := d.OpenWindow(desktop.WindowSpec{
		Path: "/two", Title: "Second", Width: 400, Height: 300, SidebarWidth: 180,
		Style: desktop.WindowStyle{Material: desktop.MaterialWindow, Chrome: desktop.ChromeUnified, TrafficLightInset: &desktop.Inset{X: 20, Y: 16}},
	})
	if err != nil {
		t.Fatal(err)
	}
	calls := h.Shell.OpenWindowCalls()
	if len(calls) != 1 || calls[0].Spec.Style.Material != desktop.MaterialWindow || calls[0].Spec.Style.Chrome != desktop.ChromeUnified || *calls[0].Spec.Style.TrafficLightInset != (desktop.Inset{X: 20, Y: 16}) || h.Shell.SidebarWidthOf(w.ID()) != 180 {
		t.Fatalf("secondary chrome = %+v", calls)
	}
}

func TestSetChromeValidation(t *testing.T) {
	h, _ := chromeApp(t, desktop.Config{Title: "Chrome"})
	for _, input := range []map[string]any{{"sidebarWidth": -1}, {"sidebarWidth": 5000}, {"sidebarWidth": "wide"}} {
		h.CallFrom("main", "window", "setChrome", input).AssertCode(t, desktop.CodeInvalidInput)
	}
	if h.Shell.SidebarWidthOf("main") != 0 {
		t.Fatal("refused setChrome changed width")
	}
	if res := h.CallFrom("main", "window", "setChrome", map[string]any{"sidebarWidth": 300}).AssertOK(t); string(res.Result) != "null" || h.Shell.SidebarWidthOf("main") != 300 {
		t.Fatalf("setChrome result=%s width=%d", res.Result, h.Shell.SidebarWidthOf("main"))
	}
	w2 := openPath(t, h, "/two")
	h.CallFrom(w2, "window", "setChrome", map[string]any{"sidebarWidth": 240}).AssertOK(t)
	if h.Shell.SidebarWidthOf("main") != 300 || h.Shell.SidebarWidthOf(w2) != 240 {
		t.Fatalf("widths main=%d w2=%d", h.Shell.SidebarWidthOf("main"), h.Shell.SidebarWidthOf(w2))
	}
}

func TestWindowFocusBlurEvents(t *testing.T) {
	h, _ := chromeApp(t, desktop.Config{Title: "Chrome"})
	w2 := openPath(t, h, "/two")
	h.FocusWindow("main")
	if string(h.WaitEvent("window_focus").Payload) != `{"id":"main"}` {
		t.Fatal("main window_focus mismatch")
	}
	h.FocusWindow(w2)
	h.Wait("w2 focus", func() bool { return len(eventsNamed(h.Events(), "window_focus")) >= 2 })
	got := eventsNamed(h.Window(w2).Events(), "window_focus")
	if len(got) < 2 || string(got[len(got)-1].Payload) != `{"id":"`+w2+`"}` {
		t.Fatalf("w2 window_focus = %+v", got)
	}
	h.BlurWindow(w2)
	if string(h.WaitEvent("window_blur").Payload) != `{"id":"`+w2+`"}` {
		t.Fatal("window_blur mismatch")
	}
}

func TestReduceTransparencyReachesPage(t *testing.T) {
	h, _ := chromeApp(t, desktop.Config{Title: "Chrome"})
	openPath(t, h, "/two")
	if h.Shell.Appearance().ReduceTransparency {
		t.Fatal("starts with Reduce Transparency on")
	}
	h.SetReduceTransparency(true)
	if string(h.WaitEvent("reduce_transparency").Payload) != `{"on":true}` || !h.Shell.Appearance().ReduceTransparency {
		t.Fatal("SetReduceTransparency(true) failed")
	}
	h.SetReduceTransparency(false)
	h.Wait("off event on w2", func() bool { return len(eventsNamed(h.Window("w2").Events(), "reduce_transparency")) >= 2 })
	for on, want := range map[bool]string{true: `reduceTransparency\":true`, false: `reduceTransparency\":false`} {
		if js := desktop.BootstrapJS("main", on); !strings.Contains(js, want) {
			t.Fatalf("BootstrapJS(%v) = %s", on, js)
		}
	}
}

func TestNewRefusesBadChrome(t *testing.T) {
	neg := -3
	for _, tc := range []struct {
		name string
		cfg  desktop.Config
		want string
	}{
		{"unknown material", desktop.Config{ID: "chrome.bad.test", Style: desktop.WindowStyle{Material: "frosted"}}, "Material"},
		{"negative inset x", desktop.Config{ID: "chrome.bad.test", Style: desktop.WindowStyle{TrafficLightInset: &desktop.Inset{X: neg, Y: 4}}}, "TrafficLightInset"},
		{"negative inset y", desktop.Config{ID: "chrome.bad.test", Style: desktop.WindowStyle{TrafficLightInset: &desktop.Inset{X: 4, Y: neg}}}, "TrafficLightInset"},
		{"sidebar width negative", desktop.Config{ID: "chrome.bad.test", SidebarWidth: -1}, "SidebarWidth"},
		{"sidebar width over cap", desktop.Config{ID: "chrome.bad.test", SidebarWidth: 4097}, "SidebarWidth"},
		{"bad widget style", desktop.Config{ID: "chrome.bad.test", Widgets: []desktop.WindowSpec{{Path: "/two", Style: desktop.WindowStyle{Material: "frosted"}}}}, "Material"},
		{"bad settings style", desktop.Config{ID: "chrome.bad.test", Settings: &desktop.WindowSpec{Path: "/settings", Style: desktop.WindowStyle{TrafficLightInset: &desktop.Inset{X: neg}}}}, "TrafficLightInset"},
	} {
		func() {
			defer func() {
				if msg, _ := recover().(string); !strings.Contains(msg, tc.want) || !strings.Contains(msg, "desktop:") {
					t.Fatalf("%s: panic = %q", tc.name, msg)
				}
			}()
			desktop.New(tc.cfg)
		}()
	}
	desktop.New(desktop.Config{ID: "chrome.ok.test", SidebarWidth: 4096, Shell: desktoptest.NewShell()})
	desktop.New(desktop.Config{ID: "chrome.ok.test", SidebarWidth: 0, Shell: desktoptest.NewShell()})
}

func TestOpenWindowRefusesBadStyle(t *testing.T) {
	h, d := chromeApp(t, desktop.Config{Title: "Chrome"})
	if _, err := d.OpenWindow(desktop.WindowSpec{Path: "/two", Style: desktop.WindowStyle{Material: "frosted"}}); err == nil || err.(*desktop.Error).Code != desktop.CodeInvalidInput || len(h.Shell.OpenWindowCalls()) != 0 {
		t.Fatalf("OpenWindow = %v calls=%d", err, len(h.Shell.OpenWindowCalls()))
	}
}

func mustOK(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
