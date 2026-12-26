package themecmd

import (
	"bytes"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/runtime/minify"
	"github.com/DonaldMurillo/gofastr/framework/gallery"
	uitheme "github.com/DonaldMurillo/gofastr/framework/ui/theme"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

func newTestServer(t *testing.T) *ThemeEditServer {
	t.Helper()
	outDir := filepath.Join(t.TempDir(), "theme")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatal(err)
	}
	base := uitheme.Default()
	a := app.NewApp("theme-edit-test").WithTheme(base)
	a.Register("/preview", &GalleryPreviewScreen{}, nil)
	return &ThemeEditServer{
		Host:    uihost.New(a),
		Base:    base,
		Working: base,
		OutPath: filepath.Join(outDir, "theme.go"),
		Hosts:   []string{"127.0.0.1:0"},
		Origins: []string{"http://127.0.0.1:0"},
		Token:   "test-token", // not-a-secret: fixture bearer for the in-process test server
	}
}

func doThemeReq(srv *ThemeEditServer, method, path, body, host, origin string, withAuth bool) *httptest.ResponseRecorder {
	var r io.Reader
	if body != "" {
		r = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, r)
	if host != "" {
		req.Host = host
	} else {
		req.Host = "127.0.0.1:0"
	}
	if withAuth {
		req.Header.Set("Authorization", "Bearer "+srv.Token)
	}
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	return rec
}

func TestThemeEditCSPExemptionIsLocal(t *testing.T) {
	page, err := os.ReadFile("theme_edit_page.go")
	if err != nil {
		t.Fatal(err)
	}
	server, err := os.ReadFile("theme_edit.go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(strings.ReplaceAll(string(page), "\r\n", "\n"), "// check-csp:ignore-file\n") {
		t.Error("theme_edit_page.go lacks the exemption for its inline script and style")
	}
	if strings.HasPrefix(strings.ReplaceAll(string(server), "\r\n", "\n"), "// check-csp:ignore-file\n") {
		t.Error("theme_edit.go carries a CSP exemption despite emitting no inline script or style")
	}
}

func TestThemeEditVariantCSSCarriesEditedValue(t *testing.T) {
	srv := newTestServer(t)
	hash, err := srv.applyToken("color-primary", "#B91C1C")
	if err != nil || hash == "" {
		t.Fatalf("applyToken: hash=%q err=%v", hash, err)
	}
	rec := httptest.NewRecorder()
	srv.Host.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/__gofastr/app.css?t="+hash, nil))
	if rec.Code != 200 {
		t.Fatalf("app.css?t=%s: status %d", hash, rec.Code)
	}
	if !strings.Contains(rec.Body.String(), minify.ServedCSS("--color-primary: #B91C1C")) {
		t.Fatalf("variant CSS missing edited value:\n%s", clitest.Truncate(rec.Body.String(), 400))
	}
	if cc := rec.Header().Get("Cache-Control"); !strings.Contains(cc, "immutable") {
		t.Errorf("variant Cache-Control = %q, want immutable", cc)
	}
}

func TestThemeEditApplyRejectsInvalidValue(t *testing.T) {
	srv := newTestServer(t)
	before := srv.Working.Colors.Primary.Value
	_, err := srv.applyToken("color-primary", "red; --x:}body{display:none}")
	if err == nil {
		t.Fatal("ApplyTokens accepted a CSS-escaping value")
	}
	if !strings.Contains(err.Error(), "color-primary") {
		t.Errorf("error does not name offending key: %v", err)
	}
	if srv.Working.Colors.Primary.Value != before {
		t.Error("working theme mutated despite rejection")
	}
}

func TestThemeEditApplyRejectsUnknownKey(t *testing.T) {
	if _, err := newTestServer(t).applyToken("color-nonexistent", "#000000"); err == nil {
		t.Fatal("ApplyTokens accepted an unknown key")
	}
}

