package desktop_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/desktop"
	"github.com/DonaldMurillo/gofastr/battery/desktop/appstate"
	"github.com/DonaldMurillo/gofastr/battery/desktop/desktoptest"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
)

func TestStringRoutesRefuseLineBreaks(t *testing.T) {
	app, battery := prefsApp(t)
	harness := desktoptest.Run(t, app, battery)
	for _, text := range []string{"one\ntwo", "three\rfour", "five\r\nsix"} {
		values := map[string]any{"export_folder": text, "work_minutes": 40}
		result := harness.Call("preferences", "set", map[string]any{"values": values})
		result.AssertCode(t, desktop.CodeInvalidInput)
		if !strings.Contains(result.Message, "export_folder") {
			t.Errorf("bridge refusal lost the field key: %s", result.Message)
		}
		response := harness.Post("/__gofastr/desktop/preferences", values)
		response.AssertStatus(t, http.StatusBadRequest)
		var envelope struct{ Fields map[string][]string }
		if err := json.Unmarshal([]byte(response.Body), &envelope); err != nil || len(envelope.Fields["export_folder"]) == 0 {
			t.Errorf("form lost the field error: %s (%v)", response.Body, err)
		}
		if battery.Preferences().String("export_folder") != "" || battery.Preferences().Int("work_minutes") != 25 {
			t.Error("a refused request changed preferences")
		}
	}
}

func TestLegacyStringFormSave(t *testing.T) {
	for name, legacy := range map[string]string{"lf": "north\nsouth", "cr": "east\rwest", "crlf": "up\r\ndown"} {
		t.Run(name, func(t *testing.T) { legacyStringFormSave(t, name, legacy) })
	}
}

// legacyStringFormSave loads a stored preference holding legacy line
// breaks, saves an unrelated field through the settings form, then
// edits the legacy field, and checks the stored value never changes:
// not by the save, not by the refused edit, and not on disk.
func legacyStringFormSave(t *testing.T, name, legacy string) {
	statePath := seedLegacyPreferences(t, legacy)
	app, battery := prefsApp(t)
	harness := desktoptest.Run(t, app, battery)
	if battery.Preferences().String("export_folder") != legacy {
		t.Fatal("legacy fixture did not load unchanged")
	}
	ctx := chromedptest.Context(t)
	displayed := saveUnrelatedPreference(t, ctx, harness)
	if displayed != strings.NewReplacer("\r", "", "\n", "").Replace(legacy) {
		t.Fatalf("browser sanitization = %q", displayed)
	}
	harness.Wait("the unrelated preference to save", func() bool { return battery.Preferences().Int("work_minutes") == 40 })
	if battery.Preferences().String("export_folder") != legacy {
		t.Fatal("saving another field silently stripped legacy line breaks")
	}
	message, screenshot := editLegacyPreference(t, ctx)
	if message == "" || battery.Preferences().String("export_folder") != legacy || battery.Preferences().Int("work_minutes") != 40 {
		t.Fatalf("legacy edit did not fail atomically with a field error: %q", message)
	}
	writePreferencesShot(t, name, screenshot)
	if err := harness.Quit(); err != nil {
		t.Fatal(err)
	}
	var saved map[string]any
	if _, err := appstate.Open(statePath, nil).Get("settings", &saved); err != nil || saved["export_folder"] != legacy || saved["work_minutes"] != float64(40) {
		t.Fatalf("legacy value changed on disk: %+v (%v)", saved, err)
	}
}

// seedLegacyPreferences points the desktop data dir at a temp dir and
// writes settings whose export_folder holds legacy, returning the state
// file's path.
func seedLegacyPreferences(t *testing.T, legacy string) string {
	t.Helper()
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
	return statePath
}

// saveUnrelatedPreference opens the settings form signed in, reads the
// export_folder value it shows, and submits work_minutes 40.
func saveUnrelatedPreference(t *testing.T, ctx context.Context, harness *desktoptest.Harness) string {
	t.Helper()
	cookie := harness.SessionCookie()
	var displayed string
	if err := chromedp.Do(ctx,
		chromedptest.Send(network.SetCookie, network.SetCookieParams{Name: cookie.Name, Value: cookie.Value, URL: harness.URL("/"), HTTPOnly: new(true)}),
		chromedp.Navigate(harness.URL("/settings")),
		chromedp.WaitVisible(`#f-export_folder`),
		chromedptest.Into(&displayed, chromedp.Value(`#f-export_folder`)),
		chromedp.SetValue(`#f-work_minutes`, "40"),
		chromedp.Click(`form button[type="submit"]`),
	); err != nil {
		t.Fatal(err)
	}
	return displayed
}

// editLegacyPreference submits a replacement export_folder with
// work_minutes 55, waits for the field to be marked invalid, and
// returns its error message and a screenshot.
func editLegacyPreference(t *testing.T, ctx context.Context) (string, []byte) {
	t.Helper()
	var message string
	var screenshot []byte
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
	return message, screenshot
}

// writePreferencesShot writes screenshot as preferences-<name>.png to
// GOFASTR_TEST_ARTIFACT_DIR, or to a temp dir when it is unset.
func writePreferencesShot(t *testing.T, name string, screenshot []byte) {
	t.Helper()
	artifactDir := t.TempDir()
	if configured := os.Getenv("GOFASTR_TEST_ARTIFACT_DIR"); configured != "" {
		artifactDir = configured
	}
	if err := os.WriteFile(filepath.Join(artifactDir, fmt.Sprintf("preferences-%s.png", name)), screenshot, 0o600); err != nil {
		t.Fatal(err)
	}
}
