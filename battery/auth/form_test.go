package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"github.com/DonaldMurillo/gofastr/core/bodylimit"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/router"
)

const formURLEncoded = "application/x-www-form-urlencoded"

// ─── Form redirect & error-path handling ────────────────────────────────────

func TestSuccessRedirect_RejectsBackslashBypass(t *testing.T) {
	for _, tc := range []struct{ name, next string }{
		{"backslash double-slash", `/\evil.example/path`},
		{"backslash single", `/\evil.example`},
		{"mixed slash backslash", `/\/evil.example/`},
		{"protocol-relative double slash", `//evil.example/`},
		{"absolute http URL", `http://evil.example/`},
		{"absolute https URL", `https://evil.example/`},
		{"javascript scheme", `javascript:alert(1)`},
		{"data URL", `data:text/html,<script>`},
		{"control character", "/normal\x00/evil"},
		{"CRLF injection", "/normal\r\nLocation: https://evil"},
		{"url-encoded backslash", "/%5Cevil.example/path"},
		{"url-encoded uppercase backslash", "/%5cevil.example/path"},
		{"url-encoded double-percent", "/%5C%5Cevil.example/"},
		{"url-encoded CRLF", "/normal%0d%0aLocation:%20evil"},
		{"url-encoded NUL", "/normal%00/evil"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/auth/login?next="+url.QueryEscape(tc.next), strings.NewReader(""))
			if got := successRedirect(httptest.NewRecorder(), req, "/safe"); got != "/safe" {
				t.Errorf("next=%q redirected to %q, want /safe", tc.next, got)
			}
		})
	}
}

func TestSuccessRedirect_AllowsLegitimatePath(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/auth/login?next=/dashboard", nil)
	if got := successRedirect(httptest.NewRecorder(), req, "/"); got != "/dashboard" {
		t.Errorf("got %q, want /dashboard", got)
	}
}

func TestWriteFormAuthError_RejectsCrossOriginReferer(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/auth/login", nil)
	req.Host = "real.example"
	req.Header.Set("Host", "real.example")
	req.Header.Set("Referer", "https://evil.example/phish.html")
	rec := httptest.NewRecorder()
	writeFormAuthError(rec, req, http.StatusUnauthorized, reasonInvalidCredentials)
	if loc := rec.Header().Get("Location"); strings.Contains(loc, "evil.example") {
		t.Errorf("redirected to attacker Referer: %q", loc)
	}
}

func TestWriteFormAuthError_StripsRefererQuery(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/auth/login", nil)
	req.Host = "real.example"
	req.Header.Set("Referer", "https://real.example/login?return=//evil.attack&token=hijack")
	rec := httptest.NewRecorder()
	writeFormAuthError(rec, req, http.StatusUnauthorized, reasonInvalidCredentials)
	loc := rec.Header().Get("Location")
	if strings.Contains(loc, "return=") || strings.Contains(loc, "token=hijack") || !strings.Contains(loc, "error=invalid_credentials") {
		t.Errorf("Location = %q", loc)
	}
}

func TestWriteLoginFormError_PreservesOnlySafeSubmittedNext(t *testing.T) {
	const dst = "/documents?tab=files&sort=old"
	for _, tc := range []struct{ name, queryNext, formNext, want string }{
		{"form", "", dst, dst},
		{"query override", dst, "/app", dst},
		{"rejected", "", "not-a-path", ""},
		{"missing", "", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/auth/login?next="+url.QueryEscape(tc.queryNext), nil)
			req.Header.Set("Referer", "http://example.com/login?next=%2Fother&view=discard")
			req.PostForm = url.Values{"next": {tc.formNext}}
			rec := httptest.NewRecorder()
			writeLoginFormError(rec, req, http.StatusUnauthorized, reasonInvalidCredentials)
			want := url.Values{"error": {"invalid_credentials"}}
			if tc.want != "" {
				want.Set("next", tc.want)
			}
			if got := rec.Header().Get("Location"); rec.Code != http.StatusSeeOther || got != "/login?"+want.Encode() {
				t.Errorf("got %d %q, want 303 /login?%s", rec.Code, got, want.Encode())
			}
		})
	}
}

func TestWriteFormAuthError_AcceptsSameOriginReferer(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/auth/login", nil)
	req.Host = "real.example"
	req.Header.Set("Referer", "https://real.example/login")
	rec := httptest.NewRecorder()
	writeFormAuthError(rec, req, http.StatusUnauthorized, reasonInvalidCredentials)
	loc := rec.Header().Get("Location")
	if !strings.Contains(loc, "/login") || !strings.Contains(loc, "error=invalid_credentials") {
		t.Errorf("same-origin Referer Location = %q", loc)
	}
}

func TestFormAuthError_FallsBackToConfiguredPath(t *testing.T) {
	SetDefaultLoginErrorPath("/login")
	t.Cleanup(func() { SetDefaultLoginErrorPath("") })
	rec := httptest.NewRecorder()
	writeFormAuthError(rec, httptest.NewRequest(http.MethodPost, "/auth/login", nil), http.StatusUnauthorized, reasonInvalidCredentials)
	wantCode(t, rec, http.StatusSeeOther)
	loc := rec.Header().Get("Location")
	if !strings.HasPrefix(loc, "/login") || !strings.Contains(loc, "error=invalid_credentials") {
		t.Errorf("Location = %q", loc)
	}
	if strings.Contains(rec.Body.String(), `"error"`) {
		t.Errorf("body emitted JSON instead of redirect: %s", rec.Body.String())
	}
}

func TestDefaultLoginErrorPath_ConcurrentSettersDontRace(t *testing.T) {
	prev := getDefaultLoginErrorPath()
	t.Cleanup(func() { SetDefaultLoginErrorPath(prev) })
	done := make(chan struct{})
	for i := range 100 {
		go func(i int) {
			SetDefaultLoginErrorPath("/path-" + string(rune('a'+i%26)))
			_ = getDefaultLoginErrorPath()
			done <- struct{}{}
		}(i)
	}
	for range 100 {
		<-done
	}
}

func TestFormAuthError_NoConfigStillFallsToJSON(t *testing.T) {
	SetDefaultLoginErrorPath("")
	rec := httptest.NewRecorder()
	writeFormAuthError(rec, httptest.NewRequest(http.MethodPost, "/auth/login", nil), http.StatusUnauthorized, reasonInvalidCredentials)
	if rec.Code == http.StatusSeeOther || !strings.Contains(rec.Body.String(), "invalid_credentials") {
		t.Errorf("got %d %s, want JSON 401", rec.Code, rec.Body.String())
	}
}

