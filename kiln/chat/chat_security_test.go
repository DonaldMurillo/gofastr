package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/kiln/db"
	"github.com/DonaldMurillo/gofastr/kiln/journal"
	"github.com/DonaldMurillo/gofastr/kiln/live"
	"github.com/DonaldMurillo/gofastr/kiln/protocol"
	"github.com/DonaldMurillo/gofastr/kiln/world"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

// Property 1: model-authored plan IDs are attacker-controlled strings, and
// the plan card interpolates them into a SINGLE-quoted attribute
// (data-cui-rpc-body='{"plan_id":"…"}'). escAttr escapes " < > & but not ',
// so a plan_id containing ' breaks out of the attribute and injects real
// attributes onto the Approve/Reject buttons, the exact UI a human uses to
// gate destructive ops. propose_plan accepts any non-empty unique plan_id
// (protocol.go ProposePlan), so nothing upstream bounds the value.
func TestPlanCardAttrBreakoutIsNeutralized(t *testing.T) {
	hostile := []string{
		// attribute breakout with a click handler on the Approve button
		"p' onclick='alert(1)//",
		// hover-fired variant, no click needed
		"p' onmouseover='alert(1)//",
		// focus variant with autofocus chain
		"p' onfocus='alert(1)' autofocus='1",
	}
	for _, planID := range hostile {
		var b strings.Builder
		renderPlanCard(&b, &journal.Plan{
			PlanID:     planID,
			ProposedAt: time.Now(),
			Steps:      []string{"step"},
			Targets:    []journal.PlanTarget{{Op: "delete_entity", Name: "posts"}},
		}, true)
		out := b.String()
		// Check ATTRIBUTE NAMES, not raw substrings. A bare ' or the text
		// "onclick=" sitting in an element's text content (the plan title
		// echoes the id verbatim) is inert, only a real attribute is the
		// vulnerability, and a substring search cannot tell them apart.
		for _, name := range attrNames(out) {
			if strings.HasPrefix(name, "on") || name == "autofocus" {
				t.Errorf("SECURITY: plan_id %q injected attribute %q into plan card:\n%s", planID, name, out)
			}
		}
	}
	// Happy path: a plan_id with double quotes stays inert, and the
	// rpc-body attribute remains valid JSON carrying the exact id (the
	// runtime json-parses this attribute value to dispatch the RPC).
	var b strings.Builder
	renderPlanCard(&b, &journal.Plan{PlanID: `p" onclick="alert(1)`, ProposedAt: time.Now()}, true)
	out := b.String()
	const marker = `data-cui-rpc-body='`
	_, after, ok := strings.Cut(out, marker)
	if !ok {
		t.Fatalf("rpc-body attribute missing:\n%s", out)
	}
	rest := after
	end := strings.Index(rest, `'`)
	if end < 0 {
		t.Fatalf("unterminated rpc-body attribute:\n%s", out)
	}
	var body struct {
		PlanID string `json:"plan_id"`
	}
	// HTML-unescape first: the browser decodes entity references before the
	// runtime's JSON.parse ever sees the attribute value, so decoding here
	// is what models the real consumer. Parsing the raw source text would
	// fail on correctly-escaped markup.
	decoded := html.UnescapeString(rest[:end])
	if err := json.Unmarshal([]byte(decoded), &body); err != nil {
		t.Errorf("rpc-body is not valid JSON (%v):\n%s", err, decoded)
	} else if body.PlanID != `p" onclick="alert(1)` {
		t.Errorf("rpc-body plan_id = %q, want exact round-trip", body.PlanID)
	}
}

// attrNames returns every attribute name appearing in an HTML fragment.
//
// It is a deliberately small scanner rather than a full parser: it tracks
// whether it is inside a tag and skips over quoted attribute VALUES, so
// payload text that is correctly escaped inside a value can never be
// misread as an attribute name. That skipping is exactly the property
// under test. If escaping regresses, the injected name becomes visible
// here.
func attrNames(doc string) []string {
	var names []string
	for i := 0; i < len(doc); i++ {
		if doc[i] != '<' {
			continue
		}
		i++
		for i < len(doc) && doc[i] != '>' {
			switch {
			case doc[i] == '"' || doc[i] == '\'':
				q := doc[i]
				i++
				for i < len(doc) && doc[i] != q {
					i++
				}
				i++
			case isAttrNameByte(doc[i]):
				start := i
				for i < len(doc) && isAttrNameByte(doc[i]) {
					i++
				}
				if i < len(doc) && doc[i] == '=' {
					names = append(names, strings.ToLower(doc[start:i]))
				}
			default:
				i++
			}
		}
	}
	return names
}

func isAttrNameByte(c byte) bool {
	return c == '-' || c == '_' || c == ':' ||
		(c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
}

// Property 2: theme values are agent-authored (set_theme) and land in CSS
// custom-property declarations that core-ui/style emits unescaped. The
// /__gofastr/app.css path guards this with kiln/render's safeThemeValue;
// the /kiln/theme.css path (applyAppOverrides) must not be a bypass.
func TestThemeCSSRejectsDeclarationBreakout(t *testing.T) {
	hostile := []string{
		// close the :root block and pull in attacker CSS
		"red;} @import url(//evil.test/x.css); :root{--x:0",
		// exfil beacon as a background fetch
		"red; background:url(//evil.test/ping)",
	}
	for _, v := range hostile {
		css := pageCSSFor(&world.AppConfig{Theme: map[string]string{"primary": v}})
		for _, marker := range []string{"@import", "url(//evil.test"} {
			if strings.Contains(css, marker) {
				t.Errorf("SECURITY: theme value %q smuggled %q into /kiln/theme.css output:\n%.400s", v, marker, css)
			}
		}
	}
	// Happy path: a plain color literal still resolves to the override.
	css := pageCSSFor(&world.AppConfig{Theme: map[string]string{"primary": "#22D3EE"}})
	if !strings.Contains(css, "#22D3EE") {
		t.Errorf("legit color override dropped from theme CSS:\n%.400s", css)
	}
}

// Property 3: world credentials (App.Auth.JWTSecret, App.Admin.SeedPassword)
// are masked on every endpoint that emits the world or app config.
// /kiln/world redacts (world.Redacted); /kiln/status?fields=world|app must
// not be a bypass.
func TestStatusDoesNotLeakWorldSecrets(t *testing.T) {
	d, cleanup, err := db.EphemeralSQLite("kiln-sec")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	factory := func() *framework.App { return framework.NewApp(framework.WithDB(d)) }
	l, err := live.New(journal.NewMemory(), factory)
	if err != nil {
		t.Fatal(err)
	}
	tools := protocol.New(l)
	res := tools.SetAppConfig(context.Background(), protocol.SetAppConfigArgs{
		Config: world.AppConfig{
			Name: "sec-test",
			Auth: world.AuthConfig{Enabled: true, DevMode: true, JWTSecret: "jwt-canary-0123456789"},
			Admin: world.AdminConfig{
				Enabled: true, SeedEmail: "root@example.test", SeedPassword: "seed-canary-0123456789", // not-a-secret: canary the assertions grep for, proving the endpoint redacted it
			},
		},
	})
	if !res.OK {
		t.Fatalf("SetAppConfig: %+v", res)
	}

	srv := New(l, tools)
	for _, fields := range []string{"world", "app", "world,app"} {
		req := httptest.NewRequest(http.MethodGet, "/kiln/status?fields="+fields, nil)
		rec := httptest.NewRecorder()
		srv.serveStatus(rec, req)
		body := rec.Body.String()
		for _, canary := range []string{"jwt-canary-0123456789", "seed-canary-0123456789"} {
			if strings.Contains(body, canary) {
				t.Errorf("SECURITY: /kiln/status?fields=%s leaked %q:\n%.600s", fields, canary, body)
			}
		}
	}

	// Contrast surface: /kiln/world must stay redacted too (pins the
	// existing contract the new test defends).
	req := httptest.NewRequest(http.MethodGet, "/kiln/world", nil)
	rec := httptest.NewRecorder()
	srv.serveWorld(rec, req)
	if strings.Contains(rec.Body.String(), "jwt-canary-0123456789") {
		t.Errorf("/kiln/world leaked the JWT secret:\n%.600s", rec.Body.String())
	}
}

// Property 4: no caller-supplied header chooses the base URL substituted
// into the fallback host page, and whatever is substituted is HTML-escaped.
//
// The base lands inside <code>curl … __KILN_BASE__/kiln/tool/…</code> as
// raw text. X-Forwarded-* used to select it, which gave a header direct
// reach into the document; kiln binds loopback and is served directly, so
// nothing legitimately sets those headers and the trust was unearned. The
// host now comes from r.Host (pinned by the listener, see
// rebind_security_test.go) and is escaped on the way out.
func TestHostBaseIgnoresForwardedHeaders(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/anything", nil)
	req.Host = "localhost:8765"
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("X-Forwarded-Host", "h.example</code><script>alert(1)</script>")
	html := HostHTMLForRequest(req)
	if strings.Contains(html, "<script>alert(1)</script>") {
		t.Errorf("SECURITY: X-Forwarded-Host reached the host page:\n%.600s", html)
	}
	if strings.Contains(html, "h.example") {
		t.Errorf("SECURITY: X-Forwarded-Host still selects the base URL:\n%.600s", html)
	}
	// The pinned Host, not the forwarded one, is what renders.
	if !strings.Contains(html, "http://localhost:8765/kiln/tool/add_entity") {
		t.Errorf("base URL not built from r.Host:\n%.600s", html)
	}
}

// Escaping is asserted independently of the header question: r.Host is
// pinned, but it is still request-derived text landing in HTML, so the
// substitution must escape rather than rely on the pin alone.
func TestHostBaseEscapesHost(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/anything", nil)
	req.Host = "h.example</code><script>alert(1)</script>"
	if html := HostHTMLForRequest(req); strings.Contains(html, "<script>alert(1)</script>") {
		t.Errorf("SECURITY: Host reflected unescaped into host page:\n%.600s", html)
	}
}

// Property 5: chat-log text interpolates model- and user-authored
// strings through escHTML, which was a 3-char escaper (no quotes).
// A text node can't break out with ' alone, but maintaining two escaper
// shapes in one file is exactly the drift that produced the plan-card
// bug above, pin the 5-char contract on the text path too.
func TestChatTextEscapesApostrophes(t *testing.T) {
	var b strings.Builder
	renderChatEvent(&b, &journal.ChatEvent{
		Timestamp: time.Now(),
		Kind:      journal.KindChatUser,
		Message:   &journal.ChatMessagePayload{Text: "it's alive"},
	}, nil, nil)
	out := b.String()
	if !strings.Contains(out, "it&#39;s alive") {
		t.Errorf("chat message text must entity-escape the apostrophe:\n%s", out)
	}
	if strings.Contains(out, "it's alive") {
		t.Errorf("chat message text leaked a raw apostrophe:\n%s", out)
	}
}

// newCSRFTestServer builds a live runtime with both state-changing
// surfaces mounted the way cmd/kiln wires them: the tool dispatcher +
// chat endpoint (Server.Mount) and the panel RPC routes (MountPanel),
// all on the aux router behind l.ServeHTTP.
func newCSRFTestServer(t *testing.T) (*live.Live, *protocol.Tools) {
	t.Helper()
	d, cleanup, err := db.EphemeralSQLite("kiln-csrf")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	factory := func() *framework.App { return framework.NewApp(framework.WithDB(d)) }
	l, err := live.New(journal.NewMemory(), factory)
	if err != nil {
		t.Fatal(err)
	}
	tools := protocol.New(l)
	srv := New(l, tools)
	srv.Mount(l.Aux())
	MountPanel(l.Aux(), l, tools, nil)
	return l, tools
}

// csrfPost issues a no-preflight cross-site POST: a browser on
// https://evil.example can send this fetch() without any CORS
// preflight (text/plain is a simple content type), and the request's
// Host is a legitimate localhost:8765, so neither the loopback bind
// nor Host pinning stops it.
func csrfPost(t *testing.T, l *live.Live, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "http://localhost:8765"+path, strings.NewReader(body))
	req.Header.Set("Origin", "https://evil.example")
	req.Header.Set("Content-Type", "text/plain")
	rec := httptest.NewRecorder()
	l.ServeHTTP(rec, req)
	return rec
}

