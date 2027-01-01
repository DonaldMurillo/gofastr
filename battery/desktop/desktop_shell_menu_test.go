package desktop

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/desktop/internal/update"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

func TestDefaultShellUnsupportedNamesPlatform(t *testing.T) {
	s := NewUnsupportedShell()
	err := s.Run(context.Background(), WindowConfig{}, func(Window) {})
	assertErrCode(t, err, CodeUnsupported)
	if !strings.Contains(err.Error(), runtime.GOOS) || !strings.Contains(err.Error(), runtime.GOARCH) {
		t.Fatalf("error must name GOOS/GOARCH: %v", err)
	}
	s.Quit()
	mainer, ok := s.(interface{ Main(func()) error })
	if !ok {
		t.Fatal("default shell missing Main")
	}
	ran := false
	if err := mainer.Main(func() { ran = true }); err != nil || !ran {
		t.Fatalf("Main: ran=%v err=%v", ran, err)
	}
	ctx := context.Background()
	if _, err := s.Clipboard().ReadText(ctx); err == nil {
		t.Fatal("clipboard read must be unsupported")
	}
	if _, err := s.Dialogs().OpenFile(ctx, OpenOptions{}); err == nil {
		t.Fatal("dialog must be unsupported")
	}
	if err := s.Notifier().Show(ctx, Notification{Title: "x"}); err == nil {
		t.Fatal("notify must be unsupported")
	}
	if _, err := s.Prompt(ctx, PermissionRequest{}); err == nil {
		t.Fatal("prompt must be unsupported")
	}
}

func TestDefaultShellHasNoFileManager(t *testing.T) {
	fm := NewUnsupportedShell().FileManager()
	for name, show := range map[string]func(context.Context, string) error{"Reveal": fm.Reveal, "ShowFolder": fm.ShowFolder} {
		err := show(context.Background(), t.TempDir())
		if de, ok := err.(*Error); !ok || de.Code != CodeUnsupported || !strings.Contains(de.Message, runtime.GOOS) {
			t.Fatalf("%s = %v", name, err)
		}
	}
}

func TestErrSentinels(t *testing.T) {
	if ErrUnsupported.Code != CodeUnsupported || ErrCancelled.Code != CodeCancelled || !strings.Contains(ErrUnsupported.Error(), "desktop:") {
		t.Fatalf("sentinels invalid: %v %v", ErrUnsupported, ErrCancelled)
	}
}

func TestNewWithoutShellPicksUnsupported(t *testing.T) {
	err := New(Config{ID: "dev.gofastr.shell-default"}).Shell().SetTrayTitle("x")
	if de, ok := err.(*Error); !ok || de.Code != CodeUnsupported || !strings.Contains(de.Message, "GOOS="+runtime.GOOS) {
		t.Fatalf("SetTrayTitle on default shell = %v", err)
	}
}

func frShellCtx() context.Context {
	cat := i18n.NewMapCatalog()
	for k, v := range map[string]string{
		"desktop.menu_about":           "À propos de {{app}}",
		"desktop.menu_settings":        "Réglages…",
		"desktop.menu_quit":            "Quitter {{app}}",
		"desktop.menu_show":            "Afficher {{app}}",
		"desktop.menu_edit":            "Édition",
		"desktop.menu_undo":            "Annuler",
		"desktop.menu_select_all":      "Tout sélectionner",
		"desktop.permission_asks":      "{{capability}}.{{method}} demande la permission {{permission}}",
		"desktop.permission_allow":     "Autoriser",
		"desktop.permission_deny":      "Refuser",
		"desktop.permission_once":      "Autoriser une fois",
		"desktop.permission_title":     "Permission requise",
		"desktop.permission_use":       "Autoriser cette application à utiliser {{capability}}.",
		"desktop.permission_choose":    "Choisissez.",
		"desktop.settings_title":       "Réglages",
		"desktop.settings_description": "Préférences de cette installation",
	} {
		cat.Set("fr", k, i18n.Message{Text: v})
	}
	return i18n.WithContext(i18n.WithTranslator(context.Background(), i18n.NewTranslator(cat, "en")), i18n.Locale{Tag: "fr"})
}

func TestPlanMenuBarSpeaksLocale(t *testing.T) {
	m := &Menu{Items: []MenuItem{{Title: testPhrase("Fichier"), Children: []MenuItem{{Role: RoleQuit}, {Role: RoleShow}}}}}
	plans, _ := PlanMenuBar(frShellCtx(), "Notes", m, true)
	app, file, edit := plans[0], plans[1], plans[len(plans)-1]
	if app.Items[0].Title != "À propos de Notes" || app.Items[1].Title != "Réglages…" || app.Items[3].Title != "Quitter Notes" {
		t.Errorf("app menu = %+v", app.Items)
	}
	if file.Items[0].Title != "Quitter Notes" || file.Items[1].Title != "Afficher Notes" {
		t.Errorf("role rows = %q, %q", file.Items[0].Title, file.Items[1].Title)
	}
	if edit.Title != "Édition" || edit.Items[0].Title != "Annuler" || edit.Items[len(edit.Items)-1].Title != "Tout sélectionner" {
		t.Errorf("Edit menu = %q / %q / %q", edit.Title, edit.Items[0].Title, edit.Items[len(edit.Items)-1].Title)
	}
	if editMenuRows[0].Title != "" {
		t.Errorf("editMenuRows mutated: %q", editMenuRows[0].Title)
	}
}

func TestPlanEnglishIgnoresDefault(t *testing.T) {
	cat := i18n.NewMapCatalog()
	cat.Set("fr", "desktop.menu_quit", i18n.Message{Text: "Quitter {{app}}"})
	prev := i18n.Default()
	i18n.SetDefault(i18n.NewTranslator(cat, "fr"))
	t.Cleanup(func() { i18n.SetDefault(prev) })
	plans, ids := PlanMenuBar(frShellCtx(), "Notes", nil, false)
	if got := plans[0].Items[len(plans[0].Items)-1].English; got != "Quit Notes" {
		t.Errorf("Quit English = %q", got)
	}
	if tray := PlanTrayMenu(frShellCtx(), &Tray{Menu: &Menu{Items: []MenuItem{{Role: RoleQuit}}}}, "Notes", &ids); len(tray) != 1 || tray[0].English != "Quit Notes" {
		t.Errorf("tray Quit English = %+v", tray)
	}
}

func TestPlanKeepsEnglishNames(t *testing.T) {
	file := testPhrase("File")
	cat := i18n.NewMapCatalog()
	cat.Set("fr", "desktop.menu_quit", i18n.Message{Text: "Quitter {{app}}"})
	cat.Set("fr", file.Key(), i18n.Message{Text: "Fichier"})
	ctx := i18n.WithContext(i18n.WithTranslator(context.Background(), i18n.NewTranslator(cat, "en")), i18n.Locale{Tag: "fr"})
	m := &Menu{Items: []MenuItem{{Title: file, Children: []MenuItem{{Title: file, Navigate: "/f"}, {Role: RoleQuit}}}}}
	plans, ids := PlanMenuBar(ctx, "Notes", m, false)
	if plans[1].Title != "Fichier" || plans[1].English != "File" {
		t.Errorf("menu = %q / %q", plans[1].Title, plans[1].English)
	}
	rows := plans[1].Items
	if rows[0].Title != "Fichier" || rows[0].English != "File" || rows[1].Title != "Quitter Notes" || rows[1].English != "Quit Notes" || plans[0].Items[len(plans[0].Items)-1].English != "Quit Notes" {
		t.Errorf("rows = %+v", rows)
	}
	tray := PlanTrayMenu(ctx, &Tray{Menu: &Menu{Items: []MenuItem{{Title: file, Navigate: "/t"}}}}, "Notes", &ids)
	if tray[0].Title != "Fichier" || tray[0].English != "File" || len(ids) != 2 || tray[0].Tag != 1 {
		t.Errorf("tray = %+v ids=%v", tray, ids)
	}
}

func TestShellContextPicksPreferredLanguage(t *testing.T) {
	cat := i18n.NewMapCatalog()
	cat.Set("fr", "k.k", i18n.Message{Text: "v"})
	cat.Set("de", "k.k", i18n.Message{Text: "v"})
	prev := i18n.Default()
	i18n.SetDefault(i18n.NewTranslator(cat, "en"))
	t.Cleanup(func() { i18n.SetDefault(prev) })
	t.Setenv("LANGUAGE", "")
	t.Setenv("LC_ALL", "de_DE.UTF-8")
	if got := i18n.FromContext(ShellContext(context.Background(), []string{"pt-BR", "fr-CA"})).Tag; got != "fr" {
		t.Errorf("preferred = %q, want fr", got)
	}
	if got := i18n.FromContext(ShellContext(context.Background(), []string{"pt-BR"})).Tag; got != "de" {
		t.Errorf("fallback = %q, want de", got)
	}
}

func TestPromptTextSpeaksLocale(t *testing.T) {
	w := PromptText(frShellCtx(), PermissionRequest{Capability: "fs", Method: "read", Permission: "fs.read"})
	if w.Message != "fs.read demande la permission fs.read" || w.Allow != "Autoriser" || w.AllowOnce != "Autoriser une fois" ||
		w.Deny != "Refuser" || w.Title != "Permission requise" || w.Use != "Autoriser cette application à utiliser fs." {
		t.Errorf("PromptText = %+v", w)
	}
}

func TestSettingsTitleSpeaksLocale(t *testing.T) {
	_, shell := newTestBattery(t)
	b := New(Config{ID: "settings.example.app", Title: "Notes", Shell: shell, Logger: testLogger(t), Settings: &WindowSpec{Path: "/settings"}})
	b.grants = newMemGrantStore()
	markReadyForWindows(b, &fakeWindow{id: "main"})
	if _, err := b.OpenSettings(frShellCtx()); err != nil {
		t.Fatal(err)
	}
	if got := shell.openWindowCallsList()[0].spec.Title; got != "Réglages" {
		t.Errorf("settings window title = %q", got)
	}
	s := &preferencesScreen{b: b}
	if s.ScreenTitle(frShellCtx()) != "Réglages" || s.ScreenDescription(frShellCtx()) != "Préférences de cette installation" {
		t.Errorf("screen title/desc = %q / %q", s.ScreenTitle(frShellCtx()), s.ScreenDescription(frShellCtx()))
	}
}

func TestHiddenWindowHasShowMenu(t *testing.T) {
	for _, menu := range []*Menu{nil, {Items: []MenuItem{{Role: RoleQuit}}}, {Items: []MenuItem{{Role: RoleShow}}}} {
		var actions []string
		shows := 0
		for _, row := range PlanTrayMenu(context.Background(), &Tray{Menu: menu, CloseHidesWindow: true}, "Notes", &actions) {
			if row.Role == RoleShow {
				shows++
			}
		}
		if shows != 1 {
			t.Errorf("menu %+v has %d Show rows, want 1", menu, shows)
		}
	}
}

