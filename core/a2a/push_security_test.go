package a2a

import (
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// Property: a push-notification URL refused as an internal name or address
// returns a fixed refusal message on every registration surface, never echoing
// the internal IP address or hostname from netguard.ErrInternalTarget.
func TestPushRefusalHidesInternalTarget(t *testing.T) {
	h := newHarness(t, nil) // AllowPrivate false
	task := h.send("alice")

	targets := []struct {
		name, rawURL, leak string
	}{
		{"rfc1918", "https://10.0.0.5/hook", "10.0.0.5"},
		{"metadata", "https://169.254.169.254/latest", "169.254.169.254"},
		{"loopback", "https://127.0.0.1/hook", "127.0.0.1"},
		{"internal name", "https://db.corp.internal/hook", "db.corp.internal"},
	}
	inlineParams := func(u string) map[string]any {
		return map[string]any{
			"message":       map[string]any{"role": "ROLE_USER", "parts": []any{map[string]any{"text": "hi"}}, "metadata": map[string]any{"skill": "echo"}},
			"configuration": map[string]any{"taskPushNotificationConfig": map[string]any{"url": u}},
		}
	}
	surfaces := []struct {
		name, method string
		params       func(string) map[string]any
	}{
		{"create push config", MethodCreateTaskPushNotificationConfig, func(u string) map[string]any {
			return map[string]any{"taskId": task.ID, "url": u}
		}},
		{"send inline config", MethodSendMessage, inlineParams},
		{"stream inline config", MethodSendStreamingMessage, inlineParams},
	}
	for _, surf := range surfaces {
		for _, tc := range targets {
			t.Run(surf.name+"/"+tc.name, func(t *testing.T) {
				_, e, raw := h.call("alice", surf.method, surf.params(tc.rawURL))
				if e.Error == nil || e.Error.Code != CodeInvalidParams {
					t.Fatalf("got %s, want -32602", raw)
				}
				if strings.Contains(e.Error.Message, tc.leak) {
					t.Errorf("SECURITY: [ssrf-oracle] %s echoed internal target %q in error %q", surf.name, tc.leak, e.Error.Message)
				}
			})
		}
	}
	_, e, raw := h.call("alice", MethodCreateTaskPushNotificationConfig, map[string]any{
		"taskId": task.ID, "url": "ftp://public.example/hook",
	})
	if e.Error == nil || e.Error.Code != CodeInvalidParams || !strings.Contains(e.Error.Message, "scheme") {
		t.Fatalf("control scheme error = %s, want -32602 mentioning scheme", raw)
	}
}

type cookieLeakProbe struct {
	mu         sync.Mutex
	bobCookies []string
	bobToken   string
	aliceDone  chan struct{}
	bobDone    chan struct{}
}

func (p *cookieLeakProbe) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/alice":
		http.SetCookie(w, &http.Cookie{Name: "session", Value: "alice-secret-cookie", Path: "/"})
		w.WriteHeader(http.StatusOK)
		select {
		case p.aliceDone <- struct{}{}:
		default:
		}
	case "/bob":
		p.mu.Lock()
		for _, c := range r.Cookies() {
			p.bobCookies = append(p.bobCookies, c.Name+"="+c.Value)
		}
		p.bobToken = r.Header.Get(PushNotificationTokenHeader)
		p.mu.Unlock()
		w.WriteHeader(http.StatusOK)
		select {
		case p.bobDone <- struct{}{}:
		default:
		}
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func waitPushSignal(t *testing.T, ch <-chan struct{}, who string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(3 * time.Second):
		t.Fatalf("%s push never arrived", who)
	}
}

// Property: a caller-supplied PushOptions.Client carrying a CookieJar never
// retains cookies set by one owner's push receiver or attaches them to another
// owner's delivery.
func TestPushClientDropsCookieJar(t *testing.T) {
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	probe := &cookieLeakProbe{aliceDone: make(chan struct{}, 1), bobDone: make(chan struct{}, 1)}
	srv := httptest.NewServer(probe)
	defer srv.Close()

	supplied := &http.Client{Jar: jar}
	h := newHarness(t, func(c *Config) {
		c.Push.AllowPrivate = true
		c.Push.Client = supplied
	})
	if _, e, raw := h.call("alice", MethodSendMessage, pushConfigParams(srv.URL+"/alice", "tok-alice")); e.Error != nil {
		t.Fatalf("alice send: %s", raw)
	}
	waitPushSignal(t, probe.aliceDone, "alice")
	if _, e, raw := h.call("bob", MethodSendMessage, pushConfigParams(srv.URL+"/bob", "tok-bob")); e.Error != nil {
		t.Fatalf("bob send: %s", raw)
	}
	waitPushSignal(t, probe.bobDone, "bob")

	probe.mu.Lock()
	gotCookies, gotToken := append([]string(nil), probe.bobCookies...), probe.bobToken
	probe.mu.Unlock()
	if len(gotCookies) > 0 {
		t.Errorf("SECURITY: [push-cookie-leak] bob's push delivery carried cookies from alice's receiver: %v", gotCookies)
	}
	if gotToken != "tok-bob" {
		t.Errorf("control: bob's token header = %q, want tok-bob", gotToken)
	}
	if supplied.Jar != jar {
		t.Error("guardedClient mutated the caller's http.Client Jar")
	}
}
