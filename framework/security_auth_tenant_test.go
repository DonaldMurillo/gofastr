package framework

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/embed"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/event"
	"github.com/DonaldMurillo/gofastr/framework/pagination"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
	"github.com/DonaldMurillo/gofastr/internal/credheader"
)

func sec32(s string) string { return strings.Repeat(s, 32) }

func policyCtx(p *access.RolePolicy, roles ...string) context.Context {
	ctx := access.WithPolicy(context.Background(), p)
	if len(roles) > 0 {
		ctx = access.WithRoles(ctx, roles)
	}
	return ctx
}

func TestRolePolicyGrantAndCheck(t *testing.T) {
	p := access.NewRolePolicy()
	p.Grant("admin", "posts:read", "posts:write")
	p.Grant("viewer", "posts:read")
	admin := policyCtx(p, "admin")
	checkTrue(t, p.Can(admin, "posts:read"), "admin read")
	checkTrue(t, p.Can(admin, "posts:write"), "admin write")
	viewer := policyCtx(p, "viewer")
	checkTrue(t, p.Can(viewer, "posts:read"), "viewer read")
	checkFalse(t, p.Can(viewer, "posts:write"), "viewer write")
}

func TestRolePolicyMultipleRolesUnion(t *testing.T) {
	p := access.NewRolePolicy()
	p.Grant("editor", "posts:read", "posts:write")
	p.Grant("moderator", "posts:delete", "posts:moderate")
	ctx := policyCtx(p, "editor", "moderator")
	for _, perm := range []access.Permission{"posts:read", "posts:write", "posts:delete", "posts:moderate"} {
		checkTrue(t, p.Can(ctx, perm), perm)
	}
}

func TestRolePolicyRevoke(t *testing.T) {
	p := access.NewRolePolicy()
	p.Grant("admin", "posts:read", "posts:write", "posts:delete")
	ctx := policyCtx(p, "admin")
	wantTrue(t, p.Can(ctx, "posts:read") && p.Can(ctx, "posts:write") && p.Can(ctx, "posts:delete"), "all granted initially")
	p.Revoke("admin", "posts:write")
	checkTrue(t, p.Can(ctx, "posts:read"), "posts:read")
	checkFalse(t, p.Can(ctx, "posts:write"), "posts:write revoked")
	checkTrue(t, p.Can(ctx, "posts:delete"), "posts:delete")
}

func TestRolePolicyNoRoles(t *testing.T) {
	p := access.NewRolePolicy()
	p.Grant("admin", "posts:read")
	checkFalse(t, p.Can(policyCtx(p), "posts:read"), "deny with no roles")
}

func TestEventSubscribeAndEmit(t *testing.T) {
	bus := event.NewEventBus()
	var received event.Event
	bus.On("user.created", func(_ context.Context, e event.Event) error { received = e; return nil })
	mustf(t, bus.Emit(context.Background(), event.Event{Type: "user.created", Data: map[string]any{"id": 42}}), "Emit")
	checkEq(t, received.Type, "user.created")
	checkFalse(t, received.Timestamp.IsZero(), "timestamp set")
}

func TestEventEmitCallsAllHandlersInOrder(t *testing.T) {
	bus := event.NewEventBus()
	var order []int
	for _, id := range []int{1, 2, 3} {
		bus.On("test.order", func(context.Context, event.Event) error { order = append(order, id); return nil })
	}
	mustf(t, bus.Emit(context.Background(), event.Event{Type: "test.order"}), "Emit")
	wantTruef(t, slices.Equal(order, []int{1, 2, 3}), "order = %v", order)
}

func TestEventEmitStopsOnError(t *testing.T) {
	bus := event.NewEventBus()
	var called bool
	bus.On("test.err", func(context.Context, event.Event) error { return errors.New("boom") })
	bus.On("test.err", func(context.Context, event.Event) error { called = true; return nil })
	wantErr(t, bus.Emit(context.Background(), event.Event{Type: "test.err"}), "expected error from Emit")
	checkFalse(t, called, "second handler called after error")
}

func TestCursorEncodeDecodeRoundTrip(t *testing.T) {
	f, v, err := pagination.DecodeCursor(pagination.EncodeCursor("id", "abc123"))
	mustf(t, err, "DecodeCursor")
	checkEq(t, f, "id")
	checkEq(t, v, "abc123")
}