func TestMenuValidationCases(t *testing.T) {
	for _, tc := range []struct {
		name string
		menu *Menu
		want string
	}{
		{"both navigate and handler", &Menu{Items: []MenuItem{{Title: testPhrase("x"), Navigate: "/a", Handler: func(context.Context) error { return nil }}}}, "both Navigate and Handler"},
		{"navigate with scheme", &Menu{Items: []MenuItem{{Title: testPhrase("x"), Navigate: "https://evil.example"}}}, "Navigate"},
		{"navigate with dotdot", &Menu{Items: []MenuItem{{Title: testPhrase("x"), Navigate: "/a/../../etc"}}}, "Navigate"},
		{"navigate protocol-relative", &Menu{Items: []MenuItem{{Title: testPhrase("x"), Navigate: "//host/path"}}}, "Navigate"},
		{"unknown role", &Menu{Items: []MenuItem{{Title: testPhrase("x"), Role: "explody"}}}, "unknown role"},
		{"separator with navigate", &Menu{Items: []MenuItem{{Role: RoleSeparator, Navigate: "/a"}}}, "separator"},
		{"bad accelerator", &Menu{Items: []MenuItem{{Title: testPhrase("x"), Key: "cmd+n!", Navigate: "/a"}}}, "Key"},
		{"duplicate ids", &Menu{Items: []MenuItem{{ID: "same", Title: testPhrase("a"), Navigate: "/a"}, {ID: "same", Title: testPhrase("b"), Navigate: "/b"}}}, "duplicate menu item id"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := validateMenu(tc.menu); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("validateMenu = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestMenuValidationAcceptsValidTreeAndAssignsIDs(t *testing.T) {
	m := &Menu{Items: []MenuItem{{Title: testPhrase("File"), Children: []MenuItem{
		{Title: testPhrase("New"), Navigate: "/new", Key: "cmd+n"},
		{ID: "custom", Title: testPhrase("Open"), Navigate: "/open"},
		{Role: RoleSeparator},
		{Title: testPhrase("Quit"), Role: RoleQuit},
	}}}}
	out, err := validateMenu(m)
	if err != nil {
		t.Fatal(err)
	}
	if out.Items[0].Children[0].ID != "m2" || out.Items[0].Children[1].ID != "custom" || m.Items[0].Children[0].ID != "" {
		t.Fatalf("ids = (%q, %q) orig=%q", out.Items[0].Children[0].ID, out.Items[0].Children[1].ID, m.Items[0].Children[0].ID)
	}
}

func TestNewPanicsOnInvalidMenuNavigate(t *testing.T) {
	assertPanicsWith(t, func() {
		New(Config{ID: "x.example.app", Menu: &Menu{Items: []MenuItem{{Title: testPhrase("bad"), Navigate: "https://evil.example"}}}})
	}, "Navigate")
}

func TestMenuNavigateDispatchEmitsExactEval(t *testing.T) {
	b, _ := newTestBattery(t)
	win := &fakeWindow{}
	b.windowMu.Lock()
	b.window, b.addr = win, "127.0.0.1:8123"
	b.windowMu.Unlock()
	b.menu = &Menu{Items: []MenuItem{{ID: "m1", Title: testPhrase("Go"), Navigate: "/x"}}}
	b.dispatchMenu("m1")
	if evals := win.evals(); len(evals) != 1 || evals[0] != `if (location.origin === "http://127.0.0.1:8123") { window.__gofastr.navigate("/x") }` {
		t.Fatalf("evals = %v", evals)
	}
	if win.focusCount() != 1 {
		t.Fatal("a Navigate row did not show the window its page opens in")
	}
}

func TestMenuHandlerRunsAsyncAndErrorsAreLoggedWithID(t *testing.T) {
	cl := &swapLogCapture{}
	b, _ := newTestBattery(t)
	b.logger = slog.New(cl)
	errCh := make(chan error, 1)
	b.menu = &Menu{Items: []MenuItem{{ID: "boomitem", Title: testPhrase("Boom"), Handler: func(context.Context) error {
		errCh <- errors.New("handler blew up")
		return errors.New("handler blew up")
	}}}}
	b.dispatchMenu("boomitem")
	select {
	case <-errCh:
	case <-time.After(2 * time.Second):
		t.Fatal("handler never ran")
	}
	waitFor(t, "handler error logged", func() bool {
		return strings.Contains(cl.text(), "boomitem") && strings.Contains(cl.text(), "handler blew up")
	})
}

func TestMainMenuDispatchDoesNotWaitForTheHandler(t *testing.T) {
	b, _ := newTestBattery(t)
	release := make(chan struct{})
	defer close(release)
	b.menu = &Menu{Items: []MenuItem{{ID: "slow", Title: testPhrase("Slow"), Handler: func(context.Context) error { <-release; return nil }}}}
	done := make(chan struct{})
	go func() { b.dispatchMenu("slow"); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("dispatchMenu blocked on handler")
	}
}

func TestMenuUnknownIDLoggedWarn(t *testing.T) {
	cl := &swapLogCapture{}
	b, _ := newTestBattery(t)
	b.logger = slog.New(cl)
	b.dispatchMenu("nonexistent")
	if !strings.Contains(cl.text(), "nonexistent") {
		t.Fatalf("unknown id not logged: %q", cl.text())
	}
}

func TestMenuNavigateWithoutWindowLogged(t *testing.T) {
	cl := &swapLogCapture{}
	b, _ := newTestBattery(t)
	b.logger = slog.New(cl)
	b.menu = &Menu{Items: []MenuItem{{ID: "m1", Navigate: "/x"}}}
	b.dispatchMenu("m1")
	if !strings.Contains(cl.text(), "window") {
		t.Fatalf("missing-window warn not logged: %q", cl.text())
	}
}

func TestTrayMenuHandlerCompletionIsSynchronous(t *testing.T) {
	b, _ := newTestBattery(t)
	started, release, returned := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	defer unblock()
	b.menu = &Menu{Items: []MenuItem{{ID: "blocked", Handler: func(ctx context.Context) error {
		if _, ok := ctx.Deadline(); !ok {
			t.Error("tray handler has no deadline")
		}
		close(started)
		<-release
		return nil
	}}}}
	go func() { b.dispatchTrayMenu("blocked"); close(returned) }()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("handler did not start")
	}
	select {
	case <-returned:
		unblock()
		t.Fatal("tray dispatch detached its handler")
	case <-time.After(50 * time.Millisecond):
	}
	unblock()
	select {
	case <-returned:
	case <-time.After(2 * time.Second):
		t.Fatal("dispatch did not finish with handler")
	}
}

func TestTrayMenuHandlerPanicIsContained(t *testing.T) {
	cl := &swapLogCapture{}
	b, _ := newTestBattery(t)
	b.logger = slog.New(cl)
	b.menu = &Menu{Items: []MenuItem{{ID: "panic-tray", Handler: func(context.Context) error { panic("fixture") }}}}
	b.dispatchTrayMenu("panic-tray")
	if !strings.Contains(cl.text(), "menu handler panicked") {
		t.Fatal("tray handler panic not reported")
	}
}

func TestMenuKeyNeedsCommandModifier(t *testing.T) {
	for _, key := range []string{"n", "N", "5", "shift+n", "hyper+n", "cmd", "cmd+shift", "f5", "cmd+n+x"} {
		if _, err := validateMenu(&Menu{Items: []MenuItem{{Title: testPhrase("x"), Key: key, Navigate: "/a"}}}); err == nil || !strings.Contains(err.Error(), "modifier") {
			t.Errorf("Key %q: err = %v", key, err)
		}
	}
	for _, key := range []string{"cmd+n", "CTRL+Shift+T", "alt+5", "command+option+k", "meta+f5", "control+opt+x"} {
		if _, err := validateMenu(&Menu{Items: []MenuItem{{Title: testPhrase("x"), Key: key, Navigate: "/a"}}}); err != nil {
			t.Errorf("Key %q refused: %v", key, err)
		}
	}
}

func TestKeyEquivalentSplitting(t *testing.T) {
	for _, tc := range []struct {
		key, eq string
		mask    uintptr
	}{
		{"", "", 0}, {"n", "n", 0}, {"cmd+n", "n", nsModifierCommand},
		{"cmd+shift+t", "t", nsModifierCommand | nsModifierShift},
		{"ctrl+shift+t", "t", nsModifierControl | nsModifierShift},
		{"alt+option+o", "o", nsModifierOption}, {"opt+q", "q", nsModifierOption}, {"CMD+N", "n", nsModifierCommand},
		{"cmd+ctrl+alt+shift+x", "x", nsModifierCommand | nsModifierControl | nsModifierOption | nsModifierShift},
	} {
		if eq, mask := keyEquivalent(tc.key); eq != tc.eq || mask != tc.mask {
			t.Errorf("keyEquivalent(%q) = (%q, %#x), want (%q, %#x)", tc.key, eq, mask, tc.eq, tc.mask)
		}
	}
}

func TestPlanMenuBarSynthesizesAppAndEditMenus(t *testing.T) {
	plans, actions := PlanMenuBar(context.Background(), "Notes", nil, false)
	if len(actions) != 0 || len(plans) != 2 || plans[0].Title != "Notes" || plans[1].Title != "Edit" {
		t.Fatalf("plans=%+v actions=%v", plans, actions)
	}
	wantApp := []MenuItemPlan{
		{Title: "About Notes", English: "About Notes", Role: RoleAbout},
		{Sep: true},
		{Title: "Quit Notes", English: "Quit Notes", Role: RoleQuit, Key: "q", Mask: nsModifierCommand},
	}
	if !reflect.DeepEqual(plans[0].Items, wantApp) {
		t.Fatalf("app items = %+v", plans[0].Items)
	}
	var labels []string
	for _, r := range plans[1].Items {
		if r.Role != "" || r.Action {
			t.Fatalf("edit row %+v must be plain first-responder", r)
		}
		if !r.Sep {
			labels = append(labels, r.Title)
		}
	}
	if !slices.Equal(labels, []string{"Undo", "Redo", "Cut", "Copy", "Paste", "Select All"}) {
		t.Fatalf("edit labels = %v", labels)
	}
}

func TestPlanMacMenuBarAddsStandardRows(t *testing.T) {
	shape := func(rows []MenuItemPlan) (out []string) {
		for _, r := range rows {
			out = append(out, fmt.Sprintf("%s|%s|%#x|%s%s", r.English, r.Key, r.Mask, r.FirstResponder, r.Role))
		}
		return out
	}
	plans, _ := PlanMacMenuBar(frShellCtx(), "Notes", nil, false)
	if len(plans) != 3 || plans[2].English != "Window" {
		t.Fatalf("plans = %+v", plans)
	}
	if got, want := shape(plans[0].Items), []string{
		"About Notes||0x0|about", "||0x0|",
		"Hide Notes|h|0x100000|hide:", "Hide Others|h|0x180000|hideOtherApplications:", "Show All||0x0|unhideAllApplications:", "||0x0|",
		"Quit Notes|q|0x100000|quit",
	}; !slices.Equal(got, want) {
		t.Errorf("app menu = %q", got)
	}
	if got, want := shape(plans[2].Items), []string{"Minimize|m|0x100000|performMiniaturize:", "Close|w|0x100000|performClose:"}; !slices.Equal(got, want) {
		t.Errorf("Window menu = %q", got)
	}
}

func TestPlanMacMenuBarYieldsToTheApp(t *testing.T) {
	m := &Menu{Items: []MenuItem{{Title: testPhrase("File"), Children: []MenuItem{
		{Title: testPhrase("Tabs"), Children: []MenuItem{{Title: testPhrase("Close tab"), Navigate: "/close", Key: "Command+W"}}},
	}}}}
	plans, ids := PlanMacMenuBar(context.Background(), "Notes", m, false)
	window := plans[len(plans)-1].Items
	if len(ids) != 1 || window[1].Key != "" || window[1].Mask != 0 || window[1].FirstResponder != "performClose:" || window[0].Key != "m" {
		t.Errorf("Window rows = %+v", window)
	}
	m.Items = append(m.Items, MenuItem{Title: testPhrase("Window"), Children: []MenuItem{{Title: testPhrase("Tile"), Navigate: "/tile"}}})
	plans, _ = PlanMacMenuBar(context.Background(), "Notes", m, false)
	if names := planTitles(plans); !slices.Equal(names, []string{"Notes", "File", "Window", "Edit"}) {
		t.Errorf("menus = %q", names)
	}
}

func planTitles(plans []MenuPlan) (names []string) {
	for _, p := range plans {
		names = append(names, p.English)
	}
	return names
}

func TestPlanCarriesCheckedRows(t *testing.T) {
	items := []MenuItem{{Title: testPhrase("On"), Navigate: "/on", Checked: true}, {Title: testPhrase("Off"), Navigate: "/off"}}
	plans, ids := PlanMenuBar(context.Background(), "Notes", &Menu{Items: []MenuItem{{Title: testPhrase("View"), Children: items}}}, false)
	tray := PlanTrayMenu(context.Background(), &Tray{Menu: &Menu{Items: items}}, "Notes", &ids)
	for name, rows := range map[string][]MenuItemPlan{"menu": plans[1].Items, "tray": tray} {
		if len(rows) != 2 || !rows[0].Checked || rows[1].Checked {
			t.Errorf("%s rows = %+v", name, rows)
		}
	}
}

func TestPlanMenuBarUserMenusAndTags(t *testing.T) {
	validated, err := validateMenu(&Menu{Items: []MenuItem{
		{Title: testPhrase("File"), Children: []MenuItem{
			{Title: testPhrase("New"), Navigate: "/new", Key: "cmd+n"},
			{ID: "open", Title: testPhrase("Open"), Navigate: "/open"},
			{Role: RoleSeparator},
			{Title: testPhrase("Bye"), Role: RoleQuit},
		}},
		{Title: testPhrase("Go"), Children: []MenuItem{
			{Title: testPhrase("Two"), Navigate: "/two"},
			{Title: testPhrase("Ping"), Handler: func(context.Context) error { return nil }},
		}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	plans, actions := PlanMenuBar(context.Background(), "Notes", validated, false)
	if len(plans) != 4 || !slices.Equal(actions, []string{"m2", "open", "m7", "m8"}) || plans[1].Title != "File" {
		t.Fatalf("plans=%d actions=%v", len(plans), actions)
	}
	wantFile := []MenuItemPlan{
		{Title: "New", English: "New", Key: "n", Mask: nsModifierCommand, Action: true, Tag: 0},
		{Title: "Open", English: "Open", Action: true, Tag: 1},
		{Sep: true},
		{Title: "Bye", English: "Bye", Role: RoleQuit},
	}
	if !reflect.DeepEqual(plans[1].Items, wantFile) || len(plans[2].Items) != 2 || !plans[2].Items[0].Action || plans[2].Items[0].Tag != 2 || !plans[2].Items[1].Action || plans[2].Items[1].Tag != 3 {
		t.Fatalf("rows mismatch: file=%+v go=%+v", plans[1].Items, plans[2].Items)
	}
}

func TestPlanMenuBarNestedSubmenus(t *testing.T) {
	validated, err := validateMenu(&Menu{Items: []MenuItem{{Title: testPhrase("File"), Children: []MenuItem{
		{Title: testPhrase("Export"), Children: []MenuItem{
			{Title: testPhrase("PDF"), Navigate: "/export/pdf"},
			{Title: testPhrase("Markdown"), Navigate: "/export/md"},
		}},
	}}}})
	if err != nil {
		t.Fatal(err)
	}
	plans, actions := PlanMenuBar(context.Background(), "Notes", validated, false)
	file := plans[1]
	if len(file.Items) != 1 || file.Items[0].Title != "Export" || file.Items[0].Action ||
		len(file.Items[0].Submenu) != 2 || !file.Items[0].Submenu[0].Action || file.Items[0].Submenu[0].Tag != 0 ||
		!file.Items[0].Submenu[1].Action || file.Items[0].Submenu[1].Tag != 1 || !slices.Equal(actions, []string{"m3", "m4"}) {
		t.Fatalf("nested submenu = %+v actions=%v", file.Items, actions)
	}
}

func TestPlanMenuBarChildlessTopLevelActionStaysReachable(t *testing.T) {
	validated, err := validateMenu(&Menu{Items: []MenuItem{{Title: testPhrase("Standalone"), Navigate: "/solo"}}})
	if err != nil {
		t.Fatal(err)
	}
	plans, actions := PlanMenuBar(context.Background(), "Notes", validated, false)
	solo := plans[1]
	if solo.Title != "Standalone" || len(solo.Items) != 1 || !solo.Items[0].Action || solo.Items[0].Tag != 0 || solo.Items[0].Title != "Standalone" || !slices.Equal(actions, []string{"m1"}) {
		t.Fatalf("solo = %+v actions=%v", solo, actions)
	}
}

func TestPlanMenuBarDropsTopLevelSeparator(t *testing.T) {
	validated, err := validateMenu(&Menu{Items: []MenuItem{{Role: RoleSeparator}}})
	if err != nil {
		t.Fatal(err)
	}
	if plans, _ := PlanMenuBar(context.Background(), "Notes", validated, false); len(plans) != 2 {
		t.Fatalf("plans = %d, want 2", len(plans))
	}
}

func TestPlanMenuBarRoleTitleDefaults(t *testing.T) {
	plans, _ := PlanMenuBar(context.Background(), "Notes", &Menu{Items: []MenuItem{{Title: testPhrase("File"), Children: []MenuItem{{Role: RoleQuit}, {Role: RoleAbout}}}}}, false)
	rows := plans[1].Items
	if rows[0].Title != "Quit Notes" || rows[0].Role != RoleQuit || rows[1].Title != "About Notes" || rows[1].Role != RoleAbout {
		t.Fatalf("role defaults = %+v", rows)
	}
}

func TestPlanMenuBarSettingsRowOnlyWhenConfigured(t *testing.T) {
	plans, _ := PlanMenuBar(context.Background(), "Notes", nil, false)
	for _, r := range plans[0].Items {
		if r.Role == RoleSettings {
			t.Fatalf("unexpected settings row: %+v", plans[0].Items)
		}
	}
	plans, _ = PlanMenuBar(context.Background(), "Notes", nil, true)
	want := []MenuItemPlan{
		{Title: "About Notes", English: "About Notes", Role: RoleAbout},
		{Title: "Settings…", English: "Settings…", Role: RoleSettings, Key: ",", Mask: nsModifierCommand},
		{Sep: true},
		{Title: "Quit Notes", English: "Quit Notes", Role: RoleQuit, Key: "q", Mask: nsModifierCommand},
	}
	if !reflect.DeepEqual(plans[0].Items, want) {
		t.Fatalf("app menu items = %+v, want %+v", plans[0].Items, want)
	}
}

func TestPlanTrayMenuSharesActionIDTable(t *testing.T) {
	b := New(Config{
		ID:   "tray.example.app",
		Menu: &Menu{Items: []MenuItem{{Title: testPhrase("File"), Children: []MenuItem{{Title: testPhrase("New"), Navigate: "/new", Key: "cmd+n"}}}}},
		Tray: &Tray{Menu: &Menu{Items: []MenuItem{
			{Title: testPhrase("Show Notes"), Role: RoleShow},
			{Title: testPhrase("New"), Navigate: "/new"},
			{Title: testPhrase("Settings…"), Role: RoleSettings},
			{Role: RoleSeparator},
			{Role: RoleQuit},
		}}},
	})
	plans, actionIDs := PlanMenuBar(context.Background(), "Notes", b.runMenu, true)
	trayRows := PlanTrayMenu(context.Background(), b.tray, "Notes", &actionIDs)
	wantTray := []MenuItemPlan{
		{Title: "Show Notes", English: "Show Notes", Role: RoleShow},
		{Title: "New", English: "New", Action: true, Tag: 1},
		{Title: "Settings…", English: "Settings…", Role: RoleSettings},
		{Sep: true},
		{Title: "Quit Notes", English: "Quit Notes", Role: RoleQuit},
	}
	if len(plans[1].Items) != 1 || !plans[1].Items[0].Action || plans[1].Items[0].Tag != 0 || !reflect.DeepEqual(trayRows, wantTray) || !slices.Equal(actionIDs, []string{"m2", "m4"}) {
		t.Fatalf("tray plan mismatch: file=%+v tray=%+v ids=%v", plans[1].Items, trayRows, actionIDs)
	}
	if _, ok := b.menu.find("m4"); !ok {
		t.Fatal("tray item id missing from dispatch menu")
	}
	for _, it := range b.runMenu.Items {
		if it.ID == "m4" {
			t.Fatal("tray item leaked into menu-bar menu")
		}
	}
}

func TestPlanRowsRoleDefaultsForSettingsAndShow(t *testing.T) {
	validated, err := validateMenu(&Menu{Items: []MenuItem{{Title: testPhrase("Tray"), Children: []MenuItem{{Role: RoleShow}, {Role: RoleSettings}}}}})
	if err != nil {
		t.Fatal(err)
	}
	rows := planRows(context.Background(), validated.Items[0].Children, "Notes", new([]string))
	if rows[0].Title != "Show Notes" || rows[0].Role != RoleShow || rows[0].Action || rows[1].Title != "Settings…" || rows[1].Role != RoleSettings || rows[1].Action {
		t.Fatalf("rows = %+v", rows)
	}
}

type stalledDeepLinkWindow struct {
	*fakeWindow
	entered, release chan struct{}
	first            sync.Once
}

func (w *stalledDeepLinkWindow) Focus() error {
	w.first.Do(func() { close(w.entered); <-w.release })
	return w.fakeWindow.Focus()
}

func navigatedPaths(w *fakeWindow) []string {
	var out []string
	for _, js := range w.evals() {
		js = strings.TrimSuffix(strings.TrimPrefix(js, `if (location.origin === "http://") { `), " }")
		if p, ok := strings.CutPrefix(js, "window.__gofastr.navigate("); ok {
			out = append(out, strings.TrimSuffix(p, ")"))
		}
	}
	return out
}

func assertWarmPendingQueue(t *testing.T, b *Battery, logs *bytes.Buffer) {
	t.Helper()
	b.deepLinks.mu.Lock()
	pending := slices.Clone(b.deepLinks.pending)
	b.deepLinks.mu.Unlock()
	if len(pending) != maxQueuedDeepLinks {
		t.Fatalf("pending = %d, want %d", len(pending), maxQueuedDeepLinks)
	}
	for i, d := range pending {
		if want := fmt.Sprintf("/queue/%d", i+2); d.path != want {
			t.Fatalf("pending[%d] = %q, want %q", i, d.path, want)
		}
	}
	if got := strings.Count(logs.String(), "delivery queue is full"); got != 2 {
		t.Fatalf("overflow warnings = %d, want 2", got)
	}
}

func TestWarmDeepLinkQueueBoundAndReplay(t *testing.T) {
	var logs bytes.Buffer
	var mapped atomic.Int32
	win := &stalledDeepLinkWindow{fakeWindow: &fakeWindow{id: MainWindowID}, entered: make(chan struct{}), release: make(chan struct{})}
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(win.release) }) }
	t.Cleanup(release)
	b := &Battery{
		logger: slog.New(slog.NewTextHandler(&logs, nil)),
		cfg: Config{DeepLink: &DeepLinkConfig{Scheme: "notes", OnDeepLink: func(u *url.URL) (string, bool) {
			mapped.Add(1)
			return "/" + u.Host + u.Path, true
		}}},
		window: win, windows: map[string]Window{MainWindowID: win}, winOrder: []string{MainWindowID},
	}
	b.deepLinks.flushed = true
	b.handleDeepLink("notes://first")
	<-win.entered
	for i := range maxQueuedDeepLinks + 2 {
		b.handleDeepLink(fmt.Sprintf("notes://queue/%d", i))
	}
	assertWarmPendingQueue(t, b, &logs)
	release()
	waitFor(t, "warm queue to drain", func() bool { b.deepLinks.mu.Lock(); defer b.deepLinks.mu.Unlock(); return !b.deepLinks.draining })
	navs := navigatedPaths(win.fakeWindow)
	if len(navs) != maxQueuedDeepLinks+1 || navs[0] != `"/first"` || mapped.Load() != maxQueuedDeepLinks+3 {
		t.Fatalf("navs=%q mapped=%d", navs, mapped.Load())
	}
	for i, p := range navs[1:] {
		if want := fmt.Sprintf(`"/queue/%d"`, i+2); p != want {
			t.Fatalf("replay[%d] = %q, want %q", i, p, want)
		}
	}
}

func TestWarmDeepLinkOverflowLogIsScrubbed(t *testing.T) {
	var logs bytes.Buffer
	b := &Battery{logger: slog.New(slog.NewTextHandler(&logs, nil))}
	b.deepLinks.draining = true
	b.enqueueDeepLink(deepLinkDelivery{raw: "notes://bad\ninjected\x1b"})
	for i := range maxQueuedDeepLinks {
		b.enqueueDeepLink(deepLinkDelivery{raw: fmt.Sprintf("notes://ok/%d", i)})
	}
	if !strings.Contains(logs.String(), "notes://bad?injected?") {
		t.Fatalf("overflow log not scrubbed: %q", logs.String())
	}
}

func TestDeepLinkArrivingAsWindowComesUpIsNotStranded(t *testing.T) {
	win := &fakeWindow{id: MainWindowID}
	b := &Battery{logger: testLogger(t), cfg: Config{DeepLink: &DeepLinkConfig{Scheme: "notes"}}, windows: map[string]Window{}}
	flushDone := make(chan struct{})
	hook := func() {
		b.windowMu.Lock()
		b.window, b.windows[MainWindowID] = win, win
		b.windowMu.Unlock()
		go func() { b.flushDeepLinks(win); close(flushDone) }()
		select {
		case <-flushDone:
		case <-time.After(100 * time.Millisecond):
		}
	}
	deepLinkRouteHook.Store(&hook)
	t.Cleanup(func() { deepLinkRouteHook.Store(nil) })
	b.handleDeepLink("notes://late/1")
	deepLinkRouteHook.Store(nil)
	<-flushDone
	waitFor(t, "late link delivered", func() bool { return len(navigatedPaths(win)) > 0 })
	waitFor(t, "delivery line drained", func() bool {
		b.deepLinks.mu.Lock()
		defer b.deepLinks.mu.Unlock()
		return !b.deepLinks.draining && len(b.deepLinks.queued) == 0
	})
	if got := navigatedPaths(win); !slices.Equal(got, []string{`"/late/1"`}) {
		t.Fatalf("navigations = %q", got)
	}
	b.handleDeepLink("notes://after/2")
	waitFor(t, "post-flush link", func() bool { return len(navigatedPaths(win)) == 2 })
	if got := navigatedPaths(win)[1]; got != `"/after/2"` {
		t.Fatalf("post-flush = %q", got)
	}
}

func TestDeepLinkBeforeFlushKeepsArrivalOrder(t *testing.T) {
	win := &fakeWindow{id: MainWindowID}
	b := &Battery{logger: testLogger(t), cfg: Config{DeepLink: &DeepLinkConfig{Scheme: "notes"}}, windows: map[string]Window{}}
	for i := range 3 {
		b.handleDeepLink(fmt.Sprintf("notes://cold/%d", i))
	}
	b.windowMu.Lock()
	b.window, b.windows[MainWindowID] = win, win
	b.windowMu.Unlock()
	b.handleDeepLink("notes://warm/3")
	b.flushDeepLinks(win)
	waitFor(t, "four deliveries", func() bool { return len(navigatedPaths(win)) == 4 })
	if got := navigatedPaths(win); !slices.Equal(got, []string{`"/cold/0"`, `"/cold/1"`, `"/cold/2"`, `"/warm/3"`}) {
		t.Fatalf("delivery order = %q", got)
	}
}

func TestColdDeepLinkQueueIsBounded(t *testing.T) {
	b := New(Config{ID: "coldq.example.app", Shell: newFakeShell(), Logger: testLogger(t), DeepLink: &DeepLinkConfig{Scheme: "notes"}})
	for i := range 3 * maxQueuedDeepLinks {
		b.handleDeepLink(fmt.Sprintf("notes://q/%d", i))
	}
	q := b.deepLinkQueueState()
	q.mu.Lock()
	n, first := len(q.queued), q.queued[0].path
	q.mu.Unlock()
	if n != maxQueuedDeepLinks || first != fmt.Sprintf("/q/%d", 2*maxQueuedDeepLinks) {
		t.Fatalf("cold queue = (%d, %s)", n, first)
	}
}

type panickingFocusWindow struct{ *fakeWindow }

func (panickingFocusWindow) Focus() error { panic("focus blew up") }

func TestDeepLinkDeliveryPanicIsContained(t *testing.T) {
	b := New(Config{ID: "dlpanic.example.app", Shell: newFakeShell(), Logger: testLogger(t), DeepLink: &DeepLinkConfig{Scheme: "notes"}})
	w := panickingFocusWindow{&fakeWindow{id: MainWindowID}}
	b.window, b.windows[MainWindowID] = w, w
	b.flushDeepLinks(w)
	b.handleDeepLink("notes://a")
	b.handleDeepLink("notes://b")
	waitFor(t, "drain after panic", func() bool {
		q := b.deepLinkQueueState()
		q.mu.Lock()
		defer q.mu.Unlock()
		return !q.draining && len(q.pending) == 0
	})
}

func TestDeepLinkSchemeBounds(t *testing.T) {
	for _, scheme := range []string{"", "a" + strings.Repeat("b", maxDeepLinkSchemeLen)} {
		if err := validateDeepLink(&DeepLinkConfig{Scheme: scheme}); err == nil {
			t.Errorf("scheme %q accepted", scheme)
		}
	}
	b := New(Config{ID: "dlscheme.example.app", Shell: newFakeShell(), Logger: testLogger(t), DeepLink: &DeepLinkConfig{Scheme: "notes"}})
	b.cfg.DeepLink.Scheme = "NOTES"
	if path, ok := b.mapDeepLink("notes://a"); ok {
		t.Fatalf("mapped %q under off-grammar scheme", path)
	}
}

func TestScrubDeepLinkCutsAndMasks(t *testing.T) {
	if got := scrubDeepLink(strings.Repeat("a", 500)); len(got) != 200 {
		t.Fatalf("scrubbed length = %d", len(got))
	}
	if got := scrubDeepLink("a\x7fb\x00c\x1bd"); got != "a?b?c?d" {
		t.Fatalf("scrubDeepLink = %q", got)
	}
}

type bootingPageWindow struct {
	*fakeWindow
	asks atomic.Int32
}

func (w *bootingPageWindow) EvalAsync(context.Context, string) (json.RawMessage, error) {
	return json.RawMessage(strconv.FormatBool(w.asks.Add(1) >= 3)), nil
}
func (w *bootingPageWindow) Eval(js string) error {
	if w.asks.Load() < 3 {
		return fmt.Errorf("eval before runtime booted")
	}
	return w.fakeWindow.Eval(js)
}

func TestDeepLinkWaitsForThePageRuntime(t *testing.T) {
	b := New(Config{ID: "dlwait.example.app", Shell: newFakeShell(), Logger: testLogger(t), DeepLink: &DeepLinkConfig{Scheme: "notes"}})
	w := &bootingPageWindow{fakeWindow: &fakeWindow{id: MainWindowID}}
	b.window, b.windows[MainWindowID] = w, w
	b.deliverDeepLink(w, "notes://a", "/a")
	if len(w.fakeWindow.evaluated) == 0 {
		t.Fatal("navigate eval ran before page runtime answered")
	}
}

type twoStagePage struct {
	*fakeWindow
	asks atomic.Int32
	lost atomic.Bool
}

func (w *twoStagePage) booted() (core, desk bool) { n := w.asks.Load(); return n >= 2, n >= 5 }
func (w *twoStagePage) EvalAsync(_ context.Context, js string) (json.RawMessage, error) {
	w.asks.Add(1)
	core, desk := w.booted()
	ok := core && (!strings.Contains(js, "_dispatch") || desk)
	return json.RawMessage(strconv.FormatBool(ok)), nil
}
func (w *twoStagePage) Eval(js string) error {
	if _, desk := w.booted(); strings.Contains(js, "._dispatch(") && !desk {
		w.lost.Store(true)
	}
	return w.fakeWindow.Eval(js)
}

func TestDeepLinkWaitsForTheDesktopModule(t *testing.T) {
	b := New(Config{ID: "dlmodule.example.app", Shell: newFakeShell(), Logger: testLogger(t), DeepLink: &DeepLinkConfig{Scheme: "notes"}})
	w := &twoStagePage{fakeWindow: &fakeWindow{id: MainWindowID}}
	b.window, b.windows[MainWindowID] = w, w
	b.deliverDeepLink(w, "notes://a", "/a")
	if w.lost.Load() || !strings.Contains(strings.Join(w.evals(), "\n"), "._dispatch(") {
		t.Fatalf("lost=%v evals=%v", w.lost.Load(), w.evals())
	}
}

func TestNotificationClickWaitsForThePageRuntime(t *testing.T) {
	b, _ := newTestBattery(t)
	w := &twoStagePage{fakeWindow: &fakeWindow{id: MainWindowID}}
	b.deliverNotificationClick(w, Notification{Title: "n", Path: "/a"})
	if core, _ := w.booted(); !core {
		t.Fatal("the click navigated before the page's runtime loaded, so the page never saw it")
	}
	if got := navigatedPaths(w.fakeWindow); len(got) != 1 || got[0] != `"/a"` {
		t.Fatalf("navigations = %q, want the clicked path once", got)
	}
}

// TestPlatform is the updater's OS seam exposed to package desktop_test using
// only builtin types so external tests do not import internal/update.
type TestPlatform interface {
	Version() string
	Identifier() string
	Bundle() (name, dir string, ok bool)
	VerifySignature(appDir string) error
	Relaunch(appDir string) error
}

type platformAdapter struct{ inner TestPlatform }

func (a platformAdapter) Version() string                     { return a.inner.Version() }
func (a platformAdapter) Identifier() string                  { return a.inner.Identifier() }
func (a platformAdapter) Bundle() (string, string, bool)      { return a.inner.Bundle() }
func (a platformAdapter) VerifySignature(appDir string) error { return a.inner.VerifySignature(appDir) }
func (a platformAdapter) Relaunch(appDir string) error        { return a.inner.Relaunch(appDir) }

func (b *Battery) SetUpdatePlatform(p any) {
	u := b.updaterFor()
	if p == nil {
		u.platform = nil
		return
	}
	u.platform = platformAdapter{inner: p.(TestPlatform)}
}

func (b *Battery) SetUpdatePlatformKey(key string)              { b.updaterFor().platformKey = key }
func (b *Battery) ResetGrantsForTest(ctx context.Context) error { return b.grants.Reset(ctx) }

type fakeUpdatePlatform struct {
	version, name, dir, identifier string
	mu                             sync.Mutex
	verified, relaunched           []string
	verifyErr                      error
	verifyHook                     func()
	versionHook                    func() string
}

func (f *fakeUpdatePlatform) Version() string {
	if f.versionHook != nil {
		return f.versionHook()
	}
	return f.version
}
func (f *fakeUpdatePlatform) Identifier() string { return f.identifier }
func (f *fakeUpdatePlatform) Bundle() (string, string, bool) {
	if f.name == "" {
		return "", "", false
	}
	return f.name, f.dir, true
}
func (f *fakeUpdatePlatform) VerifySignature(appDir string) error {
	if f.verifyHook != nil {
		f.verifyHook()
	}
	f.mu.Lock()
	f.verified = append(f.verified, appDir)
	f.mu.Unlock()
	return f.verifyErr
}
func (f *fakeUpdatePlatform) Relaunch(appDir string) error {
	f.mu.Lock()
	f.relaunched = append(f.relaunched, appDir)
	f.mu.Unlock()
	return nil
}

type policyPlatform struct {
	fakeUpdatePlatform
	policy update.SignaturePolicy
	set    bool
}

func (p *policyPlatform) SetSignaturePolicy(policy update.SignaturePolicy) {
	p.policy, p.set = policy, true
}

type hookUpdateWindow struct {
	fakeWindow
	onEval func(js string) error
}

func (w *hookUpdateWindow) Eval(js string) error {
	if w.onEval != nil {
		return w.onEval(js)
	}
	return w.fakeWindow.Eval(js)
}

type updateFeedServer struct {
	srv    *httptest.Server
	pubHex string
}

func newUpdateFeedServer(t *testing.T, version string) *updateFeedServer {
	t.Helper()
	return newUpdateFeedServerExpiring(t, version, time.Now().Add(time.Hour))
}

func newUpdateFeedServerExpiring(t *testing.T, version string, expires time.Time) *updateFeedServer {
	t.Helper()
	pub, priv, _ := ed25519.GenerateKey(nil)
	manifest, sig, err := update.SignFeed(update.Feed{
		Expires: expires.UTC().Format(time.RFC3339),
		Version: version,
		Notes:   "What changed",
		Platforms: map[string]update.PlatformEntry{
			update.PlatformKey(): {URL: "https://example.com/Notes.zip", SHA256: strings.Repeat("0", 64), Size: 1},
		},
	}, priv)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/manifest.json":
			_, _ = w.Write(manifest)
		case "/manifest.json.sig":
			_, _ = w.Write(sig)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return &updateFeedServer{srv: srv, pubHex: hex.EncodeToString(pub)}
}

func updateTestBattery(t *testing.T, feedURL, pubHex, version, bundleName, bundleDir string) (*Battery, *fakeUpdatePlatform) {
	t.Helper()
	b := New(Config{
		ID: "update.test.app", Title: "UpdateTest", Shell: newFakeShell(), Logger: testLogger(t),
		Update: &UpdateConfig{FeedURL: feedURL, PublicKey: pubHex},
	})
	b.grants = newMemGrantStore()
	fp := &fakeUpdatePlatform{version: version, name: bundleName, dir: bundleDir}
	b.updaterFor().platform = fp
	return b, fp
}

func setMainWindow(b *Battery, w Window) {
	b.windowMu.Lock()
	b.window = w
	b.windowMu.Unlock()
}

func buildUpdateZip(t *testing.T, dirs []string, files []struct{ name, body string }) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, d := range dirs {
		hdr := &zip.FileHeader{Name: d, Method: zip.Deflate}
		hdr.SetMode(0o755 | os.ModeDir)
		if _, err := zw.CreateHeader(hdr); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range files {
		hdr := &zip.FileHeader{Name: f.name, Method: zip.Deflate}
		hdr.SetMode(0o755)
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(f.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

const installTestID = "dev.gofastr.notes"

func installBundleZip(t *testing.T, id, version string) []byte {
	t.Helper()
	plist := `<?xml version="1.0"?><plist version="1.0"><dict>` +
		`<key>CFBundleIdentifier</key><string>` + id + `</string>` +
		`<key>CFBundleShortVersionString</key><string>` + version + `</string>` +
		`</dict></plist>`
	return buildUpdateZip(t,
		[]string{"Notes.app/", "Notes.app/Contents/", "Notes.app/Contents/MacOS/"},
		[]struct{ name, body string }{
			{"Notes.app/Contents/MacOS/Notes", "#!new " + version},
			{"Notes.app/Contents/Info.plist", plist},
		},
	)
}

func installFixture(t *testing.T, feedVersion string, archive []byte) (*Battery, *fakeUpdatePlatform, string) {
	t.Helper()
	return installFixtureServing(t, feedVersion, archive, archive)
}

func installFixtureServing(t *testing.T, feedVersion string, signed, archive []byte) (*Battery, *fakeUpdatePlatform, string) {
	t.Helper()
	pub, priv, _ := ed25519.GenerateKey(nil)
	sum := sha256.Sum256(signed)
	var manifest, sig []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/manifest.json":
			_, _ = w.Write(manifest)
		case "/manifest.json.sig":
			_, _ = w.Write(sig)
		case "/Notes.zip":
			_, _ = w.Write(archive)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	var err error
	manifest, sig, err = update.SignFeed(update.Feed{
		Expires: time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
		Version: feedVersion,
		Platforms: map[string]update.PlatformEntry{
			update.PlatformKey(): {URL: srv.URL + "/Notes.zip", SHA256: hex.EncodeToString(sum[:]), Size: int64(len(signed))},
		},
	}, priv)
	if err != nil {
		t.Fatal(err)
	}
	bundleDir := t.TempDir()
	writeTree(t, bundleDir, map[string]string{"Notes.app/Contents/MacOS/Notes": "#!old 1.0.0"})
	b, fp := updateTestBattery(t, srv.URL+"/manifest.json", hex.EncodeToString(pub), "1.0.0", "Notes.app", bundleDir)
	b.dataDir = t.TempDir()
	fp.identifier = installTestID
	return b, fp, bundleDir
}

func runningExe(t *testing.T, bundleDir string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(bundleDir, "Notes.app", "Contents", "MacOS", "Notes"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func assertNoStaging(t *testing.T, b *Battery) {
	t.Helper()
	entries, err := os.ReadDir(b.dataDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "update-") {
			t.Fatalf("staging directory %s survived the install", e.Name())
		}
	}
}

func assertNothingInstalled(t *testing.T, b *Battery, fp *fakeUpdatePlatform, bundleDir string) {
	t.Helper()
	assertNoStaging(t, b)
	if got := runningExe(t, bundleDir); got != "#!old 1.0.0" {
		t.Fatalf("the running bundle was replaced: %q", got)
	}
	if len(fp.relaunched) != 0 {
		t.Fatalf("relaunched %v", fp.relaunched)
	}
	if _, err := os.Lstat(filepath.Join(bundleDir, "Notes.app.old")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the running bundle was moved aside: %v", err)
	}
}

func writeTree(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, []byte(body), 0o700)); err != nil {
			t.Fatal(err)
		}
	}
}

func readIn(t *testing.T, dir, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		return "<" + err.Error() + ">"
	}
	return string(b)
}

type layoutPlatform struct{ *fakeUpdatePlatform }

func (p *layoutPlatform) Units() ([]update.Unit, bool) {
	return []update.Unit{
		{Rel: "Notes.exe", Current: filepath.Join(p.dir, "Notes.exe")},
		{Rel: update.WebView2LoaderName, Current: filepath.Join(p.dir, update.WebView2LoaderName)},
	}, true
}

func (p *layoutPlatform) Inspect(extracted string) (update.BundleInfo, error) {
	if err := update.CheckWindowsBundle(extracted, "Notes"); err != nil {
		return update.BundleInfo{}, err
	}
	body, err := os.ReadFile(filepath.Join(extracted, "Notes.exe"))
	if err != nil {
		return update.BundleInfo{}, err
	}
	return update.BundleInfo{Identifier: installTestID, ShortVersion: strings.TrimPrefix(string(body), "exe ")}, nil
}

type blankIDLayout struct{ *layoutPlatform }

func (p *blankIDLayout) Inspect(extracted string) (update.BundleInfo, error) {
	info, err := p.layoutPlatform.Inspect(extracted)
	info.Identifier = ""
	return info, err
}

func windowsLayoutZip(t *testing.T, version string, extra ...string) []byte {
	t.Helper()
	files := []struct{ name, body string }{
		{"Notes/Notes.exe", "exe " + version},
		{"Notes/" + update.WebView2LoaderName, "dll " + version},
	}
	for _, name := range extra {
		files = append(files, struct{ name, body string }{"Notes/" + name, "stray"})
	}
	return buildUpdateZip(t, []string{"Notes/"}, files)
}

func layoutFixture(t *testing.T, archive []byte) (*Battery, *layoutPlatform, string) {
	t.Helper()
	b, fp, _ := installFixture(t, "1.2.0", archive)
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{"Notes.exe": "exe 1.0.0", update.WebView2LoaderName: "dll 1.0.0"})
	fp.name, fp.dir = "Notes", dir
	p := &layoutPlatform{fakeUpdatePlatform: fp}
	b.updaterFor().platform = p
	return b, p, dir
}

type swapLogCapture struct {
	mu    sync.Mutex
	lines []string
}

func (c *swapLogCapture) Handle(_ context.Context, r slog.Record) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	line := r.Message
	r.Attrs(func(a slog.Attr) bool { line += " " + a.Key + "=" + a.Value.String(); return true })
	c.lines = append(c.lines, line)
	return nil
}
func (c *swapLogCapture) Enabled(context.Context, slog.Level) bool { return true }
func (c *swapLogCapture) WithAttrs([]slog.Attr) slog.Handler       { return c }
func (c *swapLogCapture) WithGroup(string) slog.Handler            { return c }
func (c *swapLogCapture) text() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return strings.Join(c.lines, "\n")
}

