package ui

import (
	"context"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
)

func testConfirmSlot(titleID, bodyID, title, body, rpcPath, rpcMethod string) *confirmDialogSlot {
	return &confirmDialogSlot{titleID: titleID, bodyID: bodyID, title: title, body: body, rpcPath: rpcPath, rpcMethod: rpcMethod, confirmLabel: "OK", cancelLabel: "Cancel"}
}

func TestModal_TitleXSS(t *testing.T) {
	t.Parallel()
	h := testConfirmSlot("test-modal-title-xss-title", "test-modal-title-xss-body", `<script>alert("xss")</script>`, "Safe body", "", "").Render()
	mustNotContain(t, h, "<script>")
	mustContain(t, h, "&lt;script&gt;")
}

func TestModal_BodyXSS(t *testing.T) {
	t.Parallel()
	h := testConfirmSlot("test-modal-body-xss-title", "test-modal-body-xss-body", "Safe title", `<img src=x onerror="alert(1)">`, "", "").Render()
	mustNotContain(t, h, "<img")
	mustContain(t, h, "&lt;img")
}

func TestModal_ActionURLXSS(t *testing.T) {
	t.Parallel()
	mustPanicSub(t, "same-origin", func() {
		_ = testConfirmSlot("test-modal-url-xss-title", "test-modal-url-xss-body", "Delete?", "Sure?", `javascript:alert(1)`, "POST").Render()
	})
}

func TestModal_ClassInjection(t *testing.T) {
	t.Parallel()
	h := testConfirmSlot("x-title", "x-body", "Title", `Body"><script>alert(1)</script><span class="`, "", "").Render()
	mustNotContain(t, h, "<script>", `class=""><script`)
}

func TestModal_IDInjection(t *testing.T) {
	t.Parallel()
	h := testConfirmSlot(`my-modal"><script>alert(1)</script>`, `my-modal-body"><img src=x onerror=alert(1)>`, "Test", "Body", "", "").Render()
	mustNotContain(t, h, "<script>", "<img")
}

func TestModal_EmptyBodyHandled(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() {
		ConfirmAction(ConfirmActionConfig{Name: "test-modal-empty", TriggerLabel: "Open", Title: "Title", Body: "", RPCPath: "/test"})
	})
}

func TestDrawer_TitleXSS(t *testing.T) {
	t.Parallel()
	h := sidebarBodyRegion(context.Background(), SidebarConfig{Title: `<script>alert("xss")</script>`, Items: []SidebarItem{{Label: "Home", Href: "/"}}}, "t", "fui-sidebar fui-sidebar__body")
	mustNotContain(t, h, "<script>")
	mustContain(t, h, "&lt;script&gt;")
}

func TestDrawer_BodyXSS(t *testing.T) {
	t.Parallel()
	h := sidebarBodyRegion(context.Background(), SidebarConfig{Items: []SidebarItem{{Label: `<img src=x onerror="alert(1)">`, Href: "/safe"}}}, "t", "fui-sidebar fui-sidebar__body")
	mustNotContain(t, h, "<img")
	mustContain(t, h, "&lt;img")
}

func TestDrawer_PositionInjection(t *testing.T) {
	t.Parallel()
	h := Sidebar(SidebarConfig{Title: "Nav", Items: []SidebarItem{{Label: "Home", Href: "/"}}, DrawerName: `drawer"><script>alert(1)</script>`}).Render()
	mustNotContain(t, h, "<script>")
}

func TestDrawer_ClassInjection(t *testing.T) {
	t.Parallel()
	h := string(sidebarBodyRegion(context.Background(), SidebarConfig{Items: []SidebarItem{{Label: `" onclick="alert(1)" data-x="`, Href: "/safe"}}}, "t", "fui-sidebar fui-sidebar__body"))
	mustClass(t, h, "fui-sidebar__label")
}

func TestDropdown_ItemsXSS(t *testing.T) {
	t.Parallel()
	h := Menu(MenuConfig{Label: "Menu", Items: []MenuItem{{Label: `<script>alert(1)</script>`}}})
	mustNotContain(t, h, "<script>")
	mustContain(t, h, "&lt;script&gt;")
}

func TestDropdown_ItemValueXSS(t *testing.T) {
	t.Parallel()
	mustNotContain(t, Menu(MenuConfig{Label: "Menu", Items: []MenuItem{{Label: "Click", Href: `javascript:alert(1)`}}}), `javascript:`)
}