func TestCursorEncodeDecodeIntValue(t *testing.T) {
	f, v, err := pagination.DecodeCursor(pagination.EncodeCursor("created_at", 12345))
	mustf(t, err, "DecodeCursor")
	checkEq(t, f, "created_at")
	checkEq(t, v, "12345")
}

func TestCursorPageWithMore(t *testing.T) {
	data := []map[string]any{{"id": 1, "name": "a"}, {"id": 2, "name": "b"}, {"id": 3, "name": "c"}, {"id": 4, "name": "d"}}
	page, err := pagination.NewCursorPage(data, "id", 3)
	must(t, err)
	checkTrue(t, page.HasMore, "HasMore")
	checkEq(t, len(page.Data), 3)
	checkFalse(t, page.Cursor == "", "next cursor")
	field, val, _ := pagination.DecodeCursor(page.Cursor)
	checkEq(t, field, "id")
	checkEq(t, val, "3")
}

func TestCursorPageNoMore(t *testing.T) {
	page, err := pagination.NewCursorPage([]map[string]any{{"id": 1}, {"id": 2}}, "id", 3)
	must(t, err)
	checkFalse(t, page.HasMore, "HasMore")
	checkEq(t, page.Cursor, "")
}

func TestOffsetPageCalculation(t *testing.T) {
	page := pagination.NewOffsetPage([]map[string]any{{"id": 1}, {"id": 2}}, 2, 10, 55)
	checkEq(t, page.Page, 2)
	checkEq(t, page.PageSize, 10)
	checkEq(t, page.Total, 55)
	checkEq(t, page.TotalPages, 6)
}

func TestOffsetPageExactFit(t *testing.T) {
	checkEq(t, pagination.NewOffsetPage([]map[string]any{{"id": 1}}, 1, 10, 20).TotalPages, 2)
}

func TestOffsetPageZeroTotal(t *testing.T) {
	checkEq(t, pagination.NewOffsetPage(nil, 1, 10, 0).TotalPages, 0)
}

func TestFrameworkSitesReadTheCredentialCanon(t *testing.T) {
	wantEq(t, embed.GrantHeader, credheader.Embed)
	anon := httptest.NewRequest(http.MethodGet, "/", nil)
	anon.Header.Set("X-Other", "v")
	wantFalse(t, credentialFingerprint(anon) != "" || len(credentialSnapshot(anon)) != 0, "uncredentialed request fingerprinted")
	for _, name := range credheader.Names() {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Header.Add(name, "")
		r.Header.Add(name, "secret")
		checkFalsef(t, credentialFingerprint(r) == "", "%s ignored by credentialFingerprint", name)
		checkTruef(t, slices.Equal(credentialSnapshot(r).Values(name), []string{"secret"}), "%s snapshot mismatch", name)
		checkTruef(t, isInProcessCredentialHeader(strings.ToLower(name)), "%s not refused by InProcessHandler", name)
	}
}

func postCSPReport(t *testing.T, app *App) int {
	t.Helper()
	const body = `[{"type":"csp-violation","body":{"documentURL":"https://app.example/","blockedURL":"inline","effectiveDirective":"script-src-elem","disposition":"enforce"}}]`
	return serveReq(t, app.router, http.MethodPost, middleware.CSPReportPath, body, withHeader("Content-Type", "application/reports+json")).Code
}

func TestWithCSPReportsMountsSinkAndPointsPolicyAtIt(t *testing.T) {
	var got []handler.CSPReport
	app, cleanup := startApp(t, NewApp(WithCSPReports(func(_ *http.Request, r handler.CSPReport) { got = append(got, r) })))
	defer cleanup()
	checkContains(t, serveReq(t, app.router, http.MethodGet, "/", nil).Header().Get("Content-Security-Policy"), "report-uri "+middleware.CSPReportPath)
	wantEq(t, postCSPReport(t, app), http.StatusNoContent)
	wantFalsef(t, len(got) != 1 || got[0].EffectiveDirective != "script-src-elem", "callback got %+v", got)
}

func TestWithCSPReportsLogsByDefault(t *testing.T) {
	var buf bytes.Buffer
	app, cleanup := startApp(t, NewApp(WithLogger(slog.New(slog.NewTextHandler(&buf, nil))), WithCSPReports(nil)))
	defer cleanup()
	wantEq(t, postCSPReport(t, app), http.StatusNoContent)
	wantContains(t, buf.String(), "content security policy violation")
	wantContains(t, buf.String(), "directive=script-src-elem")
}

