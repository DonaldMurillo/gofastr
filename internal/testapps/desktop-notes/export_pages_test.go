package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/battery/desktop"
)

func TestExportIncludesEveryOwnedNote(t *testing.T) {
	harness := newHarness(t)
	for index := 0; index < 1001; index++ {
		createNote(t, harness, fmt.Sprintf("Note %04d", index), "body")
	}
	target := filepath.Join(t.TempDir(), "notes.md")
	harness.Shell.SetSaveFile(target, nil)
	harness.ClickMenu("File", "Export all…")
	harness.WaitEvent("notes_exported")
	data, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if count := strings.Count(string(data), "# Note "); count != 1001 {
		t.Fatalf("export contains %d notes, want 1001", count)
	}
	for index := 0; index < 1001; index++ {
		if title := fmt.Sprintf("# Note %04d\n", index); strings.Count(string(data), title) != 1 {
			t.Errorf("export must contain %q exactly once", title)
		}
	}
}

// TestSettingsFormShapedSaveRoundTrips drives the preferences route the
// way the rendered form does: the runtime serializes the
// hidden/checkbox pair and the number inputs as STRINGS ("true",
// "false", ""), and the route accepts exactly those spellings. Both
// bool directions persist, the re-rendered form reflects the value,
// and a blank string field is a real empty value.
func TestSettingsFormShapedSaveRoundTrips(t *testing.T) {
	h := newHarness(t)

	// Off: the string "false" persists and the form reflects it.
	res := h.Post("/__gofastr/desktop/preferences", map[string]any{
		"notify_on_save": "false",
		"export_folder":  "/tmp/exports",
	})
	if res.Status != http.StatusOK {
		t.Fatalf("form save off = %d %s", res.Status, res.Body)
	}
	if h.Battery.Preferences().Bool("notify_on_save") {
		t.Fatal(`notify_on_save="false" did not persist`)
	}
	if got := h.Battery.Preferences().String("export_folder"); got != "/tmp/exports" {
		t.Fatalf("export_folder = %q, want /tmp/exports", got)
	}
	form := h.Get("/settings").AssertStatus(t, http.StatusOK).Body
	if strings.Contains(inputTag(form, "f-notify_on_save"), "checked") {
		t.Fatal("form still renders the box checked after saving false")
	}

	// On again: the string "true".
	res = h.Post("/__gofastr/desktop/preferences", map[string]any{
		"notify_on_save": "true",
		"export_folder":  "",
	})
	if res.Status != http.StatusOK {
		t.Fatalf("form save on = %d %s", res.Status, res.Body)
	}
	if !h.Battery.Preferences().Bool("notify_on_save") {
		t.Fatal(`notify_on_save="true" did not persist`)
	}
	if got := h.Battery.Preferences().String("export_folder"); got != "" {
		t.Fatalf("export_folder = %q, want empty", got)
	}
	form = h.Get("/settings").AssertStatus(t, http.StatusOK).Body
	if !strings.Contains(inputTag(form, "f-notify_on_save"), `checked=""`) {
		t.Fatal("form does not render the box checked after saving true")
	}

	// A value the form could not have produced is a field error, so
	// this test cannot pass by accident of a laxer validator.
	res = h.Post("/__gofastr/desktop/preferences", map[string]any{"notify_on_save": "on"})
	if res.Status != http.StatusBadRequest {
		t.Fatalf(`notify_on_save="on" = %d, want 400`, res.Status)
	}
	var env struct {
		Fields map[string][]string `json:"fields"`
	}
	if err := json.Unmarshal([]byte(res.Body), &env); err != nil {
		t.Fatal(err)
	}
	if _, ok := env.Fields["notify_on_save"]; !ok {
		t.Fatalf("envelope fields = %v, want notify_on_save", env.Fields)
	}
}

