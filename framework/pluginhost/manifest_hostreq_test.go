package pluginhost

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/access"
)

func captureWarnings() (*slog.Logger, *strings.Builder) {
	var buf strings.Builder
	return slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn})), &buf
}

func warnCount(buf *strings.Builder) int { return strings.Count(buf.String(), "level=WARN") }

func scannerModule(t *testing.T, feature string) ClientModule {
	t.Helper()
	m, err := NewClientModule("scanner", Manifest{
		Entry: "/__gofastr/plugin/scanner/scan.html", Sandbox: []string{"allow-scripts"},
		HostRequirements: []string{HostRequirementPrefix + feature},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestManifestValidateRejectsAllowSameOrigin(t *testing.T) {
	if err := (Manifest{Entry: "/p/editor.html", Sandbox: []string{"allow-scripts", "allow-same-origin"}}).Validate(); err == nil || !strings.Contains(err.Error(), "allow-same-origin") {
		t.Fatalf("got %v, want allow-same-origin rejection", err)
	}
}

func TestManifestValidateRequiresAllowScriptsWhenSandboxSpecified(t *testing.T) {
	if err := (Manifest{Entry: "/p/editor.html", Sandbox: []string{}}).Validate(); err != nil {
		t.Fatalf("empty sandbox rejected: %v", err)
	}
	if err := (Manifest{Entry: "/p/editor.html", Sandbox: []string{"allow-forms"}}).Validate(); err == nil || !strings.Contains(err.Error(), "allow-scripts") {
		t.Fatalf("got %v, want allow-scripts error", err)
	}
}

func TestManifestValidateEntryRequired(t *testing.T) {
	if err := (Manifest{Sandbox: []string{"allow-scripts"}}).Validate(); err == nil || !strings.Contains(err.Error(), "entry") {
		t.Fatalf("got %v, want entry error", err)
	}
}

func TestManifestValidateRejectsUnknownIsolation(t *testing.T) {
	if err := (Manifest{Entry: "/p/editor.html", Isolation: "same-origin-component"}).Validate(); err == nil || !strings.Contains(err.Error(), "unsupported isolation") {
		t.Fatalf("got %v, want unsupported isolation", err)
	}
}

func TestManifestValidateAcceptsV1Fixpoint(t *testing.T) {
	for _, iso := range []string{IsolationSandboxOpaque, ""} {
		if err := (Manifest{Entry: "/p/editor.html", Isolation: iso, Sandbox: []string{"allow-scripts"}}).Validate(); err != nil {
			t.Fatalf("isolation %q rejected: %v", iso, err)
		}
	}
}

func TestManifestSandboxString(t *testing.T) {
	for _, c := range []struct {
		sandbox []string
		want    string
	}{
		{nil, "allow-scripts"}, {[]string{}, "allow-scripts"},
		{[]string{"allow-scripts"}, "allow-scripts"}, {[]string{"allow-scripts", "allow-popups"}, "allow-scripts allow-popups"},
	} {
		if got := (Manifest{Sandbox: c.sandbox}).SandboxString(); got != c.want {
			t.Errorf("SandboxString(%v)=%q want %q", c.sandbox, got, c.want)
		}
	}
}

func TestManifestSandboxString_StripsSameOriginForcesScripts(t *testing.T) {
	for _, c := range []struct {
		sandbox []string
		want    string
	}{
		{[]string{"allow-scripts", "allow-same-origin"}, "allow-scripts"},
		{[]string{"allow-same-origin"}, "allow-scripts"},
		{[]string{"allow-popups", "allow-same-origin"}, "allow-scripts allow-popups"},
		{[]string{"allow-scripts", "allow-scripts"}, "allow-scripts"},
		{[]string{" allow-scripts ", "allow-same-origin "}, "allow-scripts"},
		{[]string{"allow-forms", "allow-same-origin", "allow-forms"}, "allow-scripts allow-forms"},
		{[]string{"Allow-Same-Origin"}, "allow-scripts"},
		{[]string{"ALLOW-SAME-ORIGIN"}, "allow-scripts"},
		{[]string{"x allow-same-origin"}, "allow-scripts"},
		{[]string{"allow-scripts allow-same-origin"}, "allow-scripts"},
		{[]string{"allow-popups ALLOW-SAME-ORIGIN allow-forms"}, "allow-scripts allow-popups allow-forms"},
	} {
		got := (Manifest{Sandbox: c.sandbox}).SandboxString()
		if got != c.want || strings.Contains(got, "allow-same-origin") || !strings.Contains(got, "allow-scripts") {
			t.Errorf("SandboxString(%v)=%q want %q", c.sandbox, got, c.want)
		}
	}
}

func TestNewClientModule_ValidatesManifest(t *testing.T) {
	if _, err := NewClientModule("p", Manifest{Entry: "/e.html", Sandbox: []string{"allow-scripts", "allow-same-origin"}}, nil); err == nil {
		t.Fatal("accepted allow-same-origin")
	}
	if _, err := NewClientModule("", Manifest{Entry: "/e.html"}, nil); err == nil {
		t.Fatal("accepted empty name")
	}
	if cm, err := NewClientModule("p", Manifest{Entry: "/e.html", Sandbox: []string{"allow-scripts"}}, nil); err != nil || cm.Name != "p" {
		t.Fatalf("valid module: %v %+v", err, cm)
	}
}

func TestBrokerJS_SandboxForIsAuthoritative(t *testing.T) {
	js := string(brokerJSBytes)
	if strings.Contains(js, `manifest.sandbox.join(" ")`) {
		t.Error("sandboxFor must not join manifest.sandbox verbatim")
	}
	for _, want := range []string{"ALLOWED_SANDBOX", `unshift("allow-scripts")`, `.toLowerCase().split(/\s+/)`} {
		if !strings.Contains(js, want) {
			t.Errorf("sandboxFor missing %q", want)
		}
	}
}

func TestManifestValidate_CaseAndWhitespaceSameOrigin(t *testing.T) {
	for _, sb := range [][]string{{"allow-scripts", "Allow-Same-Origin"}, {"allow-scripts", "ALLOW-SAME-ORIGIN"}, {"allow-scripts x allow-same-origin"}} {
		if err := (Manifest{Entry: "/e.html", Sandbox: sb}).Validate(); err == nil || !strings.Contains(err.Error(), "allow-same-origin") {
			t.Errorf("Validate(%v) = %v", sb, err)
		}
	}
}

func TestManifestValidateRejectsBadCSP(t *testing.T) {
	for _, kw := range []string{
		"'unsafe-eval'", "'unsafe-inline'", "https://evil.example", "data:", "*",
		"wasm-unsafe-eval", "'WASM-UNSAFE-EVAL'", "'wasm-unsafe-eval'; connect-src *",
		"'wasm-unsafe-eval' 'unsafe-inline'", "'wasm-unsafe-eval", "wasm-unsafe-eval'", " 'wasm-unsafe-eval' ", "",
	} {
		if err := (Manifest{Entry: "/e.html", Sandbox: []string{"allow-scripts"}, CSP: []string{kw}}).Validate(); err == nil || !strings.Contains(err.Error(), "csp") {
			t.Errorf("Validate(%q) = %v, want csp error", kw, err)
		}
	}
}

func TestManifestValidateAcceptsWasmKeyword(t *testing.T) {
	for _, csp := range [][]string{{"'wasm-unsafe-eval'"}, {"'wasm-unsafe-eval'", "'wasm-unsafe-eval'"}} {
		if err := (Manifest{Entry: "/e.html", Sandbox: []string{"allow-scripts"}, CSP: csp}).Validate(); err != nil {
			t.Errorf("Validate(%v) = %v", csp, err)
		}
	}
}

func TestNewClientModuleRejectsBadCSP(t *testing.T) {
	if _, err := NewClientModule("p", Manifest{Entry: "/e.html", Sandbox: []string{"allow-scripts"}, CSP: []string{"'unsafe-eval'"}}, nil); err == nil || !strings.Contains(err.Error(), "csp") {
		t.Fatalf("got %v, want csp error", err)
	}
}

func TestSandboxDropsEscapeTokens(t *testing.T) {
	for _, c := range []struct {
		name    string
		sandbox []string
		banned  string
	}{
		{"popup escape", []string{"allow-scripts", "allow-popups", "allow-popups-to-escape-sandbox"}, "allow-popups-to-escape-sandbox"},
		{"top navigation", []string{"allow-scripts", "allow-top-navigation"}, "allow-top-navigation"},
		{"top navigation by user", []string{"allow-scripts", "allow-top-navigation-by-user-activation"}, "allow-top-navigation-by-user-activation"},
		{"downloads", []string{"allow-scripts", "allow-downloads"}, "allow-downloads"},
		{"case + whitespace obfuscated", []string{"  Allow-Popups-To-Escape-Sandbox   allow-scripts "}, "allow-popups-to-escape-sandbox"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := Manifest{Sandbox: c.sandbox}.SandboxString()
			if strings.Contains(got, c.banned) || !strings.Contains(got, "allow-scripts") {
				t.Errorf("SandboxString=%q banned=%q", got, c.banned)
			}
		})
	}
	got := Manifest{Sandbox: []string{"allow-scripts", "allow-forms", "allow-modals", "allow-pointer-lock", "allow-orientation-lock", "allow-presentation", "allow-popups"}}.SandboxString()
	for _, want := range []string{"allow-forms", "allow-modals", "allow-pointer-lock", "allow-popups"} {
		if !strings.Contains(got, want) {
			t.Errorf("dropped legitimate %q: %q", want, got)
		}
	}
}

func TestManifestRejectsOffOriginEntry(t *testing.T) {
	for _, entry := range []string{
		"https://evil.example/x.html", "http://evil.example/x.html", "//evil.example/x.html",
		"javascript:alert(1)", "data:text/html,<script>alert(1)</script>",
		`\\evil.example\x.html`, `/\evil.example/x.html`, "relative/path.html", "/plugin/x.html\nX-Injected: 1",
	} {
		if err := (Manifest{Entry: entry, Schema: "v1"}).Validate(); err == nil {
			t.Errorf("Validate accepted off-origin entry %q", entry)
		}
	}
}

func TestManifestAcceptsSameOriginAbsolutePath(t *testing.T) {
	for _, entry := range []string{"/__gofastr/plugin/wysiwyg/editor.html", "/__gofastr/plugin/wysiwyg/editor.html?v=2", "/plugins/x/index.html"} {
		if err := (Manifest{Entry: entry, Schema: "v1"}).Validate(); err != nil {
			t.Errorf("Validate rejected %q: %v", entry, err)
		}
	}
}

func TestBrokerJSValidatesEntry(t *testing.T) {
	js := string(brokerJSBytes)
	if !strings.Contains(js, "safeEntry") {
		t.Fatal("pluginhost.js missing safeEntry")
	}
	for line := range strings.SplitSeq(js, "\n") {
		if strings.Contains(line, `setAttribute("src"`) && !strings.Contains(line, "entry") {
			t.Errorf("iframe src not from entry: %q", strings.TrimSpace(line))
		}
	}
}

func TestBrokerJSSandboxIsAllowList(t *testing.T) {
	js := string(brokerJSBytes)
	if strings.Contains(js, "SAME_ORIGIN_COLLAPSING") || !strings.Contains(js, "ALLOWED_SANDBOX") {
		t.Fatal("pluginhost.js sandbox must use ALLOWED_SANDBOX")
	}
	for tok := range allowedSandboxTokens {
		if !strings.Contains(js, `"`+tok+`"`) {
			t.Errorf("JS allow-list missing %q", tok)
		}
	}
	for _, tok := range []string{"allow-same-origin", "allow-popups-to-escape-sandbox", "allow-top-navigation", "allow-top-navigation-by-user-activation", "allow-downloads"} {
		if strings.Contains(js, `"`+tok+`": true`) {
			t.Errorf("JS allow-list grants %q", tok)
		}
	}
}

func TestManifestValidateHostRequirementGrammar(t *testing.T) {
	for _, tok := range []string{"permissions-policy:camera", "permissions-policy:geolocation", "permissions-policy:clipboard-write", "  PERMISSIONS-POLICY:Camera  "} {
		if err := (Manifest{Entry: "/e.html", HostRequirements: []string{tok}}).Validate(); err != nil {
			t.Errorf("Validate(%q) = %v", tok, err)
		}
	}
	for _, c := range []struct{ tok, wantIn string }{
		{"", "unknown grammar"}, {"   ", "unknown grammar"}, {"permissions:camera", "unknown grammar"},
		{"capability:document:read", "unknown grammar"}, {"permissions-policy:", "not a known permissions-policy feature"},
		{"permissions-policy:camrea", `"camrea" is not a known permissions-policy feature`},
		{"permissions-policy:camera; microphone=()", "not a known"}, {"permissions-policy:camera=(self)", "not a known"},
		{"permissions-policy:camera microphone", "not a known"}, {"allow-scripts", "unknown grammar"},
	} {
		if err := (Manifest{Entry: "/e.html", HostRequirements: []string{c.tok}}).Validate(); err == nil || !strings.Contains(err.Error(), c.wantIn) {
			t.Errorf("Validate(%q) = %v want %q", c.tok, err, c.wantIn)
		}
	}
	if err := (Manifest{Entry: "/e.html"}).Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestCheckWarnsOnDeniedFeature(t *testing.T) {
	log, buf := captureWarnings()
	charts, err := NewClientModule("charts", Manifest{Entry: "/c.html", HostRequirements: []string{"permissions-policy:fullscreen"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	CheckHostRequirements(log, "geolocation=(), microphone=(), camera=()", scannerModule(t, "camera"), charts)
	out := buf.String()
	if warnCount(buf) != 1 {
		t.Fatalf("want 1 warning, got %d:\n%s", warnCount(buf), out)
	}
	for _, want := range []string{`plugin=scanner`, `requirement=permissions-policy:camera`, `camera=(self)`} {
		if !strings.Contains(out, want) {
			t.Errorf("warning missing %q:\n%s", want, out)
		}
	}
}

func TestCheckWarnsAcrossParenCommas(t *testing.T) {
	log, buf := captureWarnings()
	CheckHostRequirements(log, "camera=(self, https://a.example), microphone=()", scannerModule(t, "microphone"))
	if warnCount(buf) != 1 || !strings.Contains(buf.String(), "requirement=permissions-policy:microphone") {
		t.Fatalf("unexpected warnings:\n%s", buf.String())
	}
}

func TestCheckSilentWhenGrantedOrUndecidable(t *testing.T) {
	for _, c := range []struct{ name, policy, feat string }{
		{"self grant", "camera=(self)", ""}, {"wildcard grant", "camera=*", ""},
		{"origin-list grant", "camera=(self, https://a.example)", ""}, {"feature absent", "geolocation=(), microphone=()", ""},
		{"granted amid denials", "geolocation=(), camera=(self), microphone=()", ""}, {"bare feature", "camera", ""},
		{"empty policy non-default feat", "", "usb"}, {"comma inside allowlist", "camera=(self, https://a.example), microphone=()", ""},
		{"dup grant first", "camera=(self), camera=()", ""}, {"dup grant second", "camera=(), camera=(self)", ""}, {"padded empty", "camera=( )", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			feat := c.feat
			if feat == "" {
				feat = "camera"
			}
			log, buf := captureWarnings()
			CheckHostRequirements(log, c.policy, scannerModule(t, feat))
			if warnCount(buf) != 0 {
				t.Fatalf("want 0 warnings, got:\n%s", buf.String())
			}
		})
	}
}

func TestCheckNeverPanicsOnHostileInput(t *testing.T) {
	hostile := []string{
		"", "(", "))", "(())", "=()", ";;;", "====", "camera=(", "camera=)", "camera=();;;",
		"ünïcode=()", "camera=(ünïcode, self)", strings.Repeat("(", 64), strings.Repeat("camera=(),", 64), "permissions-policy:camera=()",
	}
	garbage := []ClientModule{{}, {Name: "raw", Manifest: Manifest{HostRequirements: []string{"", "nope:nah", "permissions-policy:camera", "permissions-policy:"}}}}
	log, buf := captureWarnings()
	for _, p := range hostile {
		CheckHostRequirements(log, p, garbage...)
		CheckHostRequirements(log, p)
	}
	CheckHostRequirements(nil, "camera=(self)", garbage...)
	if warnCount(buf) == 0 {
		t.Fatal("expected at least one warning")
	}
}

func TestCheckHostRequirementsEmptyMeansDefault(t *testing.T) {
	rec := httptest.NewRecorder()
	middleware.SecurityHeaders(middleware.SecurityHeadersConfig{})(http.NotFoundHandler()).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	emitted := rec.Header().Get("Permissions-Policy")
	if !strings.Contains(emitted, "camera=()") {
		t.Fatalf("default header=%q", emitted)
	}
	for _, feat := range []string{"camera", "microphone", "geolocation"} {
		le, be := captureWarnings()
		CheckHostRequirements(le, "", scannerModule(t, feat))
		lr, br := captureWarnings()
		CheckHostRequirements(lr, emitted, scannerModule(t, feat))
		if warnCount(be) != 1 || warnCount(br) != 1 {
			t.Errorf("%s: empty=%d real=%d", feat, warnCount(be), warnCount(br))
		}
	}
}

func TestWhitespacePolicyIsNotTheDefault(t *testing.T) {
	log, buf := captureWarnings()
	CheckHostRequirements(log, " ", scannerModule(t, "camera"))
	if warnCount(buf) != 0 {
		t.Errorf("whitespace policy warned: %s", buf.String())
	}
}

func TestDenyRuleRequiresAllDirectivesEmpty(t *testing.T) {
	for _, p := range []string{"camera=()", "camera=(), geolocation=()", "geolocation=(), camera=()", "CAMERA=()", "camera = ()", " geolocation=() , camera=() ", "microphone=(), camera=(), camera=()"} {
		if !policyDeniesFeature(p, "camera") {
			t.Errorf("policyDeniesFeature(%q) = false", p)
		}
	}
	for _, p := range []string{"camera=(self)", "camera=(self), camera=()", "camera=*, camera=()", "camera=(https://a.example), camera=()", "fullscreen=(camera)", "camera=(())", "screen-orientation=()", ""} {
		if policyDeniesFeature(p, "camera") {
			t.Errorf("policyDeniesFeature(%q) = true", p)
		}
	}
	for _, tc := range []struct {
		policy string
		warns  int
	}{{"camera=()", 1}, {"camera=(self), camera=()", 0}, {"camera=(), camera=*", 0}} {
		log, buf := captureWarnings()
		CheckHostRequirements(log, tc.policy, scannerModule(t, "camera"))
		if warnCount(buf) != tc.warns {
			t.Errorf("%q warned %d want %d", tc.policy, warnCount(buf), tc.warns)
		}
	}
}

func TestAllow_NilGrantDeniesEvenUnscopedSession(t *testing.T) {
	for _, c := range []string{"document:write", "upload:images", "theme:read"} {
		if Allow(context.Background(), nil, c) {
			t.Errorf("empty grant allowed %q", c)
		}
	}
}

func TestAllow_GrantedCapabilityPassesUnscopedSession(t *testing.T) {
	ctx := context.Background()
	if !Allow(ctx, []string{"document:write"}, "document:write") || Allow(ctx, []string{"document:write"}, "upload:images") {
		t.Error("unexpected unscoped session Allow result")
	}
}

func TestAllow_WildcardGrant(t *testing.T) {
	if !Allow(context.Background(), []string{"*:*"}, "anything:goes") {
		t.Error("*:* grant denied")
	}
}

func TestAllow_ScopedTokenIntersectsGrant(t *testing.T) {
	ctx := access.WithHeldScopes(context.Background(), []string{"document:write"})
	if !Allow(ctx, []string{"document:write", "upload:images"}, "document:write") || Allow(ctx, []string{"document:write", "upload:images"}, "upload:images") {
		t.Error("scoped token intersection failed")
	}
}

func TestAllow_PluginGrantIsCeiling(t *testing.T) {
	if Allow(access.WithHeldScopes(context.Background(), []string{"*:*"}), []string{"document:read"}, "document:write") {
		t.Error("token exceeded plugin grant ceiling")
	}
}

func TestGuard_BlocksDeniedRunsAllowed(t *testing.T) {
	called := false
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { called = true; w.WriteHeader(http.StatusOK) })
	rec := httptest.NewRecorder()
	Guard(nil, "document:write", next).ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/", nil))
	var body map[string]string
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	if called || rec.Code != http.StatusForbidden || body["error"] != "E_CAPABILITY_DENIED" {
		t.Fatalf("denied: called=%v code=%d body=%v", called, rec.Code, body)
	}
	rec = httptest.NewRecorder()
	Guard([]string{"document:write"}, "document:write", next).ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/", nil))
	if !called || rec.Code != http.StatusOK {
		t.Fatalf("allowed: called=%v code=%d", called, rec.Code)
	}
}

func TestMountMarker_FallbackInsideMarker(t *testing.T) {
	html := string(MountMarker(MountConfig{Plugin: "chart", Fallback: render.HTML(`<svg class="chart"><rect/></svg>`)}))
	if !strings.Contains(html, `<div data-fui-plugin-fallback><svg class="chart"><rect/></svg></div></div>`) || strings.Contains(html, "&lt;svg") {
		t.Fatalf("bad fallback marker:\n%s", html)
	}
}

func TestMountMarker_NoFallbackNoWrapper(t *testing.T) {
	if html := string(MountMarker(MountConfig{Plugin: "chart"})); strings.Contains(html, "data-fui-plugin-fallback") {
		t.Fatalf("unexpected fallback wrapper:\n%s", html)
	}
}

func TestMountMarker_EscapesValues(t *testing.T) {
	p := `"><script>alert(1)</script>`
	html := string(MountMarker(MountConfig{
		Plugin: p, DocID: p, Capabilities: p, Doc: p,
		Attributes: []Attribute{{Name: "data-x", Value: p}}, Fields: []Field{{Name: p, Value: p}},
	}))
	if strings.Contains(html, "<script>") || !strings.Contains(html, "&lt;script&gt;") {
		t.Fatalf("unescaped payload:\n%s", html)
	}
}

func TestMountMarker_DropsUnsafeAttributeName(t *testing.T) {
	html := string(MountMarker(MountConfig{
		Plugin:     "wysiwyg",
		Attributes: []Attribute{{Name: `x" onload="alert(1)`, Value: "v"}, {Name: "data-fui-plugin-for", Value: "body_html"}},
	}))
	if strings.Contains(html, "onload") || !strings.Contains(html, `data-fui-plugin-for="body_html"`) {
		t.Fatalf("bad attribute filtering:\n%s", html)
	}
}

func TestValidAttributeName(t *testing.T) {
	for _, s := range []string{"data-fui-plugin-for", "data-x", "aria-label", "id", "data:ns", "role"} {
		if !validAttributeName(s) {
			t.Errorf("validAttributeName(%q) = false", s)
		}
	}
	for _, s := range []string{"", "1abc", "data x", `x"y`, "x=y", "x>y", "x/y", "x<y", "-lead", "onclick", "onmouseover", "ONLOAD", "onError"} {
		if validAttributeName(s) {
			t.Errorf("validAttributeName(%q) = true", s)
		}
	}
}