func TestWithCSPReportsKeepsAConfiguredReportURI(t *testing.T) {
	app, cleanup := startApp(t, NewApp(WithSecurityHeaders(middleware.SecurityHeadersConfig{CSPReportURI: "https://reports.example/csp"}), WithCSPReports(nil)))
	defer cleanup()
	checkContains(t, serveReq(t, app.router, http.MethodGet, "/", nil).Header().Get("Content-Security-Policy"), "report-uri https://reports.example/csp")
}

func TestNoCSPReportSinkByDefault(t *testing.T) {
	app, cleanup := startApp(t, NewApp())
	defer cleanup()
	wantNeq(t, postCSPReport(t, app), http.StatusNoContent, "sink mounted without WithCSPReports")
}

// Anyone can post to the sink, so the default log takes at most
// cspLogPerWindow reports a minute and then says how many it dropped.
func TestCSPReportLogIsRateLimited(t *testing.T) {
	var buf bytes.Buffer
	app, cleanup := startApp(t, NewApp(WithLogger(slog.New(slog.NewTextHandler(&buf, nil))), WithCSPReports(nil)))
	defer cleanup()
	for range cspLogPerWindow + 15 {
		wantEq(t, postCSPReport(t, app), http.StatusNoContent)
	}
	wantEq(t, strings.Count(buf.String(), `msg="content security policy violation"`), cspLogPerWindow)
	ok, dropped := app.cspLog.take(time.Now().Add(cspLogWindow))
	wantFalsef(t, !ok || dropped != 15, "next window: ok=%v dropped=%d, want true and 15", ok, dropped)
}

// Cookie arrives as SEVERAL header fields in ordinary deployments; every
// Cookie field must contribute to the namespace fingerprint.
func TestCredentialFingerprintReadsEveryCookieField(t *testing.T) {
	mk := func(sid string) *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/orders", nil)
		r.Header.Add("Cookie", "edge=blue")
		r.Header.Add("Cookie", "session_id="+sid)
		return r
	}
	wantNeq(t, credentialFingerprint(mk("alice")), credentialFingerprint(mk("bob")), "shared cookie namespace")
}

// The same request must always land in the same namespace.
func TestCredentialFingerprintIsStable(t *testing.T) {
	mk := func() *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/orders", nil)
		r.Header.Add("Cookie", "edge=blue")
		r.Header.Add("Cookie", "session_id=alice")
		r.Header.Set("Authorization", "Bearer t")
		return r
	}
	wantEq(t, credentialFingerprint(mk()), credentialFingerprint(mk()))
}

// Distinct credential kinds are distinct namespaces, and no credential at all
// is distinguishable from every real one.
func TestCredentialFingerprintSeparatesCredentialKinds(t *testing.T) {
	seen := map[string]string{}
	for name, hdr := range map[string][2]string{
		"none": {}, "cookie": {"Cookie", "session_id=a"}, "bearer": {"Authorization", "Bearer a"},
		"apikey": {"X-API-Key", "a"}, "grant": {embed.GrantHeader, "a"},
	} {
		r := httptest.NewRequest(http.MethodPost, "/orders", nil)
		if hdr[0] != "" {
			r.Header.Set(hdr[0], hdr[1])
		}
		got := credentialFingerprint(r)
		wantNoMapKey(t, seen, got)
		seen[got] = name
	}
}

// embedMountable is the shape App.Mount duck-types on to hand an embed host its
// signing keys, the same seam SetFanout and SetSessionKey use.
type embedMountable struct{ host *embed.Host }

func (m *embedMountable) Mount(*router.Router)   {}
func (m *embedMountable) EmbedHost() *embed.Host { return m.host }

type fwTestScreen struct{ path string }

func (s fwTestScreen) RoutePath() string { return s.path }

func hostWithSurface(t *testing.T, path string) *embed.Host {
	t.Helper()
	h, err := embed.New(embed.Config{Surfaces: []embed.Surface{{Name: "reports", Screen: fwTestScreen{path}, Origins: []string{"https://acme.com"}}}, BurnStore: embed.NewMemoryBurnStore()})
	mustf(t, err, "embed.New(%q)", path)
	return h
}

func newTestEmbedHost(t *testing.T) *embed.Host { return hostWithSurface(t, "/reports") }