func TestDropdown_ClassInjection(t *testing.T) {
	t.Parallel()
	mustNotContain(t, Menu(MenuConfig{Label: "Menu", PanelClass: `" onclick="alert(1)`, Items: []MenuItem{{Label: "Safe"}}}), "<script>", ` onclick="alert(1)`)
}

func TestDropdown_EmptyItemsHandled(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { Menu(MenuConfig{Label: "Empty"}) })
}

func TestMenu_ItemsXSS(t *testing.T) {
	t.Parallel()
	mustNotContain(t, Menu(MenuConfig{Label: "Menu", Items: []MenuItem{{Label: `"><iframe src="data:text/html,<script>alert(1)</script>">`}}}), "<iframe", "<script>")
}

func TestMenu_ItemsHrefXSS(t *testing.T) {
	t.Parallel()
	h := Menu(MenuConfig{Label: "Menu", Items: []MenuItem{{Label: "Evil", Href: `javascript:alert(document.cookie)`}, {Label: "Data", Href: `data:text/html,<script>alert(1)</script>`}}})
	mustNotContain(t, h, `javascript:alert`, `href="data:text/html,<script>`)
}

func TestMenu_ClassInjection(t *testing.T) {
	t.Parallel()
	mustNotContain(t, Menu(MenuConfig{Label: "Menu", TriggerClass: `"><script>alert(1)</script>`, Items: []MenuItem{{Label: "Safe"}}}), "<script>")
}

func TestCommandPalette_ItemsXSS(t *testing.T) {
	t.Parallel()
	trigger, _ := CommandPalette(CommandPaletteConfig{RPCPath: "/commands", FallbackHref: "/search", TriggerLabel: `<script>alert("xss")</script>`})
	mustNotContain(t, trigger, "<script>")
	mustContain(t, trigger, "&lt;script&gt;")
}

func TestCommandPalette_PlaceholderXSS(t *testing.T) {
	t.Parallel()
	_, palette := CommandPalette(CommandPaletteConfig{RPCPath: "/commands", FallbackHref: "/search", Placeholder: `<img src=x onerror="alert(1)">`})
	h := palette.Definition().Slots[0].Component.Render()
	mustNotContain(t, h, "<img")
	mustContain(t, h, `placeholder="&lt;img src=x onerror=`)
}

func TestCommandPalette_ClassInjection(t *testing.T) {
	t.Parallel()
	trigger, palette := CommandPalette(CommandPaletteConfig{Name: `cmd"><script>alert(1)</script>`, RPCPath: "/commands", FallbackHref: "/search"})
	h := string(trigger) + string(palette.Definition().Slots[0].Component.Render())
	mustNotContainS(t, h, "<script>")
	if !strings.Contains(h, "cmd&#34;&gt;&lt;script&gt;") && !strings.Contains(h, "cmd&quot;&gt;&lt;script&gt;") {
		t.Fatalf("escaped palette name is missing: %s", h)
	}
}

func TestPaletteHrefDropsUnsafeSchemes(t *testing.T) {
	slot := &commandPaletteSlot{
		widgetName: "cmdk",
		options:    paletteCommandsToOptions([]PaletteCommand{{Label: "Evil", Href: "javascript:alert(1)"}, {Label: "Docs", Href: "/docs"}}),
	}
	h := strings.ToLower(string(slot.Render()))
	mustNotContainS(t, h, "javascript:")
	mustContainS(t, h, `data-cui-push-state="/docs"`)
}

func TestNotification_TitleXSS(t *testing.T) {
	t.Parallel()
	h := Notification(NotificationConfig{Title: `<script>alert("xss")</script>`})
	mustNotContain(t, h, "<script>")
	mustContain(t, h, "&lt;script&gt;")
}

func TestNotification_MessageXSS(t *testing.T) {
	t.Parallel()
	mustNotContain(t, Notification(NotificationConfig{Title: "Alert", Body: `<img src=x onerror="alert(1)">`}), "<img")
}

func TestNotification_ActionLinkXSS(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() {
		Notification(NotificationConfig{Title: "Dismiss me", DismissHref: `javascript:alert(1)`, Island: headless.Island{Endpoint: "/island/n", Signal: "n"}})
	})
}

func TestNotification_TypeInjection(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() {
		Notification(NotificationConfig{Title: "Test", Variant: StatusVariant(`<script>alert(1)</script>`)})
	})
}

func TestNotification_ClassInjection(t *testing.T) {
	t.Parallel()
	h := string(Notification(NotificationConfig{Title: "Test", Class: `" onclick="alert(1)`}))
	mustNotAttrBreakout(t, h, `onclick="alert(1)`)
	mustNotContainS(t, h, "<script>")
}

