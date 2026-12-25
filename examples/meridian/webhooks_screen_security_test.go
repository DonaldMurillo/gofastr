package main

// Pins the Webhooks screen (webhooks_screen.go): it renders for a
// signed-in user, creates through its form with the runtime and without
// it, shows a signing secret only in the answer that made it, takes the
// scope from the session, and gives another user a not-found for every
// view and action on a webhook that is not theirs.

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
)

// webhookScreenDo sends body as the runtime does (JSON), or, with form
// set, as a native urlencoded post; it never follows a redirect.
func webhookScreenDo(t *testing.T, c *http.Client, method, u, body string, form bool, header ...string) (*http.Response, string) {
	t.Helper()
	var rdr io.Reader
	if body != "" {
		rdr = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, u, rdr)
	if err != nil {
		t.Fatal(err)
	}
	switch {
	case form:
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	case body != "":
		req.Header.Set("Content-Type", "application/json")
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	noFollow := *c
	noFollow.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := noFollow.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, u, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

var (
	webhookSecretRe = regexp.MustCompile(`whsec_[A-Za-z0-9_-]+`)
	webhookIDRe     = regexp.MustCompile(`/app/webhooks\?webhook=([^"&]+)`)
)

// webhookCreated reads the secret and the new webhook's id from a create answer.
func webhookCreated(t *testing.T, who, body string) (secret, id string) {
	t.Helper()
	secret = webhookSecretRe.FindString(body)
	m := webhookIDRe.FindStringSubmatch(body)
	if secret == "" || len(m) != 2 {
		t.Fatalf("%s's create answer has no secret or no link to the webhook:\n%s", who, body)
	}
	id, err := url.QueryUnescape(m[1])
	if err != nil {
		t.Fatal(err)
	}
	return secret, id
}

func TestWebhooksScreen(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("builds + boots the binary")
	}
	base := e2eBootApp(t)
	alice := plansGateUser(t, base, "alice@webhooks.example")
	bob := plansGateUser(t, base, "bob@webhooks.example")

	t.Run("anonymous is sent to sign in", func(t *testing.T) {
		resp, _ := webhookScreenDo(t, &http.Client{}, "GET", base+"/app/webhooks", "", false)
		if loc := resp.Header.Get("Location"); resp.StatusCode/100 != 3 || !strings.HasPrefix(loc, "/login") {
			t.Errorf("anonymous GET /app/webhooks = %d to %q, want a redirect to /login", resp.StatusCode, loc)
		}
		resp, _ = webhookScreenDo(t, &http.Client{}, "POST", base+"/app/webhooks/new", `{"url":"https://hooks.example.com/anon","events":["entity.created"]}`, false)
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("anonymous create = %d, want 401", resp.StatusCode)
		}
	})

	resp, body := webhookScreenDo(t, alice, "GET", base+"/app/webhooks", "", false)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "No webhooks yet") {
		t.Fatalf("alice's empty Webhooks screen = %d:\n%s", resp.StatusCode, body)
	}

	// The runtime's create: JSON in, the secret panel's HTML out. An
	// owner in the body is ignored: the scope is the session's.
	resp, body = webhookScreenDo(t, alice, "POST", base+"/app/webhooks/new",
		`{"url":"https://hooks.example.com/alice","events":["entity.created","entity.updated"],"owner":"someone-else"}`, false)
	if resp.StatusCode != http.StatusCreated || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html") {
		t.Fatalf("alice's create = %d %s:\n%s", resp.StatusCode, resp.Header.Get("Content-Type"), body)
	}
	if cc := resp.Header.Get("Cache-Control"); !strings.Contains(cc, "no-store") {
		t.Errorf("the create answer carries a secret but Cache-Control is %q", cc)
	}
	secret, id := webhookCreated(t, "alice", body)

	t.Run("the secret is shown once", func(t *testing.T) {
		for _, p := range []string{"/app/webhooks", "/app/webhooks?webhook=" + url.QueryEscape(id)} {
			resp, body := webhookScreenDo(t, alice, "GET", base+p, "", false)
			if resp.StatusCode != http.StatusOK || !strings.Contains(body, "https://hooks.example.com/alice") {
				t.Errorf("alice's GET %s = %d, want her webhook listed", p, resp.StatusCode)
			}
			if strings.Contains(body, secret) || webhookSecretRe.MatchString(body) {
				t.Errorf("SECURITY: GET %s shows a signing secret; it is shown only in the answer that made it", p)
			}
		}
	})

	t.Run("another user cannot see or act on it", func(t *testing.T) {
		resp, body := webhookScreenDo(t, bob, "GET", base+"/app/webhooks", "", false)
		if resp.StatusCode != http.StatusOK || strings.Contains(body, "hooks.example.com/alice") {
			t.Errorf("SECURITY: bob's Webhooks screen (%d) lists alice's webhook", resp.StatusCode)
		}
		resp, body = webhookScreenDo(t, bob, "GET", base+"/app/webhooks?webhook="+url.QueryEscape(id), "", false)
		if resp.StatusCode != http.StatusNotFound || strings.Contains(body, "hooks.example.com/alice") {
			t.Errorf("SECURITY: bob opening alice's webhook = %d, want 404 without her URL", resp.StatusCode)
		}
		for _, op := range []string{"pause", "resume", "test", "rotate", "delete", "deliveries/nope/replay"} {
			resp, body := webhookScreenDo(t, bob, "POST", base+"/app/webhooks/"+url.PathEscape(id)+"/"+op, "{}", false)
			if resp.StatusCode != http.StatusNotFound || webhookSecretRe.MatchString(body) {
				t.Errorf("SECURITY: bob's %s of alice's webhook = %d: %s, want 404", op, resp.StatusCode, body)
			}
		}
		resp, body = webhookScreenDo(t, alice, "GET", base+"/api/webhooks/"+url.PathEscape(id), "", false)
		if resp.StatusCode != http.StatusOK || !strings.Contains(body, `"paused":false`) {
			t.Errorf("alice's webhook after bob's attempts = %d: %s, want it there and active", resp.StatusCode, body)
		}
	})

	t.Run("pause, resume, test and rotate", func(t *testing.T) {
		do := func(op string, want int) string {
			t.Helper()
			resp, body := webhookScreenDo(t, alice, "POST", base+"/app/webhooks/"+url.PathEscape(id)+"/"+op, "{}", false)
			if resp.StatusCode != want {
				t.Fatalf("alice's %s = %d: %s, want %d", op, resp.StatusCode, body, want)
			}
			return body
		}
		do("pause", http.StatusNoContent)
		if _, body := webhookScreenDo(t, alice, "GET", base+"/api/webhooks/"+url.PathEscape(id), "", false); !strings.Contains(body, `"paused":true`) {
			t.Errorf("after pause the webhook reads %s", body)
		}
		do("test", http.StatusConflict)
		do("resume", http.StatusNoContent)
		do("test", http.StatusNoContent)
		do("test", http.StatusTooManyRequests)
		rotated := webhookSecretRe.FindString(do("rotate", http.StatusOK))
		if rotated == "" || rotated == secret {
			t.Errorf("rotate answered secret %q, want a new one", rotated)
		}
	})

	t.Run("script off", func(t *testing.T) {
		// A refused native create renders the form again with the URL and why.
		form := url.Values{"url": {"https://localhost/hook"}, "events": {"entity.deleted"}}.Encode()
		resp, body := webhookScreenDo(t, alice, "POST", base+"/app/webhooks/new", form, true)
		if resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, "https://localhost/hook") || !strings.Contains(body, "cannot take webhooks") {
			t.Errorf("a refused native create = %d, want 400 with the form, the URL and the reason:\n%s", resp.StatusCode, body)
		}
		form = url.Values{"url": {"http://hooks.example.com/plain"}, "events": {"entity.deleted"}}.Encode()
		resp, body = webhookScreenDo(t, alice, "POST", base+"/app/webhooks/new", form, true)
		if resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, "Use an https:// URL") {
			t.Errorf("a native create with an http URL = %d, want 400 asking for https:\n%s", resp.StatusCode, body)
		}
		form = url.Values{"url": {"https://hooks.example.com/alice-nojs"}, "events": {"entity.deleted"}}.Encode()
		resp, body = webhookScreenDo(t, alice, "POST", base+"/app/webhooks/new", form, true)
		if resp.StatusCode != http.StatusCreated || !strings.Contains(body, "<html") {
			t.Fatalf("a native create = %d, want 201 and a page:\n%s", resp.StatusCode, body)
		}
		_, nojsID := webhookCreated(t, "alice (script off)", body)
		resp, _ = webhookScreenDo(t, alice, "POST", base+"/app/webhooks/"+url.PathEscape(nojsID)+"/pause", "", true)
		if loc := resp.Header.Get("Location"); resp.StatusCode != http.StatusSeeOther || !strings.Contains(loc, "result=paused") {
			t.Errorf("a native pause = %d to %q, want 303 back with result=paused", resp.StatusCode, loc)
		}
	})

	t.Run("a cross-site form post is refused", func(t *testing.T) {
		forged := []string{"Sec-Fetch-Site", "cross-site", "Origin", "https://evil.example.com"}
		form := url.Values{"url": {"https://evil.example.com/steal"}, "events": {"entity.created"}}.Encode()
		resp, _ := webhookScreenDo(t, alice, "POST", base+"/app/webhooks/new", form, true, forged...)
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("SECURITY: a cross-site native create = %d, want 403", resp.StatusCode)
		}
		if _, body := webhookScreenDo(t, alice, "GET", base+"/app/webhooks", "", false); strings.Contains(body, "evil.example.com") {
			t.Errorf("SECURITY: a cross-site form post registered a webhook")
		}
		before := webhookStateOf(t, alice, base, id)
		if len(before.deliveries) == 0 {
			t.Fatal("alice's webhook has no delivery to replay")
		}
		for _, op := range []string{"pause", "resume", "test", "rotate", "delete", "deliveries/" + url.PathEscape(before.deliveries[0]) + "/replay"} {
			resp, _ := webhookScreenDo(t, alice, "POST", base+"/app/webhooks/"+url.PathEscape(id)+"/"+op, "", true, forged...)
			if resp.StatusCode != http.StatusForbidden {
				t.Errorf("SECURITY: a cross-site native %s = %d, want 403", op, resp.StatusCode)
			}
		}
		if after := webhookStateOf(t, alice, base, id); !after.same(before) {
			t.Errorf("SECURITY: refused cross-site posts changed alice's webhook: %+v, was %+v", after, before)
		}
	})

	t.Run("delete", func(t *testing.T) {
		resp, body := webhookScreenDo(t, alice, "POST", base+"/app/webhooks/"+url.PathEscape(id)+"/delete", "{}", false)
		if resp.StatusCode != http.StatusNoContent {
			t.Fatalf("alice's delete = %d: %s", resp.StatusCode, body)
		}
		if resp, _ := webhookScreenDo(t, alice, "GET", base+"/api/webhooks/"+url.PathEscape(id), "", false); resp.StatusCode != http.StatusNotFound {
			t.Errorf("after delete the webhook reads %d, want 404", resp.StatusCode)
		}
	})
}