func newReservedEmbedApp(t *testing.T, surface string) (*App, *embed.Host) {
	t.Helper()
	host := hostWithSurface(t, surface)
	app := NewApp(WithSecret("reserve-test-secret-reserve-test-"))
	app.Mount(&embedMountable{host: host})
	return app, host
}

func TestMountDerivesEmbedKeysFromTheAppSecret(t *testing.T) {
	host := newTestEmbedHost(t)
	wantFalse(t, host.Ready(), "freshly constructed host already has keys")
	app := NewApp(WithSecret("mount-test-secret-mount-test-sec"))
	app.Mount(&embedMountable{host: host})
	wantTrue(t, host.Ready(), "Mount did not hand the embed host its signing keys")
	mustf(t, err2(host.MintNonce(context.Background(), "reports", "u-1", "https://acme.com", nil)), "MintNonce")
}

// An embed host with no app secret is a boot failure, not a warning.
func TestMountPanicsOnAnEmbedHostWithoutASecret(t *testing.T) {
	host := newTestEmbedHost(t)
	mustPanicContains(t, "secret", func() { NewApp().Mount(&embedMountable{host: host}) })
}

// A Mountable that exposes the seam but carries no host must not be treated as
// an embed app.
func TestMountIgnoresANilEmbedHost(t *testing.T) {
	NewApp().Mount(&embedMountable{host: nil})
}

// Two embed grant holders sending the same Idempotency-Key must not share a namespace.
func TestIdempotencyNamespaceSeparatesEmbedSubjects(t *testing.T) {
	principalFor := func(grant string) string {
		req := httptest.NewRequest(http.MethodPost, "/reports/save", nil)
		if grant != "" {
			req.Header.Set("X-Gofastr-Embed", grant)
		}
		return ownerPrincipal(req)
	}
	alice, bob := principalFor("emg_alice-grant"), principalFor("emg_bob-grant")
	wantNeq(t, alice, bob, "different grants share idempotency namespace")
	checkFalse(t, alice == "anon" || bob == "anon", "grant-bearing request namespaced as anon")
	checkEq(t, principalFor(""), "anon")
	checkEq(t, principalFor("emg_alice-grant"), alice)
}

// Ordinary authenticated callers must also land in distinct namespaces.
func TestIdempotencyNamespaceSeparatesOrdinaryCallers(t *testing.T) {
	with := func(mutate func(*http.Request)) string {
		req := httptest.NewRequest(http.MethodPost, "/orders", nil)
		mutate(req)
		return ownerPrincipal(req)
	}
	alice := with(func(r *http.Request) { r.AddCookie(&http.Cookie{Name: "session_id", Value: "alice-session"}) })
	bob := with(func(r *http.Request) { r.AddCookie(&http.Cookie{Name: "session_id", Value: "bob-session"}) })
	bearer := with(func(r *http.Request) { r.Header.Set("Authorization", "Bearer alice-jwt") })
	anon := with(func(*http.Request) {})
	checkTrue(t, alice != bob, "two sessions share namespace")
	checkTrue(t, bearer != alice && bearer != anon, "bearer shares namespace")
	checkEq(t, anon, "anon")
	checkEq(t, with(func(r *http.Request) { r.AddCookie(&http.Cookie{Name: "session_id", Value: "alice-session"}) }), alice)
}

// A prefix reported by a PLUGIN is enforced, not just one from a mountable.
func TestInitPluginsReadsReservationsFromPlugins(t *testing.T) {
	app, _ := newReservedEmbedApp(t, "/back-office")
	app.RegisterPlugin(&stubPlugin{name: "reserving-plugin", reserved: []string{"/back-office"}})
	mustPanic(t, func() { _ = app.InitPlugins() })
}

// And one reported by a BATTERY.
func TestInitPluginsReadsReservationsFromBatteries(t *testing.T) {
	app, _ := newReservedEmbedApp(t, "/back-office")
	app.Batteries.Register(&stubBattery{name: "reserving-battery", reserved: []string{"/back-office"}})
	mustPanic(t, func() { _ = app.InitPlugins() })
}

// A battery that relocated its prefix takes its protection with it.
func TestInitPluginsRefusesASurfaceOverAMountedBatteryPrefix(t *testing.T) {
	app, _ := newReservedEmbedApp(t, "/back-office")
	app.Mount(&stubMount{reserved: []string{"/back-office"}})
	mustPanicContains(t, "/back-office", func() { _ = app.InitPlugins() })
}