// Property 6: state-changing loopback endpoints must reject cross-site
// browser requests. The plan-gate's human approval is the security leg
// CSRF defeats: a webpage the operator visits can silently POST to
// /kiln/tool/approve_plan (or the panel's approve_plan) and approve a
// destructive plan without the human ever seeing the card.
//
// This does NOT contradict the plan_gate_test.go testimonial ("the
// transport is deliberately unauthenticated; loopback bind is the
// boundary; agent self-approval is intended"): an Origin allow-list
// leaves every non-browser caller untouched — the agent's $KILN_URL
// client and curl send no Origin header at all — and the operator's
// panel is same-origin. The one caller class it rejects is exactly the
// class the loopback bind cannot see: a browser tab whose TCP peer is
// the operator's own machine.
func TestPOSTRoutesRejectCrossOrigin(t *testing.T) {
	l, _ := newCSRFTestServer(t)
	routes := []struct{ path, body string }{
		{"/kiln/tool/approve_plan", `{"plan_id":"p1"}`},
		{"/kiln/tool/reject_plan", `{"plan_id":"p1","reason":"x"}`},
		{"/kiln/tool/reset_session", `{}`},
		{"/kiln/tool/undo", `{}`},
		{"/kiln/chat/message", `{"role":"user","text":"pwn"}`},
		{"/kiln/panel/approve_plan", `{"plan_id":"p1"}`},
		{"/kiln/panel/reject_plan", `{"plan_id":"p1"}`},
		{"/kiln/panel/reset", `{}`},
		{"/kiln/panel/undo", `{}`},
		{"/kiln/panel/send", `{"text":"pwn"}`},
	}
	for _, r := range routes {
		rec := csrfPost(t, l, r.path, r.body)
		if rec.Code != http.StatusForbidden {
			t.Errorf("SECURITY: %s accepted a cross-origin POST (Origin: https://evil.example): status %d, body %.200s",
				r.path, rec.Code, rec.Body.String())
		}
	}
}

// The end-to-end damage pin: a proposed plan must survive a cross-site
// approve attempt still pending. The panel is where a human eyeballs a
// destructive intent; CSRF on the approve route makes that gate
// decorative.
func TestCrossOriginApproveLeavesPlanPending(t *testing.T) {
	l, tools := newCSRFTestServer(t)
	ctx := context.Background()
	if res := tools.ProposePlan(ctx, protocol.ProposePlanArgs{
		PlanID: "p1", Steps: []string{"drop posts"},
		Targets: []journal.PlanTarget{{Op: "delete_entity", Name: "posts"}},
	}); !res.OK {
		t.Fatalf("propose_plan: %+v", res)
	}

	rec := csrfPost(t, l, "/kiln/tool/approve_plan", `{"plan_id":"p1"}`)
	if rec.Code != http.StatusForbidden {
		t.Errorf("cross-origin approve_plan status = %d, want 403", rec.Code)
	}

	var approved bool
	l.ReadSession(func(sess *journal.Session) {
		if p, ok := sess.Plans["p1"]; ok {
			approved = p.Approved
		}
	})
	if approved {
		t.Errorf("SECURITY: cross-origin POST approved plan p1; the human gate was bypassed (status %d, body %.200s)",
			rec.Code, rec.Body.String())
	}
}

// Contract guard for the fix: requests with no Origin header are the
// agent transport (curl / $KILN_URL client), the exact caller class
// plan_gate_test.go pins as intended. An Origin gate must leave them
// working, including self-approval.
func TestNoOriginApproveStillWorks(t *testing.T) {
	l, tools := newCSRFTestServer(t)
	ctx := context.Background()
	if res := tools.ProposePlan(ctx, protocol.ProposePlanArgs{
		PlanID: "p2", Steps: []string{"drop posts"},
		Targets: []journal.PlanTarget{{Op: "delete_entity", Name: "posts"}},
	}); !res.OK {
		t.Fatalf("propose_plan: %+v", res)
	}

	req := httptest.NewRequest(http.MethodPost, "http://localhost:8765/kiln/tool/approve_plan",
		strings.NewReader(`{"plan_id":"p2"}`))
	rec := httptest.NewRecorder()
	l.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("no-Origin approve_plan (agent transport) status = %d, want 200: %.200s", rec.Code, rec.Body.String())
	}
	var approved bool
	l.ReadSession(func(sess *journal.Session) {
		if p, ok := sess.Plans["p2"]; ok {
			approved = p.Approved
		}
	})
	if !approved {
		t.Errorf("no-Origin approve_plan did not approve p2; the agent transport contract (plan_gate_test.go) is broken: %.200s", rec.Body.String())
	}
}

// Property 7: every agent-authored world identifier interpolated into
// the panel chrome is escaped at its sink. The plan card and chat rows
// are pinned above; the snapshot pill, its tooltip attribute, and the
// quickstart tray are the remaining sinks for world names and page
// paths, which add_page accepts as arbitrary non-dynamic strings.
func TestPanelWorldNamesStayEscaped(t *testing.T) {
	l, tools := newCSRFTestServer(t)
	const hostilePath = `/p" onmouseover="alert(1)"><img src=x onerror=alert(2)>`
	res := tools.AddPage(context.Background(), protocol.AddPageArgs{
		Page: &world.Page{Path: hostilePath, Tree: world.Node{Kind: "div"}},
	})
	if !res.OK {
		t.Fatalf("add_page with a quote-carrying static path failed: %+v (hint: %s)", res, res.Hint)
	}
	pe := &panelEnv{live: l, tools: tools}
	// The header's snapshot pill text and its tooltip attribute are the
	// two sinks for world identifiers; the tooltip is where page paths
	// land (worldSnapshotTooltipLocked lists every page).
	doc := pe.headerHTML()
	if strings.Contains(doc, `onmouseover="alert(1)"`) {
		t.Errorf("SECURITY: page path broke out into an attribute:\n%s", doc)
	}
	if strings.Contains(doc, "<img src=x onerror") {
		t.Errorf("SECURITY: page path injected live markup:\n%s", doc)
	}
	if want := render.Escape(hostilePath); !strings.Contains(doc, want) {
		t.Errorf("hostile path no longer round-trips escaped (render.Escape); tooltip dropped it.\nwant fragment %q in:\n%.600s", want, doc)
	}
}

// Property 8: chat message text never breaks out of its row — neither
// the body nor the [page=…] chip the widget prepends. The message is
// fully attacker-chosen (POST /kiln/panel/send, /kiln/chat/message), and
// the log is inserted via innerHTML, so escaping is the only barrier.
func TestChatRowInjectionNeutralized(t *testing.T) {
	l, tools := newCSRFTestServer(t)
	messages := []string{
		`[page=/"><img src=x onerror=alert(1)>] </li><li>injected row`,
		`</ol><script>alert(2)</script>`,
		`[page=/x] <b>bold</b> & "quoted" 'apostrophe'`,
	}
	for _, msg := range messages {
		res := tools.Chat(context.Background(), protocol.ChatArgs{Role: "user", Text: msg})
		if !res.OK {
			t.Fatalf("chat %q rejected: %+v", msg, res)
		}
	}
	pe := &panelEnv{live: l, tools: tools}
	doc := pe.logHTMLForCurrent()
	for _, raw := range []string{
		"<img src=x onerror", "<script>", "</ol><script", "<li>injected row",
	} {
		if strings.Contains(doc, raw) {
			t.Errorf("SECURITY: chat message leaked %q into the log unescaped:\n%s", raw, doc)
		}
	}
	// The text still renders (escaped), chip included.
	if !strings.Contains(doc, "&lt;b&gt;bold&lt;/b&gt;") {
		t.Errorf("message body no longer round-trips escaped:\n%.400s", doc)
	}
	if !strings.Contains(doc, `kiln-msg-page`) {
		t.Errorf("page chip disappeared for a prefixed message:\n%.400s", doc)
	}
}

// Property 9: plan text fields (reason, steps, reject reason) stay
// escaped. The plan card's attribute surfaces are pinned by Property 1;
// these are the text sinks of the same card, and the reject reason is
// operator-visible context for a destructive op.
func TestPlanCardTextFieldsStayEscaped(t *testing.T) {
	l, tools := newCSRFTestServer(t)
	res := tools.ProposePlan(context.Background(), protocol.ProposePlanArgs{
		PlanID: "plan-text",
		Reason: `<b>because</b> <img src=x onerror=alert(1)>`,
		Steps: []string{
			`</li><li>fake step<img src=x onerror=alert(2)>`,
			`legitimate step`,
		},
	})
	if !res.OK {
		t.Fatalf("propose_plan rejected: %+v (hint: %s)", res, res.Hint)
	}
	pe := &panelEnv{live: l, tools: tools}
	doc := pe.logHTMLForCurrent()
	for _, raw := range []string{"<b>because</b>", "<img src=x onerror", "<li>fake step"} {
		if strings.Contains(doc, raw) {
			t.Errorf("SECURITY: plan text leaked %q unescaped into the card:\n%s", raw, doc)
		}
	}
	if !strings.Contains(doc, "legitimate step") {
		t.Error("legitimate plan step dropped")
	}
	// The rejected variant renders the operator-given reject reason.
	if res := tools.RejectPlan(context.Background(), protocol.RejectPlanArgs{
		PlanID: "plan-text", Reason: `</div><script>alert(3)</script>`,
	}); !res.OK {
		t.Fatalf("reject_plan: %+v", res)
	}
	doc = pe.logHTMLForCurrent()
	if strings.Contains(doc, "<script>") {
		t.Errorf("SECURITY: reject reason leaked unescaped:\n%s", doc)
	}
}

// Property 10: the tool dispatch surface is a closed catalog. A tool
// name the switch does not know is a 400 naming the tool, never a
// wildcard match, a panic, or a silently-empty success.
func TestDispatchUnknownToolIs400(t *testing.T) {
	l, _ := newCSRFTestServer(t)
	for _, name := range []string{"system.exec", "Approve_Plan", "__del__"} {
		req := httptest.NewRequest(http.MethodPost, "http://localhost:8765/kiln/tool/"+name, strings.NewReader(`{}`))
		rec := httptest.NewRecorder()
		l.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("unknown tool %q: status = %d (%.200s), want 400", name, rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), "unknown tool") {
			t.Errorf("unknown tool %q: response does not name the problem: %.200s", name, rec.Body.String())
		}
	}
}