func assertNoPath(t *testing.T, log string, dirs ...string) {
	t.Helper()
	for _, d := range dirs {
		for _, form := range []string{d, filepath.ToSlash(d)} {
			if strings.Contains(log, form) {
				t.Fatalf("the log names the path %q:\n%s", form, log)
			}
		}
	}
}

func assertUpdateCode(t *testing.T, err error, want string) {
	t.Helper()
	if de, ok := err.(*Error); !ok || de.Code != want {
		t.Fatalf("err = %v, want code %v", err, want)
	}
}

func TestUpdateConfigValidation(t *testing.T) {
	good := &UpdateConfig{FeedURL: "https://updates.example.com/feed/manifest.json", PublicKey: strings.Repeat("ab", 32)}
	for _, cfg := range []*UpdateConfig{
		good,
		{FeedURL: "http://127.0.0.1:9/manifest.json", PublicKey: good.PublicKey},
		{FeedURL: good.FeedURL, PublicKey: good.PublicKey, MacOSTeamID: "ABCDE12345"},
		{FeedURL: good.FeedURL, PublicKey: good.PublicKey, MacOSAllowAdHoc: true},
	} {
		if err := validateUpdateConfig(cfg); err != nil {
			t.Fatalf("good config %+v refused: %v", cfg, err)
		}
	}
	bad := map[string]func(*UpdateConfig){
		"plain http":      func(c *UpdateConfig) { c.FeedURL = "http://example.com/manifest.json" },
		"no host":         func(c *UpdateConfig) { c.FeedURL = "https://" },
		"garbage url":     func(c *UpdateConfig) { c.FeedURL = "not a url" },
		"short key":       func(c *UpdateConfig) { c.PublicKey = "abcd" },
		"non-hex key":     func(c *UpdateConfig) { c.PublicKey = strings.Repeat("zz", 32) },
		"long channel":    func(c *UpdateConfig) { c.Channel = strings.Repeat("a", 65) },
		"ctrl channel":    func(c *UpdateConfig) { c.Channel = "a\nb" },
		"short team":      func(c *UpdateConfig) { c.MacOSTeamID = "ABCDE1234" },
		"long team":       func(c *UpdateConfig) { c.MacOSTeamID = "ABCDE123456" },
		"lower team":      func(c *UpdateConfig) { c.MacOSTeamID = "abcde12345" },
		"quoted team":     func(c *UpdateConfig) { c.MacOSTeamID = `ABCDE1234"` },
		"spaced team":     func(c *UpdateConfig) { c.MacOSTeamID = "ABCDE 1234" },
		"team and ad-hoc": func(c *UpdateConfig) { c.MacOSTeamID, c.MacOSAllowAdHoc = "ABCDE12345", true },
	}
	for name, mutate := range bad {
		c := *good
		mutate(&c)
		if err := validateUpdateConfig(&c); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	defer func() {
		if recover() == nil {
			t.Fatal("New accepted a bad Config.Update")
		}
	}()
	New(Config{ID: "x.example.app", Shell: newFakeShell(), Logger: testLogger(t),
		Update: &UpdateConfig{FeedURL: "http://example.com/m.json", PublicKey: "short"}})
}

func TestSigningPinReachesPlatform(t *testing.T) {
	for name, cfg := range map[string]UpdateConfig{
		"default": {}, "team": {MacOSTeamID: "ABCDE12345"}, "ad-hoc": {MacOSAllowAdHoc: true},
	} {
		cfg.FeedURL, cfg.PublicKey = "https://updates.example.com/manifest.json", strings.Repeat("ab", 32)
		b := New(Config{ID: "update.test.app", Title: "UpdateTest", Shell: newFakeShell(), Logger: testLogger(t), Update: &cfg})
		p := &policyPlatform{}
		b.updaterFor().configurePlatform(p)
		want := update.SignaturePolicy{TeamID: cfg.MacOSTeamID, AllowAdHoc: cfg.MacOSAllowAdHoc}
		if !p.set || p.policy != want {
			t.Errorf("%s: platform got %+v (set=%v), want %+v", name, p.policy, p.set, want)
		}
	}
}

func TestCheckExpiredFeedRefused(t *testing.T) {
	feed := newUpdateFeedServerExpiring(t, "9.9.9", time.Now().Add(-time.Minute))
	b, _ := updateTestBattery(t, feed.srv.URL+"/manifest.json", feed.pubHex, "1.0.0", "Notes.app", t.TempDir())
	res, err := b.CheckForUpdates(context.Background())
	if err != errUpdateFeedExpired || res.Available || res.Version != "" {
		t.Fatalf("expired feed check = %+v, %v", res, err)
	}
	if err := b.InstallUpdate(context.Background()); err != errUpdateFeedExpired {
		t.Fatalf("install err = %v, want errUpdateFeedExpired", err)
	}
}

func TestUpdatesCapabilityShape(t *testing.T) {
	b, _ := newTestBattery(t)
	cap, ok := b.reg.lookup("updates")
	if !ok || cap.Version != 1 || len(cap.Methods) != 2 {
		t.Fatalf("capability = %+v (ok=%v)", cap, ok)
	}
	if cap.Methods[0].Name != "check" || cap.Methods[0].Permission != "" ||
		cap.Methods[1].Name != "install" || cap.Methods[1].Permission != "updates:install" {
		t.Fatalf("methods = %+v", cap.Methods)
	}
}

func TestUpdatesMethodsUnconfiguredRefuse(t *testing.T) {
	b, _ := newTestBattery(t)
	for _, m := range []string{"check", "install"} {
		_, err := callMethod(t, b, "updates", m, `{}`)
		assertUpdateCode(t, err, CodeUnsupported)
	}
	if _, err := b.CheckForUpdates(context.Background()); err != errUpdateNotConfigured {
		t.Fatalf("CheckForUpdates err = %v", err)
	}
	if err := b.InstallUpdate(context.Background()); err != errUpdateNotConfigured {
		t.Fatalf("InstallUpdate err = %v", err)
	}
	feed := newUpdateFeedServer(t, "1.2.0")
	kb, _ := updateTestBattery(t, feed.srv.URL+"/manifest.json", feed.pubHex, "1.0.0", "Notes.app", t.TempDir())
	kb.updaterFor().pub = nil
	if _, err := kb.CheckForUpdates(context.Background()); err != errUpdateNotConfigured {
		t.Fatalf("CheckForUpdates with no key err = %v, want %v", err, errUpdateNotConfigured)
	}
}

func TestCheckUnbundledRefuses(t *testing.T) {
	feed := newUpdateFeedServer(t, "1.2.0")
	b, _ := updateTestBattery(t, feed.srv.URL+"/manifest.json", feed.pubHex, "", "", "")
	res, err := b.CheckForUpdates(context.Background())
	if err == nil || res.Available {
		t.Fatalf("unbundled check = %+v, %v; want refusal", res, err)
	}
	assertUpdateCode(t, err, CodeUnsupported)
	if err := b.InstallUpdate(context.Background()); err == nil {
		t.Fatal("unbundled install accepted")
	}
}

func TestCheckFeedFailureIsClosedCodeWithoutURL(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	pub, _, _ := ed25519.GenerateKey(nil)
	b, _ := updateTestBattery(t, srv.URL+"/manifest.json", hex.EncodeToString(pub), "1.0.0", "Notes.app", t.TempDir())
	_, err := b.CheckForUpdates(context.Background())
	assertUpdateCode(t, err, CodeInternal)
	if strings.Contains(err.Error(), srv.URL) || strings.Contains(err.Error(), "127.0.0.1") {
		t.Fatalf("error leaks the feed URL: %v", err)
	}
}

func TestUpdateChecksRefuseLocalIneligibilityBeforeFetching(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		http.NotFound(w, r)
	}))
	defer srv.Close()
	pub, _, _ := ed25519.GenerateKey(nil)
	for _, tc := range []struct {
		name, version, bundle string
		want                  error
	}{
		{"unsupported", "", "", errUpdateNeedsBundle},
		{"unbundled with version", "1.0.0", "", errUpdateNeedsBundle},
		{"bundle without version", "", "Notes.app", errUpdateNeedsBundle},
		{"invalid running version", "bad", "Notes.app", errUpdateRunningVersion},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requests.Store(0)
			ctx := context.Background()
			b, _ := updateTestBattery(t, srv.URL+"/manifest.json", hex.EncodeToString(pub), tc.version, tc.bundle, t.TempDir())
			if _, err := b.CheckForUpdates(ctx); err != tc.want {
				t.Errorf("check err = %v, want %v", err, tc.want)
			}
			if err := b.InstallUpdate(ctx); err != tc.want {
				t.Errorf("install err = %v, want %v", err, tc.want)
			}
			if !b.updaterFor().checkAndNotify(ctx) {
				t.Error("scheduled check should stop")
			}
			if got := requests.Load(); got != 0 {
				t.Errorf("ineligible host made %d feed requests", got)
			}
		})
	}
}