// An unrelated prefix must not break an app that was fine.
func TestInitPluginsAcceptsUnrelatedBatteryPrefixes(t *testing.T) {
	app, host := newReservedEmbedApp(t, "/reports")
	app.Mount(&stubMount{reserved: []string{"/back-office", "/telemetry"}})
	mustInit(t, app)
	mustf(t, host.AddReservedPrefixes("/telemetry"), "re-registering reserved prefix")
}

// An app with no embed host ignores reservations cleanly.
func TestInitPluginsIgnoresReservationsWithoutAnEmbedHost(t *testing.T) {
	app := NewApp(WithSecret("reserve-test-secret-reserve-test-"))
	app.Mount(&stubMount{reserved: []string{"/back-office"}})
	mustInit(t, app)
}

// A mountable that does not implement the seam is simply skipped.
func TestInitPluginsSkipsMountablesWithoutTheSeam(t *testing.T) {
	app, _ := newReservedEmbedApp(t, "/reports")
	app.Mount(&embedMountable{})
	mustInit(t, app)
}

// TestSecretRotationKeepsAWhitespaceCarryingSecret: GOFASTR_SECRET_PREVIOUS
// must preserve whitespace so rotated file-mounted secrets keep verifying.
func TestSecretRotationKeepsAWhitespaceCarryingSecret(t *testing.T) {
	const base = "0123456789abcdef0123456789abcdef-old"
	for _, old := range []string{base + "\n", base + "\r\n", base + " ", base + "\t", " " + base, "\t" + base + " "} {
		t.Run(strconv.Quote(old), func(t *testing.T) {
			t.Setenv("GOFASTR_SECRET", old)
			t.Setenv("GOFASTR_SECRET_PREVIOUS", "")
			before := NewApp()
			signed, _, err := sessionKeysForMount(before.secret, before.previousSecrets, false)
			must(t, err)
			t.Setenv("GOFASTR_SECRET", "0123456789abcdef0123456789abcdef-new")
			t.Setenv("GOFASTR_SECRET_PREVIOUS", old)
			after := NewApp()
			_, previous, err := sessionKeysForMount(after.secret, after.previousSecrets, false)
			must(t, err)
			wantTruef(t, slices.ContainsFunc(previous, func(k []byte) bool { return bytes.Equal(k, signed) }),
				"no previous key verifies what %q signed", old)
		})
	}
}

func TestWithSecretRejectsShort(t *testing.T) {
	mustPanic(t, func() { WithSecret("too-short") })
}

func TestNewAppRefusesAShortSecretFromTheEnvironment(t *testing.T) {
	t.Setenv("GOFASTR_SECRET", "too-short")
	mustPanicContains(t, "at least 32 characters", func() { NewApp(WithoutDefaultMiddleware()) })
}

func TestSecretEnvFallback(t *testing.T) {
	t.Setenv("GOFASTR_SECRET", sec32("e"))
	wantEq(t, string(NewApp(WithoutDefaultMiddleware()).secret), sec32("e"))
	wantEq(t, string(NewApp(WithoutDefaultMiddleware(), WithSecret(sec32("w"))).secret), sec32("w"))
}

func TestDeriveKeyDeterministic(t *testing.T) {
	a, b := deriveKey([]byte(sec32("s")), "purpose-a"), deriveKey([]byte(sec32("s")), "purpose-a")
	wantTrue(t, bytes.Equal(a, b), "same secret+purpose derived different keys")
	wantEq(t, len(a), 32)
}

func TestDeriveKeySeparatesPurposes(t *testing.T) {
	secret := []byte(sec32("s"))
	wantFalse(t, bytes.Equal(deriveKey(secret, "purpose-a"), deriveKey(secret, "purpose-b")), "different purposes derived same key")
}

func TestSessionKeySingleReplicaNoSecret(t *testing.T) {
	key, previous, err := sessionKeysForMount(nil, nil, false)
	wantFalsef(t, err != nil || key != nil || previous != nil, "= %v, %v, %v", key, previous, err)
}

func TestSessionKeyFanoutNoSecretFails(t *testing.T) {
	wantErr(t, err3(sessionKeysForMount(nil, nil, true)), "fanout without secret did not fail closed")
}

