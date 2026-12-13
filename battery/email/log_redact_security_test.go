package email

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

// TestRedactBodyEveryParam pins RedactBody against credential query
// parameters whose name does not start with the keyword, and relative
// links (2026-10-27 bug bash E8): the pattern once required the keyword
// right after ? or &, and an http(s) scheme in front.
func TestRedactBodyEveryParam(t *testing.T) {
	const secret = "S3CR3TVALUE"
	for _, body := range []string{
		"https://app.test/reset?token=" + secret,
		"https://app.test/cb?api_key=" + secret,
		"https://app.test/cb?client_secret=" + secret,
		"https://app.test/cb?session_token=" + secret,
		"https://app.test/cb?resetToken=" + secret,
		"https://app.test/cb?next=home&amp;accessToken=" + secret,
		"/auth/reset-password?token=" + secret,
		`<a href="/auth/reset-password?token=` + secret + `">reset</a>`,
	} {
		if got := RedactBody(body); strings.Contains(got, secret) {
			t.Errorf("RedactBody(%q) = %q, still holds the secret", body, got)
		}
	}
	for _, body := range []string{"https://app.test/docs?page=2", "/search?q=gofastr"} {
		if got := RedactBody(body); got != body {
			t.Errorf("RedactBody(%q) = %q, want it unchanged", body, got)
		}
	}
}

// TestLogSenderScrubsHeaders pins LogSender's custom header lines and
// envelope lines (E11): a token in a header value was printed while the
// body's copy was redacted, and ESC reached the dev terminal.
func TestLogSenderScrubsHeaders(t *testing.T) {
	const secret = "S3CR3TVALUE"
	var buf bytes.Buffer
	err := NewLogSender(&buf).Send(context.Background(), Email{
		From:     "a\x1b]0;x\x07@app.test",
		To:       []string{"b@app.test"},
		Subject:  "reset\x1b[2J",
		TextBody: "https://app.test/reset?token=" + secret,
		Headers: map[string]string{
			"X-Reset-Link": "https://app.test/reset?token=" + secret,
			"X-Note":       "a\x1b[2Jb",
			"X-\x1bKey":    "v",
		},
	})
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	out := buf.String()
	if !strings.Contains(out, "X-Note") {
		t.Fatalf("log carries no X-Note header line:\n%s", out)
	}
	if strings.Contains(out, secret) {
		t.Errorf("log holds the secret from a header value:\n%s", out)
	}
	if strings.ContainsRune(out, '\x1b') || strings.ContainsRune(out, '\x07') {
		t.Errorf("log holds a raw control byte:\n%q", out)
	}
}

// TestLogSenderRedactsObfuscatedSecrets pins that RedactBody and LogSender
// strip unsafe characters before redacting bodies, normalize header keys before
// matching sensitiveHeaderNames, redact Subject, and redact fragment secrets.
func TestLogSenderRedactsObfuscatedSecrets(t *testing.T) {
	t.Parallel()
	secrets := []string{
		"S3CR3T-TEXT-ZWSP",
		"S3CR3T-HTML-NUL",
		"S3CR3T-BEARER-ZWSP",
		"S3CR3T-APIKEY-ZWSP",
		"S3CR3T-AUTH-C1",
		"S3CR3T-COOKIE-WS",
		"S3CR3T-SUBJ-URL",
		"S3CR3T-SUBJ-BEARER",
		"S3CR3T-FRAG-TOKEN",
	}
	var buf bytes.Buffer
	err := NewLogSender(&buf).Send(context.Background(), Email{
		From:    "noreply@app.test",
		To:      []string{"user@app.test"},
		Subject: "Reset https://app.test/reset?token=" + secrets[6] + " Bearer " + secrets[7], // not-a-secret: built from fake secrets
		TextBody: "https://app.test/reset?to\u200bken=" + secrets[0] +
			"\nBe\u200barer " + secrets[2] +
			"\nhttps://app.test/cb#access_token=" + secrets[8] +
			"\nhttps://app.test/docs?page=2",
		HTMLBody: `<a href="https://app.test/reset?to` + "\x00" + `ken=` + secrets[1] + `">reset</a>`,
		Headers: map[string]string{
			"X-API-Key\u200b":     secrets[3],
			"Authorization\u009b": "Basic " + secrets[4],
			" Cookie":             "sid=" + secrets[5],
			"X-Note":              "benign-value",
		},
	})
	if err != nil {
		t.Fatalf("LogSender.Send: %v", err)
	}
	out := buf.String()
	for _, secret := range secrets {
		if strings.Contains(out, secret) {
			t.Errorf("LogSender leaked %q in log output:\n%s", secret, out)
		}
	}
	if !strings.Contains(out, "https://app.test/docs?page=2") || !strings.Contains(out, "X-Note: benign-value") {
		t.Errorf("LogSender dropped benign log fields:\n%s", out)
	}
	assertRedactBodySeesThroughObfuscation(t)
}

func assertRedactBodySeesThroughObfuscation(t *testing.T) {
	t.Helper()
	for _, tc := range []struct {
		in, secret string
	}{
		{"https://app.test/reset?to\u200bken=S3CR3T-DIRECT-URL", "S3CR3T-DIRECT-URL"},
		{"Be\u200barer S3CR3T-DIRECT-BEARER", "S3CR3T-DIRECT-BEARER"},
		{"https://app.test/reset?to\x00ken=S3CR3T-DIRECT-NUL", "S3CR3T-DIRECT-NUL"},
	} {
		if got := RedactBody(tc.in); strings.Contains(got, tc.secret) {
			t.Errorf("RedactBody(%q) = %q, leaked %q", tc.in, got, tc.secret)
		}
	}
	if want := "line1\n\thttps://app.test/docs?page=2"; RedactBody(want) != want {
		t.Errorf("RedactBody altered benign text with newline/tab: got %q, want %q", RedactBody(want), want)
	}
}

func TestRedactLogHeaderNormalizesControls(t *testing.T) {
	for _, tc := range []struct{ name, value, want string }{
		{"URL with an encoded control", "Reset /reset?token=\tfixture", "Reset [REDACTED-URL]"},
		{"Bearer with an invisible value prefix", "Bearer \u200b fixture", "Bearer [REDACTED]"},
		{"Bearer with C1 and tab", "Bea\u0085rer\tfixture", "Bearer [REDACTED]"},
		{"ordinary controls are still encoded", "Ready\tfor review", "Ready%09for review"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := redactLogHeader(tc.value); got != tc.want {
				t.Errorf("redactLogHeader() = %q, want %q", got, tc.want)
			}
		})
	}
}