func TestCheckComparesAgainstRunningVersion(t *testing.T) {
	feed := newUpdateFeedServer(t, "1.2.0")
	for _, tc := range []struct {
		running   string
		available bool
	}{{"1.0.0", true}, {"1.2.0", false}, {"2.0.0", false}} {
		b, _ := updateTestBattery(t, feed.srv.URL+"/manifest.json", feed.pubHex, tc.running, "Notes.app", t.TempDir())
		res, err := b.CheckForUpdates(context.Background())
		if err != nil || res.Available != tc.available {
			t.Fatalf("running %s: check = %+v, %v", tc.running, res, err)
		}
		if tc.available && (res.Version != "1.2.0" || res.Notes != "What changed") {
			t.Fatalf("check = %+v", res)
		}
	}
}

func TestCheckBadRunningVersionOwnError(t *testing.T) {
	feed := newUpdateFeedServer(t, "1.2.0")
	b, _ := updateTestBattery(t, feed.srv.URL+"/manifest.json", feed.pubHex, "1.0", "Notes.app", t.TempDir())
	if _, err := b.CheckForUpdates(context.Background()); !errors.Is(err, errUpdateRunningVersion) {
		t.Fatalf("err = %v, want errUpdateRunningVersion", err)
	}
	if !b.updaterFor().checkAndNotify(context.Background()) {
		t.Fatal("a running version no check can parse kept the scheduled loop alive")
	}
}