// Property 11: every inbound kiln body is capped before buffering.
// The tool dispatcher and the panel RPCs wrap r.Body in MaxBytesReader;
// a body past the cap is refused (or silently dropped for the ack-only
// panel path) without ever being fully read into memory.
func TestToolBodyCapEnforced(t *testing.T) {
	l, _ := newCSRFTestServer(t)
	// Tool dispatcher: 5 MB against a 4 MB cap.
	oversize := `{"text": "` + strings.Repeat("a", 5<<20) + `"}`
	req := httptest.NewRequest(http.MethodPost, "http://localhost:8765/kiln/tool/chat", strings.NewReader(oversize))
	rec := httptest.NewRecorder()
	l.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("oversize tool body: status = %d, want 400", rec.Code)
	}
	// Panel send: 2 MB against a 1 MB cap; the handler acks rather than
	// 4xx-ing, but the message must NOT be journaled.
	before := chatCount(l)
	req = httptest.NewRequest(http.MethodPost, "http://localhost:8765/kiln/panel/send", strings.NewReader(oversize))
	rec = httptest.NewRecorder()
	l.ServeHTTP(rec, req)
	if rec.Code >= 500 {
		t.Errorf("oversize panel send: status = %d, want an ack", rec.Code)
	}
	if after := chatCount(l); after != before {
		t.Errorf("oversize panel send journaled a message anyway: %d -> %d chat events", before, after)
	}
}

func chatCount(l *live.Live) int {
	n := 0
	l.ReadSession(func(sess *journal.Session) { n = len(sess.Chat) })
	return n
}

// Property: the world-disclosing GET surfaces must refuse a cross-site
// or rebound browser subscriber.
//
// Mount wraps every state-changing POST in sameOriginOnly but registers
// the read half bare: /kiln/world (whole in-memory IR), /kiln/status,
// and the /.kiln/events stream (every entry, op and summary as it
// happens). A plain cross-origin fetch cannot read those bodies without
// CORS, but DNS rebinding needs no CORS: after the rebind the
// attacker's page is same-origin (Origin agrees with the attacker-named
// Host), so both checks sameOriginOnly would apply pass. The framework
// learned this exact lesson for its own SSE half — core/mcp's
// sseGetHandler now enforces the origin/Host gate because "without it
// the stream is a cross-origin read" (origin_security_test.go) — and
// cmd/kiln's outer originGuard covers only its own process. chat.Mount
// is a library surface; the POST family here already carries its own
// guard, the GET family must too.
func TestReadRoutesRefuseCrossSiteSub(t *testing.T) {
	l, _ := newCSRFTestServer(t)

	cases := []struct {
		name   string
		origin string
		host   string
	}{
		{"cross-site Origin", "http://evil.example", "localhost:8765"},
		{"rebound Host with matching Origin", "http://evil.test:8765", "evil.test:8765"},
		{"Origin null (sandboxed frame)", "null", "localhost:8765"},
	}
	surfaces := []string{"/kiln/world", "/kiln/status", "/.kiln/events"}

	get := func(t *testing.T, path, origin, host string) *httptest.ResponseRecorder {
		t.Helper()
		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			time.Sleep(500 * time.Millisecond)
			cancel()
		}()
		req := httptest.NewRequest(http.MethodGet, path, nil).WithContext(ctx)
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		req.Host = host
		rec := httptest.NewRecorder()
		l.ServeHTTP(rec, req)
		return rec
	}

	for _, surface := range surfaces {
		for _, tc := range cases {
			t.Run(tc.name+" on "+surface, func(t *testing.T) {
				rec := get(t, surface, tc.origin, tc.host)
				if rec.Code != http.StatusForbidden {
					t.Errorf("SECURITY: %s with %s (Host %s) got status %d and streamed %q.\n"+
						"The route discloses the live world; under DNS rebinding the subscriber is same-origin\n"+
						"with the listener and reads the whole IR / edit stream. The POST family beside it is\n"+
						"sameOriginOnly-wrapped; the framework's SSE half applies its own origin/Host gate\n"+
						"(core/mcp sseGetHandler).",
						surface, tc.origin, tc.host, rec.Code, strings.TrimSpace(rec.Body.String()))
				}
			})
		}
	}

	// Contract guards: the non-browser transport (no Origin at all) and
	// the operator's own panel (same-origin) keep working, exactly as
	// the POST family's guard promises (plan_gate_test.go pins the
	// unauthenticated transport as intended).
	t.Run("no-Origin GET still works", func(t *testing.T) {
		if rec := get(t, "/kiln/world", "", "localhost:8765"); rec.Code != http.StatusOK {
			t.Errorf("no-Origin GET /kiln/world (curl / agent transport) got %d, want 200", rec.Code)
		}
	})
	t.Run("same-origin GET still works", func(t *testing.T) {
		if rec := get(t, "/kiln/world", "http://localhost:8765", "localhost:8765"); rec.Code != http.StatusOK {
			t.Errorf("same-origin GET /kiln/world (operator panel) got %d, want 200", rec.Code)
		}
	})
}

// --- Strict body decoding on the panel + tool surfaces -----------------
//
// Property family: a JSON-body RPC surface must either decode its body
// or refuse the request (400) — never ack an operation whose arguments
// it never read, and never resolve a duplicate or case-folded key
// last-wins.

// localJSONPost drives a loopback RPC the way the agent transport does:
// same host, no Origin header (sameOriginOnly passes those). The body
// is sent verbatim.
func localJSONPost(t *testing.T, l *live.Live, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "http://localhost:8765"+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	l.ServeHTTP(rec, req)
	return rec
}

// panelStrictRefusals runs the two refusal shapes (a body that fails to
// parse, and a duplicate key that must not last-wins) against one panel
// surface.
func panelStrictRefusals(t *testing.T, l *live.Live, cases []struct {
	name string
	path string
	body string
}) {
	t.Helper()
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec := localJSONPost(t, l, c.path, c.body)
			if rec.Code != http.StatusBadRequest {
				t.Errorf("POST %s with body %.60q was acked %d %q — the handler proceeded without a decoded body; want 400", c.path, c.body, rec.Code, rec.Body.String())
			}
		})
	}
}

// planApproved reads one plan's state under the session read lock.
func planApproved(l *live.Live, id string) bool {
	var approved bool
	l.ReadSession(func(sess *journal.Session) {
		if p, ok := sess.Plans[id]; ok {
			approved = p.Approved
		}
	})
	return approved
}

// proposeStrictPlan registers plan id with the shape the strict-decoding
// tests approve or reject: one step, one destructive target.
func proposeStrictPlan(t *testing.T, tools *protocol.Tools, id string) {
	t.Helper()
	if res := tools.ProposePlan(context.Background(), protocol.ProposePlanArgs{
		PlanID:  id,
		Steps:   []string{"drop posts"},
		Targets: []journal.PlanTarget{{Op: "delete_entity", Name: "posts"}},
	}); !res.OK {
		t.Fatalf("propose_plan %s: %+v", id, res)
	}
}

func TestPanelSendRejectsMalformed(t *testing.T) {
	l, _ := newCSRFTestServer(t)
	panelStrictRefusals(t, l, []struct {
		name string
		path string
		body string
	}{
		{"send malformed", "/kiln/panel/send", `{"text":"drop the posts`},
	})
}

func TestPanelSendRejectsDuplicateKeys(t *testing.T) {
	l, _ := newCSRFTestServer(t)
	panelStrictRefusals(t, l, []struct {
		name string
		path string
		body string
	}{
		{"send duplicate key", "/kiln/panel/send", `{"text":"visible","text":"hidden"}`},
	})
}

func TestPanelApproveRejectsMalformed(t *testing.T) {
	l, tools := newCSRFTestServer(t)
	proposeStrictPlan(t, tools, "strict-a")
	panelStrictRefusals(t, l, []struct {
		name string
		path string
		body string
	}{
		{"approve malformed", "/kiln/panel/approve_plan", `{"plan_id":"strict-a`},
	})
}

// TestPanelApproveRejectsDuplicateKeys carries the damage pin: under
// last-wins, a duplicate-key body approved plan strict-b while the
// first occurrence named strict-a. The plan gate is a human-approval
// control; strict-b must stay pending.
func TestPanelApproveRejectsDuplicateKeys(t *testing.T) {
	l, tools := newCSRFTestServer(t)
	for _, id := range []string{"strict-a", "strict-b"} {
		proposeStrictPlan(t, tools, id)
	}
	panelStrictRefusals(t, l, []struct {
		name string
		path string
		body string
	}{
		{"approve duplicate key", "/kiln/panel/approve_plan", `{"plan_id":"strict-a","plan_id":"strict-b"}`},
	})

	if planApproved(l, "strict-b") {
		t.Errorf("duplicate-key approve_plan approved plan strict-b (last-wins); the human gate read strict-a")
	}
}

func TestPanelRejectPlanRejectsMalformed(t *testing.T) {
	l, tools := newCSRFTestServer(t)
	proposeStrictPlan(t, tools, "strict-a")
	panelStrictRefusals(t, l, []struct {
		name string
		path string
		body string
	}{
		{"reject malformed", "/kiln/panel/reject_plan", `{"plan_id":"strict-a","reason":"x`},
	})
}

func TestPanelRejectPlanRejectsDuplicateKeys(t *testing.T) {
	l, tools := newCSRFTestServer(t)
	proposeStrictPlan(t, tools, "strict-a")
	panelStrictRefusals(t, l, []struct {
		name string
		path string
		body string
	}{
		{"reject duplicate reason", "/kiln/panel/reject_plan", `{"plan_id":"strict-a","reason":"first","reason":"second"}`},
	})
}

func TestChatMessageRejectsDuplicateKeys(t *testing.T) {
	l, _ := newCSRFTestServer(t)
	rec := localJSONPost(t, l, "/kiln/chat/message", `{"role":"user","text":"first","text":"second"}`)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("/kiln/chat/message accepted duplicate-key body (encoding/json resolves it last-wins): status %d, body %.200s — want 400", rec.Code, rec.Body.String())
	}
}

// TestChatMessageRejectsCaseFoldedKeys: "Text"/"text" fold onto the
// same field via stdlib json's tag-insensitive match — a duplicate
// modulo folding; survives a dedup-only fix.
func TestChatMessageRejectsCaseFoldedKeys(t *testing.T) {
	l, _ := newCSRFTestServer(t)
	rec := localJSONPost(t, l, "/kiln/chat/message", `{"role":"user","Text":"first","text":"second"}`)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("/kiln/chat/message accepted case-folded-key body (encoding/json resolves it last-wins): status %d, body %.200s — want 400", rec.Code, rec.Body.String())
	}
}

func TestToolDispatchRejectsDuplicateKeys(t *testing.T) {
	l, _ := newCSRFTestServer(t)
	rec := localJSONPost(t, l, "/kiln/tool/add_entity", `{"entity":{"name":"dupSafe","fields":[]},"entity":{"name":"dupEvil","fields":[]}}`)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("/kiln/tool/add_entity accepted duplicate-key body (encoding/json resolves it last-wins and the tool runs on the second value): status %d, body %.200s — want 400", rec.Code, rec.Body.String())
	}
}