func TestSessionKeyDerivedWhenSecretSet(t *testing.T) {
	secret := []byte(sec32("s"))
	key, previous, err := sessionKeysForMount(secret, nil, true)
	wantFalsef(t, err != nil || len(key) != 32 || previous != nil, "= %v, %v, %v", key, previous, err)
	wantFalse(t, bytes.Equal(key, secret[:32]), "session key is the raw secret")
}

func TestWithSecretRotationRejectsShortCurrent(t *testing.T) {
	mustPanic(t, func() { WithSecretRotation("too-short", sec32("p")) })
}

func TestWithSecretRotationRejectsShortPrevious(t *testing.T) {
	mustPanic(t, func() { WithSecretRotation(sec32("c"), "too-short-prev") })
}

func TestWithSecretRotationSetsCurrentAndPrevious(t *testing.T) {
	cur, prev := sec32("c"), sec32("p")
	a := NewApp(WithoutDefaultMiddleware(), WithSecretRotation(cur, prev))
	wantEq(t, string(a.secret), cur)
	wantFalsef(t, len(a.previousSecrets) != 1 || string(a.previousSecrets[0]) != prev, "previousSecrets = %v", a.previousSecrets)
}

// WithSecret (the no-rotation path) must leave previousSecrets empty.
func TestWithSecretLeavesPreviousEmpty(t *testing.T) {
	wantEq(t, len(NewApp(WithoutDefaultMiddleware(), WithSecret(sec32("c"))).previousSecrets), 0)
}

func TestSessionKeysForMountDerivesPrevious(t *testing.T) {
	cur, prev := []byte(sec32("c")), []byte(sec32("p"))
	current, prevKeys, err := sessionKeysForMount(cur, [][]byte{prev}, false)
	mustf(t, err, "sessionKeysForMount")
	wantEq(t, len(current), 32)
	wantFalsef(t, len(prevKeys) != 1 || len(prevKeys[0]) != 32, "previous keys = %v", prevKeys)
	wantTrue(t, bytes.Equal(prevKeys[0], deriveKey(prev, uihostSessionPurpose)), "previous key derivation mismatch")
	wantFalse(t, bytes.Equal(current, prevKeys[0]), "current and previous derived keys identical")
}

func TestSessionKeysForMountFanoutNoSecretFails(t *testing.T) {
	wantErr(t, err3(sessionKeysForMount(nil, [][]byte{[]byte(sec32("p"))}, true)), "fanout without current secret")
}

func TestSessionKeysForMountNoSecretReturnsNil(t *testing.T) {
	current, prevKeys, err := sessionKeysForMount(nil, [][]byte{[]byte(sec32("p"))}, false)
	wantFalsef(t, err != nil || current != nil || prevKeys != nil, "= %v, %v, %v", current, prevKeys, err)
}

func TestSecretPreviousEnvFallback(t *testing.T) {
	t.Setenv("GOFASTR_SECRET", sec32("c"))
	t.Setenv("GOFASTR_SECRET_PREVIOUS", sec32("p"))
	a := NewApp(WithoutDefaultMiddleware())
	wantEq(t, string(a.secret), sec32("c"))
	wantFalsef(t, len(a.previousSecrets) != 1 || string(a.previousSecrets[0]) != sec32("p"), "previousSecrets = %v", a.previousSecrets)
}

// GOFASTR_SECRET_PREVIOUS is comma-separated and trims whitespace; empty fields are skipped.
func TestSecretPreviousEnvCommaSeparated(t *testing.T) {
	t.Setenv("GOFASTR_SECRET", sec32("c"))
	t.Setenv("GOFASTR_SECRET_PREVIOUS", "  "+sec32("a")+" , "+sec32("b")+"  ")
	wantEq(t, len(NewApp(WithoutDefaultMiddleware()).previousSecrets), 2)
}

// An explicit WithSecretRotation option wins over the GOFASTR_SECRET_PREVIOUS env.
func TestSecretRotationExplicitOptionWinsOverEnv(t *testing.T) {
	t.Setenv("GOFASTR_SECRET_PREVIOUS", strings.Repeat("env-prev", 8))
	opt := strings.Repeat("opt-prev", 8)
	a := NewApp(WithoutDefaultMiddleware(), WithSecretRotation(sec32("c"), opt))
	wantFalsef(t, len(a.previousSecrets) != 1 || string(a.previousSecrets[0]) != opt, "explicit option did not win: %v", a.previousSecrets)
}