func decodeUpdateEvalPayload(t *testing.T, raw string) (version, notes string) {
	t.Helper()
	start := strings.Index(raw, "JSON.parse(") + len("JSON.parse(")
	end := strings.Index(raw[start:], ")") + start
	var quoted string
	if err := json.Unmarshal([]byte(raw[start:end]), &quoted); err != nil {
		t.Fatalf("payload not a quoted string: %v", err)
	}
	var payload struct {
		Version string `json:"version"`
		Notes   string `json:"notes"`
	}
	if err := json.Unmarshal([]byte(quoted), &payload); err != nil {
		t.Fatalf("payload not JSON: %v", err)
	}
	return payload.Version, payload.Notes
}

func TestScheduledCheckEmitsEventOncePerVersion(t *testing.T) {
	feed := newUpdateFeedServer(t, "1.2.0")
	b, _ := updateTestBattery(t, feed.srv.URL+"/manifest.json", feed.pubHex, "1.0.0", "Notes.app", t.TempDir())
	fw := &fakeWindow{id: "main"}
	setMainWindow(b, fw)
	u := b.updaterFor()
	if u.checkAndNotify(context.Background()) {
		t.Fatal("available update stopped the loop")
	}
	evs := fw.evals()
	if len(evs) != 1 || !strings.Contains(evs[0], "update_available") || !strings.Contains(evs[0], "1.2.0") {
		t.Fatalf("evals = %v", evs)
	}
	if v, n := decodeUpdateEvalPayload(t, evs[0]); v != "1.2.0" || n != "What changed" {
		t.Fatalf("payload = (%q, %q)", v, n)
	}
	if u.checkAndNotify(context.Background()) || len(fw.evals()) != 1 {
		t.Fatalf("second check stopped or re-emitted: evals=%d", len(fw.evals()))
	}
}