func rejectSmuggledApply(t *testing.T, body, what, why string) {
	t.Helper()
	srv := newTestServer(t)
	before := srv.Working.Colors.Primary.Value
	rec := doThemeReq(srv, http.MethodPost, "http://127.0.0.1:0/__theme/apply", body, "", "", true)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("POST /__theme/apply with %s returned %d %q — %s; want 400", what, rec.Code, rec.Body.String(), why)
	}
	if after := srv.Working.Colors.Primary.Value; after != before {
		t.Errorf("%s mutated color-primary %q -> %q", what, before, after)
	}
}

func TestThemeApplyRejectsDuplicateKeys(t *testing.T) {
	t.Parallel()
	rejectSmuggledApply(t,
		`{"key":"color-primary","value":"#00FF00","key":"color-primary","value":"#FF0000"}`,
		"duplicate key/value pairs", "last-wins smuggled the second value")
}

func TestThemeApplyRejectsCaseFoldedKeys(t *testing.T) {
	t.Parallel()
	rejectSmuggledApply(t,
		`{"key":"color-primary","value":"#00FF00","Key":"color-primary","Value":"#FF0000"}`,
		"case-folded Key/Value keys", "the folded spelling still binds the field last-wins")
}

func TestTokenControlType(t *testing.T) {
	for _, c := range []struct{ key, want string }{
		{"color-primary", "color"}, {"dark.color-primary", "color"}, {"color-text-muted", "color"},
		{"z-modal", "number"}, {"font-weight-bold", "number"},
		{"spacing-md", "number-px"}, {"radii-lg", "number-px"}, {"breakpoint-md", "number-px"},
		{"component.density", "select"}, {"component.button.treatment", "select"}, {"component.field.radius", "select"},
		{"shadow-md", "text"}, {"duration-fast", "text"}, {"easing-spring", "text"},
		{"text-base", "text"}, {"tk-kw", "text"}, {"dark.tk-kw", "text"}, {"unknown-future-token", "text"},
	} {
		if got := tokenControlType(c.key); got != c.want {
			t.Errorf("tokenControlType(%q) = %q, want %q", c.key, got, c.want)
		}
	}
}

func renderControlsBody(t *testing.T, srv *ThemeEditServer) string {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Host = "127.0.0.1:0"
	srv.ServeControlsPage(rec, req)
	if rec.Code != 200 {
		t.Fatalf("controls page status %d, want 200", rec.Code)
	}
	return rec.Body.String()
}

func TestThemeEditControlsPageContainsTokenControls(t *testing.T) {
	body := renderControlsBody(t, newTestServer(t))
	if !strings.Contains(body, `data-token="color-primary"`) { // not-a-secret: DOM attribute selector
		t.Errorf("controls page missing color-primary:\n%s", clitest.Truncate(body, 400))
	}
	if !strings.Contains(body, `name="theme-edit-token"`) {
		t.Error(`controls page missing name="theme-edit-token"`)
	}
}

func checkComponentSelectsOrderAndMarkup(t *testing.T, body string) {
	t.Helper()
	last := -1
	for _, o := range uitheme.Options() {
		at := strings.Index(body, `data-token="component.`+o.Key+`"`) // not-a-secret: control selector
		if at <= last {
			t.Errorf("component option %q renders out of catalogue order", o.Key)
		}
		if at == -1 || !strings.Contains(body[max(0, at-40):at], "<select") {
			t.Errorf("component option %q renders as something other than a select", o.Key)
		}
		last = at
	}
}

func TestThemeEditComponentOptionsRenderAsSelects(t *testing.T) {
	body := renderControlsBody(t, newTestServer(t))
	for _, m := range []string{"filled", "outline", "soft"} {
		if !strings.Contains(body, `value="`+m+`">`+m+`</option>`) {
			t.Errorf("button treatment select missing member %q", m)
		}
	}
	if !strings.Contains(body, `selected="" value="filled">filled</option>`) {
		t.Error("button treatment select does not preselect filled")
	}
	checkComponentSelectsOrderAndMarkup(t, body)
	labelFor := regexp.MustCompile(`<label[^>]*for="([^"]+)"[^>]*>Button treatment</label>`).FindStringSubmatch(body)
	if labelFor == nil {
		t.Fatal("Button treatment label missing or carries no for")
	}
	treatment := regexp.MustCompile(`<select[^>]*data-token="component.button.treatment"[^>]*>`).FindString(body) // not-a-secret: control selector
	if !strings.Contains(treatment, ` id="`+labelFor[1]+`"`) {
		t.Errorf("label for=%q != select id: %s", labelFor[1], treatment)
	}
	iColors, iComp, iDark := strings.Index(body, "Colors ("), strings.Index(body, "Component options (5)"), strings.Index(body, "Colors (dark)")
	if iColors < 0 || iComp < 0 || iDark < 0 || !(iColors < iComp && iComp < iDark) {
		t.Errorf("Component options group ordering invalid: colors=%d comp=%d dark=%d", iColors, iComp, iDark)
	}
}

