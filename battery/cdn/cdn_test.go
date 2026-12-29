package cdn

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

var _ uihost.PageCDN = (*CDN)(nil)

type seen struct {
	method, path, body string
	header             http.Header
}

func fakeAPI(t *testing.T, status int, header http.Header, answer string) (base string, last *seen) {
	t.Helper()
	last = &seen{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		*last = seen{r.Method, r.URL.EscapedPath(), string(body), r.Header.Clone()}
		for name, vals := range header {
			w.Header()[name] = vals
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, answer)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, last
}

func TestCloudflarePurgesTags(t *testing.T) {
	base, last := fakeAPI(t, 200, nil, `{"success":true,"errors":[],"result":{"id":"z"}}`)
	c := Cloudflare("zone/1", "tok", WithBaseURL(base+"/"))
	if err := c.Purge(context.Background(), []string{"posts", "posts:7"}); err != nil {
		t.Fatal(err)
	}
	var body struct{ Tags []string }
	if err := json.Unmarshal([]byte(last.body), &body); err != nil || strings.Join(body.Tags, " ") != "posts posts:7" {
		t.Errorf("body = %s (%v)", last.body, err)
	}
	if last.method != "POST" || last.path != "/zones/zone%2F1/purge_cache" || last.header.Get("Authorization") != "Bearer tok" {
		t.Errorf("sent %s %s auth %q", last.method, last.path, last.header.Get("Authorization"))
	}
	if name, value := c.TagHeader([]string{"a", "b:1"}); name != "Cache-Tag" || value != "a,b:1" {
		t.Errorf("tag header = %s: %s", name, value)
	}
}

func TestFastlyPurgesTags(t *testing.T) {
	base, last := fakeAPI(t, 200, nil, `{"posts":"1-2","posts:7":"1-3"}`)
	c := Fastly("svc", "tok", WithBaseURL(base))
	if err := c.Purge(context.Background(), []string{"posts", "posts:7"}); err != nil {
		t.Fatal(err)
	}
	if last.method != "POST" || last.path != "/service/svc/purge" || last.header.Get("Fastly-Key") != "tok" || last.header.Get("Surrogate-Key") != "posts posts:7" {
		t.Errorf("sent %+v", *last)
	}
	if name, value := c.TagHeader([]string{"a", "b:1"}); name != "Surrogate-Key" || value != "a b:1" {
		t.Errorf("tag header = %s: %s", name, value)
	}
}

func TestRefusedPurgeIsAnError(t *testing.T) {
	cases := []struct {
		name   string
		cdn    func(string, string, ...Option) *CDN
		status int
		header http.Header
		answer string
		want   string
		wait   time.Duration
	}{
		{"rate limit", Cloudflare, 429, http.Header{"Retry-After": {"12"}}, `{"success":false,"errors":[{"code":10000,"message":"slow down"}]}`, "slow down (code 10000)", 12 * time.Second},
		{"a 200 that is no success", Cloudflare, 200, nil, `{"success":false}`, "does not say success", 0},
		{"a proxy's page", Cloudflare, 200, nil, "<h1>hello\r\nthere</h1>", "not JSON", 0},
		{"an answer that echoes the token", Cloudflare, 403, nil, strings.Repeat("x", maxMessageLen-31) + " secret-token", " [redac", 0},
		{"an error that echoes the token", Fastly, 400, nil, `{"msg":"no service for secret-token"}`, "no service for [redacted]", 0},
		{"a proxy's page for Fastly", Fastly, 200, nil, "<h1>sign in</h1>", "not a JSON object", 0},
		{"broken JSON", Fastly, 200, nil, `{"a":"1-2"`, "not a JSON object", 0},
		{"a list", Fastly, 200, nil, `["a"]`, "not a JSON object", 0},
		{"no purge at all", Fastly, 200, nil, `{}`, "names no purge of a", 0},
		{"a purge of something else", Fastly, 200, nil, `{"b":"1-2","a":""}`, "names no purge of a", 0},
		{"bad token", Fastly, 401, nil, `{"msg":"Provided credentials are missing or invalid"}`, "credentials are missing", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			base, _ := fakeAPI(t, tc.status, tc.header, tc.answer)
			err := tc.cdn("id", "secret-token", WithBaseURL(base)).Purge(context.Background(), []string{"a"})
			var refused *Error
			if !errors.As(err, &refused) {
				t.Fatalf("err = %v, want an *Error", err)
			}
			if refused.Status != tc.status || refused.RetryAfter() != tc.wait || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("status %d wait %v err %q", refused.Status, refused.RetryAfter(), err)
			}
			if strings.ContainsAny(err.Error(), "\r\n") || strings.Contains(err.Error(), "secret") {
				t.Errorf("err = %q holds a line break or part of the token", err)
			}
		})
	}
}

func TestPurgeFollowsNoRedirect(t *testing.T) {
	reached := false
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reached = true
		_, _ = io.WriteString(w, `{"a":"1-2"}`)
	}))
	defer elsewhere.Close()
	base, _ := fakeAPI(t, 307, http.Header{"Location": {elsewhere.URL}}, "")
	for name, opts := range map[string][]Option{
		"default":           nil,
		"a client":          {WithHTTPClient(&http.Client{})},
		"a client that may": {WithHTTPClient(&http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return nil }})},
		"nil":               {WithHTTPClient(nil)},
	} {
		if err := Fastly("svc", "tok", append(opts, WithBaseURL(base))...).Purge(context.Background(), []string{"a"}); err == nil {
			t.Errorf("%s: a redirect passed for a purge", name)
		}
		if reached {
			t.Fatalf("%s: the redirect was followed, with the Fastly-Key header on it", name)
		}
	}
}

func TestWithHTTPClientKeepsTheClientAsItWas(t *testing.T) {
	mine := &http.Client{Transport: &http.Transport{}}
	c := Cloudflare("z", "tok", WithHTTPClient(mine))
	if c.client == mine || c.client.Transport != mine.Transport || c.client.Timeout != requestTimeout {
		t.Errorf("purges go through %+v", c.client)
	}
	if mine.Timeout != 0 || mine.CheckRedirect != nil {
		t.Errorf("the client handed in was changed: %+v", mine)
	}
	if got := Cloudflare("z", "tok", WithHTTPClient(&http.Client{Timeout: time.Second})).client.Timeout; got != time.Second {
		t.Errorf("a client's own timeout became %v", got)
	}
}

func TestRetryAfterReadsBothForms(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for v, want := range map[string]time.Duration{
		"":                              0,
		"7":                             7 * time.Second,
		"-3":                            0,
		"9223372036854775807":           24 * time.Hour,
		"Thu, 01 Jan 2026 00:00:30 GMT": 30 * time.Second,
		"Wed, 31 Dec 2025 00:00:30 GMT": 0,
		"soon":                          0,
	} {
		if got := retryAfter(v, now); got != want {
			t.Errorf("retryAfter(%q) = %v, want %v", v, got, want)
		}
	}
}

func TestMissingCredentialPanics(t *testing.T) {
	for name, build := range map[string]func(){
		"zone":    func() { Cloudflare("", "t") },
		"token":   func() { Cloudflare("z", " ") },
		"service": func() { Fastly("", "t") },
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s: no panic", name)
				}
			}()
			build()
		}()
	}
}