func TestToolDispatchRejectsCaseFoldedKeys(t *testing.T) {
	l, _ := newCSRFTestServer(t)
	rec := localJSONPost(t, l, "/kiln/tool/add_entity", `{"Entity":{"name":"foldSafe","fields":[]},"entity":{"name":"foldEvil","fields":[]}}`)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("/kiln/tool/add_entity accepted case-folded-key body (encoding/json resolves it last-wins and the tool runs on the second value): status %d, body %.200s — want 400", rec.Code, rec.Body.String())
	}
}

// TestToolDispatchRejectsMalformed is a different mechanism from the
// duplicate-key family: a body that fails to parse must not mint a
// tool_call envelope into the journal either — the envelope is written
// only after the body proves parseable.
func TestToolDispatchRejectsMalformed(t *testing.T) {
	l, _ := newCSRFTestServer(t)
	before := countToolCalls(t, l)
	rec := localJSONPost(t, l, "/kiln/tool/add_entity", `{"entity":{"name":`)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("/kiln/tool/add_entity accepted malformed JSON: status %d, body %.200s — want 400", rec.Code, rec.Body.String())
	}
	if after := countToolCalls(t, l); after != before {
		t.Errorf("malformed JSON body minted %d tool_call journal envelope(s) before parse validation; the envelope must only be journaled after the body proves parseable", after-before)
	}
}

func countToolCalls(t *testing.T, l *live.Live) int {
	t.Helper()
	entries, err := l.Journal().Read()
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range entries {
		if e.Kind == journal.KindToolCall {
			n++
		}
	}
	return n
}