// webhookState is what a forged action would change: whether the webhook
// is there and paused, when its rotated-out secret expires, and its
// deliveries.
type webhookState struct {
	found          bool
	paused         bool
	oldSecretUntil string
	deliveries     []string
}

func (s webhookState) same(o webhookState) bool {
	return s.found == o.found && s.paused == o.paused && s.oldSecretUntil == o.oldSecretUntil &&
		strings.Join(s.deliveries, ",") == strings.Join(o.deliveries, ",")
}

// webhookStateOf reads the webhook and its deliveries through the JSON API.
func webhookStateOf(t *testing.T, c *http.Client, base, id string) webhookState {
	t.Helper()
	resp, body := webhookScreenDo(t, c, "GET", base+"/api/webhooks/"+url.PathEscape(id), "", false)
	if resp.StatusCode == http.StatusNotFound {
		return webhookState{}
	}
	var sub struct {
		Data struct {
			Paused         bool    `json:"paused"`
			OldSecretUntil *string `json:"oldSecretUntil"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &sub); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET webhook %s = %d: %s (%v)", id, resp.StatusCode, body, err)
	}
	st := webhookState{found: true, paused: sub.Data.Paused}
	if sub.Data.OldSecretUntil != nil {
		st.oldSecretUntil = *sub.Data.OldSecretUntil
	}
	resp, body = webhookScreenDo(t, c, "GET", base+"/api/webhooks/"+url.PathEscape(id)+"/deliveries", "", false)
	var ds struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &ds); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET deliveries of %s = %d: %s (%v)", id, resp.StatusCode, body, err)
	}
	for _, d := range ds.Data {
		st.deliveries = append(st.deliveries, d.ID)
	}
	return st
}