// inputTag returns the whole <input ...> tag carrying id, so an
// attribute check sees every attribute: they render sorted, and
// "checked" comes before "id".
func inputTag(body, id string) string {
	i := strings.Index(body, `id="`+id+`"`)
	if i < 0 {
		return ""
	}
	start := strings.LastIndex(body[:i], "<")
	end := strings.Index(body[i:], ">")
	if start < 0 || end < 0 {
		return ""
	}
	return body[start : i+end+1]
}

// The floating Quick note widget through the harness: the tray row
// opens it with the widget style, the screen renders design-system
// markup only (drag handle, close button, the same entity form), and
// the page's windows.close drops it.

func TestQuickNoteWidgetOpensFromTrayRow(t *testing.T) {
	h := newHarness(t)

	h.ClickTray("Quick note…")
	h.Wait("the widget window", func() bool { return len(h.Shell.OpenWindowCalls()) == 1 })
	calls := h.Shell.OpenWindowCalls()
	spec := calls[0].Spec
	if calls[0].ID != "w2" {
		t.Fatalf("widget id = %q, want w2 (the normal id rule)", calls[0].ID)
	}
	if spec.Path != "/widget" || calls[0].URL != h.URL("/widget") {
		t.Fatalf("widget path/url = %q / %q", spec.Path, calls[0].URL)
	}
	if spec.Width != 320 || spec.Height != 280 {
		t.Fatalf("widget size = %dx%d, want 320x280", spec.Width, spec.Height)
	}
	s := spec.Style
	if s.Chrome != desktop.ChromeNone || !s.Panel || !s.Transparent {
		t.Fatalf("widget style = %+v, want borderless non-activating transparent panel", s)
	}

	// The widget's screen is design-system components: the drag handle
	// attribute, the close hook, and the entity form with its reset.
	page := h.Get("/widget").AssertStatus(t, http.StatusOK)
	for _, want := range []string{
		"Quick note",
		`data-cui-window-drag`,
		`data-notes-widget-close`,
		`data-cui-rpc="/api/notes"`,
		`data-cui-rpc-reset`,
		`id="widget-note-title"`,
		`Add note`,
	} {
		page.AssertContains(t, want)
	}

	// A second activation focuses the open widget, it does not stack.
	h.ClickTray("Quick note…")
	h.Wait("the focus", func() bool { return h.Window("w2").Focuses() == 1 })
	if n := len(h.Shell.OpenWindowCalls()); n != 1 {
		t.Fatalf("OpenWindow calls after a second tray click = %d, want 1 (focus)", n)
	}
}

func TestQuickNoteWidgetFormCreatesANote(t *testing.T) {
	h := newHarness(t)
	h.ClickTray("Quick note…")
	h.Wait("the widget window", func() bool { return len(h.Shell.OpenWindowCalls()) == 1 })

	// The exact request the widget's form intercept sends.
	id := createNote(t, h, "From the widget", "")
	if id == "" {
		t.Fatal("createNote returned no id")
	}
	h.Get("/").AssertStatus(t, http.StatusOK).AssertContains(t, "From the widget")
	h.Get("/notes/"+id).AssertStatus(t, http.StatusOK).AssertContains(t, "<title>From the widget")
}

func TestQuickNoteWidgetClosesThroughThePage(t *testing.T) {
	h := newHarness(t)
	h.ClickTray("Quick note…")
	h.Wait("the widget window", func() bool { return len(h.WindowIDs()) == 2 })

	// windows.close with the widget's own id, the way the Close button
	// drives it.
	h.Call("windows", "close", map[string]any{"id": "w2"}).AssertOK(t)
	if ids := h.WindowIDs(); len(ids) != 1 {
		t.Fatalf("windows after the page close = %v, want main only", ids)
	}
	if !h.Window("w2").Closed() {
		t.Fatal("the widget's fake window was not closed")
	}

	// The path is free again: the tray row reopens a fresh widget.
	h.ClickTray("Quick note…")
	h.Wait("the reopened widget", func() bool { return len(h.Shell.OpenWindowCalls()) == 2 })
}
