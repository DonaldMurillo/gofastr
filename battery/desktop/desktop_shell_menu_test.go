package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/i18n"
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