func TestFormAuthError_QueryBeforeFragment(t *testing.T) {
	t.Cleanup(func() {
		SetDefaultLoginErrorPath("")
		SetDefaultRegisterErrorPath("")
	})
	loginPrep := func(p string) func(*http.Request) *http.Request {
		return func(r *http.Request) *http.Request {
			SetDefaultLoginErrorPath(p)
			SetDefaultRegisterErrorPath("")
			return r
		}
	}
	regPrep := func(p string) func(*http.Request) *http.Request {
		return func(r *http.Request) *http.Request {
			SetDefaultLoginErrorPath("")
			SetDefaultRegisterErrorPath(p)
			return asRegisterForm(r)
		}
	}
	for _, tc := range []struct {
		name, next, want string
		prep             func(*http.Request) *http.Request
	}{
		{"login fragment only", "", "/auth?error=invalid_credentials#login", loginPrep("/auth#login")},
		{"login fragment with next", "/dash", "/auth?error=invalid_credentials&next=%2Fdash#login", loginPrep("/auth#login")},
		{"login query and fragment", "", "/auth?error=invalid_credentials&tab=1#login", loginPrep("/auth?tab=1#login")},
		{"question mark inside fragment", "", "/auth?error=invalid_credentials#step?a=1", loginPrep("/auth#step?a=1")},
		{"register fragment only", "", "/auth?error=invalid_credentials#register", regPrep("/auth#register")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := tc.prep(httptest.NewRequest(http.MethodPost, "/auth/login", nil))
			rec := httptest.NewRecorder()
			redirectFormAuthError(rec, req, http.StatusUnauthorized, reasonInvalidCredentials, tc.next)
			wantCode(t, rec, http.StatusSeeOther)
			if got := rec.Header().Get("Location"); got != tc.want {
				t.Errorf("Location = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestRegisterErrorsLandOnRegisterPath(t *testing.T) {
	SetDefaultLoginErrorPath("/login")
	SetDefaultRegisterErrorPath("/signup")
	t.Cleanup(func() {
		SetDefaultLoginErrorPath("")
		SetDefaultRegisterErrorPath("")
	})
	r := newAuthRig(t, rigProd(), rigCore())
	r.seedUser("alice@example.com", "password123")
	post := func(path string, vals url.Values, opts ...reqOption) string {
		all := append([]reqOption{withHost("app.example")}, opts...)
		w := r.postForm(path, vals, all...)
		wantCode(t, w, http.StatusSeeOther)
		return w.Header().Get("Location")
	}
	weak := url.Values{"email": {"new@example.com"}, "password": {"x"}}
	for _, tc := range []struct {
		name, path, want string
		vals             url.Values
		opts             []reqOption
	}{
		{"weak password", "/auth/register", "/signup?error=weak_password", weak, nil},
		{"missing field", "/auth/register", "/signup?error=", url.Values{"email": {"new@example.com"}}, nil},
		{"cross-site", "/auth/register", "/signup?error=", weak, []reqOption{withOrigin("https://evil.example")}},
		{"login", "/auth/login", "/login?error=", url.Values{"email": {"alice@example.com"}, "password": {"wrong-password"}}, nil},
	} {
		if loc := post(tc.path, tc.vals, tc.opts...); !strings.HasPrefix(loc, tc.want) {
			t.Errorf("%s: Location = %q, want prefix %q", tc.name, loc, tc.want)
		}
	}
	SetDefaultRegisterErrorPath("")
	if loc := post("/auth/register", weak); !strings.HasPrefix(loc, "/login?error=") {
		t.Errorf("no register path: Location = %q, want /login?error=", loc)
	}
}

// ─── Form handlers, Clear-Site-Data & multipart ─────────────────────────────

func newFormHandlerRig(t *testing.T) *authRig {
	t.Helper()
	return newAuthRig(t, rigConfig(func(c *AuthConfig) { c.SessionCookie = "test_session" }), rigCore())
}

func TestRegisterAcceptsFormEncoded(t *testing.T) {
	r := newFormHandlerRig(t)
	w := r.postForm("/auth/register", url.Values{"email": {"form-user@example.com"}, "password": {"hunter22"}})
	wantCode(t, w, http.StatusSeeOther)
	if loc := w.Header().Get("Location"); loc != "/" {
		t.Errorf("Location = %q, want /", loc)
	}
	if c := findCookie(w, "test_session"); c != nil {
		t.Errorf("form-register set a session cookie: %+v", c)
	}
}

func TestLoginAcceptsFormEncoded(t *testing.T) {
	r := newFormHandlerRig(t)
	r.postJSON("/auth/register", map[string]string{"email": "alice@example.com", "password": "hunter22"})
	w := r.postForm("/auth/login", url.Values{"email": {"alice@example.com"}, "password": {"hunter22"}, "next": {"/dashboard"}})
	wantCode(t, w, http.StatusSeeOther)
	if loc := w.Header().Get("Location"); loc != "/dashboard" {
		t.Errorf("Location = %q, want /dashboard", loc)
	}
	c := mustCookie(t, w, "test_session")
	if _, err := r.mgr.SessionStore().Get(context.Background(), c.Value); err != nil {
		t.Errorf("session not recoverable: %v", err)
	}
}

func TestLoginFormRejectsExternalRedirect(t *testing.T) {
	r := newFormHandlerRig(t)
	r.postJSON("/auth/register", map[string]string{"email": "u@example.com", "password": "hunter22"})
	w := r.postForm("/auth/login", url.Values{"email": {"u@example.com"}, "password": {"hunter22"}, "next": {"//evil.example/"}})
	if loc := w.Header().Get("Location"); loc != "/" {
		t.Errorf("external next allowed: Location=%q (want /)", loc)
	}
}

func TestLogoutFormRedirects(t *testing.T) {
	r := newFormHandlerRig(t)
	wantCode(t, r.postForm("/auth/logout", url.Values{}), http.StatusSeeOther)
}

func TestLoginJSONStillReturnsJSON(t *testing.T) {
	r := newFormHandlerRig(t)
	r.postJSON("/auth/register", map[string]string{"email": "j@example.com", "password": "hunter22"})
	w := r.postJSON("/auth/login", map[string]string{"email": "j@example.com", "password": "hunter22"})
	wantCode(t, w, http.StatusOK)
	if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("Content-Type = %q", ct)
	}
}

func TestLogoutSendsClearSiteData(t *testing.T) {
	r := newFormHandlerRig(t)
	w := r.do(http.MethodPost, "/auth/logout", nil)
	wantCode(t, w, http.StatusNoContent)
	if got := w.Header().Get("Clear-Site-Data"); got != `"cache", "storage"` {
		t.Fatalf("Clear-Site-Data = %q", got)
	}
}

func TestSignedInLogoutSendsClearSiteData(t *testing.T) {
	r := newAuthRig(t, rigCore())
	sess, cookie := r.mintSession("u1")
	w := r.do(http.MethodPost, "/auth/logout", nil, withCookie(cookie))
	wantCode(t, w, http.StatusNoContent)
	if _, err := r.sessions.Get(context.Background(), sess.Token); err == nil {
		t.Fatal("session still live after logout")
	}
	if got := w.Header().Get("Clear-Site-Data"); got != `"cache", "storage"` {
		t.Fatalf("Clear-Site-Data = %q", got)
	}
}

func TestLogoutClearSiteDataConfigurable(t *testing.T) {
	if got := NewCorePlugin().WithLogoutClearSiteData("cache", "cookies").clearSiteData; got != `"cache", "cookies"` {
		t.Fatalf("clearSiteData = %q", got)
	}
	if got := NewCorePlugin().WithLogoutClearSiteData().clearSiteData; got != "" {
		t.Fatalf("WithLogoutClearSiteData() = %q, want none", got)
	}
	defer func() {
		if recover() == nil {
			t.Fatal("unknown type did not panic")
		}
	}()
	NewCorePlugin().WithLogoutClearSiteData(`cache", "x`)
}

type multipartField struct {
	name, value string
	file        bool
}

func postMultipartRig(t *testing.T, r *authRig, path string, fields ...multipartField) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for _, f := range fields {
		if f.file {
			fw, err := mw.CreateFormFile(f.name, "x.txt")
			if err != nil {
				t.Fatal(err)
			}
			_, _ = io.WriteString(fw, f.value)
			continue
		}
		if err := mw.WriteField(f.name, f.value); err != nil {
			t.Fatal(err)
		}
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	return r.do(http.MethodPost, path, &buf, withContentType(mw.FormDataContentType()))
}

func TestMultipartRegisterAndLogin(t *testing.T) {
	r := newFormHandlerRig(t)
	wantCode(t, postMultipartRig(t, r, "/auth/register",
		multipartField{name: "email", value: "mp@example.com"},
		multipartField{name: "password", value: "hunter22"}), http.StatusSeeOther)

	w := postMultipartRig(t, r, "/auth/login",
		multipartField{name: "email", value: "mp@example.com"},
		multipartField{name: "password", value: "hunter22"},
		multipartField{name: "next", value: "/dashboard"})
	wantCode(t, w, http.StatusSeeOther)
	if loc := w.Header().Get("Location"); loc != "/dashboard" {
		t.Errorf("Location = %q, want /dashboard", loc)
	}
	c := mustCookie(t, w, "test_session")
	if _, err := r.sessions.Get(t.Context(), c.Value); err != nil {
		t.Errorf("multipart login session not found: %v", err)
	}

	lw := postMultipartRig(t, r, "/auth/logout", multipartField{name: "next", value: "/bye"})
	if loc := lw.Header().Get("Location"); lw.Code != http.StatusSeeOther || loc != "/bye" {
		t.Errorf("multipart logout = %d %q, want 303 /bye", lw.Code, loc)
	}
}

func TestMultipartLoginRefusesDuplicateAndFileFields(t *testing.T) {
	r := newFormHandlerRig(t)
	postMultipartRig(t, r, "/auth/register",
		multipartField{name: "email", value: "dup@example.com"},
		multipartField{name: "password", value: "hunter22"})
	for name, fields := range map[string][]multipartField{
		"duplicate email":    {{name: "email", value: "dup@example.com"}, {name: "email", value: "other@example.com"}, {name: "password", value: "hunter22"}},
		"duplicate password": {{name: "email", value: "dup@example.com"}, {name: "password", value: "hunter22"}, {name: "password", value: "x"}},
		"file part":          {{name: "email", value: "dup@example.com"}, {name: "password", value: "hunter22"}, {name: "avatar", value: "data", file: true}},
	} {
		w := postMultipartRig(t, r, "/auth/login", fields...)
		wantCode(t, w, http.StatusBadRequest)
		if c := findCookie(w, "test_session"); c != nil && c.Value != "" {
			t.Errorf("%s: minted a session cookie", name)
		}
	}
}

func TestForgotPasswordOverlongEmailWritesOneDocument(t *testing.T) {
	r := newAuthRig(t, rigUserStore(newHookPasswordUserStore()), rigCore(),
		rigPlugins(NewPasswordResetPlugin(PasswordResetConfig{BaseURL: "http://localhost", DevMode: true})))
	w := r.postJSON("/auth/forgot-password", map[string]string{"email": strings.Repeat("a", maxEmailLen) + "@example.com"})
	dec := json.NewDecoder(bytes.NewReader(w.Body.Bytes()))
	docs := 0
	for {
		var v any
		if err := dec.Decode(&v); err == io.EOF {
			break
		} else if err != nil {
			t.Fatalf("body not JSON: %v (%q)", err, w.Body.String())
		}
		docs++
	}
	if docs != 1 || w.Code != http.StatusBadRequest {
		t.Errorf("docs=%d status=%d body=%q; want 1 doc and 400", docs, w.Code, w.Body.String())
	}
}

// ─── Body limits, Content-Type enforcement & JSON strictness ────────────────

func TestBodyRefusalsMatchBodylimit(t *testing.T) {
	big := strings.Repeat("a", int(bodylimit.MaxJSONBodyBytes)+1)
	overCap := &http.MaxBytesError{Limit: bodylimit.MaxJSONBodyBytes}
	other := errors.New("other")
	driveJSON := func(rec *httptest.ResponseRecorder, req *http.Request) {
		req.Header.Set("Content-Type", "application/json")
		var dst struct {
			Email string `json:"email"`
		}
		decodeJSONLimited(rec, req, &dst)
	}
	driveForm := func(rec *httptest.ResponseRecorder, req *http.Request) {
		req.Header.Set("Content-Type", formURLEncoded)
		req.Body = http.MaxBytesReader(rec, req.Body, bodylimit.MaxJSONBodyBytes)
		parseAuthFormOrRefuse(rec, req)
	}
	for _, tc := range []struct {
		name  string
		body  io.Reader
		drive func(*httptest.ResponseRecorder, *http.Request)
		want  func() (int, i18n.Phrase)
	}{
		{"json over cap", strings.NewReader(`"` + big + `"`), driveJSON, func() (int, i18n.Phrase) { return bodylimit.ReadRefusal(overCap) }},
		{"json unreadable", iotest.ErrReader(other), driveJSON, func() (int, i18n.Phrase) { return bodylimit.ReadRefusal(other) }},
		{"json malformed", strings.NewReader(`{"email":`), driveJSON, func() (int, i18n.Phrase) { return bodylimit.DecodeRefusal(other) }},
		{"form over cap", strings.NewReader("a=" + big), driveForm, func() (int, i18n.Phrase) { return bodylimit.FormRefusal(overCap) }},
		{"form malformed", strings.NewReader("a=%zz"), driveForm, func() (int, i18n.Phrase) { return bodylimit.FormRefusal(other) }},
	} {
		req := httptest.NewRequest(http.MethodPost, "/login", tc.body)
		rec, want := httptest.NewRecorder(), httptest.NewRecorder()
		tc.drive(rec, req)
		status, phrase := tc.want()
		writeAuthError(want, req, status, phrase)
		if rec.Code != want.Code || rec.Body.String() != want.Body.String() {
			t.Errorf("%s: got %d %s, want %d %s", tc.name, rec.Code, rec.Body, want.Code, want.Body)
		}
	}
}

func assertAuthRefusal(t *testing.T, rec *httptest.ResponseRecorder, reason, text string) {
	t.Helper()
	wantCode(t, rec, http.StatusBadRequest)
	body := decodeJSON[struct {
		Error  string `json:"error"`
		Reason string `json:"reason"`
	}](t, rec)
	if body.Reason != reason || body.Error != text {
		t.Errorf("got (%q, %q), want (%q, %q)", body.Error, body.Reason, text, reason)
	}
}

func TestDecodeJSONLimitedReadFailureNamesTheUnreadableBody(t *testing.T) {
	var dst struct{}
	req := httptest.NewRequest(http.MethodPost, "/login", iotest.ErrReader(errors.New("connection reset")))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	if decodeJSONLimited(rec, req, &dst) {
		t.Fatal("failed read reported success")
	}
	assertAuthRefusal(t, rec, "body_unreadable", "failed to read request body")
}

func TestDecodeJSONLimitedMalformedJSONStaysInvalidJSONBody(t *testing.T) {
	var dst struct {
		Email string `json:"email"`
	}
	req := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(`{"email":`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	if decodeJSONLimited(rec, req, &dst) {
		t.Fatal("malformed body reported success")
	}
	assertAuthRefusal(t, rec, "invalid_json_body", "invalid JSON body")
}

func newForgotContentTypeRig(t *testing.T) *authRig {
	t.Helper()
	r := newAuthRig(t, rigUserStore(newHookPasswordUserStore()), rigCore(),
		rigPlugins(NewPasswordResetPlugin(PasswordResetConfig{BaseURL: "http://localhost", TokenTTL: time.Hour, DevMode: true})))
	r.seedUser("forgot@example.com", "oldpw123")
	return r
}

func newMagicLinkContentTypeRig(t *testing.T) *authRig {
	t.Helper()
	return newAuthRig(t, rigProd(), rigPlugins(NewMagicLinkPlugin(MagicLinkConfig{
		BaseURL: "http://localhost:8080", TokenTTL: 15 * time.Minute, DevMode: true,
	})))
}

func TestLogin_RejectsTextPlainJSON(t *testing.T) {
	r := newAuthRig(t, rigCore())
	r.seedUser("alice@example.com", "password123")
	wantCode(t, postAuthJSON(r.router, "/auth/login", map[string]string{"email": "alice@example.com", "password": "password123"}, "text/plain"), http.StatusUnsupportedMediaType)
}

func TestRegister_RejectsTextPlainJSON(t *testing.T) {
	r := newAuthRig(t, rigCore())
	wantCode(t, postAuthJSON(r.router, "/auth/register", map[string]string{"email": "new@example.com", "password": "password123"}, "text/plain"), http.StatusUnsupportedMediaType)
}

func TestLogin_RejectsMissingContentType(t *testing.T) {
	r := newAuthRig(t, rigCore())
	r.seedUser("alice@example.com", "password123")
	wantCode(t, postAuthJSON(r.router, "/auth/login", map[string]string{"email": "alice@example.com", "password": "password123"}, ""), http.StatusUnsupportedMediaType)
}

func TestRegister_RejectsMissingContentType(t *testing.T) {
	r := newAuthRig(t, rigCore())
	wantCode(t, postAuthJSON(r.router, "/auth/register", map[string]string{"email": "new2@example.com", "password": "password123"}, ""), http.StatusUnsupportedMediaType)
}

func TestMagicLinkSend_RejectsTextPlainJSON(t *testing.T) {
	r := newMagicLinkContentTypeRig(t)
	wantCode(t, postAuthJSON(r.router, "/auth/magic-link/send", map[string]string{"email": "alice@example.com"}, "text/plain"), http.StatusUnsupportedMediaType)
}

func TestMagicLinkSend_RejectsMissingContentType(t *testing.T) {
	r := newMagicLinkContentTypeRig(t)
	wantCode(t, postAuthJSON(r.router, "/auth/magic-link/send", map[string]string{"email": "alice@example.com"}, ""), http.StatusUnsupportedMediaType)
}

func TestForgotPassword_RejectsTextPlainJSON(t *testing.T) {
	r := newForgotContentTypeRig(t)
	wantCode(t, postAuthJSON(r.router, "/auth/forgot-password", map[string]string{"email": "forgot@example.com"}, "text/plain"), http.StatusUnsupportedMediaType)
}

func TestForgotPassword_RejectsMissingContentType(t *testing.T) {
	r := newForgotContentTypeRig(t)
	wantCode(t, postAuthJSON(r.router, "/auth/forgot-password", map[string]string{"email": "forgot@example.com"}, ""), http.StatusUnsupportedMediaType)
}

func TestLoginJSONStrictTopLevelKeys(t *testing.T) {
	r := newAuthRig(t, rigProd(), rigCore())
	r.seedUser("alice@example.com", "hunter22")
	wantCode(t, r.postJSON("/auth/login", `{"email":"alice@example.com","password":"hunter22"}`), http.StatusOK)
	for name, body := range map[string]string{
		"duplicate email key":      `{"email":"alice@example.com","email":"alice@example.com","password":"hunter22"}`,
		"duplicate password key":   `{"email":"alice@example.com","password":"hunter22","password":"hunter22"}`,
		"case-folded EMAIL key":    `{"EMAIL":"alice@example.com","password":"hunter22"}`,
		"case-folded PASSword key": `{"email":"alice@example.com","PASSword":"hunter22"}`,
	} {
		t.Run(name, func(t *testing.T) {
			wantCode(t, r.postJSON("/auth/login", body), http.StatusBadRequest)
		})
	}
}

func TestLoginFormDuplicateFieldsRejected(t *testing.T) {
	r := newAuthRig(t, rigProd(), rigCore())
	r.seedUser("alice@example.com", "hunter22")
	if w := r.do(http.MethodPost, "/auth/login", strings.NewReader("email=alice%40example.com&password=hunter22"), withContentType(formURLEncoded)); w.Code != http.StatusSeeOther && w.Code != http.StatusOK {
		t.Fatalf("control form login = %d", w.Code)
	}
	for name, body := range map[string]string{
		"duplicate email field":    "email=alice%40example.com&password=hunter22&email=alice%40example.com",
		"duplicate password field": "email=alice%40example.com&password=hunter22&password=hunter22",
	} {
		t.Run(name, func(t *testing.T) {
			wantCode(t, r.do(http.MethodPost, "/auth/login", strings.NewReader(body), withContentType(formURLEncoded)), http.StatusBadRequest)
		})
	}
}

func TestDecodeDuplicateResolvesDifferentlyPerSurface(t *testing.T) {
	fReq := httptest.NewRequest(http.MethodPost, "/auth/login", strings.NewReader("email=alice@example.com&email=mallory@example.com"))
	fReq.Header.Set("Content-Type", formURLEncoded)
	fW := httptest.NewRecorder()
	_, _, _, okForm := decodeAuthCredentials(fW, fReq, CanonicalEmail)

	jReq := httptest.NewRequest(http.MethodPost, "/auth/login", strings.NewReader(`{"email":"alice@example.com","email":"mallory@example.com"}`))
	jReq.Header.Set("Content-Type", "application/json")
	jW := httptest.NewRecorder()
	_, _, _, okJSON := decodeAuthCredentials(jW, jReq, CanonicalEmail)

	if okForm || okJSON || fW.Code != http.StatusBadRequest || jW.Code != http.StatusBadRequest {
		t.Fatalf("ambiguous credential body: okForm=%v(%d) okJSON=%v(%d)", okForm, fW.Code, okJSON, jW.Code)
	}
}

func TestSiblingEndpointsRejectAmbiguousJSONKeys(t *testing.T) {
	r := newForgotContentTypeRig(t)
	wantCode(t, r.postJSON("/auth/forgot-password", `{"email":"alice@example.com"}`), http.StatusOK)
	for _, body := range []string{
		`{"email":"alice@example.com","email":"mallory@example.com"}`,
		`{"EMAIL":"alice@example.com"}`,
	} {
		wantCode(t, r.postJSON("/auth/forgot-password", body), http.StatusBadRequest)
	}
}

// setupTwoFAEnrollment seeds user u-1 with a pending 2FA enrollment and
// returns the plugin, router, and live session cookie value.
func setupTwoFAEnrollment(t *testing.T) (*TwoFAPlugin, *router.Router, string) {
	t.Helper()
	twofa := NewTwoFAPlugin(TwoFAConfig{})
	r := newAuthRig(t, rigProd(),
		rigConfig(func(c *AuthConfig) { c.SessionCookie = "session_id" }),
		rigPlugins(NewCorePlugin().WithTwoFactorURL("/login/2fa"), twofa),
	)
	hash, err := HashPassword("password123")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	user := &BasicUser{ID: "u-1", Email: "alice@example.com", Roles: []string{"user"}}
	r.users.users[user.Email] = &storeEntry{user: user, hash: hash, passwordSet: true}
	r.users.byID[user.ID] = r.users.users[user.Email]
	if err := twofa.store.SetTwoFA(context.Background(), user.ID, &TwoFAState{
		Enabled: false, Secret: GenerateSecret(), Verified: false,
	}); err != nil {
		t.Fatalf("SetTwoFA: %v", err)
	}
	return twofa, r.router, r.loginCookie("alice@example.com", "password123").Value
}

func strictTokenCreatePost(t *testing.T, body string) *httptest.ResponseRecorder {
	t.Helper()
	_, ts, _ := newTokenTestDB(t)
	plugin := NewTokensPlugin(ts)
	_ = newAuthRig(t, rigPlugins(plugin))
	return serveJSON(plugin.createTokenHandler(), http.MethodPost, "/auth/tokens", body,
		withCtx(func(c context.Context) context.Context {
			return handler.SetUser(c, &BasicUser{ID: "alice", Email: "alice@example.com", Roles: []string{"user"}})
		}))
}

func strictTwoFAChallengePost(t *testing.T, body string) *httptest.ResponseRecorder {
	t.Helper()
	twofa, r, _ := setupTwoFAEnrollment(t)
	if err := twofa.store.SetTwoFA(context.Background(), "u-1", &TwoFAState{
		Enabled: true, Secret: GenerateSecret(), Verified: true,
	}); err != nil {
		t.Fatalf("SetTwoFA: %v", err)
	}
	lw := serveJSON(r, http.MethodPost, "/auth/login", map[string]string{"email": "alice@example.com", "password": "password123"})
	wantCode(t, lw, http.StatusOK)
	return serveJSON(r, http.MethodPost, "/auth/2fa/challenge", body, withCookie(mustCookie(t, lw, "session_id")))
}

func TestTokenCreateRejectsDuplicateKeys(t *testing.T) {
	wantCode(t, strictTokenCreatePost(t, `{"name":"ci","name":"ci","scopes":["posts:read"],"ttl_seconds":3600}`), http.StatusBadRequest)
}

func TestTokenCreateRejectsCaseFoldedKeys(t *testing.T) {
	wantCode(t, strictTokenCreatePost(t, `{"Name":"ci","name":"ci","scopes":["posts:read"],"ttl_seconds":3600}`), http.StatusBadRequest)
}

func TestMagicLinkSendRejectsDuplicateKeys(t *testing.T) {
	r := newMagicLinkContentTypeRig(t)
	wantCode(t, r.postJSON("/auth/magic-link/send", `{"email":"alice@example.com","email":"alice@example.com"}`), http.StatusBadRequest)
}

func TestMagicLinkSendRejectsCaseFoldedKeys(t *testing.T) {
	r := newMagicLinkContentTypeRig(t)
	wantCode(t, r.postJSON("/auth/magic-link/send", `{"Email":"alice@example.com","email":"alice@example.com"}`), http.StatusBadRequest)
}

func TestResetConfirmRejectsDuplicateKeys(t *testing.T) {
	r := newForgotContentTypeRig(t)
	wantCode(t, r.postJSON("/auth/reset-password", `{"token":"strict-tok","token":"strict-tok","password":"brandnewpw1"}`), http.StatusBadRequest)
}

func TestResetConfirmRejectsCaseFoldedKeys(t *testing.T) {
	r := newForgotContentTypeRig(t)
	wantCode(t, r.postJSON("/auth/reset-password", `{"Token":"strict-tok","token":"strict-tok","password":"brandnewpw1"}`), http.StatusBadRequest)
}

func TestTwoFAVerifyRejectsDuplicateKeys(t *testing.T) {
	_, r, sess := setupTwoFAEnrollment(t)
	wantCode(t, serveJSON(r, http.MethodPost, "/auth/2fa/verify", `{"code":"123456","code":"123456"}`,
		withCookie(&http.Cookie{Name: "session_id", Value: sess})), http.StatusBadRequest)
}

func TestTwoFAVerifyRejectsCaseFoldedKeys(t *testing.T) {
	_, r, sess := setupTwoFAEnrollment(t)
	wantCode(t, serveJSON(r, http.MethodPost, "/auth/2fa/verify", `{"Code":"123456","code":"123456"}`,
		withCookie(&http.Cookie{Name: "session_id", Value: sess})), http.StatusBadRequest)
}

func TestTwoFAChallengeRejectsDuplicateKeys(t *testing.T) {
	wantCode(t, strictTwoFAChallengePost(t, `{"code":"123456","code":"123456"}`), http.StatusBadRequest)
}

func TestTwoFAChallengeRejectsCaseFoldedKeys(t *testing.T) {
	wantCode(t, strictTwoFAChallengePost(t, `{"Code":"123456","code":"123456"}`), http.StatusBadRequest)
}

// ─── Registration security: anti-enumeration, notice queue, rate limit, roles ─

func TestRegisterNoEmailTakenOracle(t *testing.T) {
	r := newAuthRig(t, rigAudit(), rigCore())
	holder := r.seedUser("owner@example.com", "supersecret1")
	known := r.postJSON("/auth/register", map[string]string{"email": "owner@example.com", "password": "supersecret1"}, withRemoteAddr("203.0.113.9:5555"))
	unknown := r.postJSON("/auth/register", map[string]string{"email": "nobody-knew@example.com", "password": "supersecret1"}, withRemoteAddr("203.0.113.9:5555"))

	if known.Code != unknown.Code || known.Body.String() != unknown.Body.String() {
		t.Errorf("SECURITY: [register-enum] known %d %q != unknown %d %q", known.Code, known.Body, unknown.Code, unknown.Body)
	}
	wantCode(t, known, http.StatusAccepted)
	for _, rec := range []*httptest.ResponseRecorder{known, unknown} {
		if findCookie(rec, r.mgr.Config().SessionCookie) != nil {
			t.Errorf("SECURITY: [register-enum] register minted a session cookie")
		}
	}
	if u, _, err := r.users.FindByEmail(context.Background(), "owner@example.com"); err != nil || u.GetID() != holder.GetID() {
		t.Errorf("existing account mutated: %v %v", u, err)
	}
	if ev, ok := r.audit.find("register.duplicate"); !ok || ev.UserID != holder.GetID() {
		t.Errorf("register.duplicate = (%+v, %v), want holder %s", ev, ok, holder.GetID())
	}
}

func TestRegisterDuplicateNotifiesHolder(t *testing.T) {
	got := make(chan sentMail, 2)
	sender := &recordingMailer{onSend: func(_ context.Context, to, body string) error {
		got <- sentMail{To: to, Body: body}
		return nil
	}}
	r := newAuthRig(t, rigConfig(func(c *AuthConfig) { c.RegisterEmailSender = sender }), rigCore())
	r.seedUser("holder@example.com", "supersecret1")
	wantCode(t, r.postJSON("/auth/register", map[string]string{"email": "holder@example.com", "password": "supersecret1"}), http.StatusAccepted)
	var m sentMail
	select {
	case m = <-got:
	case <-time.After(2 * time.Second):
		t.Fatal("holder not notified of duplicate registration")
	}
	if len(got) != 0 {
		t.Fatalf("extra duplicate notices queued: %d", len(got))
	}
	if m.To != "holder@example.com" || strings.Contains(m.Body, "http") {
		t.Errorf("notice = %+v, want holder@example.com without URL", m)
	}
}

func TestDuplicateNoticeBoundedAndStopped(t *testing.T) {
	var inFlight, peak, deadlines atomic.Int32
	started := make(chan struct{}, 1)
	sender := &recordingMailer{onSend: func(ctx context.Context, _, _ string) error {
		n := inFlight.Add(1)
		defer inFlight.Add(-1)
		for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
		}
		if _, ok := ctx.Deadline(); ok {
			deadlines.Add(1)
		}
		select {
		case started <- struct{}{}:
		default:
		}
		<-ctx.Done()
		return ctx.Err()
	}}
	core := NewCorePlugin()
	r := newAuthRig(t, rigConfig(func(c *AuthConfig) { c.RegisterEmailSender = sender }), rigPlugins(core))
	req := httptest.NewRequest(http.MethodPost, "/auth/register", nil)
	for range mailQueueWorkers * 3 {
		core.deliverRegisterDuplicateNotice(req, "holder@example.com")
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("no notice sent")
	}
	time.Sleep(50 * time.Millisecond)
	if p := peak.Load(); p > mailQueueWorkers {
		t.Errorf("%d sends in flight; want <= %d", p, mailQueueWorkers)
	}
	if deadlines.Load() != peak.Load() {
		t.Errorf("%d/%d sends had deadline", deadlines.Load(), peak.Load())
	}
	stopCtx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if err := r.mgr.OnStop(stopCtx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("OnStop = %v, want DeadlineExceeded", err)
	}
	for d := time.Now().Add(2 * time.Second); inFlight.Load() != 0 && time.Now().Before(d); time.Sleep(5 * time.Millisecond) {
	}
	if n := inFlight.Load(); n != 0 {
		t.Fatalf("%d sends still running after OnStop", n)
	}
}

func TestRegisterRateLimitedByDefault(t *testing.T) {
	r := newAuthRig(t, rigProd(), rigCore())
	for i := range 60 {
		w := r.postJSON("/auth/register", map[string]string{
			"email": fmt.Sprintf("user%d@example.com", i), "password": "long-enough-password-123",
		}, withRemoteAddr("203.0.113.9:4444"))
		if w.Code == http.StatusTooManyRequests {
			return
		}
	}
	t.Fatal("60 registrations from one IP never hit 429")
}

func TestCrossSitePostsDontBurnRateBudget(t *testing.T) {
	r := newAuthRig(t, rigProd(), rigCore())
	vals := url.Values{"email": {"victim@example.com"}, "password": {"long-enough-password-123"}}
	for range 50 {
		wantCode(t, r.postForm("/auth/register", vals, withOrigin("https://evil.example"), withHost("app.example"), withRemoteAddr("203.0.113.9:4444")), http.StatusForbidden)
	}
	if w := r.postJSON("/auth/register", map[string]string{"email": "victim@example.com", "password": "long-enough-password-123"},
		withRemoteAddr("203.0.113.9:4444")); w.Code == http.StatusTooManyRequests {
		t.Fatal("SECURITY: 403 cross-site posts consumed per-IP budget")
	}
}

func TestRegisterFormRateLimit303(t *testing.T) {
	r := newAuthRig(t, rigProd(), rigCore())
	for i := range 60 {
		w := r.postForm("/auth/register", url.Values{
			"email": {fmt.Sprintf("user%d@example.com", i)}, "password": {"long-enough-password-123"},
		}, withReferer("http://app.example/signup"), withHost("app.example"), withRemoteAddr("203.0.113.7:4444"))
		if w.Code == http.StatusTooManyRequests {
			t.Fatalf("form register got raw 429 at attempt %d", i)
		}
		if w.Code == http.StatusSeeOther && strings.Contains(w.Header().Get("Location"), "error=rate_limit") {
			return
		}
	}
	t.Fatal("60 form registrations never produced rate_limit 303 redirect")
}

func TestCoreRoutesSpareBudgetOnBadType(t *testing.T) {
	rl := RateLimiterConfig{MaxAttempts: 5, Window: time.Minute, BlockDuration: time.Minute}
	for _, tc := range []struct {
		name, path, legitBody string
		want                  int
	}{
		{"POST /auth/login", "/auth/login", `{"email":"alice@example.com","password":"supersecret123"}`, http.StatusOK},
		{"POST /auth/register", "/auth/register", `{"email":"new@example.com","password":"supersecret123"}`, http.StatusAccepted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newAuthRig(t, rigProd(), rigConfig(func(c *AuthConfig) {
				c.LoginRateLimit, c.RegisterRateLimit = &rl, &rl
			}), rigCore())
			r.seedUser("alice@example.com", "supersecret123")
			const ip = "203.0.113.50:1234"
			for range 5 {
				wantCode(t, r.do(http.MethodPost, tc.path, strings.NewReader(tc.legitBody), withContentType("text/plain"), withRemoteAddr(ip)), http.StatusUnsupportedMediaType)
			}
			wantCode(t, r.postForm(tc.path, url.Values{"email": {"alice@example.com"}, "password": {"supersecret123"}},
				withOrigin("https://evil.example"), withHost("app.example"), withRemoteAddr(ip)), http.StatusForbidden)
			wantCode(t, r.postJSON(tc.path, tc.legitBody, withRemoteAddr(ip)), tc.want)
		})
	}
}

func assertNoEscalatedRoles(t *testing.T, r *authRig, email string, wantStatus int, wantRoles []string) {
	t.Helper()
	u, _, err := r.users.FindByEmail(context.Background(), email)
	if err != nil {
		t.Fatalf("created user not found: %v", err)
	}
	for _, role := range u.GetRoles() {
		if role == "admin" || role == "owner" || role == "superuser" {
			t.Fatalf("PRIVILEGE ESCALATION: role %q honored (%v)", role, u.GetRoles())
		}
	}
	if wantRoles != nil && !slices.Equal(u.GetRoles(), wantRoles) {
		t.Fatalf("roles = %v, want %v (status %d)", u.GetRoles(), wantRoles, wantStatus)
	}
}

func TestRegister_IgnoresClientSuppliedRoles_JSON(t *testing.T) {
	r := newAuthRig(t, rigCore())
	w := r.postJSON("/auth/register", map[string]any{
		"email": "attacker@example.com", "password": "password123", "roles": []string{"admin", "owner", "superuser"},
	})
	if w.Code == http.StatusBadRequest {
		if _, _, err := r.users.FindByEmail(context.Background(), "attacker@example.com"); err == nil {
			t.Fatal("refused body still created account")
		}
		return
	}
	wantCode(t, w, http.StatusAccepted)
	assertNoEscalatedRoles(t, r, "attacker@example.com", w.Code, nil)
}

func TestRegister_IgnoresClientSuppliedRoles_Form(t *testing.T) {
	r := newAuthRig(t, rigCore())
	vals := url.Values{"email": {"csrf-victim@example.com"}, "password": {"password123"}, "roles": {"admin", "owner"}}
	wantCode(t, r.postForm("/auth/register", vals), http.StatusSeeOther)
	assertNoEscalatedRoles(t, r, "csrf-victim@example.com", http.StatusSeeOther, nil)
}

func TestRegisterUsesConfiguredRoles(t *testing.T) {
	r := newAuthRig(t, rigConfig(func(c *AuthConfig) { c.DefaultRoles = []string{"member", "editor"} }), rigCore())
	wantCode(t, r.postJSON("/auth/register", map[string]string{"email": "alice@example.com", "password": "password123"}), http.StatusAccepted)
	assertNoEscalatedRoles(t, r, "alice@example.com", http.StatusAccepted, []string{"member", "editor"})
}

func TestDefaultRolesIgnoreClientInput(t *testing.T) {
	r := newAuthRig(t, rigConfig(func(c *AuthConfig) { c.DefaultRoles = []string{"member"} }), rigCore())
	w := r.postJSON("/auth/register", map[string]any{
		"email": "attacker@example.com", "password": "password123", "roles": []string{"admin", "superuser"},
	})
	if w.Code == http.StatusBadRequest {
		if _, _, err := r.users.FindByEmail(context.Background(), "attacker@example.com"); err == nil {
			t.Fatal("refused body still created account")
		}
		return
	}
	wantCode(t, w, http.StatusCreated)
	assertNoEscalatedRoles(t, r, "attacker@example.com", w.Code, []string{"member"})
}

// ─── Invite-only, CreateLink, WithdrawMailedSignIns & OnFailureURL ──────────

type inviteOnlyRig struct {
	*authRig
	links  *MagicLinkPlugin
	codes  *EmailCodePlugin
	mailCh chan sentMail
}

func newInviteOnlyRig(t *testing.T, opts ...rigOption) *inviteOnlyRig {
	t.Helper()
	ch := make(chan sentMail, 8)
	mailer := &recordingMailer{onSend: func(_ context.Context, to, body string) error {
		ch <- sentMail{To: to, Body: body}
		return nil
	}}
	links := NewMagicLinkPlugin(MagicLinkConfig{BaseURL: "https://app.test", EmailSender: mailer, OnSuccessURL: "/home"})
	codes := NewEmailCodePlugin(EmailCodeConfig{EmailSender: mailer, OnSuccessURL: "/home"})
	base := []rigOption{
		rigProd(),
		rigConfig(func(c *AuthConfig) {
			c.SessionCookie = "session_id"
			c.InviteOnly = true
			c.MailAddressRateLimit = &RateLimiterConfig{MaxAttempts: 1000, Window: time.Minute, BlockDuration: time.Minute}
		}),
		rigPlugins(NewCorePlugin(), links, codes),
	}
	r := newAuthRig(t, append(base, opts...)...)
	return &inviteOnlyRig{authRig: r, links: links, codes: codes, mailCh: ch}
}

func (f *inviteOnlyRig) invite(email string) {
	f.t.Helper()
	if _, err := f.users.CreateUser(context.Background(), email, "x", []string{"user"}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *inviteOnlyRig) oneMail() sentMail {
	f.t.Helper()
	select {
	case m := <-f.mailCh:
		return m
	case <-time.After(5 * time.Second):
		f.t.Fatal("no mail arrived")
		return sentMail{}
	}
}

func (f *inviteOnlyRig) sameOrigin(method, target, ct, body string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	return f.do(method, target, strings.NewReader(body), withContentType(ct), withReqHeader("Sec-Fetch-Site", "same-origin"), withCookies(cookies...))
}

func hasAccount(t *testing.T, s *memoryUserStore, email string) bool {
	t.Helper()
	_, _, err := s.FindByEmail(context.Background(), email)
	if err != nil && !errors.Is(err, ErrUserNotFound) {
		t.Fatal(err)
	}
	return err == nil
}

func TestInviteOnlyMailsAccountsOnly(t *testing.T) {
	for _, tc := range []struct{ name, path string }{
		{"link", "/auth/magic-link/send"},
		{"code", "/auth/email-code/send"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newInviteOnlyRig(t)
			f.invite("elena@client.test")
			stranger := f.sameOrigin(http.MethodPost, tc.path, "application/json", `{"email":"stranger@else.test"}`)
			invited := f.sameOrigin(http.MethodPost, tc.path, "application/json", `{"email":"elena@client.test"}`)
			if stranger.Code != http.StatusOK || stranger.Code != invited.Code || stranger.Body.String() != invited.Body.String() {
				t.Fatalf("answers differ: stranger %d %s, invited %d %s", stranger.Code, stranger.Body, invited.Code, invited.Body)
			}
			if got := f.oneMail(); got.To != "elena@client.test" {
				t.Fatalf("mailed %q", got.To)
			}
			select {
			case got := <-f.mailCh:
				t.Fatalf("second mail went to %q", got.To)
			case <-time.After(50 * time.Millisecond):
			}
			if hasAccount(t, f.users, "stranger@else.test") {
				t.Fatal("send created an account")
			}
		})
	}
}

func TestInviteOnlyAnswersBeforeTheMailIsSent(t *testing.T) {
	f := newInviteOnlyRig(t)
	f.invite("elena@client.test")
	release := make(chan struct{})
	defer close(release)
	f.links.config.EmailSender = &recordingMailer{onSend: func(context.Context, string, string) error { <-release; return nil }}
	done := make(chan int, 1)
	go func() {
		done <- f.sameOrigin(http.MethodPost, "/auth/magic-link/send", "application/json", `{"email":"elena@client.test"}`).Code
	}()
	select {
	case code := <-done:
		if code != http.StatusOK {
			t.Fatalf("status %d", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("send waited for mail delivery")
	}
}

func TestInviteOnlyRedeemCreatesNoAccount(t *testing.T) {
	f := newInviteOnlyRig(t)
	token, err := createPurposeToken(context.Background(), f.links.tokenStore, purposeMagicLink, "stranger@else.test", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	rec := f.sameOrigin(http.MethodPost, "/auth/magic-link/verify", formURLEncoded, "token="+token)
	if rec.Code != http.StatusUnauthorized || len(rec.Result().Cookies()) != 0 || hasAccount(t, f.users, "stranger@else.test") {
		t.Fatalf("status=%d cookies=%v created=%v", rec.Code, rec.Result().Cookies(), hasAccount(t, f.users, "stranger@else.test"))
	}
}

func TestInviteOnlyDoesNotMountRegister(t *testing.T) {
	f := newInviteOnlyRig(t)
	wantCode(t, f.sameOrigin(http.MethodPost, "/auth/register", "application/json", `{"email":"stranger@else.test","password":"long-enough-1"}`), http.StatusNotFound)
	if hasAccount(t, f.users, "stranger@else.test") {
		t.Fatal("register created an account")
	}
}

func TestInviteOnlyRefusesOAuthNewcomer(t *testing.T) {
	users := newMemoryUserStore()
	p := &OAuth2Plugin{mgr: New(AuthConfig{DevMode: true, UserStore: users, InviteOnly: true})}
	info := &OAuth2UserInfo{Provider: "google", ID: "g-1", Email: "stranger@else.test", EmailVerified: true}
	if _, _, err := p.resolveOAuthUser(context.Background(), users, info); !errors.Is(err, errNotInvited) || hasAccount(t, users, info.Email) {
		t.Fatalf("resolveOAuthUser = %v, created = %v", err, hasAccount(t, users, info.Email))
	}
	rec := httptest.NewRecorder()
	p.refuseResolution(rec, httptest.NewRequest(http.MethodGet, "/", nil), "google", info, errNotInvited)
	wantErrReason(t, rec, http.StatusForbidden, "not_invited")
}

func TestCreateLinkSignsInAndLandsOnNext(t *testing.T) {
	f := newInviteOnlyRig(t)
	f.invite("elena@client.test")
	link, err := f.links.CreateLink(context.Background(), " Elena@Client.test ", MagicLinkOptions{TTL: 48 * time.Hour, Next: "/work/WR-104"})
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(link)
	if err != nil || u.Host != "app.test" {
		t.Fatalf("link %q: %v", link, err)
	}
	page := f.sameOrigin(http.MethodGet, u.RequestURI(), "", "")
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), "next=%2Fwork%2FWR-104") {
		t.Fatalf("confirm form dropped next: %d %s", page.Code, page.Body)
	}
	form := url.Values{"token": {u.Query().Get("token")}}.Encode()
	rec := f.sameOrigin(http.MethodPost, "/auth/magic-link/verify?next=%2Fwork%2FWR-104", formURLEncoded, form)
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/work/WR-104" {
		t.Fatalf("landed on %d %q", rec.Code, rec.Header().Get("Location"))
	}
}

func TestCreateLinkRefusals(t *testing.T) {
	f := newInviteOnlyRig(t)
	f.invite("elena@client.test")
	ctx := context.Background()
	if _, err := f.links.CreateLink(ctx, "stranger@else.test", MagicLinkOptions{}); !errors.Is(err, errNotInvited) {
		t.Fatalf("uninvited: %v", err)
	}
	if _, err := f.links.CreateLink(ctx, "elena@client.test", MagicLinkOptions{Next: "https://evil.test/"}); err == nil {
		t.Fatal("off-site Next accepted")
	}
	if _, err := f.links.CreateLink(ctx, "", MagicLinkOptions{}); err == nil {
		t.Fatal("empty address accepted")
	}
	if _, err := NewMagicLinkPlugin(MagicLinkConfig{}).CreateLink(ctx, "elena@client.test", MagicLinkOptions{}); err == nil {
		t.Fatal("CreateLink before Init accepted")
	}
}

func TestWithdrawMailedSignIns(t *testing.T) {
	f := newInviteOnlyRig(t)
	f.invite("elena@client.test")
	f.invite("devon@client.test")
	ctx := context.Background()
	open := func(email string) func() int {
		link, err := f.links.CreateLink(ctx, email, MagicLinkOptions{})
		if err != nil {
			t.Fatal(err)
		}
		u, _ := url.Parse(link)
		form := url.Values{"token": {u.Query().Get("token")}}.Encode()
		return func() int { return f.sameOrigin(http.MethodPost, "/auth/magic-link/verify", formURLEncoded, form).Code }
	}
	hers, theirs := open("elena@client.test"), open("devon@client.test")
	sent := f.sameOrigin(http.MethodPost, "/auth/email-code/send", "application/json", `{"email":"elena@client.test"}`)
	code := f.oneMail().Body

	if err := f.mgr.WithdrawMailedSignIns(ctx, "her-id", " Elena@Client.test "); err != nil {
		t.Fatal(err)
	}
	if got := hers(); got != http.StatusUnauthorized {
		t.Errorf("withdrawn link = %d", got)
	}
	if got := f.sameOrigin(http.MethodPost, "/auth/email-code/verify", "application/json", `{"code":"`+code+`"}`, sent.Result().Cookies()...).Code; got != http.StatusUnauthorized {
		t.Errorf("withdrawn code = %d", got)
	}
	if got := theirs(); got != http.StatusFound {
		t.Errorf("other user's link = %d", got)
	}
	for name, store := range map[string]MagicLinkTokenStore{
		"withdraw a link": struct{ MagicLinkTokenStore }{NewMemoryMagicLinkTokenStore()},
		"read a link first": struct {
			MagicLinkTokenStore
			MagicLinkTokenPurger
		}{NewMemoryMagicLinkTokenStore(), NewMemoryMagicLinkTokenStore()},
	} {
		f.links.tokenStore = store
		if err := f.mgr.WithdrawMailedSignIns(ctx, "her-id", "elena@client.test"); err == nil {
			t.Errorf("store that cannot %s not reported", name)
		}
	}
}

func startUnderWayLink(t *testing.T, f *inviteOnlyRig, who string) func() *httptest.ResponseRecorder {
	t.Helper()
	link, err := f.links.CreateLink(context.Background(), who, MagicLinkOptions{})
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(link)
	body := url.Values{"token": {u.Query().Get("token")}}.Encode()
	return func() *httptest.ResponseRecorder {
		return f.sameOrigin(http.MethodPost, "/auth/magic-link/verify", formURLEncoded, body)
	}
}

func startUnderWayCode(t *testing.T, f *inviteOnlyRig, who string) func() *httptest.ResponseRecorder {
	t.Helper()
	cookies := f.sameOrigin(http.MethodPost, "/auth/email-code/send", "application/json", `{"email":"`+who+`"}`).Result().Cookies()
	body := `{"code":"` + f.oneMail().Body + `"}`
	return func() *httptest.ResponseRecorder {
		return f.sameOrigin(http.MethodPost, "/auth/email-code/verify", "application/json", body, cookies...)
	}
}

func hookWithdrawOnRedeem(t *testing.T, f *inviteOnlyRig, store *hookTokenStore, who string, after func()) {
	t.Helper()
	store.onRedeem = func(ctx context.Context, tok string) (string, error) {
		got, err := store.MemoryMagicLinkTokenStore.RedeemToken(ctx, tok)
		store.onRedeem = nil
		f.users.mu.Lock()
		delete(f.users.byID, f.users.users[who].user.GetID())
		delete(f.users.users, who)
		f.users.mu.Unlock()
		if werr := f.mgr.WithdrawMailedSignIns(context.Background(), "her-id", who); werr != nil {
			t.Error(werr)
		}
		if after != nil {
			after()
		}
		return got, err
	}
}

func runWithdrawUnderWay(t *testing.T, who string, modeOpt rigOption, flow func(*testing.T, *inviteOnlyRig, string) func() *httptest.ResponseRecorder, hook func(*testing.T, *inviteOnlyRig, *hookTokenStore), check func(*testing.T, *httptest.ResponseRecorder)) {
	t.Helper()
	f := newInviteOnlyRig(t, modeOpt)
	f.invite(who)
	store := newHookTokenStore()
	f.links.tokenStore = store
	f.codes.tokenStore, f.codes.peeker = store, store
	finish := flow(t, f, who)
	if hook != nil {
		hook(t, f, store)
	}
	check(t, finish())
}

func TestWithdrawReachesASignInUnderWay(t *testing.T) {
	const who = "elena@client.test"
	wantSignedIn := func(t *testing.T, rec *httptest.ResponseRecorder) {
		if findCookie(rec, "session_id") == nil {
			t.Errorf("answered %d without session cookie, want signed in", rec.Code)
		}
	}
	wantRefused := func(t *testing.T, rec *httptest.ResponseRecorder) {
		if findCookie(rec, "session_id") != nil || rec.Code != http.StatusUnauthorized {
			t.Errorf("answered %d (cookie=%v), want 401 without session", rec.Code, findCookie(rec, "session_id") != nil)
		}
	}
	type scenario struct {
		name  string
		hook  func(*testing.T, *inviteOnlyRig, *hookTokenStore)
		check func(*testing.T, *httptest.ResponseRecorder)
	}
	scenarios := []scenario{
		{"nothing", nil, wantSignedIn},
		{"a new account", func(t *testing.T, f *inviteOnlyRig, s *hookTokenStore) {
			hookWithdrawOnRedeem(t, f, s, who, func() { f.invite(who) })
		}, wantRefused},
		{"no account", func(t *testing.T, f *inviteOnlyRig, s *hookTokenStore) {
			hookWithdrawOnRedeem(t, f, s, who, nil)
		}, wantRefused},
	}
	flows := map[string]func(*testing.T, *inviteOnlyRig, string) func() *httptest.ResponseRecorder{
		"link": startUnderWayLink,
		"code": startUnderWayCode,
	}
	modes := map[string]rigOption{
		"invite": rigConfig(func(c *AuthConfig) { c.InviteOnly = true }),
		"open":   rigConfig(func(c *AuthConfig) { c.InviteOnly = false }),
	}
	for modeName, modeOpt := range modes {
		for flowName, flow := range flows {
			for _, sc := range scenarios {
				t.Run(fmt.Sprintf("%s/%s/%s", modeName, flowName, sc.name), func(t *testing.T) {
					runWithdrawUnderWay(t, who, modeOpt, flow, sc.hook, sc.check)
				})
			}
		}
	}
}

func TestMagicLinkVerifyIgnoresOffSiteNext(t *testing.T) {
	f := newInviteOnlyRig(t)
	f.invite("elena@client.test")
	link, err := f.links.CreateLink(context.Background(), "elena@client.test", MagicLinkOptions{})
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(link)
	rec := f.sameOrigin(http.MethodPost, "/auth/magic-link/verify?next=%2F%2Fevil.test", formURLEncoded, url.Values{"token": {u.Query().Get("token")}}.Encode())
	if got := rec.Header().Get("Location"); got != "/home" {
		t.Fatalf("landed on %q, want /home", got)
	}
}

func TestMagicLinkRefusalGoesToOnFailureURL(t *testing.T) {
	f := newInviteOnlyRig(t)
	f.invite("elena@client.test")
	f.links.config.OnFailureURL = "/sign-in?from=link"
	link, err := f.links.CreateLink(context.Background(), "elena@client.test", MagicLinkOptions{})
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(link)
	form := url.Values{"token": {u.Query().Get("token")}}.Encode()
	if got := f.sameOrigin(http.MethodPost, u.Path, formURLEncoded, form).Header().Get("Location"); got != "/home" {
		t.Fatalf("good link landed on %q", got)
	}
	for name, rec := range map[string]*httptest.ResponseRecorder{
		"open a used link":    f.sameOrigin(http.MethodGet, u.RequestURI(), "", ""),
		"confirm a used link": f.sameOrigin(http.MethodPost, u.Path, formURLEncoded, form),
		"open without token":  f.sameOrigin(http.MethodGet, u.Path, "", ""),
	} {
		at, err := url.Parse(rec.Header().Get("Location"))
		if err != nil || rec.Code != http.StatusSeeOther || at.Path != "/sign-in" || at.Query().Get("from") != "link" || at.Query().Get("error") == "" {
			t.Errorf("%s: %d to %q", name, rec.Code, rec.Header().Get("Location"))
		}
		if len(rec.Result().Cookies()) != 0 || rec.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s: cookies=%v Cache-Control=%q", name, rec.Result().Cookies(), rec.Header().Get("Cache-Control"))
		}
	}
	f.links.config.OnFailureURL = ""
	wantCode(t, f.sameOrigin(http.MethodGet, u.RequestURI(), "", ""), http.StatusUnauthorized)
}

func TestMagicLinkInitRefusesOffSiteOnFailureURL(t *testing.T) {
	for _, to := range []string{"https://evil.test/", "//evil.test", "sign-in"} {
		if err := NewMagicLinkPlugin(MagicLinkConfig{BaseURL: "https://app.test", OnFailureURL: to}).Init(New(AuthConfig{DevMode: true})); err == nil || !strings.Contains(err.Error(), "OnFailureURL") {
			t.Errorf("OnFailureURL %q: %v", to, err)
		}
	}
}

func TestEmailCodeRefusalGoesToOnFailureURL(t *testing.T) {
	codes := NewEmailCodePlugin(EmailCodeConfig{EmailSender: &recordingMailer{}, OnFailureURL: "/sign-in/code"})
	r := newAuthRig(t, rigConfig(func(c *AuthConfig) { c.AllowInMemoryStores = true }), rigPlugins(codes))
	rec := r.postForm("/auth/email-code/verify", url.Values{"code": {"12345678"}, "next": {"/work"}})
	if got := rec.Header().Get("Location"); rec.Code != http.StatusSeeOther || got != "/sign-in/code?error=invalid_code&next=%2Fwork" {
		t.Errorf("wrong code went to %d %q", rec.Code, got)
	}
	codes.verifyLimit = NewRateLimiter(RateLimiterConfig{MaxAttempts: 1, Window: time.Minute, BlockDuration: time.Minute})
	for range 2 {
		rec = r.postForm("/auth/email-code/verify", url.Values{"code": {"12345678"}, "next": {"/work"}})
	}
	if got := rec.Header().Get("Location"); rec.Code != http.StatusSeeOther || got != "/sign-in/code?error=rate_limit&next=%2Fwork" {
		t.Errorf("rate-limited try went to %d %q", rec.Code, got)
	}
	bad := NewEmailCodePlugin(EmailCodeConfig{OnFailureURL: "https://evil.test/"})
	if err := bad.Init(New(AuthConfig{DevMode: true, JWTSecret: "x", AllowInMemoryStores: true})); err == nil || !strings.Contains(err.Error(), "OnFailureURL") {
		t.Errorf("off-site OnFailureURL accepted: %v", err)
	}
}

func TestEmailCodeFormKeepsNext(t *testing.T) {
	f := newInviteOnlyRig(t)
	f.invite("elena@client.test")
	sent := f.sameOrigin(http.MethodPost, "/auth/email-code/send", formURLEncoded, "email=elena%40client.test&next=%2Fcode")
	wantCode(t, sent, http.StatusSeeOther)
	code := f.oneMail().Body
	rec := f.postForm("/auth/email-code/verify", url.Values{"code": {"nope"}, "next": {"/work"}},
		withReferer("http://example.com/code?next=/work"), withCookie(sent.Result().Cookies()[0]))
	if got := rec.Header().Get("Location"); !strings.HasPrefix(got, "/code?error=") || !strings.HasSuffix(got, "&next=%2Fwork") {
		t.Fatalf("wrong code went to %q", got)
	}
	ok := f.sameOrigin(http.MethodPost, "/auth/email-code/verify", formURLEncoded, "code="+code+"&next=%2Fwork", sent.Result().Cookies()...)
	if ok.Code != http.StatusSeeOther || ok.Header().Get("Location") != "/work" {
		t.Fatalf("landed on %d %q", ok.Code, ok.Header().Get("Location"))
	}
}