func TestScheduledCheckUpToDateEmitsNothing(t *testing.T) {
	feed := newUpdateFeedServer(t, "1.0.0")
	b, _ := updateTestBattery(t, feed.srv.URL+"/manifest.json", feed.pubHex, "1.0.0", "Notes.app", t.TempDir())
	fw := &fakeWindow{id: "main"}
	setMainWindow(b, fw)
	if b.updaterFor().checkAndNotify(context.Background()) || len(fw.evals()) != 0 {
		t.Fatalf("up-to-date check stopped or emitted: %v", fw.evals())
	}
}

func TestScheduledCheckStopsOnUnsupported(t *testing.T) {
	feed := newUpdateFeedServer(t, "1.2.0")
	b, _ := updateTestBattery(t, feed.srv.URL+"/manifest.json", feed.pubHex, "", "", "")
	if !b.updaterFor().checkAndNotify(context.Background()) {
		t.Fatal("unbundled host did not stop the scheduled loop")
	}
}

func TestScheduledCheckRecoversFromPanic(t *testing.T) {
	feed := newUpdateFeedServer(t, "1.2.0")
	b, fp := updateTestBattery(t, feed.srv.URL+"/manifest.json", feed.pubHex, "1.0.0", "Notes.app", t.TempDir())
	fp.versionHook = func() string { panic("boom in version read") }
	if b.updaterFor().checkAndNotify(context.Background()) {
		t.Fatal("a panicked check should retry next interval, not stop")
	}
}

func TestStartUpdaterRemovesStaleOldBundle(t *testing.T) {
	dir := t.TempDir()
	app, old := filepath.Join(dir, "Notes.app"), filepath.Join(dir, "Notes.app.old")
	if err := errors.Join(os.MkdirAll(app, 0o700), os.MkdirAll(filepath.Join(old, "Contents"), 0o700)); err != nil {
		t.Fatal(err)
	}
	feed := newUpdateFeedServer(t, "1.2.0")
	b, _ := updateTestBattery(t, feed.srv.URL+"/manifest.json", feed.pubHex, "1.2.0", "Notes.app", dir)
	b.startUpdater(context.Background())
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatalf("stale .old bundle survived: %v", err)
	}
	if _, err := os.Stat(app); err != nil {
		t.Fatalf("the running bundle was removed: %v", err)
	}
}

func TestStartUpdaterNegativeIntervalStartsNoLoop(t *testing.T) {
	pub, _, _ := ed25519.GenerateKey(nil)
	for _, interval := range []time.Duration{-1, 0, time.Hour} {
		t.Run(interval.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var log bytes.Buffer
				b := New(Config{
					ID: "update.test.app", Shell: newFakeShell(), Logger: slog.New(slog.NewTextHandler(&log, nil)),
					Update: &UpdateConfig{FeedURL: "https://example.com/manifest.json", PublicKey: hex.EncodeToString(pub), Interval: interval},
				})
				b.updaterFor().platform = &fakeUpdatePlatform{}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				b.startUpdater(ctx)
				time.Sleep(firstUpdateCheckDelay + time.Second)
				synctest.Wait()
				if checked := strings.Contains(log.String(), "scheduled checks stopped"); checked != (interval >= 0) {
					t.Fatalf("interval %s: scheduled check ran = %t, log = %s", interval, checked, &log)
				}
			})
		})
	}
}

func TestStartUpdaterWarnsOnAdHocOptOut(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("the field only acts on macOS")
	}
	for _, allow := range []bool{false, true} {
		var logs bytes.Buffer
		b := New(Config{
			ID: "update.test.app", Shell: newFakeShell(), Logger: slog.New(slog.NewTextHandler(&logs, nil)),
			Update: &UpdateConfig{FeedURL: "https://updates.example.com/manifest.json", PublicKey: strings.Repeat("ab", 32), Interval: -1, MacOSAllowAdHoc: allow},
		})
		b.updaterFor().platform = &fakeUpdatePlatform{version: "1.0.0", name: "Notes.app", dir: t.TempDir()}
		b.startUpdater(context.Background())
		if warned := strings.Contains(logs.String(), "MacOSAllowAdHoc is set"); warned != allow {
			t.Errorf("MacOSAllowAdHoc=%v: warned=%v; log: %s", allow, warned, logs.String())
		}
	}
}