// An embed host gets no per-boot fallback key, and nonce/grant/session keys are distinct and deterministic.
func TestEmbedKeysRequireASecret(t *testing.T) {
	wantErr(t, err3(embedKeysForMount(nil)), "embed keys derived without secret")
	secret := []byte("test-secret-test-secret-test-sec")
	nonceKey, grantKey, err := embedKeysForMount(secret)
	mustf(t, err, "embedKeysForMount")
	wantFalsef(t, len(nonceKey) != 32 || len(grantKey) != 32, "key lengths = %d / %d", len(nonceKey), len(grantKey))
	sessionKey, _, err := sessionKeysForMount(secret, nil, false)
	mustf(t, err, "sessionKeysForMount")
	seen := map[string]string{}
	for name, k := range map[string]string{"nonce": string(nonceKey), "grant": string(grantKey), "session": string(sessionKey)} {
		wantNoMapKey(t, seen, k)
		seen[k] = name
	}
	n2, g2, err := embedKeysForMount(secret)
	mustf(t, err, "embedKeysForMount")
	wantFalse(t, string(n2) != string(nonceKey) || string(g2) != string(grantKey), "non-deterministic key derivation")
}

// Explicit secret options refuse to inherit GOFASTR_SECRET_PREVIOUS from the environment.
func TestExplicitSecretOptionIgnoresEnvPrevious(t *testing.T) {
	const cur, stale = "current-secret-aaaaaaaaaaaaaaaaaaaaaaaa", "stale-previous-secret-bbbbbbbbbbbbbbbbbb"
	t.Setenv("GOFASTR_SECRET_PREVIOUS", stale)
	for _, tc := range []struct {
		name string
		opt  AppOption
	}{{"WithSecret", WithSecret(cur)}, {"WithSecretRotation no previous", WithSecretRotation(cur)}} {
		t.Run(tc.name, func(t *testing.T) {
			wantEq(t, len(NewApp(WithoutDefaultMiddleware(), tc.opt).previousSecrets), 0)
		})
	}
	t.Setenv("GOFASTR_SECRET", cur)
	wantEq(t, len(NewApp(WithoutDefaultMiddleware()).previousSecrets), 1)
}

// Every retired secret must be run through the SAME HKDF derivation as the current one.
func TestEmbedPreviousKeysForMount(t *testing.T) {
	a, b := []byte("previous-secret-a-aaaaaaaaaaaaaaaaaaaa"), []byte("previous-secret-b-bbbbbbbbbbbbbbbbbbbb")
	nonceKeys, grantKeys := embedPreviousKeysForMount([][]byte{a, nil, b})
	wantFalsef(t, len(nonceKeys) != 2 || len(grantKeys) != 2, "got %d/%d keys", len(nonceKeys), len(grantKeys))
	for i, want := range [][]byte{a, b} {
		checkTruef(t, bytes.Equal(nonceKeys[i], deriveKey(want, embedNoncePurpose)), "nonce key %d", i)
		checkTruef(t, bytes.Equal(grantKeys[i], deriveKey(want, embedGrantPurpose)), "grant key %d", i)
		checkFalsef(t, bytes.Equal(nonceKeys[i], want) || bytes.Equal(grantKeys[i], want), "raw secret %d", i)
	}
	checkFalse(t, bytes.Equal(nonceKeys[0], grantKeys[0]), "purpose separation lost")
	n, g := embedPreviousKeysForMount(nil)
	checkTrue(t, n == nil && g == nil, "no previous secrets should derive no keys")
}

// TestTenantField_InvalidPanicsAtDefine: an invalid TenantField fails loud at define time.
func TestTenantField_InvalidPanicsAtDefine(t *testing.T) {
	mustPanicContains(t, "TenantField", func() {
		entity.Define("bad", entity.EntityConfig{
			Scope:      &entity.ScopeConfig{MultiTenant: true, TenantField: "org id"},
			Pagination: &entity.PaginationConfig{},
			Fields:     []schema.Field{{Name: "x", Type: schema.String}},
		})
	})
}