func TestNotification_EmptyTitleHandled(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { Notification(NotificationConfig{Title: ""}) })
}

func TestNotification_VeryLongMessage(t *testing.T) {
	t.Parallel()
	h := Notification(NotificationConfig{Title: "Long", Body: strings.Repeat(`<script>alert("xss")</script> `, 1000)})
	mustNotContain(t, h, "<script>")
	mustContain(t, h, "&lt;script&gt;")
}

func TestNotificationBell_ClassInjection(t *testing.T) {
	t.Parallel()
	trigger, _ := NotificationBell(NotificationBellConfig{Name: "bell", Label: "Notifications", Href: "/notifications", Class: `" onclick="alert(1)`})
	h := string(trigger)
	mustNotContainS(t, h, `<script>`)
	mustNotAttrBreakout(t, h, `onclick="alert(1)`)
}

func TestNotification_VariantHandling(t *testing.T) {
	t.Parallel()
	for _, v := range []StatusVariant{StatusSuccess, StatusWarning, StatusDanger, StatusInfo, StatusNeutral} {
		h := Notification(NotificationConfig{Title: "Test", Variant: v})
		mustContain(t, h, "fui-notification--"+string(v))
		mustNotContain(t, h, `"><script`)
	}
}

func TestNotification_ConcurrentRender(t *testing.T) {
	t.Parallel()
	var wg sync.WaitGroup
	errs := make(chan string, 50)
	for i := range 50 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			h := string(Notification(NotificationConfig{Title: "Concurrent-" + strings.Repeat("x", id%100), Body: `<script>alert(` + strings.Repeat("A", id%50) + `)</script>`, Variant: StatusInfo}))
			if strings.Contains(h, "<script>") {
				errs <- "concurrent-xss-leak"
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Errorf("SECURITY: [notification-concurrent-render] %s", e)
	}
}

func TestFileUpload_ActionXSS(t *testing.T) {
	t.Parallel()
	h := FileUpload(FileUploadConfig{Name: `javascript:alert(1)`, Label: "Upload"})
	mustNotContain(t, h, `href="javascript:`)
	mustContain(t, h, `name="`)
}

func TestFileUpload_ClassInjection(t *testing.T) {
	t.Parallel()
	h := string(FileUpload(FileUploadConfig{Name: "upload", Label: "Upload", Class: `" onclick="alert(1)`}))
	mustNotAttrBreakout(t, h, `onclick="alert(1)`)
	mustNotContainS(t, h, "<script>")
}

func TestFileUpload_AcceptInjection(t *testing.T) {
	t.Parallel()
	h := string(FileUpload(FileUploadConfig{Name: "upload", Label: "Upload", Accept: `image/*" onclick="alert(1)" x="`}))
	mustNotAttrBreakout(t, h, `onclick="alert(1)"`)
}

func TestFileUpload_MultipleAttribute(t *testing.T) {
	t.Parallel()
	mustContain(t, FileUpload(FileUploadConfig{Name: "upload", Label: "Upload", Multiple: true}), `multiple=""`)
}

func TestFileUpload_IDInjection(t *testing.T) {
	t.Parallel()
	mustNotContain(t, FileUpload(FileUploadConfig{Name: `my-id"><script>alert(1)</script>`, Label: "Upload"}), "<script>")
}

func TestFileUpload_EmptyActionHandled(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { FileUpload(FileUploadConfig{Name: "", Label: "Upload"}) })
}

func TestDropzone_ActionXSS(t *testing.T) {
	t.Parallel()
	h := FileDropzone(FileDropzoneConfig{Name: `drop" autofocus onfocus="alert(1)`, Label: "Drop files"})
	mustNotContain(t, h, `" autofocus`, ` onfocus="`)
	mustContain(t, h, `name="drop&quot; autofocus onfocus=&quot;alert(1)"`)
}

func TestDropzone_ClassInjection(t *testing.T) {
	t.Parallel()
	h := string(FileDropzone(FileDropzoneConfig{Name: "drop", Label: "Drop", Class: `" onmouseover="alert(1)`}))
	mustNotAttrBreakout(t, h, `onmouseover="alert(1)`)
	mustNotContainS(t, h, "<script>")
}

func TestDropzone_MaxSizeEnforced(t *testing.T) {
	t.Parallel()
	h := FileDropzone(FileDropzoneConfig{Name: "drop", Label: "Drop", MaxSizeMB: 10})
	mustContain(t, h, "10 MB")
	mustNotContain(t, h, "<script>")
}