func TestUpdateNotifyRetriesDelivery(t *testing.T) {
	feed := newUpdateFeedServer(t, "1.2.0")
	b, _ := updateTestBattery(t, feed.srv.URL+"/manifest.json", feed.pubHex, "1.0.0", "Notes.app", t.TempDir())
	u, res := b.updaterFor(), Update{Available: true, Version: "1.2.0", Notes: "Changes"}
	u.notifyOnce(res) // no window yet
	refuse, attempts := true, 0
	w := &hookUpdateWindow{fakeWindow: fakeWindow{id: "main"}}
	w.onEval = func(js string) error {
		attempts++
		if refuse {
			return fmt.Errorf("window not ready")
		}
		return w.fakeWindow.Eval(js)
	}
	setMainWindow(b, w)
	u.notifyOnce(res)
	refuse = false
	u.notifyOnce(res)
	u.notifyOnce(res)
	if len(w.evals()) != 1 || attempts != 2 {
		t.Fatalf("deliveries=%d attempts=%d, want 1 and 2", len(w.evals()), attempts)
	}
}

func TestUpdateNotifySharesInflight(t *testing.T) {
	feed := newUpdateFeedServer(t, "1.2.0")
	b, _ := updateTestBattery(t, feed.srv.URL+"/manifest.json", feed.pubHex, "1.0.0", "Notes.app", t.TempDir())
	started, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	w := &hookUpdateWindow{}
	w.onEval = func(js string) error {
		once.Do(func() { close(started) })
		<-release
		return w.fakeWindow.Eval(js)
	}
	b.window = w
	u, res := b.updaterFor(), Update{Available: true, Version: "1.2.0"}
	first, second := make(chan struct{}), make(chan struct{})
	go func() { defer close(first); u.notifyOnce(res) }()
	<-started
	go func() { defer close(second); u.notifyOnce(res) }()
	select {
	case <-second:
	case <-time.After(time.Second):
		t.Error("overlapping notification did not return")
	}
	close(release)
	<-first
	<-second
	if got := len(w.evals()); got != 1 {
		t.Fatalf("overlapping deliveries = %d, want 1", got)
	}
}

func TestUpdateNotifyRetriesAfterPanic(t *testing.T) {
	feed := newUpdateFeedServer(t, "1.2.0")
	b, _ := updateTestBattery(t, feed.srv.URL+"/manifest.json", feed.pubHex, "1.0.0", "Notes.app", t.TempDir())
	panics := true
	w := &hookUpdateWindow{}
	w.onEval = func(js string) error {
		if panics {
			panic("window not ready")
		}
		return w.fakeWindow.Eval(js)
	}
	b.window = w
	u := b.updaterFor()
	if u.checkAndNotify(context.Background()) {
		t.Fatal("panic stopped scheduled checks")
	}
	panics = false
	u.checkAndNotify(context.Background())
	if got := len(w.evals()); got != 1 {
		t.Fatalf("deliveries after panic = %d, want 1", got)
	}
}

func TestInstallRefusesConcurrentInstall(t *testing.T) {
	b, fp, bundleDir := installFixture(t, "1.2.0", installBundleZip(t, installTestID, "1.2.0"))
	entered, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	fp.verifyHook = func() {
		if calls.Add(1) == 1 {
			close(entered)
			<-release
		}
	}
	first := make(chan error, 1)
	go func() { first <- b.InstallUpdate(context.Background()) }()
	<-entered
	err := b.InstallUpdate(context.Background())
	close(release)
	var derr *Error
	if !errors.As(err, &derr) || derr != errUpdateInProgress {
		t.Fatalf("second install during the first = %v, want %v", err, errUpdateInProgress)
	}
	if err := <-first; err != nil {
		t.Fatalf("first install = %v", err)
	}
	if got := runningExe(t, bundleDir); got != "#!new 1.2.0" {
		t.Fatalf("installed executable = %q", got)
	}
	assertNoStaging(t, b)
	if err := b.InstallUpdate(context.Background()); !errors.Is(err, errUpdateInstalled) {
		t.Fatalf("install after a finished install = %v, want %v", err, errUpdateInstalled)
	}
	if len(fp.relaunched) != 1 {
		t.Fatalf("relaunches = %v, want exactly one", fp.relaunched)
	}
}

func TestInstallRefusesMislabelledBundle(t *testing.T) {
	for name, archive := range map[string][]byte{
		"older version": installBundleZip(t, installTestID, "1.1.0"),
		"other app":     installBundleZip(t, "dev.gofastr.other", "1.2.0"),
	} {
		t.Run(name, func(t *testing.T) {
			b, fp, bundleDir := installFixture(t, "1.2.0", archive)
			if err := b.InstallUpdate(context.Background()); !errors.Is(err, errUpdateArchive) {
				t.Fatalf("install = %v, want %v", err, errUpdateArchive)
			}
			if got := runningExe(t, bundleDir); got != "#!old 1.0.0" {
				t.Fatalf("the running bundle was replaced: %q", got)
			}
			if len(fp.verified)+len(fp.relaunched) != 0 {
				t.Fatalf("apply steps ran: %v %v", fp.verified, fp.relaunched)
			}
		})
	}
}

func TestInstallRefusesWithoutRunningIdentifier(t *testing.T) {
	b, fp, bundleDir := installFixture(t, "1.2.0", installBundleZip(t, installTestID, "1.2.0"))
	fp.identifier = ""
	if err := b.InstallUpdate(context.Background()); !errors.Is(err, errUpdateArchive) {
		t.Fatalf("install with no running identifier = %v", err)
	}
	if got := runningExe(t, bundleDir); got != "#!old 1.0.0" {
		t.Fatalf("the running bundle was replaced: %q", got)
	}
	lb, lp, dir := layoutFixture(t, windowsLayoutZip(t, "1.2.0"))
	lp.identifier = ""
	lb.updaterFor().platform = &blankIDLayout{lp}
	if err := lb.InstallUpdate(context.Background()); !errors.Is(err, errUpdateArchive) {
		t.Fatalf("install with an empty identifier on both sides = %v", err)
	}
	if got := readIn(t, dir, "Notes.exe"); got != "exe 1.0.0" {
		t.Fatalf("the running executable was replaced: %q", got)
	}
}

func TestInstallRefusesArchiveOffTheFeed(t *testing.T) {
	served := installBundleZip(t, installTestID, "1.2.0")
	signed := bytes.Clone(served)
	signed[len(signed)-1] ^= 0xff
	b, fp, bundleDir := installFixtureServing(t, "1.2.0", signed, served)
	if err := b.InstallUpdate(context.Background()); !errors.Is(err, errUpdateArchive) {
		t.Fatalf("install = %v, want %v", err, errUpdateArchive)
	}
	if len(fp.verified) != 0 {
		t.Fatalf("signature check ran on unverified archive: %v", fp.verified)
	}
	assertNothingInstalled(t, b, fp, bundleDir)
}

func TestInstallRefusesFailedSignatureCheck(t *testing.T) {
	b, fp, bundleDir := installFixture(t, "1.2.0", installBundleZip(t, installTestID, "1.2.0"))
	fp.verifyErr = errors.New("codesign: a sealed resource is missing or invalid")
	if err := b.InstallUpdate(context.Background()); !errors.Is(err, errUpdateArchive) {
		t.Fatalf("install = %v, want %v", err, errUpdateArchive)
	}
	if len(fp.verified) != 1 {
		t.Fatalf("signature checks = %v, want one", fp.verified)
	}
	assertNothingInstalled(t, b, fp, bundleDir)
}

func TestInstallRefusesDowngrade(t *testing.T) {
	b, fp, bundleDir := installFixture(t, "1.2.0", installBundleZip(t, installTestID, "1.2.0"))
	fp.version = "2.0.0"
	if err := b.InstallUpdate(context.Background()); !errors.Is(err, errUpdateNotAvailable) {
		t.Fatalf("install = %v, want %v", err, errUpdateNotAvailable)
	}
	assertNothingInstalled(t, b, fp, bundleDir)
}

func TestFileLayoutInstallSwapsEveryFile(t *testing.T) {
	b, p, dir := layoutFixture(t, windowsLayoutZip(t, "1.2.0"))
	if err := b.InstallUpdate(context.Background()); err != nil {
		t.Fatal(err)
	}
	if readIn(t, dir, "Notes.exe") != "exe 1.2.0" || readIn(t, dir, update.WebView2LoaderName) != "dll 1.2.0" || readIn(t, dir, "Notes.exe.old") != "exe 1.0.0" {
		t.Fatalf("files after swap: exe=%q dll=%q old=%q", readIn(t, dir, "Notes.exe"), readIn(t, dir, update.WebView2LoaderName), readIn(t, dir, "Notes.exe.old"))
	}
	if len(p.relaunched) != 1 || p.relaunched[0] != filepath.Join(dir, "Notes.exe") || len(p.verified) != 1 {
		t.Fatalf("relaunched=%q verified=%q", p.relaunched, p.verified)
	}
	b.updaterFor().removeStaleOld()
	for _, name := range []string{"Notes.exe.old", update.WebView2LoaderName + ".old"} {
		if _, err := os.Lstat(filepath.Join(dir, name)); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s survived the cleanup: %v", name, err)
		}
	}
}

func TestFileLayoutInstallRefusesAStrayFile(t *testing.T) {
	b, p, dir := layoutFixture(t, windowsLayoutZip(t, "1.2.0", "README.txt"))
	if err := b.InstallUpdate(context.Background()); !errors.Is(err, errUpdateArchive) {
		t.Fatalf("install = %v, want %v", err, errUpdateArchive)
	}
	if got := readIn(t, dir, "Notes.exe"); got != "exe 1.0.0" || len(p.verified) != 0 {
		t.Fatalf("Notes.exe=%q verified=%v", got, p.verified)
	}
}

func failLoaderRename(loader, step string) func(string, string) error {
	return func(oldpath, newpath string) error {
		if (step == "aside" && oldpath == loader && newpath == loader+".old") ||
			(step == "into place" && oldpath == loader+".new" && newpath == loader) {
			return &os.LinkError{Op: "rename", Old: oldpath, New: newpath, Err: fs.ErrPermission}
		}
		return os.Rename(oldpath, newpath)
	}
}

func TestFileLayoutInstallRollsBackEarlierFiles(t *testing.T) {
	for _, step := range []string{"aside", "into place"} {
		t.Run(step, func(t *testing.T) {
			b, p, dir := layoutFixture(t, windowsLayoutZip(t, "1.2.0"))
			b.updaterFor().rename = failLoaderRename(filepath.Join(dir, update.WebView2LoaderName), step)
			if err := b.InstallUpdate(context.Background()); !errors.Is(err, errUpdateApply) {
				t.Fatalf("install = %v, want %v", err, errUpdateApply)
			}
			if got := fmt.Sprintf("%s / %s", readIn(t, dir, "Notes.exe"), readIn(t, dir, update.WebView2LoaderName)); got != "exe 1.0.0 / dll 1.0.0" {
				t.Fatalf("after failed swap: %s", got)
			}
			if len(p.relaunched) != 0 {
				t.Fatalf("relaunched %q after failed swap", p.relaunched)
			}
		})
	}
}

func TestInstallSwapFailureLogsNoPath(t *testing.T) {
	b, _, bundleDir := installFixture(t, "1.2.0", installBundleZip(t, installTestID, "1.2.0"))
	logs := &swapLogCapture{}
	b.logger = slog.New(logs)
	current, moves := filepath.Join(bundleDir, "Notes.app"), 0
	b.updaterFor().rename = func(oldpath, newpath string) error {
		if newpath == current {
			moves++
			if moves == 1 {
				return &os.LinkError{Op: "rename", Old: oldpath, New: newpath, Err: fs.ErrPermission}
			}
		}
		return os.Rename(oldpath, newpath)
	}
	if err := b.InstallUpdate(context.Background()); !errors.Is(err, errUpdateApply) {
		t.Fatalf("install = %v, want %v", err, errUpdateApply)
	}
	if got := runningExe(t, bundleDir); got != "#!old 1.0.0" {
		t.Fatalf("rollback did not restore running bundle: %q", got)
	}
	log := logs.text()
	assertNoPath(t, log, bundleDir, b.dataDir, os.TempDir())
	if !strings.Contains(log, "rename: permission denied") || strings.Contains(log, "Notes.app") {
		t.Fatalf("unexpected swap failure log:\n%s", log)
	}
}