func TestThemeEditApplyRequiresBearerToken(t *testing.T) {
	rec := doThemeReq(newTestServer(t), http.MethodPost, "/__theme/apply", `{"key":"color-primary","value":"#000"}`, "", "", false)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("apply without token: status %d, want 401", rec.Code)
	}
}

func TestThemeEditWritebackHTTP(t *testing.T) {
	srv := newTestServer(t)
	rec := doThemeReq(srv, http.MethodPost, "/__theme/writeback", `{}`, "", "", true)
	if rec.Code != 200 {
		t.Fatalf("writeback: status %d — body: %s", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(srv.OutPath); err != nil {
		t.Errorf("writeback did not create %s: %v", srv.OutPath, err)
	}
}

func TestThemeEditTokenIs32RandomBytes(t *testing.T) {
	tok, err := NewThemeEditToken()
	if err != nil {
		t.Fatal(err)
	}
	if raw, err := hex.DecodeString(tok); err != nil || len(raw) != 32 {
		t.Fatalf("token %q is not 32 hex-encoded bytes (err %v)", tok, err)
	}
}

func TestThemeEditHostGuard(t *testing.T) {
	rec := doThemeReq(newTestServer(t), http.MethodGet, "/", "", "evil.example.com:8080", "", false)
	if rec.Code != http.StatusForbidden {
		t.Errorf("Host guard: status %d for foreign Host, want 403", rec.Code)
	}
}

func TestThemeEditTokensEndpoint(t *testing.T) {
	rec := doThemeReq(newTestServer(t), http.MethodGet, "/__theme/tokens", "", "", "", true)
	if rec.Code != 200 {
		t.Fatalf("tokens: status %d — body: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "color-primary") || !strings.Contains(body, `"type":"color"`) {
		t.Errorf("tokens response unexpected:\n%s", clitest.Truncate(body, 400))
	}
}

func TestThemeEditApplyHappyPath(t *testing.T) {
	rec := doThemeReq(newTestServer(t), http.MethodPost, "/__theme/apply", `{"key":"color-primary","value":"#0F766E"}`, "", "http://127.0.0.1:0", true)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"hash"`) {
		t.Fatalf("apply: status %d, body %s", rec.Code, rec.Body.String())
	}
}

func TestThemeEditCheckOriginRejectsForeignOrigin(t *testing.T) {
	rec := doThemeReq(newTestServer(t), http.MethodPost, "/__theme/apply", `{"key":"color-primary","value":"#000"}`, "", "http://evil.example.com", true)
	if rec.Code != http.StatusForbidden {
		t.Errorf("cross-origin apply: status %d, want 403", rec.Code)
	}
}

func TestThemeEditApplyMalformedBody(t *testing.T) {
	rec := doThemeReq(newTestServer(t), http.MethodPost, "/__theme/apply", `not json`, "", "", true)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("malformed apply: status %d, want 400", rec.Code)
	}
}

func TestThemeEditApplyCapsTheBody(t *testing.T) {
	if maxThemeEditBody != 64<<10 {
		t.Fatalf("maxThemeEditBody = %d, want 64 KiB", maxThemeEditBody)
	}
	body := `{"key":"color-primary","value":"` + strings.Repeat("a", maxThemeEditBody) + `"}`
	if rec := doThemeReq(newTestServer(t), http.MethodPost, "/__theme/apply", body, "", "", true); rec.Code != http.StatusBadRequest {
		t.Errorf("apply past body cap: status %d, want 400", rec.Code)
	}
}

func TestThemeEditApplyInvalidValueJSON(t *testing.T) {
	rec := doThemeReq(newTestServer(t), http.MethodPost, "/__theme/apply", `{"key":"color-primary","value":"red;}"}`, "", "", true)
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), `"error"`) {
		t.Errorf("invalid apply: status %d, body %s", rec.Code, rec.Body.String())
	}
}

func TestThemeEditApplyRefusesBadComponentOptions(t *testing.T) {
	srv := newTestServer(t)
	before := make(map[string]string, len(srv.Working.Components))
	for k, v := range srv.Working.Components {
		before[k] = v
	}
	for _, body := range []string{
		`{"key":"component.button.treatment","value":"sparkly"}`,
		`{"key":"component.button.sparkle","value":"filled"}`,
	} {
		if code := doThemeReq(srv, http.MethodPost, "/__theme/apply", body, "", "", true).Code; code < 400 || code > 499 {
			t.Errorf("%s: status %d, want 4xx", body, code)
		}
	}
	if !reflect.DeepEqual(srv.Working.Components, before) {
		t.Errorf("refused component applies mutated working theme: %v", srv.Working.Components)
	}
}

func TestThemeEditUnknownAPIPath(t *testing.T) {
	if rec := doThemeReq(newTestServer(t), http.MethodGet, "/__theme/nope", "", "", "", true); rec.Code != http.StatusNotFound {
		t.Errorf("unknown API path: status %d, want 404", rec.Code)
	}
}

func TestThemeEditWritebackMethodGuard(t *testing.T) {
	if rec := doThemeReq(newTestServer(t), http.MethodGet, "/__theme/writeback", "", "", "", true); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET writeback: status %d, want 405", rec.Code)
	}
}

func TestThemeWriteRetriesAfterFailure(t *testing.T) {
	t.Parallel()
	server := newTestServer(t)
	write := func() int {
		return doThemeReq(server, http.MethodPost, "http://127.0.0.1:0/__theme/writeback", "", "", server.Origins[0], true).Code
	}
	if status := write(); status != http.StatusOK {
		t.Fatalf("first write: %d", status)
	}
	original, err := os.ReadFile(server.OutPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(server.OutPath, 0o444); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(server.OutPath, 0o644) })
	for _, color := range []string{"#B91C1C", "#166534"} {
		if _, err := server.applyToken("color-primary", color); err != nil {
			t.Fatal(err)
		}
		if status := write(); status != http.StatusInternalServerError {
			t.Fatalf("read-only write: %d", status)
		}
	}
	if unchanged, err := os.ReadFile(server.OutPath); err != nil || !bytes.Equal(original, unchanged) {
		t.Fatalf("failed write changed disk: %v", err)
	}
	if err := os.Chmod(server.OutPath, 0o644); err != nil {
		t.Fatal(err)
	}
	if status := write(); status != http.StatusOK {
		t.Fatalf("retry after repairing permissions: %d", status)
	}
	if updated, err := os.ReadFile(server.OutPath); err != nil || !bytes.Contains(updated, []byte("#166534")) {
		t.Fatalf("retry did not save the working theme: %v", err)
	}
}

func checkWidgetCatalogForPage(t *testing.T, srv *ThemeEditServer, cookies []*http.Cookie, page string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/__gofastr/widgets?page="+page, nil)
	req.Host = "127.0.0.1:0"
	for _, cookie := range cookies {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("widget catalog for %s: status %d", page, rec.Code)
	}
	for _, name := range []string{"site-demo-modal", "site-demo-drawer", "site-demo-bottomsheet", "ui-sidebar-drawer"} {
		if got := strings.Contains(rec.Body.String(), `"name":"`+name+`"`); got != (page == "/preview") {
			t.Errorf("widget catalog for %s contains %s = %v", page, name, got)
		}
	}
}

func TestThemeEditServeHTTPDelegatesPreviewToHost(t *testing.T) {
	srv := newTestServer(t)
	rec := doThemeReq(srv, http.MethodGet, "/preview", "", "", "", false)
	if rec.Code != 200 {
		t.Fatalf("preview: status %d, want 200", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "/__gofastr/app.css") {
		t.Errorf("preview page missing app.css link:\n%s", clitest.Truncate(rec.Body.String(), 400))
	}
	if rec.Header().Get("X-Frame-Options") != "" {
		t.Errorf("preview page still carries X-Frame-Options: %q", rec.Header().Get("X-Frame-Options"))
	}
	cookies := rec.Result().Cookies()
	for _, page := range []string{"/preview", "/other"} {
		checkWidgetCatalogForPage(t, srv, cookies, page)
	}
}

func TestThemeEditControlsPageShowsTheWorkingTheme(t *testing.T) {
	srv := newTestServer(t)
	if _, err := srv.applyToken("color-primary", "#B91C1C"); err != nil {
		t.Fatalf("applyToken: %v", err)
	}
	rec := doThemeReq(srv, http.MethodGet, "/", "", srv.Hosts[0], "", false)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "#B91C1C") || !strings.Contains(body, `name="theme-edit-variant"`) {
		t.Errorf("controls page missing edited value or variant:\n%s", clitest.Truncate(body, 400))
	}
	if got := rec.Header().Get("X-Frame-Options"); got != "DENY" {
		t.Errorf("X-Frame-Options = %q, want DENY", got)
	}
	if csp := rec.Header().Get("Content-Security-Policy"); csp != "frame-ancestors 'none'; base-uri 'none'" {
		t.Errorf("Content-Security-Policy = %q", csp)
	}
}

func TestThemeEditControlsEscapeAttributeValues(t *testing.T) {
	controls := renderTokenControls(map[string]string{
		"font-body": `"Ivy Mode", 'Comic Sans', serif`,
		"shadow-md": `0 1px 2px rgba(0,0,0,.2) /* <script>alert(1)</script> */`,
	})
	if strings.Contains(controls, `\"`) || strings.Contains(controls, "<script>") || !strings.Contains(controls, "&quot;Ivy Mode&quot;") {
		t.Errorf("unexpected attribute escaping:\n%s", clitest.Truncate(controls, 400))
	}
}

func TestThemeEditReleasesSupersededVariants(t *testing.T) {
	srv := newTestServer(t)
	for i, h := range []string{"#111111", "#222222", "#333333", "#444444", "#555555"} {
		if _, err := srv.applyToken("color-primary", h); err != nil {
			t.Fatalf("apply %d: %v", i, err)
		}
	}
	if got := srv.Host.ThemeVariantCount(); got > 1 {
		t.Fatalf("theme registry holds %d variants, want <= 1", got)
	}
}

func TestApplySameValueReleasesVariant(t *testing.T) {
	srv := newTestServer(t)
	for _, value := range []string{"#111111", "#111111", "#222222"} {
		if _, err := srv.applyToken("color-primary", value); err != nil {
			t.Fatalf("apply %s: %v", value, err)
		}
	}
	if got := srv.Host.ThemeVariantCount(); got != 1 {
		t.Fatalf("theme registry holds %d variants after duplicate edit, want 1", got)
	}
}

func TestApplyRefusesAThemeThatWouldPanicAtBoot(t *testing.T) {
	srv := newTestServer(t)
	for _, bad := range []struct{ key, value string }{
		{"spacing-md", "0px"}, {"radii-sm", "-2px"}, {"color-primary", "#FF0000"},
	} {
		if _, err := srv.applyToken(bad.key, bad.value); err == nil {
			t.Errorf("%s=%s was accepted; should fail validation", bad.key, bad.value)
		}
	}
	for _, ok := range []struct{ key, value string }{
		{"color-primary", "#0F766E"}, {"radii-sm", "0px"},
	} {
		if _, err := srv.applyToken(ok.key, ok.value); err != nil {
			t.Errorf("%s=%s refused: %v", ok.key, ok.value, err)
		}
	}
}

func checkDeclarationBreakersForKey(t *testing.T, srv *ThemeEditServer, key string, breakers []string) {
	t.Helper()
	for _, v := range breakers {
		before := srv.currentTokens()[key]
		if _, err := srv.applyToken(key, v); err == nil {
			t.Errorf("SECURITY: [theme-css-injection] token %q accepted %q", key, v)
		}
		if after := srv.currentTokens()[key]; after != before {
			t.Errorf("token %q mutated despite rejection: %q -> %q", key, before, after)
		}
	}
}

func TestThemeEditRejectsDeclarationBreaks(t *testing.T) {
	srv := newTestServer(t)
	breakers := []string{
		"#fff; } body { display:none } :root{ --x:1",
		"red; background:url(//evil.test/x)",
		"var(--color-primary)) url(",
		"#fff}",
		`"><img src=x onerror=PWN()>`,
	}
	for _, key := range []string{"color-primary", "dark.color-primary", "font-heading", "font-body", "shadow-md", "tk-kw", "text-base"} {
		checkDeclarationBreakersForKey(t, srv, key, breakers)
	}
	for _, tc := range []struct{ key, value string }{
		{"color-primary", "oklch(0.62 0.19 255)"},
		{"font-heading", "'Hanken Grotesk', ui-sans-serif, system-ui"},
		{"shadow-md", "0 4px 6px -1px rgb(0 0 0 / 0.1)"},
		{"text-base", "1rem"},
	} {
		if _, err := srv.applyToken(tc.key, tc.value); err != nil {
			t.Errorf("legitimate %s value %q rejected: %v", tc.key, tc.value, err)
		}
	}
}

func TestThemeEditSelectShowsAnUnmatchedValue(t *testing.T) {
	var opt uitheme.Option
	for _, o := range uitheme.Options() {
		if o.Key == "button.treatment" {
			opt = o
		}
	}
	h := string(componentOptionSelect(tokenControl{Key: "component.button.treatment", Value: "ghostly", Type: "select"}, opt))
	if !strings.Contains(h, `selected="" value="ghostly">ghostly</option>`) || strings.Count(h, `selected=""`) != 1 {
		t.Errorf("unmatched value not shown selected:\n%s", h)
	}
	h = string(componentOptionSelect(tokenControl{Key: "component.button.treatment", Value: "outline", Type: "select"}, opt))
	if strings.Contains(h, "ghostly") || !strings.Contains(h, `selected="" value="outline">`) {
		t.Errorf("member value should select that member:\n%s", h)
	}
}

func TestThemeEditUnknownComponentKeyFallsBackToText(t *testing.T) {
	out := string(renderOneControl(tokenControl{Key: "component.button.sparkle", Value: "x", Type: "select"}))
	if !strings.Contains(out, `data-token="component.button.sparkle"`) || !strings.Contains(out, "<input") || strings.Contains(out, "<select") || !strings.Contains(out, `value="x"`) { // not-a-secret: control selector
		t.Errorf("unknown component key fallback invalid:\n%s", out)
	}
}

func TestThemeEditGalleryPreviewRenders(t *testing.T) {
	html := string((&GalleryPreviewScreen{}).Render())
	for _, want := range []string{
		`data-cui-comp="ui-section"`, `data-cui-comp="ui-layout"`,
		`action="/__gallery/demo-form?demo=formrepeater"`, `action="/__gallery/demo-form?demo=repeater"`,
		"BlurHash decoded to a placeholder", `<div inert=""><form action="/forms/wizard"`,
		"data-cp=", "text-subtle|surface", "danger|danger-tint",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("preview missing %q", want)
		}
	}
	demos := 0
	for _, group := range gallery.Grouped() {
		for _, entry := range group.Entries {
			if !gallery.IsNoteOnly(entry.Slug) && entry.Demo != nil {
				demos++
			}
		}
	}
	if boxed := strings.Count(html, "</span><div>"); boxed < demos {
		t.Errorf("%d demos but only %d in a block box", demos, boxed)
	}
	rendered := html + previewChromeCSS
	for _, gone := range []string{"tp-category", "tp-demo", "tp-gallery", "tp-preview"} {
		if strings.Contains(rendered, gone) {
			t.Errorf("preview still carries hand-rolled %q hook", gone)
		}
	}
}

func TestThemeEditChromeHasNoBespokeClasses(t *testing.T) {
	body := renderControlsBody(t, newTestServer(t))
	if strings.Contains(body, "<style") {
		t.Error("chrome ships an inline <style> block")
	}
	if loc := regexp.MustCompile(`style="[^"]*"`).FindStringIndex(body); loc != nil {
		t.Errorf("chrome has inline style attr at %d", loc[0])
	}
	if !strings.Contains(body, `href="/__gofastr/app.css"`) || strings.Contains(body, `href="/__gofastr/app.css?t=`) {
		t.Error("chrome must link default /__gofastr/app.css without ?t=")
	}
	for _, want := range []string{
		`data-cui-comp="ui-workbench"`, `data-cui-comp="ui-form-field"`,
		`data-cui-comp="ui-callout"`, `data-cui-comp="ui-button"`,
		`data-cui-comp="fui-collapsible"`, `data-cui-comp="ui-color-field"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("chrome missing design-system marker %q", want)
		}
	}
}

func TestThemeEditContrastProbesAreNotInlineStyled(t *testing.T) {
	html := string(contrastProbeHTML())
	if strings.Contains(html, "style=") {
		t.Fatalf("contrast probes carry inline style:\n%s", html)
	}
	css := contrastProbeCSS()
	if len(contrastPairs) == 0 {
		t.Fatal("no contrast pairs declared")
	}
	for _, p := range contrastPairs {
		if !strings.Contains(html, "tp-probe--"+p.slug) || !strings.Contains(css, ".tp-probe--"+p.slug+" {") || !strings.Contains(css, p.fg) || !strings.Contains(css, p.bg) {
			t.Errorf("pair %q missing probe element or CSS rule", p.name)
		}
	}
	if !strings.Contains(css, "color-mix(in oklab, var(--color-danger) 15%") {
		t.Error("status-tone-on-its-own-tint pair missing from probe CSS")
	}
}

func TestContrastCompositesAlpha(t *testing.T) {
	for _, want := range []string{"return [d[0], d[1], d[2], d[3] / 255]", "function composite(", "var renderedFg = composite("} {
		if !strings.Contains(themeEditChromeJS, want) {
			t.Errorf("contrast script missing %q", want)
		}
	}
}

func TestThemeAppliesStayOrdered(t *testing.T) {
	for _, want := range []string{"var applyQueue = Promise.resolve();", "applyQueue = applyQueue.then(function()"} {
		if !strings.Contains(themeEditChromeJS, want) {
			t.Errorf("apply script missing %q", want)
		}
	}
}

func TestControlKeyEscapesEveryAttribute(t *testing.T) {
	controls := string(renderOneControl(tokenControl{Key: `color-a"b<c`, Value: "#000000", Type: "color"}))
	if strings.Contains(controls, `data-err-for=`) || !strings.Contains(controls, `data-field="color-a&quot;b&lt;c"`) || !strings.Contains(controls, `id="te-input-color-a-b-c-error"`) {
		t.Fatalf("unexpected control markup:\n%s", controls)
	}
}

func TestThemeSelectorsHandleQuotes(t *testing.T) {
	if strings.Contains(themeEditChromeJS, "cssEsc(") || !strings.Contains(themeEditChromeJS, "getAttribute(attr) === key") {
		t.Fatal("theme script selector handling regressed")
	}
}

func TestContrastFillsUseTheirOwnInk(t *testing.T) {
	want := map[string]string{"danger-fg|danger": "var(--color-danger-fg)", "success-fg|success": "var(--color-primary-fg)"}
	for _, p := range contrastPairs {
		if ink, ok := want[p.name]; ok {
			if p.fg != ink {
				t.Errorf("%s measures %s, want %s", p.name, p.fg, ink)
			}
			delete(want, p.name)
		}
	}
	if len(want) > 0 {
		t.Errorf("pairs missing: %v", want)
	}
}

func TestColorProbeUsesTwoSentinels(t *testing.T) {
	for _, want := range []string{"#010203", "#040506"} {
		if !strings.Contains(themeEditChromeJS, want) {
			t.Errorf("color parser lacks sentinel %s", want)
		}
	}
	if strings.Contains(themeEditChromeJS, "v !== '#000000'") {
		t.Fatal("color parser still rejects valid black spellings")
	}
}

type sendfileRecorder struct {
	*httptest.ResponseRecorder
	readFrom bool
}

func (r *sendfileRecorder) ReadFrom(src io.Reader) (int64, error) {
	r.readFrom = true
	return io.Copy(r.ResponseRecorder, src)
}

func TestFrameWriterKeepsReadFrom(t *testing.T) {
	t.Parallel()
	inner := &sendfileRecorder{ResponseRecorder: httptest.NewRecorder()}
	fw := &frameFriendlyWriter{rw: inner}
	fw.Header().Set("X-Frame-Options", "DENY")
	if _, err := io.Copy(fw, io.LimitReader(strings.NewReader("x"), 1)); err != nil {
		t.Fatal(err)
	}
	if !inner.readFrom || inner.Header().Get("X-Frame-Options") != "" {
		t.Fatalf("readFrom=%v xfo=%q", inner.readFrom, inner.Header().Get("X-Frame-Options"))
	}
}

func TestFrameFriendlyWriterStripsHeaders(t *testing.T) {
	rec := httptest.NewRecorder()
	fw := &frameFriendlyWriter{rw: rec}
	fw.Header().Set("X-Frame-Options", "DENY")
	fw.Header().Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'")
	_, _ = fw.Write([]byte("ok"))
	if rec.Header().Get("X-Frame-Options") != "" || !strings.Contains(rec.Header().Get("Content-Security-Policy"), "frame-ancestors 'self'") {
		t.Errorf("headers not adjusted: xfo=%q csp=%q", rec.Header().Get("X-Frame-Options"), rec.Header().Get("Content-Security-Policy"))
	}
}

func TestFrameWriterKeepsEveryCSPField(t *testing.T) {
	rec := httptest.NewRecorder()
	fw := &frameFriendlyWriter{rw: rec}
	fw.Header().Add("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'")
	fw.Header().Add("Content-Security-Policy", "frame-ancestors 'none', script-src 'self'")
	fw.WriteHeader(http.StatusOK)
	got := strings.Join(rec.Header().Values("Content-Security-Policy"), "\n")
	want := "default-src 'self'; frame-ancestors 'self'\nframe-ancestors 'self', script-src 'self'"
	if got != want {
		t.Fatalf("CSP fields = %q, want %q", got, want)
	}
}

type deadlineBase struct {
	*httptest.ResponseRecorder
	set bool
}

func (d *deadlineBase) SetWriteDeadline(time.Time) error { d.set = true; return nil }

func TestFrameFriendlyWriterReachesDeadline(t *testing.T) {
	base := &deadlineBase{ResponseRecorder: httptest.NewRecorder()}
	if err := http.NewResponseController(&frameFriendlyWriter{rw: base}).SetWriteDeadline(time.Now().Add(time.Second)); err != nil || !base.set {
		t.Fatalf("SetWriteDeadline through wrapper: %v (reached %v)", err, base.set)
	}
}

type previewFlushWriter struct{ *httptest.ResponseRecorder }

func (w previewFlushWriter) FlushError() error {
	w.Flush()
	return io.ErrClosedPipe
}

func TestFrameFriendlyWriterForwardsFlushError(t *testing.T) {
	base := previewFlushWriter{httptest.NewRecorder()}
	w := &frameFriendlyWriter{rw: base}
	w.Header().Set("X-Frame-Options", "DENY")
	if err := http.NewResponseController(w).Flush(); err != io.ErrClosedPipe {
		t.Errorf("preview Flush = %v, want %v", err, io.ErrClosedPipe)
	}
	if !base.Flushed || base.Result().Header.Get("X-Frame-Options") != "" {
		t.Error("preview headers were not adjusted before flushing")
	}
}

func TestFrameFriendlyWriterHeadersAfterUnsupportedFlush(t *testing.T) {
	rec := httptest.NewRecorder()
	w := &frameFriendlyWriter{rw: struct{ http.ResponseWriter }{rec}}
	w.Flush()
	w.Header().Set("X-Frame-Options", "DENY")
	w.WriteHeader(http.StatusOK)
	if got := rec.Result().Header.Get("X-Frame-Options"); got != "" {
		t.Fatalf("header after unsupported flush = %q", got)
	}
}