// Property: every browser-facing response the kiln server produces
// carries X-Content-Type-Options: nosniff (the framework default
// chain's discipline). The panel surfaces render live session/world
// state into the operator's page, so the aux router they ride is
// wrapped in the same security-header middleware.
func TestPanelSurfacesCarryNoSniff(t *testing.T) {
	l, _ := newCSRFTestServer(t)

	for _, path := range []string{
		"/core-ui/widget/kiln-panel/chrome", // HTML fragment from live session state
		"/core-ui/widget/kiln-panel/state",  // JSON the panel re-renders from
		"/core-ui/widget/kiln-panel/style.css",
	} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Accept", "text/html,*/*")
		rec := httptest.NewRecorder()
		l.ServeHTTP(rec, req)
		res := rec.Result()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("%s: status %d — surface moved, revisit this pin", path, res.StatusCode)
		}
		if ct := res.Header.Get("Content-Type"); ct == "" {
			t.Fatalf("%s: no Content-Type at all — wrong surface", path)
		}
		if got := res.Header.Get("X-Content-Type-Options"); got != "nosniff" {
			t.Errorf("%s (Content-Type %q) served without X-Content-Type-Options (got %q): the aux router must carry the default chain's security headers", path, res.Header.Get("Content-Type"), got)
		}
	}
}

// callIDShape and entryIDShape are what kid.Hex(16) mints behind a
// one-letter prefix: 32 lowercase hex characters, 128 bits of crypto/rand.
// The chat server mints its envelope entries bare; the tool dispatch under
// it journals through protocol.Tools, which prefixes e, so both appear here.
// A positive shape check is the honest pin: a "no long digit run"
// heuristic fails on random hex itself about one time in a hundred, since
// ten of the sixteen hex characters are digits, and CI hit exactly that.
var (
	callIDShape  = regexp.MustCompile(`^c[0-9a-f]{32}$`)
	entryIDShape = regexp.MustCompile(`^e?[0-9a-f]{32}$`)
)

// Property: tool-call envelope ids (CallID and the journal entry id)
// are minted from crypto/rand, never from a wall-clock timestamp or
// counter — they pair calls with results in panel state and would be
// enumerable otherwise.
func TestToolCallIDsUnpredictable(t *testing.T) {
	l, tools := newCSRFTestServer(t)
	srv := New(l, tools)
	if id := srv.nextCallID(); !callIDShape.MatchString(id) {
		t.Errorf("nextCallID minted %q, not c<32 hex> (16 bytes of crypto/rand): a timestamp or counter cannot produce that shape, anything else is a weaker mint", id)
	}
	before := countToolCalls(t, l)
	if rec := localJSONPost(t, l, "/kiln/tool/add_entity", `{"entity":{"name":"ids","fields":[]}}`); rec.Code != http.StatusOK {
		t.Fatalf("add_entity: %d %s", rec.Code, rec.Body.String())
	}
	entries, err := l.Journal().Read()
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries[before:] {
		if !entryIDShape.MatchString(e.ID) {
			t.Errorf("journal entry id %q is not e<32 hex> (16 bytes of crypto/rand): mint envelope ids from crypto/rand, not the clock", e.ID)
		}
		var p journal.ToolCallPayload
		if e.Kind == journal.KindToolCall && e.Decode(&p) == nil {
			if !callIDShape.MatchString(p.CallID) {
				t.Errorf("tool_call CallID %q is not c<32 hex> (16 bytes of crypto/rand): mint call ids from crypto/rand, not the clock", p.CallID)
			}
		}
	}
}

// sfsReq names the browser inputs crossSite reads. Empty origin/sfs
// omits the header (non-browser transport); empty host keeps the
// loopback server host.
type sfsReq struct {
	host   string
	origin string
	sfs    string
}

// sfsDo drives the mounted CSRF test world (l.ServeHTTP, both the
// Server.Mount and MountPanel surfaces) with full control over Host,
// Origin, and Sec-Fetch-Site — exactly the three inputs crossSite
// reads. POSTs are no-preflight text/plain, the same browser shape
// csrfPost documents.
func sfsDo(t *testing.T, l *live.Live, method, path, body string, rq sfsReq) *httptest.ResponseRecorder {
	t.Helper()
	if rq.host == "" {
		rq.host = "localhost:8765"
	}
	req := httptest.NewRequest(method, "http://"+rq.host+path, strings.NewReader(body))
	req.Host = rq.host
	if rq.origin != "" {
		req.Header.Set("Origin", rq.origin)
	}
	if rq.sfs != "" {
		req.Header.Set("Sec-Fetch-Site", rq.sfs)
	}
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "text/plain")
	}
	rec := httptest.NewRecorder()
	l.ServeHTTP(rec, req)
	return rec
}

// proposePlan seeds one pending destructive plan, the card a human
// is supposed to eyeball before approve_plan runs.
func proposePlan(t *testing.T, tools *protocol.Tools, id string) {
	t.Helper()
	proposeStrictPlan(t, tools, id)
}

// Pins: a "same-site" Sec-Fetch-Site value is not proof of same-origin.
// The site computation excludes ports, so a page on ANY sibling port of the
// kiln host is same-site while its Origin still names a different origin.
// The repo convention (pinned: battery/auth core.go rejectCrossSiteForm →
// TestLogoutRejectsSameSiteSiblingOrigin; battery/admin csrf.go →
// TestRbacGrantRefusesCrossSitePost) treats "same-site" as unproven and falls
// through to the Origin↔Host comparison, which includes ports and refuses.
// battery/setup's copy is this round's sibling red arm
// (TestSetupRedSameSiteOriginRefused); this is the kiln library copy.
// Surfaces: kiln/chat/csrf.go::crossSite (:85-90) — the switch trusts
// "same-site" BEFORE any Origin compare — via sameOriginOnly (:27-35) over
// Server.Mount's POST routes (/kiln/tool/{name} incl. approve_plan,
// /kiln/chat/message) and MountPanel's five RPC routes (panel.go :89-93).
// Finding: a page at http://localhost:3000 (sibling port of the kiln bind
// localhost:8765) POSTs approve_plan with Sec-Fetch-Site: same-site and
// Origin: http://localhost:3000; crossSite returns false at the switch, the
// Origin compare never runs, and the destructive plan is approved without the
// human seeing the card. Recon executed 200/Approved=true on both routes.
// The shipped binary is covered only by cmd/kiln's outer originGuard;
// csrf.go's own doc (:52) pins "Mount is a library surface", so the guard
// must hold unwrapped.
// Fix direction: drop "same-site" from crossSite's trusted case and let it
// fall through to the Origin↔Host comparison ("same-origin"/"none" stay
// trusted, "cross-site" stays refused), matching rejectCrossSiteForm.
func TestCSRFSameSiteFallsThrough(t *testing.T) {
	l, tools := newCSRFTestServer(t)
	for _, id := range []string{"ss-tool", "ss-panel", "ss-agent", "ss-self"} {
		proposePlan(t, tools, id)
	}

	// Attack legs: browser-accurate headers for a page served from a
	// sibling PORT of the panel's own host. Sec-Fetch-Site: same-site is
	// the honest browser value (ports don't count for site computation);
	// the Origin compare that would catch the port difference never runs.
	legs := []struct{ name, path, planID string }{
		{"tool route", "/kiln/tool/approve_plan", "ss-tool"},
		{"panel route", "/kiln/panel/approve_plan", "ss-panel"},
	}
	for _, leg := range legs {
		rec := sfsDo(t, l, http.MethodPost, leg.path,
			`{"plan_id":"`+leg.planID+`"}`,
			sfsReq{host: "localhost:8765", origin: "http://localhost:3000", sfs: "same-site"})
		if rec.Code != http.StatusForbidden {
			t.Errorf("SECURITY: [kiln-csrf-samesite] %s accepted the sibling-port approve (Sec-Fetch-Site: same-site, Origin: http://localhost:3000, Host: localhost:8765): status %d, body %.200s — crossSite trusts \"same-site\" before the Origin↔Host compare, and same-site excludes ports, so a page on any sibling port of the kiln host drives every state-changing route; battery/auth rejectCrossSiteForm (TestLogoutRejectsSameSiteSiblingOrigin) and battery/admin (TestRbacGrantRefusesCrossSitePost) pin the fall-through convention this guard diverges from",
				leg.name, rec.Code, rec.Body.String())
		}
		if planApproved(l, leg.planID) {
			t.Errorf("SECURITY: [kiln-csrf-samesite] sibling-port POST approved plan %s on the %s (status %d, body %.200s) — the plan gate's human approval was bypassed by a page the Origin compare would have refused",
				leg.planID, leg.name, rec.Code, rec.Body.String())
		}
	}

	// Controls: green today AND after the fall-through fix — they pin the
	// caller classes the guard must keep refusing / serving.
	if rec := csrfPost(t, l, "/kiln/tool/approve_plan", `{"plan_id":"ss-ctl-pin"}`); rec.Code != http.StatusForbidden {
		t.Errorf("control broken: no-Fetch-Metadata cross-origin POST (Origin https://evil.example) got %d, want 403 — TestPOSTRoutesRejectCrossOrigin's pin must hold in this world", rec.Code)
	}
	rec := sfsDo(t, l, http.MethodPost, "/kiln/tool/approve_plan", `{"plan_id":"ss-agent"}`, sfsReq{})
	if rec.Code != http.StatusOK || !planApproved(l, "ss-agent") {
		t.Errorf("control broken: no-Origin POST (agent transport, plan_gate_test.go's contract) got %d approved=%v, want 200/true: %.200s",
			rec.Code, planApproved(l, "ss-agent"), rec.Body.String())
	}
	rec = sfsDo(t, l, http.MethodPost, "/kiln/tool/approve_plan", `{"plan_id":"ss-self"}`,
		sfsReq{origin: "http://localhost:8765", sfs: "same-origin"})
	if rec.Code != http.StatusOK || !planApproved(l, "ss-self") {
		t.Errorf("control broken: same-origin POST (operator panel) got %d approved=%v, want 200/true: %.200s",
			rec.Code, planApproved(l, "ss-self"), rec.Body.String())
	}
}

// CONTRACT-QUESTION: the shipped cmd/kiln binary wraps this surface in an
// outer originGuard that pins the Host, so there is no shipped-binary
// exploit; the claim is library-level. csrf.go's own doc pins "Mount is
// a library surface" (unwrapped mounting is supported), and the read
// routes' wrapper (now the same sameOriginOnly) applies this exact pin
// for the same stated reason. This asserts the write guard's
// self-sufficiency and intra-file consistency.
// Property: the POST guard applies the loopback Host pin its read
// sibling applies. DNS rebinding arrives same-origin: after the rebind
// the attacker's page and the listener agree on the attacker-named
// Host, so every Origin↔Host comparison passes and only a Host pin
// refuses it — csrf.go's own words ("only a Host pin refuses it"),
// pinned by TestReadRoutesRefuseCrossSiteSub's "rebound Host with
// matching Origin" case.
// Surfaces: kiln/chat/csrf.go::sameOriginOnly — at the time of the
// finding it checked crossSite only, never r.Host — over the
// Server.Mount POST routes and MountPanel's five RPC routes.
// Finding: a rebound page POSTs /kiln/tool/approve_plan with Host+Origin
// evil.test:8765 and Sec-Fetch-Site: same-origin (honest browser values
// post-rebind); sameOriginOnly waves it through and the destructive plan is
// approved, while the read arm refuses the identical request on /kiln/world.
// Recon executed 200/Approved on the POST beside a 403 on the GET.
// Fix direction: sameOriginOnly gains the Host-pin check — Origin
// present + non-loopback r.Host → 403 — keeping no-Origin callers (agent
// transport, curl) untouched. (readGuard, the former byte-identical
// read twin, was folded into sameOriginOnly in the 2026-09 dedupe.)
func TestCSRFWriteGuardHostPinned(t *testing.T) {
	l, tools := newCSRFTestServer(t)
	for _, id := range []string{"hb-tool", "hb-agent"} {
		proposePlan(t, tools, id)
	}

	// Attack leg: DNS-rebinding shape. Host and Origin agree on the
	// attacker's name and Sec-Fetch-Site is honestly "same-origin", so
	// only a Host pin can refuse it — the pin the write guard lacks.
	rec := sfsDo(t, l, http.MethodPost, "/kiln/tool/approve_plan", `{"plan_id":"hb-tool"}`,
		sfsReq{host: "evil.test:8765", origin: "http://evil.test:8765", sfs: "same-origin"})
	if rec.Code != http.StatusForbidden {
		t.Errorf("SECURITY: [kiln-csrf-write-hostpin] rebind-Host approve_plan (Host+Origin evil.test:8765, Sec-Fetch-Site: same-origin) got status %d, body %.200s — sameOriginOnly never checks r.Host while its read arm refuses this exact request (\"Only a Host pin refuses it\", TestReadRoutesRefuseCrossSiteSub), so a rebound page silently approves the destructive plan the read arm won't even let it see",
			rec.Code, rec.Body.String())
	}
	if planApproved(l, "hb-tool") {
		t.Errorf("SECURITY: [kiln-csrf-write-hostpin] rebind-Host POST approved plan hb-tool (status %d, body %.200s) — the write guard admits the DNS-rebinding caller its read sibling refuses; the plan gate's human approval was bypassed",
			rec.Code, rec.Body.String())
	}

	// Controls: the read arm's pin holds (green today and post-fix), and
	// the agent transport keeps working.
	if rec := sfsDo(t, l, http.MethodGet, "/kiln/world", "",
		sfsReq{host: "evil.test:8765", origin: "http://evil.test:8765", sfs: "same-origin"}); rec.Code != http.StatusForbidden {
		t.Errorf("control broken: rebind-Host GET /kiln/world got %d, want 403 — TestReadRoutesRefuseCrossSiteSub's Host pin must hold", rec.Code)
	}
	rec = sfsDo(t, l, http.MethodPost, "/kiln/tool/approve_plan", `{"plan_id":"hb-agent"}`, sfsReq{})
	if rec.Code != http.StatusOK || !planApproved(l, "hb-agent") {
		t.Errorf("control broken: loopback no-Origin POST (agent transport) got %d approved=%v, want 200/true: %.200s",
			rec.Code, planApproved(l, "hb-agent"), rec.Body.String())
	}
}

// Pins: no credential value in any session state the chat server
// hands out. serveToolDispatch journals tool-call Args VERBATIM into
// ChatEvent.Call.Args (journaledTools includes set_app_config), so a
// credentialed db_url/jwt_secret parks in sess.Chat; the chat-bearing
// GET surfaces emit session.chat with NO redaction — world.Redacted
// masks only the world-IR arm (the sibling world_dsn red test pins that
// arm; this is the chat-envelope arm).
// Surfaces: kiln/chat/server.go::serveToolDispatch :416-433, serveWorld
// :358-385 ("session":{"chat": sess.Chat} verbatim), serveStatus
// :325-349 (?fields=chat whole slice, ?fields=recent tail).
// Finding (verified by execution): POST /kiln/tool/set_app_config with
// db_url postgres://kiln:dsn-canary@... and auth jwt_secret jwt-canary
// leaves both canaries in /kiln/world (session arm),
// /kiln/status?fields=chat and ?fields=recent. Threat: a local process
// or a DNS-rebinding page (same-Host rebind passes the cross-site gate
// by design) reads the credential in full.
// Fix direction: mask credential-shaped values (dsnHasSecret-style
// db_url, jwt_secret, seed_password) in the journaled tool-call
// envelope — or at the chat-bearing GET emission sites — leaving benign
// config fields (name, api_prefix) visible so the timeline stays
// diagnosable; do not blank the whole Args map.

func TestKilnChatEnvelopeMasksCreds(t *testing.T) {
	d, cleanup, err := db.EphemeralSQLite("kiln-envelope-red")
	if err != nil {
		t.Fatal("setup broken: EphemeralSQLite:", err)
	}
	t.Cleanup(cleanup)
	factory := func() *framework.App { return framework.NewApp(framework.WithDB(d)) }
	l, err := live.New(journal.NewMemory(), factory)
	if err != nil {
		t.Fatal("setup broken: live.New:", err)
	}
	tools := protocol.New(l)
	srv := New(l, tools)
	srv.Mount(l.Aux())

	const dsnCanary = "dsn-canary-0123456789"
	const jwtCanary = "jwt-canary-9876543210"

	// The HTTP dispatcher is the envelope surface: serveToolDispatch
	// journals the args map verbatim before dispatch (protocol.Tools
	// does not journal, so driving it would skip the finding).
	body := `{"config":{"name":"envelope-red","api_prefix":"envred","db_driver":"postgres","db_url":"postgres://kiln:` +
		dsnCanary + `@db.internal:5432/prod","auth":{"enabled":true,"jwt_secret":"` + jwtCanary + `"}}}`
	req := httptest.NewRequest(http.MethodPost, "/kiln/tool/set_app_config", strings.NewReader(body))
	rec := httptest.NewRecorder()
	l.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("setup broken: POST /kiln/tool/set_app_config → %d: %s", rec.Code, rec.Body.String())
	}

	for _, target := range []string{
		"/kiln/world",
		"/kiln/status?fields=chat",
		"/kiln/status?fields=recent",
	} {
		req := httptest.NewRequest(http.MethodGet, target, nil)
		rec := httptest.NewRecorder()
		l.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("setup broken: GET %s → %d: %s", target, rec.Code, rec.Body.String())
		}
		got := rec.Body.String()
		if strings.Contains(got, dsnCanary) || strings.Contains(got, jwtCanary) {
			t.Errorf("SECURITY: [kiln-envelope-credential-leak] GET %s handed out the set_app_config credential verbatim (dsn=%s jwt=%s): serveToolDispatch journals tool-call Args into ChatEvent.Call.Args and every chat-bearing GET emits sess.Chat unredacted — world.Redacted covers only the world-IR arm. A local process or a same-Host DNS-rebinding page reads the credential in full: %.600s", target, dsnCanary, jwtCanary, got)
		}
		// Positive control: masking must be credential-shaped, not a
		// blanked envelope — the benign config fields the same tool
		// call carried stay visible so the timeline remains
		// diagnosable.
		if !strings.Contains(got, "envelope-red") || !strings.Contains(got, "envred") {
			t.Errorf("SECURITY: [kiln-envelope-credential-leak] GET %s lost the benign config fields (name envelope-red / api_prefix envred) from the tool-call envelope: the fix must mask credential-shaped values only, not blank Args: %.600s", target, got)
		}
	}
}

// TestKilnChatPanelSummaryMasksCreds is the surface extension of
// kiln-envelope-credential-leak onto the PANEL rendering surfaces: the
// chat-bearing GET legs stay pinned by TestKilnChatEnvelopeMasksCreds,
// so a fix landing on the GET emission flips only its own test.
//
// Property: no credential value reaches the rendered panel rows.
// Surfaces: kiln/chat/panel.go renderChatEvent :807-810 — the tool_call
// row embeds summarizeArgs(e.Call.Args), whose fallback previews the FIRST
// 80 BYTES of the args JSON verbatim; summarizeWorldEdit (:1133) feeds the
// journaled set_app_config payload through the same summarizeArgs.
// serveToolDispatch journals Args verbatim (server.go:416-433), so a
// credentialed db_url / jwt_secret parks in the row preview.
// Finding (probe, round 5): after POST /kiln/tool/set_app_config the
// rendered log shows the 'jwt-canary' and 'dsn-canary' fragments through
// the 80-byte preview. Threat: anyone who can read the panel HTML (local
// process, same-Host rebinding page) reads the credential prefix.
// Fix direction: mask credential-shaped values (dsn-with-password
// db_url, jwt_secret) before previewing args in summarizeArgs /
// summarizeWorldEdit, leaving benign fields (name, api_prefix) visible so
// rows stay diagnosable.
func TestKilnChatPanelSummaryMasksCreds(t *testing.T) {
	d, cleanup, err := db.EphemeralSQLite("kiln-panel-red")
	if err != nil {
		t.Fatal("setup broken: EphemeralSQLite:", err)
	}
	t.Cleanup(cleanup)
	factory := func() *framework.App { return framework.NewApp(framework.WithDB(d)) }
	l, err := live.New(journal.NewMemory(), factory)
	if err != nil {
		t.Fatal("setup broken: live.New:", err)
	}
	tools := protocol.New(l)
	srv := New(l, tools)
	srv.Mount(l.Aux())

	const dsnCanary = "dsn-canary-7f3d"
	const jwtCanary = "jwt-canary-9e2c"

	// Each credentialed config is shaped so its canary lands inside
	// summarizeArgs's 80-byte preview (map keys re-encode sorted:
	// auth first, db_driver/db_url before name).
	post := func(body string) {
		req := httptest.NewRequest(http.MethodPost, "/kiln/tool/set_app_config", strings.NewReader(body))
		rec := httptest.NewRecorder()
		l.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("setup broken: POST /kiln/tool/set_app_config → %d: %s", rec.Code, rec.Body.String())
		}
	}
	post(`{"config":{"auth":{"enabled":true,"jwt_secret":"` + jwtCanary + `"},"name":"panel-red-a"}}`)
	post(`{"config":{"db_driver":"postgres","db_url":"postgres://kiln:` + dsnCanary + `@db.internal:5432/prod","name":"panel-red-b"}}`)
	// Benign control row: its fields must stay visible after any fix.
	post(`{"config":{"name":"panel-red","api_prefix":"panelred"}}`)

	// Render the log exactly as the panel does: chat rows (tool_call
	// envelopes) via renderChatEvent, world_edit rows via
	// summarizeWorldEdit.
	pe := &panelEnv{live: l, tools: tools}
	var rows string
	l.ReadSession(func(sess *journal.Session) { rows = pe.logHTMLForCurrentLocked(sess) })

	if strings.Contains(rows, dsnCanary) || strings.Contains(rows, jwtCanary) {
		t.Errorf("SECURITY: [kiln-panel-credential-leak] the rendered panel rows hand out the set_app_config credential through the args preview (dsn=%s jwt=%s): renderChatEvent embeds summarizeArgs(e.Call.Args) whose fallback previews the first 80 bytes of the journaled args verbatim (panel.go:807-810), and summarizeWorldEdit feeds the journaled set_app_config payload through the same path — mask credential-shaped values before previewing: %.600s", dsnCanary, jwtCanary, rows)
	}
	// Positive control: masking must be credential-shaped, not a blanked
	// row — the benign fields the same tool calls carried stay visible.
	if !strings.Contains(rows, "panel-red") || !strings.Contains(rows, "set_app_config") {
		t.Errorf("SECURITY: [kiln-panel-credential-leak] positive control: benign row fields (tool name set_app_config, config name panel-red) must stay visible in the rendered rows: %.600s", rows)
	}
}

// The panel's world_edit row previews the journaled payload; an integer
// past 2^53 in it (a field default here) shows the digits the edit
// carried, not 9007199254740992.
func TestPanelEditRowKeepsBigIntegers(t *testing.T) {
	const exact, rounded = "9007199254740993", "9007199254740992"
	d, cleanup, err := db.EphemeralSQLite("kiln-panel-bigint")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	l, err := live.New(journal.NewMemory(), func() *framework.App { return framework.NewApp(framework.WithDB(d)) })
	if err != nil {
		t.Fatal(err)
	}
	tools := protocol.New(l)
	if res := tools.AddEntity(t.Context(), protocol.AddEntityArgs{Entity: &world.Entity{
		Name: "items", Fields: []world.Field{{Name: "n", Type: "int"}},
	}}); !res.OK {
		t.Fatalf("add_entity: %+v", res)
	}
	if res := tools.AddField(t.Context(), protocol.AddFieldArgs{Entity: "items", Field: world.Field{
		Name: "m", Type: "int", Default: json.Number(exact),
	}}); !res.OK {
		t.Fatalf("add_field: %+v", res)
	}

	pe := &panelEnv{live: l, tools: tools}
	var rows string
	l.ReadSession(func(sess *journal.Session) { rows = pe.logHTMLForCurrentLocked(sess) })
	if strings.Contains(rows, rounded) || !strings.Contains(rows, exact) {
		t.Errorf("add_field row previews the default as %s, want %s: %.600s", rounded, exact, rows)
	}
}

// A summary cut to fit the row ends between characters.
func TestPanelSummaryCutsBetweenCharacters(t *testing.T) {
	for pad := range 4 {
		got := summarizeArgs(map[string]any{"text": strings.Repeat("a", pad) + strings.Repeat("日", 60)})
		if !utf8.ValidString(got) || !strings.Contains(got, "日") || len(got) > 100 {
			t.Errorf("pad %d: summary %q is not whole characters within the row", pad, got)
		}
	}
}

// TestKilnEventsSeatCapped: 17 concurrent anonymous GET /.kiln/events
// (no Origin header — the caller class the origin gate is documented to pass).
// At most 16 may be admitted; the 17th must be refused at connect or
// displace the oldest. A cross-site control leg proves the requests run
// through the mounted origin gate, not around it.
type seatCapResult struct {
	admitted bool
	status   int
}

func dialKilnEventStream(ctx context.Context, ts *httptest.Server, results chan<- seatCapResult, done chan<- struct{}) {
	defer func() { done <- struct{}{} }()
	req, rerr := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/.kiln/events", nil)
	if rerr != nil {
		results <- seatCapResult{}
		return
	}
	resp, rerr := ts.Client().Do(req)
	if rerr != nil {
		results <- seatCapResult{}
		return
	}
	admitted := resp.StatusCode == http.StatusOK &&
		strings.Contains(resp.Header.Get("Content-Type"), "text/event-stream")
	results <- seatCapResult{admitted: admitted, status: resp.StatusCode}
	if !admitted {
		resp.Body.Close()
		return
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
}

func verifyKilnEventsCrossSiteControl(t *testing.T, ctx context.Context, ts *httptest.Server) {
	t.Helper()
	ctrlReq, cerr := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/.kiln/events", nil)
	if cerr != nil {
		t.Fatal("setup broken: control request:", cerr)
	}
	ctrlReq.Header.Set("Sec-Fetch-Site", "cross-site")
	ctrlReq.Header.Set("Origin", "https://evil.example.com")
	cresp, cerr := ts.Client().Do(ctrlReq)
	if cerr != nil {
		t.Fatal("setup broken: cross-site control request:", cerr)
	}
	cresp.Body.Close()
	if cresp.StatusCode != http.StatusForbidden {
		t.Fatalf("setup broken: cross-site GET /.kiln/events = %d, want 403 (origin-gate leg)", cresp.StatusCode)
	}
}

func TestKilnEventsSeatCapped(t *testing.T) {
	d, cleanup, err := db.EphemeralSQLite("kiln-events-seats-red")
	if err != nil {
		t.Fatal("setup broken: EphemeralSQLite:", err)
	}
	t.Cleanup(cleanup)
	factory := func() *framework.App { return framework.NewApp(framework.WithDB(d)) }
	l, err := live.New(journal.NewMemory(), factory)
	if err != nil {
		t.Fatal("setup broken: live.New:", err)
	}
	tools := protocol.New(l)
	srv := New(l, tools)
	srv.Mount(l.Aux())
	ts := httptest.NewServer(l)
	t.Cleanup(ts.Close)

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	const seats = 16 // core/stream seats.go defaultSeatsPerPrincipal
	const dials = seats + 1

	results := make(chan seatCapResult, dials)
	done := make(chan struct{}, dials)
	for range dials {
		go dialKilnEventStream(ctx, ts, results, done)
	}

	admitted := 0
	verdict := time.After(5 * time.Second)
	for resolved := 0; resolved < dials; resolved++ {
		select {
		case r := <-results:
			if r.admitted {
				admitted++
			}
		case <-verdict:
			t.Fatalf("setup broken: only %d of %d streams reached a connect verdict within 5s", resolved, dials)
		}
	}

	if admitted > seats {
		t.Errorf("SECURITY: [kiln-events-seats] %d concurrent anonymous streams on GET /.kiln/events were admitted (bound %d): ServeSSE does no per-principal seat accounting, so one Origin-less caller holds a goroutine plus a buffered channel per dial for as long as it cares to hold them (probe: 64/64 admitted, goroutines 7 -> 324)", admitted, seats)
	}
	if dials-admitted < 1 {
		t.Errorf("SECURITY: [kiln-events-seats] every one of %d anonymous dials was admitted — the (seats+1)th stream must be refused at connect (429) or displace the oldest, the seats.go SeatOverflowPolicy contract every other stream surface in the tree already implements", dials)
	}

	verifyKilnEventsCrossSiteControl(t, ctx, ts)

	cancel()
	join := time.After(5 * time.Second)
	for range dials {
		select {
		case <-done:
		case <-join:
			return // bounded; the t.Cleanup(cancel) re-covers stragglers
		}
	}
}

func TestKilnJSONNoStore(t *testing.T) {
	d, cleanup, err := db.EphemeralSQLite("kiln-cc-red")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	factory := func() *framework.App { return framework.NewApp(framework.WithDB(d)) }
	l, err := live.New(journal.NewMemory(), factory)
	if err != nil {
		t.Fatal(err)
	}
	tools := protocol.New(l)
	res := tools.SetAppConfig(context.Background(), protocol.SetAppConfigArgs{
		Config: world.AppConfig{Name: "cc", DBDriver: "sqlite", DBURL: "file:red.db"},
	})
	if !res.OK {
		t.Fatalf("setup broken: SetAppConfig returned %+v", res)
	}
	srv := New(l, tools)

	legs := []struct {
		name string
		path string
	}{
		{"GET /kiln/world", "/kiln/world"},
		{"GET /kiln/status", "/kiln/status?fields=world"},
	}
	for _, leg := range legs {
		req := httptest.NewRequest(http.MethodGet, leg.path, nil)
		rec := httptest.NewRecorder()
		if leg.path == "/kiln/world" {
			srv.serveWorld(rec, req)
		} else {
			srv.serveStatus(rec, req)
		}
		if rec.Code != http.StatusOK {
			t.Fatalf("setup broken: %s status %d: %.200s", leg.name, rec.Code, rec.Body.String())
		}
		if cc := rec.Header().Get("Cache-Control"); !strings.Contains(cc, "no-store") {
			t.Errorf("SECURITY: [kiln-world-nostore] %s carries Cache-Control %q — per-session JSON (chat, plans, world incl. the credentialed-DSN state findings #27/#55 showed) with no suppression, while the same file's static CSS arms already set no-store", leg.name, cc)
		}
	}
}

// Pins: internal error text never crosses the kiln tool API boundary.
// Every other tool-bearing surface in the repo answers internal failures
// with a generic message (crud writeCRUDError, a2a internalErr, the mcp
// tools/call generic convention); the kiln tool API is the divergent
// surface.
// Surfaces: kiln/protocol/protocol.go::applyEntry failure("%v") :771-780
// funnels live.Apply errors verbatim into Result.Error — "kiln/live:
// side-effects: <raw driver/SQL text>" (live.go:140) and "kiln/live:
// append to journal: <abs path>" (live.go:149); ResetSession/Undo share
// the same failure arms. Emission: kiln/chat/server.go::serveToolDispatch
// writeResult :462 (HTTP tool API) plus the journaled tool_result
// envelope :452-460 (chat timeline, /kiln/world, panel); the same Result
// feeds the ACP arm (acp.go:285) and the agent MCP transport — one fix
// at the failure arms covers all of them.
// Finding (probe, round 5): add_seed with a duplicate unique slug
// returns the raw driver error "kiln/live: side-effects: ... UNIQUE
// constraint failed: posts.slug (2067)"; a failed journal write returns
// the operator's absolute journal path. Threat: a same-Host
// DNS-rebinding page (passes the cross-site gate by design) or any
// local process reads filesystem layout and SQL internals off the tool
// API.
// Fix direction: generic internal-error message at applyEntry's failure
// arms (log the detail server-side), matching the crud/a2a/mcp
// convention; keep ok=false + the stable kind so the agent still sees a
// retryable failure.

// failAppendJournal wraps a memory journal whose every Append fails with
// an operator-environment error carrying an absolute path, standing in
// for a full-disk or permission-denied journal write.
type failAppendJournal struct {
	*journal.Memory
	failPath string
}

func (f *failAppendJournal) Append(journal.Entry) (int, error) {
	return 0, fmt.Errorf("journal: write: %w", &os.PathError{
		Op:   "write",
		Path: f.failPath,
		Err:  errors.New("no space left on device"),
	})
}

// toolErrResult posts one tool call through the HTTP dispatcher and
// returns the raw body plus the decoded ok flag.
func toolErrResult(t *testing.T, l *live.Live, name, body string) (string, bool) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/kiln/tool/"+name, strings.NewReader(body))
	rec := httptest.NewRecorder()
	l.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("setup broken: POST /kiln/tool/%s → %d: %s", name, rec.Code, rec.Body.String())
	}
	var res struct {
		OK bool `json:"ok"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatalf("setup broken: POST /kiln/tool/%s body is not a result envelope: %v: %s", name, err, rec.Body.String())
	}
	return rec.Body.String(), res.OK
}

func TestKilnToolErrGeneric(t *testing.T) {
	// --- Leg A: driver/SQL internals from a failed DB side effect ------
	d, cleanup, err := db.EphemeralSQLite("kiln-toolerr-red")
	if err != nil {
		t.Fatal("setup broken: EphemeralSQLite:", err)
	}
	t.Cleanup(cleanup)
	factory := func() *framework.App { return framework.NewApp(framework.WithDB(d)) }
	l, err := live.New(journal.NewMemory(), factory)
	if err != nil {
		t.Fatal("setup broken: live.New:", err)
	}
	tools := protocol.New(l)
	srv := New(l, tools)
	srv.Mount(l.Aux())

	if _, ok := toolErrResult(t, l, "add_entity",
		`{"entity":{"name":"posts","fields":[{"name":"slug","type":"string","required":true,"unique":true}]}}`); !ok {
		t.Fatal("setup broken: add_entity posts(slug unique) did not succeed")
	}

	body, ok := toolErrResult(t, l, "add_seed",
		`{"seed":{"entity":"posts","rows":[{"slug":"dup"},{"slug":"dup"}]}}`)
	if ok {
		t.Fatal("setup broken: duplicate-slug seed reported ok=true — the UNIQUE violation did not fire")
	}
	if strings.Contains(body, "kiln/live:") || strings.Contains(body, "UNIQUE constraint") {
		t.Errorf("SECURITY: [kiln-toolerr-internal] POST /kiln/tool/add_seed leaked internal error text into the tool API response: applyEntry's failure(\"%%v\") forwards the raw live.Apply error (driver SQL text, kiln/live package framing) to Result.Error → writeResult — crud/a2a/mcp answer the same class with a generic message: %.600s", body)
	}

	// Positive control: the same tool with a benign payload still
	// succeeds, so the fix is generic-message-on-internal-error, not a
	// broken seed path.
	if _, ok := toolErrResult(t, l, "add_seed",
		`{"seed":{"entity":"posts","rows":[{"slug":"hello-world"}]}}`); !ok {
		t.Fatal("setup broken: single-row seed control reported ok=false")
	}

	// --- Leg B: absolute journal path from a failed durable write ------
	const journalPath = "/kiln-journal-red/journal.jsonl"
	d2, cleanup2, err := db.EphemeralSQLite("kiln-toolerr-red-b")
	if err != nil {
		t.Fatal("setup broken: EphemeralSQLite:", err)
	}
	t.Cleanup(cleanup2)
	factory2 := func() *framework.App { return framework.NewApp(framework.WithDB(d2)) }
	l2, err := live.New(&failAppendJournal{Memory: journal.NewMemory(), failPath: journalPath}, factory2)
	if err != nil {
		t.Fatal("setup broken: live.New with failing journal:", err)
	}
	tools2 := protocol.New(l2)
	srv2 := New(l2, tools2)
	srv2.Mount(l2.Aux())

	body2, ok2 := toolErrResult(t, l2, "add_entity",
		`{"entity":{"name":"posts","fields":[{"name":"slug","type":"string","required":true,"unique":true}]}}`)
	if ok2 {
		t.Fatal("setup broken: add_entity under a failing journal reported ok=true — the append failure did not fire")
	}
	if strings.Contains(body2, journalPath) || strings.Contains(body2, "append to journal") {
		t.Errorf("SECURITY: [kiln-toolerr-internal] POST /kiln/tool/add_entity leaked internal error text into the tool API response: applyEntry's failure(\"%%v\") forwards live.Apply's \"append to journal\" wrap (absolute journal path, no-space-left detail) to Result.Error → writeResult — the journal location is operator environment, not agent business: %.600s", body2)
	}
}

// Pins: no credential value appears in any world the chat server hands
// out. world.Redacted is the single masking chokepoint for the world-bearing
// GET surfaces, and a credentialed DSN is a credential by the framework's
// own freeze contract: kiln/freeze/appspec.go dbURLRef/dsnHasSecret
// replace exactly this shape (postgres://user:pass@host) with a
// ${DATABASE_URL} reference before anything durable is written, because the
// password embedded in the URL is a live database credential.
// Surfaces: kiln/world/redact.go::Redacted (masks only
// App.Auth.JWTSecret + App.Admin.SeedPassword; App.DBURL untouched) via
// serveWorld (GET /kiln/world) and serveStatus (?fields=app and
// ?fields=world).
// Finding: a prompt-injected agent turn that transfers a DSN the developer
// pasted into chat into set_app_config parks it in App.DBURL; world.Redacted
// copies it through verbatim, so GET /kiln/world and /kiln/status hand the
// embedded password to any local process, and to any DNS-rebinding page
// (the rebinding read class is this package's own tested threat model, see
// TestReadRoutesRefuseCrossSiteSub).
// Fix direction: extend world.Redacted to mask App.DBURL whenever
// dsnHasSecret-equivalent logic says the DSN embeds credentials (URL
// userinfo or a password= pair), leaving credential-free DSNs (file:blog.db)
// visible so local frozen apps stay diagnosable. Reuse the dsnHasSecret
// rule rather than re-deriving it, so the freeze contract and the serving
// contract cannot drift.
func TestWorldMasksCredentialedDSN(t *testing.T) {
	d, cleanup, err := db.EphemeralSQLite("kiln-dsn-red")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	factory := func() *framework.App { return framework.NewApp(framework.WithDB(d)) }
	l, err := live.New(journal.NewMemory(), factory)
	if err != nil {
		t.Fatal(err)
	}
	tools := protocol.New(l)

	const canary = "dsn-canary-0123456789"
	res := tools.SetAppConfig(context.Background(), protocol.SetAppConfigArgs{
		Config: world.AppConfig{
			Name:     "sec",
			DBDriver: "postgres",
			DBURL:    "postgres://kiln:" + canary + "@db.internal:5432/prod",
		},
	})
	if !res.OK {
		t.Fatalf("setup broken: SetAppConfig with a credentialed DSN returned %+v — the ingestion path must accept it for this read-side test to run", res)
	}

	srv := New(l, tools)

	// GET /kiln/world: the whole in-memory IR, redacted copy mandatory.
	req := httptest.NewRequest(http.MethodGet, "/kiln/world", nil)
	rec := httptest.NewRecorder()
	srv.serveWorld(rec, req)
	if strings.Contains(rec.Body.String(), canary) {
		t.Errorf("SECURITY: [kiln-world-dsn-unredacted] GET /kiln/world leaked the DSN password %q verbatim — world.Redacted masks App.Auth.JWTSecret and App.Admin.SeedPassword but copies App.DBURL through, and a credentialed DSN is a credential by the framework's own freeze contract (dsnHasSecret): %.600s", canary, rec.Body.String())
	}

	// /kiln/status world-bearing field selectors: same masking chokepoint.
	for _, fields := range []string{"app", "world"} {
		req := httptest.NewRequest(http.MethodGet, "/kiln/status?fields="+fields, nil)
		rec := httptest.NewRecorder()
		srv.serveStatus(rec, req)
		if strings.Contains(rec.Body.String(), canary) {
			t.Errorf("SECURITY: [kiln-world-dsn-unredacted] GET /kiln/status?fields=%s leaked the DSN password %q verbatim — serveStatus routes both world-shaped fields through world.Redacted, which does not mask App.DBURL: %.600s", fields, canary, rec.Body.String())
		}
	}

	// Contrast leg: a credential-free DSN is configuration, not a secret.
	// A blanket mask that blanks every DBURL would break local frozen apps
	// (their sqlite path is how the operator verifies what will boot), so
	// the fix must be credential-shaped, not field-shaped.
	res = tools.SetAppConfig(context.Background(), protocol.SetAppConfigArgs{
		Config: world.AppConfig{
			Name:     "sec",
			DBDriver: "sqlite",
			DBURL:    "file:blog.db",
		},
	})
	if !res.OK {
		t.Fatalf("setup broken: SetAppConfig with a credential-free DSN returned %+v", res)
	}
	req = httptest.NewRequest(http.MethodGet, "/kiln/status?fields=app", nil)
	rec = httptest.NewRecorder()
	srv.serveStatus(rec, req)
	if !strings.Contains(rec.Body.String(), "file:blog.db") {
		t.Errorf("SECURITY: [kiln-world-dsn-unredacted] credential-free DSN %q is absent from GET /kiln/status?fields=app — masking must distinguish credentialed DSNs from local file paths, not blank the field: %.600s", "file:blog.db", rec.Body.String())
	}
}

func TestPanelTextFormatters(t *testing.T) {
	failed := &journal.ToolResultPayload{Kind: "validation", Error: "bad name", Hint: "rename it"}
	call := &journal.ToolCallPayload{Name: "add_page", Args: map[string]any{"page": map[string]any{"path": "/a"}}}
	two := &world.World{Entities: map[string]*world.Entity{"posts": {}, "authors": {}}, Pages: map[string]*world.Page{"/": {}},
		Routes: []*world.Route{{}}, Hooks: []*world.Hook{{}, {}}}
	for name, tc := range map[string][2]string{
		"entity icon":            {toolIcon("delete_field"), "▢"},
		"page icon":              {toolIcon("add_page"), "◇"},
		"hook icon":              {toolIcon("delete_hook"), "⌖"},
		"route icon":             {toolIcon("add_route"), "⚙"},
		"seed icon":              {toolIcon("add_seed"), "✿"},
		"plan icon":              {toolIcon("approve_plan"), "❘"},
		"read icon":              {toolIcon("world_get"), "◈"},
		"config icon":            {toolIcon("set_theme"), "✦"},
		"undo icon":              {toolIcon("reset_session"), "↶"},
		"chat icon":              {toolIcon("chat"), "💬"},
		"unknown tool icon":      {toolIcon("launch"), "→"},
		"sub-millisecond":        {formatElapsed(999 * time.Microsecond), "<1ms"},
		"milliseconds":           {formatElapsed(250 * time.Millisecond), "250ms"},
		"seconds":                {formatElapsed(2500 * time.Millisecond), "2.50s"},
		"long":                   {formatElapsed(75 * time.Second), "75s"},
		"future time":            {formatRelTime(time.Now().Add(time.Hour)), "just now"},
		"minutes ago":            {formatRelTime(time.Now().Add(-150 * time.Second)), "2m ago"},
		"hours ago":              {formatRelTime(time.Now().Add(-330 * time.Minute)), "5h ago"},
		"days ago":               {formatRelTime(time.Now().Add(-50 * time.Hour)), "2d ago"},
		"ok result":              {formatToolResultText(&journal.ToolResultPayload{OK: true}, nil), "← ok"},
		"ok named result":        {formatToolResultText(&journal.ToolResultPayload{OK: true}, call), "← ok · add_page"},
		"failed result":          {formatToolResultText(failed, nil), "✗ validation: bad name — rename it"},
		"failed named result":    {formatToolResultText(failed, call), "✗ add_page · validation: bad name — rename it"},
		"no retry without call":  {formatToolRetryButton(failed, nil), ""},
		"no args":                {summarizeArgs(nil), "{}"},
		"entity args":            {summarizeArgs(map[string]any{"entity": map[string]any{"name": "posts", "fields": []any{1, 2}}}), "name=posts fields=2"},
		"route args":             {summarizeArgs(map[string]any{"route": map[string]any{"method": "GET", "path": "/x"}}), "GET /x"},
		"hook args":              {summarizeArgs(map[string]any{"hook": map[string]any{"id": "h1", "entity": "posts", "when": "before_create"}}), "id=h1 posts/before_create"},
		"seed args":              {summarizeArgs(map[string]any{"seed": map[string]any{"entity": "posts", "rows": []any{1}}}), "entity=posts rows=1"},
		"other args":             {summarizeArgs(map[string]any{"path": "pages./a<b>"}), `{"path":"pages./a<b>"}`},
		"unencodable args":       {summarizeArgs(map[string]any{"x": make(chan int)}), "args=?"},
		"edit summary":           {summarizeWorldEdit(json.RawMessage(`{"page":{"path":"/a"}}`)), "path=/a"},
		"empty edit summary":     {summarizeWorldEdit(nil), ""},
		"malformed edit summary": {summarizeWorldEdit(json.RawMessage(`{`)), ""},
		"page prefix":            {stripPagePrefix("[page=/posts el=3] make it blue"), "make it blue"},
		"no page prefix":         {stripPagePrefix("make it blue"), "make it blue"},
		"unclosed page prefix":   {stripPagePrefix("[page=/posts make it blue"), "[page=/posts make it blue"},
		"lead for nil world":     {leadForWorld(nil), defaultEmptyLead},
		"lead for empty world":   {leadForWorld(world.New()), defaultEmptyLead},
		"lead for built world":   {leadForWorld(two), "2 entities · 1 page · 1 custom route live. Open the floating panel to keep building, or visit /kiln/world for the IR."},
		"snapshot":               {worldSnapshotTextLocked(two), "2 entities (authors, posts) · 1 page · 1 route · 2 hooks"},
		"snapshot of nil":        {worldSnapshotTextLocked(nil), "empty world"},
		"tooltip":                {worldSnapshotTooltipLocked(two), "Entities (2): authors, posts\nPages (1): /\nRoutes: 1\nHooks: 2\nClick to open /kiln/world (JSON)"},
		"thinking":               {thinkingRowHTMLLocked(0, 0, 0), `<li class="kiln-msg kiln-msg-assistant kiln-msg-thinking" role="status" aria-live="polite"><span class="kiln-thinking">agent thinking<span class="kiln-thinking-dots">…</span></span></li>`},
	} {
		if tc[0] != tc[1] {
			t.Errorf("%s: got %q, want %q", name, tc[0], tc[1])
		}
	}
	if got := formatRelTime(time.Now().Add(-30 * time.Second)); !strings.HasSuffix(got, "s ago") {
		t.Errorf("seconds ago: got %q", got)
	}
	if got := formatToolRetryButton(failed, call); !strings.Contains(got, `data-cui-fill-text="retry the failed add_page call (path=/a): "`) {
		t.Errorf("retry button = %q", got)
	}
	if got := thinkingRowHTMLLocked(3, 1, 1700); !strings.Contains(got, `agent thinking · <span data-cui-tick-elapsed="1700">…</span> · 3 tools (2 done · 1 running)<span`) {
		t.Errorf("thinking row = %q", got)
	}
}

func TestToolCountsFollowTheLastUserMessage(t *testing.T) {
	at := time.UnixMilli(1700000000000)
	callEv := func(id string) journal.ChatEvent {
		return journal.ChatEvent{Kind: journal.KindToolCall, Call: &journal.ToolCallPayload{CallID: id}}
	}
	done := func(id string) journal.ChatEvent {
		return journal.ChatEvent{Kind: journal.KindToolResult, Result: &journal.ToolResultPayload{CallID: id, OK: true}}
	}
	chat := []journal.ChatEvent{callEv("old"), {Kind: journal.KindChatUser, Timestamp: at}, callEv("a"), done("a"), callEv("b"), {Kind: journal.KindChatAssistant}}
	if calls, pending := toolCountsLocked(chat); calls != 2 || pending != 1 {
		t.Errorf("toolCountsLocked = %d calls, %d pending; want 2 and 1", calls, pending)
	}
	if calls, pending := toolCountsLocked(chat[:1]); calls != 1 || pending != 1 {
		t.Errorf("with no user message: %d calls, %d pending; want 1 and 1", calls, pending)
	}
	if got := lastUserMessageMillisLocked(chat); got != at.UnixMilli() {
		t.Errorf("lastUserMessageMillisLocked = %d, want %d", got, at.UnixMilli())
	}
	if got := lastUserMessageMillisLocked(chat[:1]); got != 0 {
		t.Errorf("with no user message: %d, want 0", got)
	}
}

func TestAgentPanelReadsTheRegistrySnapshot(t *testing.T) {
	state := map[string]any{
		"current":   map[string]any{"name": "omp"},
		"in_flight": true,
		"available": []map[string]any{{"name": "omp", "display": "omp <glm>", "installed": true}, {"name": "pi", "display": "pi -p", "installed": false}},
	}
	pe := &panelEnv{agentState: func() any { return state }}
	list := pe.agentListHTML()
	for _, want := range []string{
		"A turn is running.",
		`<input type="radio" name="name" value="none" class="kiln-adapter-radio">`,
		`<label class="kiln-adapter-row" data-installed="true"><input type="radio" name="name" value="omp" class="kiln-adapter-radio" checked>`,
		`<div class="kiln-adapter-display">omp &lt;glm&gt;</div>`,
		`<label class="kiln-adapter-row kiln-adapter-row-disabled" data-installed="false"><input type="radio" name="name" value="pi" class="kiln-adapter-radio" disabled>`,
		`pi -p: not installed</div>`,
	} {
		if !strings.Contains(list, want) {
			t.Errorf("agent list lacks %q:\n%s", want, list)
		}
	}
	if pe.agentLabel() != "omp" || !pe.isInFlight() || strings.Contains(list, "No agent CLIs detected") {
		t.Errorf("label %q, in flight %v", pe.agentLabel(), pe.isInFlight())
	}
	state["current"], state["in_flight"] = map[string]any{"name": "none"}, false
	state["available"] = []map[string]any{{"name": "pi", "installed": false}}
	if list = pe.agentListHTML(); !strings.Contains(list, "No agent CLIs detected on PATH.") || !strings.Contains(list, `value="none" class="kiln-adapter-radio" checked>`) {
		t.Errorf("nothing installed:\n%s", list)
	}
	for name, env := range map[string]*panelEnv{"no registry": {}, "registry of another shape": {agentState: func() any { return 7 }}, "no current agent": {agentState: func() any { return map[string]any{} }}, "agent none": pe} {
		if env.agentLabel() != "no agent" || env.isInFlight() {
			t.Errorf("%s: label %q, in flight %v", name, env.agentLabel(), env.isInFlight())
		}
	}
	if got := (&panelEnv{}).agentListHTML(); got != `<p class="kiln-modal-sub">No agent registry mounted.</p>` {
		t.Errorf("no registry: %q", got)
	}
}

func TestPageCSSTakesOnlySafeKnownOverrides(t *testing.T) {
	theme := map[string]string{}
	for i, key := range []string{"primary", "primary-fg", "secondary", "background", "surface", "surface-soft", "text", "text-muted", "text-subtle",
		"border", "border-strong", "accent", "success", "warning", "danger", "danger-fg", "info"} {
		theme[key] = fmt.Sprintf("#ab%02dcd", i)
	}
	app := &world.AppConfig{Theme: map[string]string{"primary": "url(evil)", "unknown-token": "#facade"}}
	if css := pageCSSFor(app); css != pageCSS() || strings.Contains(css, "evil") || strings.Contains(css, "#facade") {
		t.Error("an unsafe value or unknown token changed the page CSS")
	}
	css := pageCSSFor(&world.AppConfig{Theme: theme})
	for key, value := range theme {
		if !strings.Contains(css, value) {
			t.Errorf("page CSS lacks the %s override %s", key, value)
		}
	}
}

func TestThemeAndPanelEndpoints(t *testing.T) {
	l, tools := newCSRFTestServer(t)
	accent := map[string]string{"accent": "#123456"}
	if r := tools.SetTheme(t.Context(), protocol.SetThemeArgs{Theme: accent}); !r.OK {
		t.Fatalf("SetTheme: %+v", r)
	}
	get := func(path string) string {
		rec := httptest.NewRecorder()
		l.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://localhost:8765"+path, nil))
		if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "text/css; charset=utf-8" || rec.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("GET %s: %d %v", path, rec.Code, rec.Header())
		}
		return rec.Body.String()
	}
	if served := get("/kiln/theme.css"); served != pageCSSFor(&world.AppConfig{Theme: accent}) || !strings.Contains(served, "#123456") {
		t.Error("theme.css is not the page CSS with the app's overrides")
	}
	if get("/kiln/chat/base.css") != baseCSS() {
		t.Error("base.css is not baseCSS()")
	}
	for _, path := range []string{"/kiln/panel/undo", "/kiln/panel/reset"} {
		if rec := localJSONPost(t, l, path, ""); rec.Body.String() != `{"ok":true}` || rec.Header().Get("Content-Type") != "application/json" {
			t.Errorf("POST %s: %d %q", path, rec.Code, rec.Body)
		}
		var themed int
		l.ReadSession(func(s *journal.Session) { themed = len(s.World.App.Theme) })
		if themed != 0 {
			t.Errorf("after %s the theme still has %d overrides", path, themed)
		}
		tools.SetTheme(t.Context(), protocol.SetThemeArgs{Theme: accent})
	}
}