func TestInstallRetryAfterFailedRollbackKeepsOldBundle(t *testing.T) {
	b, fp, bundleDir := installFixture(t, "1.2.0", installBundleZip(t, installTestID, "1.2.0"))
	logs := &swapLogCapture{}
	b.logger = slog.New(logs)
	current, failing := filepath.Join(bundleDir, "Notes.app"), true
	b.updaterFor().rename = func(oldpath, newpath string) error {
		if failing && newpath == current {
			return &os.LinkError{Op: "rename", Old: oldpath, New: newpath, Err: fs.ErrPermission}
		}
		return os.Rename(oldpath, newpath)
	}
	if err := b.InstallUpdate(context.Background()); !errors.Is(err, errUpdateApply) {
		t.Fatalf("install = %v, want %v", err, errUpdateApply)
	}
	if _, err := os.Lstat(current); !os.IsNotExist(err) {
		t.Fatalf("running bundle still present after failed rollback: %v", err)
	}
	oldExe := filepath.Join(current+".old", "Contents", "MacOS", "Notes")
	if got, err := os.ReadFile(oldExe); err != nil || string(got) != "#!old 1.0.0" {
		t.Fatalf(".old should hold running bundle, got %q, %v", got, err)
	}
	failing = false
	if err := b.InstallUpdate(context.Background()); !errors.Is(err, errUpdateApply) {
		t.Fatalf("retry over missing bundle = %v, want %v", err, errUpdateApply)
	}
	if got, err := os.ReadFile(oldExe); err != nil || string(got) != "#!old 1.0.0" || len(fp.relaunched) != 0 {
		t.Fatalf("retry damaged .old or relaunched: %q %v %v", got, err, fp.relaunched)
	}
	log := logs.text()
	if !strings.Contains(log, "ROLLBACK FAILED") || !strings.Contains(log, "the app bundle is missing, so the update was not applied") || strings.Contains(log, "Notes.app") {
		t.Fatalf("unexpected retry log:\n%s", log)
	}
	assertNoPath(t, log, bundleDir, b.dataDir, os.TempDir())
}

func optionalUnits(t *testing.T, have, want string) (dir, staged string, units []update.Unit) {
	t.Helper()
	dir, staged = t.TempDir(), t.TempDir()
	for at, version := range map[string]string{dir: have, staged: want} {
		files := map[string]string{"Notes.exe": "exe"}
		if version != "" {
			files["Notes.resources/helper"] = version
		}
		writeTree(t, at, files)
	}
	return dir, staged, []update.Unit{
		{Rel: "Notes.exe", Current: filepath.Join(dir, "Notes.exe")},
		{Rel: "Notes.resources", Current: filepath.Join(dir, "Notes.resources"), Optional: true},
	}
}

func helpers(t *testing.T, dir string) map[string]string {
	t.Helper()
	found, err := filepath.Glob(filepath.Join(dir, "Notes.resources*", "helper"))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, name := range found {
		body, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		out[strings.TrimPrefix(filepath.Base(filepath.Dir(name)), "Notes")] = string(body)
	}
	return out
}

func TestSwapTakesAnOptionalUnitEitherVersionLacks(t *testing.T) {
	for _, c := range []struct {
		have, want string
		after      map[string]string
	}{
		{"1", "2", map[string]string{".resources": "2", ".resources.old": "1"}},
		{"", "2", map[string]string{".resources": "2"}},
		{"1", "", map[string]string{".resources.old": "1"}},
		{"", "", map[string]string{}},
	} {
		b, _ := newTestBattery(t)
		dir, staged, units := optionalUnits(t, c.have, c.want)
		writeTree(t, dir, map[string]string{"Notes.resources.old/helper": "0", "Notes.resources.new/helper": "0"})
		if !(&updater{b: b}).swap(staged, units) {
			t.Fatalf("%q to %q: swap failed", c.have, c.want)
		}
		if got := helpers(t, dir); !maps.Equal(got, c.after) {
			t.Errorf("%q to %q: %v, want %v", c.have, c.want, got, c.after)
		}
	}
}

func TestSwapRollsBackAnOptionalUnit(t *testing.T) {
	for _, c := range []struct{ have, want string }{{"1", "2"}, {"", "2"}, {"1", ""}} {
		b, _ := newTestBattery(t)
		dir, staged, units := optionalUnits(t, c.have, c.want)
		units[0], units[1] = units[1], units[0]
		u := &updater{b: b, rename: func(from, to string) error {
			if strings.HasSuffix(from, "Notes.exe.new") {
				return errors.New("in use")
			}
			return os.Rename(from, to)
		}}
		if u.swap(staged, units) {
			t.Fatalf("%q to %q: swap reported success", c.have, c.want)
		}
		if got := helpers(t, dir)[".resources"]; got != c.have {
			t.Errorf("%q to %q: folder holds %q after rollback, want %q", c.have, c.want, got, c.have)
		}
	}
}

func TestSwapRefusesAHalfCopiedOptionalUnit(t *testing.T) {
	for _, have := range []string{"1", ""} {
		b, _ := newTestBattery(t)
		dir, staged, units := optionalUnits(t, have, "2")
		u := &updater{b: b, moveTree: func(src, dst string) error {
			if !strings.HasSuffix(src, "Notes.resources") {
				return update.MoveTree(src, dst)
			}
			writeTree(t, dst, map[string]string{"first": "2"})
			return &fs.PathError{Op: "open", Path: filepath.Join(src, "helper"), Err: fs.ErrNotExist}
		}}
		if u.swap(staged, units) {
			t.Errorf("from %q: swap reported success with half the folder", have)
		}
		if got := helpers(t, dir)[".resources"]; got != have {
			t.Errorf("from %q: folder holds %q, want %q", have, got, have)
		}
		if _, err := os.Lstat(filepath.Join(dir, "Notes.exe.old")); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("from %q: executable was moved: %v", have, err)
		}
	}
}

func TestSwapStillNeedsARequiredUnit(t *testing.T) {
	b, _ := newTestBattery(t)
	dir, staged, units := optionalUnits(t, "1", "2")
	if err := os.Remove(filepath.Join(staged, "Notes.exe")); err != nil {
		t.Fatal(err)
	}
	if (&updater{b: b}).swap(staged, units) {
		t.Fatal("swap accepted an update without its executable")
	}
	if got := helpers(t, dir)[".resources"]; got != "1" {
		t.Fatalf("folder holds %q, want installed copy", got)
	}
}

func TestSQLGrantStoreEnsureSchema_TransientDialectProbeFailsClosed(t *testing.T) {
	sqltest.AssertTransientDialectProbeFailsClosed(t, func(ctx context.Context, db *sql.DB) error {
		return newSQLGrantStore(db).ensureSchema(ctx)
	})
}

func TestCheckNamesWhatIsWrongWithTheFeed(t *testing.T) {
	feed := newUpdateFeedServer(t, "1.2.0")
	unsigned := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".sig") {
			http.NotFound(w, r)
			return
		}
		feed.srv.Config.Handler.ServeHTTP(w, r)
	}))
	defer unsigned.Close()
	stranger, _, _ := ed25519.GenerateKey(nil)
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	for name, tc := range map[string]struct {
		ctx         context.Context
		url, pubHex string
		platformKey string
		want        error
	}{
		"a feed with no signature beside it": {context.Background(), unsigned.URL, feed.pubHex, "", errUpdateFeedFetch},
		"a feed another key signed":          {context.Background(), feed.srv.URL, hex.EncodeToString(stranger), "", errUpdateFeedBad},
		"a feed with nothing for this OS":    {context.Background(), feed.srv.URL, feed.pubHex, "plan9-mips", errUpdateNoEntry},
		"a caller that already gave up":      {cancelled, feed.srv.URL, feed.pubHex, "", ErrCancelled},
	} {
		b, _ := updateTestBattery(t, tc.url+"/manifest.json", tc.pubHex, "1.0.0", "Notes.app", t.TempDir())
		b.dataDir = t.TempDir()
		b.SetUpdatePlatformKey(tc.platformKey)
		if _, err := b.CheckForUpdates(tc.ctx); err != tc.want {
			t.Errorf("%s: check = %v, want %v", name, err, tc.want)
		}
		if err := b.InstallUpdate(tc.ctx); err != tc.want {
			t.Errorf("%s: install = %v, want %v", name, err, tc.want)
		}
		if tc.want != ErrCancelled && b.updaterFor().checkAndNotify(tc.ctx) {
			t.Errorf("%s: a failed scheduled check stopped the loop", name)
		}
	}
	long := strings.Repeat("n", updateNotesLimit+1)
	if got := clipNotes(long); got != long[:updateNotesLimit] || clipNotes("short") != "short" {
		t.Errorf("clipNotes kept %d bytes of %d, want %d", len(got), len(long), updateNotesLimit)
	}
}

func TestInstallNamesTheStepThatFailed(t *testing.T) {
	good := installBundleZip(t, installTestID, "1.2.0")
	other := buildUpdateZip(t, []string{"Other.app/"}, []struct{ name, body string }{{"Other.app/Contents/MacOS/Other", "#!other"}})
	for name, tc := range map[string]struct {
		signed, served []byte
		arrange        func(t *testing.T, b *Battery)
		want           error
		log            string
	}{
		"an archive longer than the feed says": {good, append(bytes.Clone(good), 0), nil, errUpdateArchive, "update archive download failed"},
		"an archive of another bundle":         {other, other, nil, errUpdateArchive, "update archive extraction refused"},
		"a data directory that is a file": {good, good, func(t *testing.T, b *Battery) {
			b.dataDir = filepath.Join(b.dataDir, "a-file")
			mustWrite(t, b.dataDir, "x")
		}, errUpdateApply, "the update lock could not be taken"},
	} {
		b, fp, bundleDir := installFixtureServing(t, "1.2.0", tc.signed, tc.served)
		logs := &swapLogCapture{}
		b.logger = slog.New(logs)
		kept := b.dataDir
		if tc.arrange != nil {
			tc.arrange(t, b)
		}
		if err := b.InstallUpdate(context.Background()); err != tc.want {
			t.Errorf("%s: install = %v, want %v", name, err, tc.want)
		}
		if !strings.Contains(logs.text(), tc.log) {
			t.Errorf("%s: log = %q, want %q", name, logs.text(), tc.log)
		}
		b.dataDir = kept
		if got := runningExe(t, bundleDir); got != "#!old 1.0.0" || len(fp.verified)+len(fp.relaunched) != 0 {
			t.Errorf("%s: running bundle %q, apply steps %v %v", name, got, fp.verified, fp.relaunched)
		}
	}
}

type cannotRelaunch struct{ *fakeUpdatePlatform }

func (cannotRelaunch) Relaunch(string) error { return errors.New("exec format error") }

func TestInstallThatCannotRelaunchStaysInstalled(t *testing.T) {
	b, fp, bundleDir := installFixture(t, "1.2.0", installBundleZip(t, installTestID, "1.2.0"))
	logs := &swapLogCapture{}
	b.logger = slog.New(logs)
	b.updaterFor().platform = cannotRelaunch{fp}
	if err := b.InstallUpdate(context.Background()); err != errUpdateApply {
		t.Fatalf("install = %v, want %v", err, errUpdateApply)
	}
	if got := runningExe(t, bundleDir); got != "#!new 1.2.0" {
		t.Fatalf("bundle in place = %q, want the new one", got)
	}
	if !strings.Contains(logs.text(), "relaunching the updated bundle failed error=exec format error") {
		t.Fatalf("log = %q", logs.text())
	}
	if err := b.InstallUpdate(context.Background()); err != errUpdateInstalled {
		t.Fatalf("a second install = %v, want %v", err, errUpdateInstalled)
	}
}