func TestDropzone_AcceptAttributeSafe(t *testing.T) {
	t.Parallel()
	h := string(FileDropzone(FileDropzoneConfig{Name: "drop", Label: "Drop", Accept: `.pdf" onfocus="alert(1)" data-x="`}))
	mustNotAttrBreakout(t, h, `onfocus="alert(1)"`)
}

func TestLanguageMenuRefusesUnsafePaths(t *testing.T) {
	hrefRe := regexp.MustCompile(`href="([^"]*)"`)
	happy := LanguageMenu(LanguageMenuConfig{Ctx: languageMenuCtx("es", "/es/pricing?plan=pro")})
	mustContain(t, happy, `href="/pricing?plan=pro"`, `href="/fr/pricing?plan=pro"`)
	for _, tc := range []struct{ name, target string }{
		{"double-slash", "/es//evil.example"},
		{"encoded-double-slash", "/es/%2F/evil.example"},
		{"encoded-backslash", "/es/%5Cevil.example"},
		{"dot-dot", "/es/.."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := string(LanguageMenu(LanguageMenuConfig{Ctx: languageMenuCtx("es", tc.target)}))
			matches := hrefRe.FindAllStringSubmatch(out, -1)
			fatalIf(t, len(matches) == 0, "expected alternate links in output:\n%s", out)
			for _, m := range matches {
				failIf(t, !handler.IsSafeRelativePath(m[1]) || strings.Contains(m[1], "evil.example"), "SECURITY: LanguageMenu(%q) emitted unsafe alternate href %q", tc.target, m[1])
			}
		})
	}
}

func TestResponsiveCacheRace(t *testing.T) {
	var wg sync.WaitGroup
	wg.Add(64)
	for g := range 64 {
		go func(i int) {
			defer wg.Done()
			below := StackBelowMD
			if i%2 == 1 {
				below = StackBelowLG
			}
			for range 50 {
				if len(Responsive(ResponsiveConfig{Below: below}, render.Text("d"), render.Text("m"))) == 0 {
					t.Errorf("SECURITY: [responsive-cache-race] empty output for %q", below)
				}
			}
		}(g)
	}
	wg.Wait()
	mustContain(t, Responsive(ResponsiveConfig{Below: StackBelowLG}, render.Text("d"), render.Text("m")),
		"fui-responsive__desktop", "fui-responsive__mobile", "d", "m")
}

type testRoleKey struct{}

func TestSidebarRolesFilterEveryRenderPath(t *testing.T) {
	prev := rolesExtractor
	SetRolesExtractor(func(ctx context.Context) []string {
		roles, _ := ctx.Value(testRoleKey{}).([]string)
		return roles
	})
	t.Cleanup(func() { rolesExtractor = prev })
	adminCtx := context.WithValue(context.Background(), testRoleKey{}, []string{"admin"})
	guestCtx := context.WithValue(context.Background(), testRoleKey{}, []string{"guest"})
	cfg := SidebarConfig{Items: []SidebarItem{{Label: "Dashboard", Href: "/"}, {Label: "Admin Billing", Href: "/admin/billing", Roles: []string{"admin"}}}}
	mustContain(t, component.RenderComponentCtx(adminCtx, Sidebar(cfg)), "/admin/billing")
	adminBodyCfg := cfg
	adminBodyCfg.Ctx = adminCtx
	mustContain(t, SidebarBody(adminBodyCfg), "/admin/billing")
	for _, s := range []struct {
		name string
		html render.HTML
	}{
		{"Sidebar.RenderCtx(guest)", component.RenderComponentCtx(guestCtx, Sidebar(cfg))},
		{"Sidebar.Render()", Sidebar(cfg).Render()},
		{"sidebarDrawerSlot.Render()", sidebarDrawerSlot{cfg: cfg}.Render()},
		{"SidebarBody(no-ctx)", SidebarBody(cfg)},
		{"SidebarBody(guest)", SidebarBody(SidebarConfig{Ctx: guestCtx, Items: cfg.Items})},
	} {
		t.Run(s.name, func(t *testing.T) {
			mustNotContain(t, s.html, "/admin/billing", "Admin Billing")
			mustContain(t, s.html, `href="/"`)
		})
	}
}

func TestLightboxCaptionStaysTextMode(t *testing.T) {
	payload := `"><img src=x onerror=alert(1)>`
	h := (&lightboxSlot{name: "lb", label: payload, navArrows: true, showCaption: true, allowDownload: true}).Render()
	mustNotContain(t, h, `data-cui-signal-mode="html"`, payload, "<img src=x")
	mustContain(t, h, `data-cui-signal-attr="src"`, `data-cui-signal-attr="href"`, "&lt;img")
}