// TestWithMultiTenant_HonorsConfigField: tenant.WithMultiTenant flows TenantConfig.Field into TenantField.
func TestWithMultiTenant_HonorsConfigField(t *testing.T) {
	ent := entity.Define("acct", entity.EntityConfig{Fields: []schema.Field{{Name: "name", Type: schema.String}}}.WithTimestamps(false))
	tenant.WithMultiTenant(ent, tenant.TenantConfig{Field: "org_id"})
	wantFalsef(t, !ent.Config.Scope.MultiTenant || ent.Config.Scope.TenantField != "org_id", "got %+v", ent.Config)
	wantEq(t, ent.Config.TenantColumn(), "org_id")
}

// TestTenantField_CustomColumnEndToEnd proves a custom MultiTenant column name
// is honored consistently across Define, AutoMigrate, and CRUD reads/writes.
func TestTenantField_CustomColumnEndToEnd(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		ent := entity.Define("docs", entity.EntityConfig{
			Table:  "docs",
			Scope:  &entity.ScopeConfig{MultiTenant: true, TenantField: "org_id"},
			Fields: []schema.Field{{Name: "title", Type: schema.String}},
		}.WithTimestamps(false))
		hasField := func(name string) bool {
			return slices.ContainsFunc(ent.GetFields(), func(f schema.Field) bool { return f.Name == name })
		}
		wantTrue(t, hasField("org_id") && !hasField("tenant_id"), "expected org_id injected, not tenant_id")
		reg := NewRegistry()
		reg.Register(ent)
		mustf(t, AutoMigrate(db, reg), "AutoMigrate")
		cols := liveColumns(t, db, "docs")
		wantMapKey(t, cols, "org_id")
		wantNoMapKey(t, cols, "tenant_id")
		ch := crud.NewCrudHandler(ent, db)
		ch.Registry = reg
		ctxA, ctxB := tenant.SetTenantID(context.Background(), "org-A"), tenant.SetTenantID(context.Background(), "org-B")
		mustf(t, err2(ch.CreateOne(ctxA, map[string]any{"title": "alpha"})), "create A")
		mustf(t, err2(ch.CreateOne(ctxB, map[string]any{"title": "beta"})), "create B")
		var org string
		mustf(t, db.QueryRow("SELECT org_id FROM docs WHERE title = $1", "alpha").Scan(&org), "read org_id")
		wantEq(t, org, "org-A")
		aRows, err := ch.ListAll(ctxA, crud.ListOptions{})
		mustf(t, err, "ListAll A")
		wantFalsef(t, len(aRows) != 1 || aRows[0]["title"] != "alpha", "tenant A rows: %+v", aRows)
		bRows, _ := ch.ListAll(ctxB, crud.ListOptions{})
		wantFalsef(t, len(bRows) != 1 || bRows[0]["title"] != "beta", "tenant B rows: %+v", bRows)
	})
}

// tenant.WithMultiTenant must inject or rename the tenant column on an already-defined entity.
func TestWithMultiTenantAddsTheTenantColumn(t *testing.T) {
	for _, tc := range []struct {
		name       string
		atDefine   bool
		field, col string
	}{
		{"default column on a plain entity", false, "", "tenant_id"},
		{"custom column on a plain entity", false, "org_id", "org_id"},
		{"custom column over the injected default", true, "org_id", "org_id"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
				ent := entity.Define("notes", entity.EntityConfig{Table: "notes", Scope: &entity.ScopeConfig{MultiTenant: tc.atDefine}, Fields: []schema.Field{{Name: "title", Type: schema.String}}}.WithTimestamps(false))
				tenant.WithMultiTenant(ent, tenant.TenantConfig{Field: tc.field})
				reg := NewRegistry()
				must(t, reg.Register(ent))
				mustf(t, AutoMigrate(db, reg), "AutoMigrate")
				cols := liveColumns(t, db, "notes")
				wantMapKey(t, cols, tc.col)
				if tc.col != "tenant_id" {
					wantNoMapKey(t, cols, "tenant_id")
				}
				ch := crud.NewCrudHandler(ent, db)
				ch.Registry = reg
				mustf(t, err2(ch.CreateOne(tenant.SetTenantID(context.Background(), "org-A"), map[string]any{"title": "alpha"})), "create")
				var got string
				must(t, db.QueryRow("SELECT "+tc.col+" FROM notes").Scan(&got))
				wantEq(t, got, "org-A")
				rows, err := ch.ListAll(tenant.SetTenantID(context.Background(), "org-B"), crud.ListOptions{})
				wantFalsef(t, err != nil || len(rows) != 0, "tenant B listed %v (%v)", rows, err)
			})
		})
	}
}
