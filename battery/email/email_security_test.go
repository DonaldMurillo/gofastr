package email

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/smtp"
	"net/textproto"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestEmail_HeaderInjection(t *testing.T) {
	cases := []struct {
		name  string
		email Email
	}{
		{"newline_in_to", Email{From: "a@b.test", To: []string{"x@y.test\r\nBcc: victim@e.com"}, Subject: "hi", TextBody: "body"}},
		{"newline_in_from", Email{From: "a@b.test\r\nBcc: victim@e.com", To: []string{"x@y.test"}, Subject: "hi", TextBody: "body"}},
		{"newline_in_subject", Email{From: "a@b.test", To: []string{"x@y.test"}, Subject: "hi\r\nBcc: victim@e.com", TextBody: "body"}},
		{"newline_in_custom_header", Email{From: "a@b.test", To: []string{"x@y.test"}, Subject: "hi", TextBody: "body", Headers: map[string]string{"X-Mailer": "evil\r\nBcc: victim@e.com"}}},
		{"bare_lf", Email{From: "a@b.test", To: []string{"x@y.test\nBcc: victim@e.com"}, Subject: "hi", TextBody: "body"}},
		{"del_in_subject", Email{From: "a@b.test", To: []string{"x@y.test"}, Subject: "hi\x7fthere", TextBody: "body"}},
		{"invalid_utf8_in_subject", Email{From: "a@b.test", To: []string{"x@y.test"}, Subject: "hi\x9b\xffthere", TextBody: "body"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := buildMessage(tc.email); err == nil {
				t.Errorf("SECURITY: [email] buildMessage accepted CR/LF or bad bytes in header")
			}
		})
	}
}

func isValidB64Rune(c rune) bool {
	return c == '\r' || c == '\n' || c == '+' || c == '/' || c == '=' ||
		(c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
}

func TestEmail_Base64Encoding(t *testing.T) {
	for _, tc := range []struct{ name, input string }{
		{"simple", "Hello, World!"},
		{"unicode", "日本語テスト"},
		{"special_chars", "<script>alert('xss')</script>"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			encoded := b64Encode([]byte(tc.input))
			assertContainsNone(t, encoded, "<script>")
			for _, c := range encoded {
				if !isValidB64Rune(c) {
					t.Errorf("SECURITY: [email] unexpected char in base64 output: %c (%d)", c, c)
				}
			}
		})
	}
}

func TestEmail_AttachmentFilenameHeaderInjection(t *testing.T) {
	e := Email{
		From: "a@b.test", To: []string{"x@y.test"}, Subject: "hi", TextBody: "body",
		Attachments: []Attachment{{Filename: "invoice.pdf\"\r\nBcc: victim@example.com\r\nX-Evil: 1", ContentType: "application/pdf", Content: []byte("fake-pdf")}},
	}
	if _, err := buildMessage(e); err == nil {
		t.Fatalf("SECURITY: [email] accepted CR/LF in attachment filename")
	}
}

func TestEmail_AttachmentContentTypeHeaderInjection(t *testing.T) {
	e := Email{
		From: "a@b.test", To: []string{"x@y.test"}, Subject: "hi", TextBody: "body",
		Attachments: []Attachment{{Filename: "report.csv", ContentType: "text/csv\r\nBcc: victim@example.com\r\nX-Evil: 1", Content: []byte("a,b,c")}},
	}
	if _, err := buildMessage(e); err == nil {
		t.Fatalf("SECURITY: [email] accepted CR/LF in attachment content type")
	}
}

func TestLogSender_DoesNotExposeBCCRecipients(t *testing.T) {
	out := sendLog(t, Email{From: "a@b.test", To: []string{"primary@example.com"}, BCC: []string{"hidden@example.com"}, Subject: "secret", TextBody: "body"})
	assertContainsNone(t, out, "hidden@example.com", "BCC:")
}

func TestLogSender_DoesNotExposeSensitiveHeaders(t *testing.T) {
	out := sendLog(t, Email{
		From: "a@b.test", To: []string{"primary@example.com"}, Subject: "secret", TextBody: "body",
		Headers: map[string]string{"Authorization": "Bearer super-secret-token", "X-API-Key": "top-secret"},
	})
	assertContainsNone(t, out, "super-secret-token", "top-secret", "Authorization:", "X-API-Key:")
}

func TestLogSender_DoesNotExposeLiveResetLinks(t *testing.T) {
	cases := []struct {
		name  string
		email Email
		token string
	}{
		{
			name:  "text body",
			email: Email{From: "a@b.test", To: []string{"primary@example.com"}, Subject: "reset", TextBody: "Reset your password: http://localhost/reset-password?token=live-secret-token"},
			token: "live-secret-token", // not-a-secret: fixture; this test pins it never reaches the logs
		},
		{
			name:  "HTML body",
			email: Email{From: "a@b.test", To: []string{"primary@example.com"}, Subject: "reset", HTMLBody: `<a href="http://localhost/reset-password?token=html-live-secret">Reset password</a>`},
			token: "html-live-secret", // not-a-secret: fixture; this test pins it never reaches the logs
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			logs := sendLog(t, tc.email)
			if strings.Contains(logs, "token="+tc.token) || strings.Contains(logs, "/reset-password?token=") { // not-a-secret: asserts the token never appears
				t.Fatalf("SECURITY: [email-log] LogSender exposed live reset link in %s logs: %q", tc.name, logs)
			}
		})
	}
}

func TestLogSenderScrubsBodiesAndAttachments(t *testing.T) {
	out := sendLog(t, Email{
		From: "a@b.test", To: []string{"c@d.test"}, Subject: "s",
		TextBody:    "line one\n\x1b[2Jline\ttwo\u009b\x9b\u202e",
		HTMLBody:    "<p>\x1b]0;title\x07</p>",
		Attachments: []Attachment{{Filename: "r\x1b[31m.txt", ContentType: "text/\x1bplain", Content: []byte("x")}},
	})
	if strings.ContainsAny(out, "\x1b\x07\u009b\u202e") || strings.Contains(out, "\x9b") {
		t.Fatalf("control bytes reached log: %q", out)
	}
	assertContainsAll(t, out, "line one\n", "\ttwo")
}

func TestLogSenderRedactsEscapedAmpersandURL(t *testing.T) {
	const secret = "S3CRET-reset-token"
	for _, url := range []string{
		"https://app.example/reset?next=home&token=" + secret,
		"https://app.example/reset?next=home&lang=en&reset_token=" + secret,
	} {
		msg, err := Execute(Template{Subject: "Reset", HTMLBody: `<p><a href="{{.URL}}">Reset your password</a></p>`}, map[string]any{"URL": url})
		if err != nil {
			t.Fatal(err)
		}
		assertContainsAll(t, msg.HTMLBody, "&amp;")
		assertContainsNone(t, sendLog(t, msg), secret)
	}
}

func TestRedactBodyNumericAmpersand(t *testing.T) {
	for _, sep := range []string{"&#38;", "&#x26;", "&#X26;", "&#038;"} {
		body := `<a href="https://app.example/reset?next=home` + sep + `token=S3CRET">x</a>`
		if got := RedactBody(body); strings.Contains(got, "S3CRET") {
			t.Errorf("separator %s: %s", sep, got)
		}
	}
	if got := RedactBody("https://app.example/docs?next=home&amp;page=2"); strings.Contains(got, "REDACTED") {
		t.Errorf("benign URL redacted: %s", got)
	}
}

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
			t.Errorf("RedactBody(%q) = %q, still holds secret", body, got)
		}
	}
	for _, body := range []string{"https://app.test/docs?page=2", "/search?q=gofastr"} {
		if got := RedactBody(body); got != body {
			t.Errorf("RedactBody(%q) = %q, want unchanged", body, got)
		}
	}
}

func TestLogSenderScrubsHeaders(t *testing.T) {
	const secret = "S3CR3TVALUE"
	out := sendLog(t, Email{
		From: "a\x1b]0;x\x07@app.test", To: []string{"b@app.test"}, Subject: "reset\x1b[2J",
		TextBody: "https://app.test/reset?token=" + secret,
		Headers:  map[string]string{"X-Reset-Link": "https://app.test/reset?token=" + secret, "X-Note": "a\x1b[2Jb", "X-\x1bKey": "v"}, // not-a-secret: test fixture
	})
	assertContainsAll(t, out, "X-Note")
	assertContainsNone(t, out, secret, "\x1b", "\x07")
}

func TestLogSenderRedactsObfuscatedSecrets(t *testing.T) {
	t.Parallel()
	secrets := []string{
		"S3CR3T-TEXT-ZWSP", "S3CR3T-HTML-NUL", "S3CR3T-BEARER-ZWSP", "S3CR3T-APIKEY-ZWSP",
		"S3CR3T-AUTH-C1", "S3CR3T-COOKIE-WS", "S3CR3T-SUBJ-URL", "S3CR3T-SUBJ-BEARER", "S3CR3T-FRAG-TOKEN",
	}
	out := sendLog(t, Email{
		From:    "noreply@app.test",
		To:      []string{"user@app.test"},
		Subject: "Reset https://app.test/reset?token=" + secrets[6] + " Bearer " + secrets[7], // not-a-secret: built from fake secrets
		TextBody: "https://app.test/reset?to\u200bken=" + secrets[0] + "\nBe\u200barer " + secrets[2] +
			"\nhttps://app.test/cb#access_token=" + secrets[8] + "\nhttps://app.test/docs?page=2", // not-a-secret: test fixture
		HTMLBody: `<a href="https://app.test/reset?to` + "\x00" + `ken=` + secrets[1] + `">reset</a>`,
		Headers: map[string]string{
			"X-API-Key\u200b": secrets[3], "Authorization\u009b": "Basic " + secrets[4],
			" Cookie": "sid=" + secrets[5], "X-Note": "benign-value",
		},
	})
	assertContainsNone(t, out, secrets...)
	assertContainsAll(t, out, "https://app.test/docs?page=2", "X-Note: benign-value")
	for _, tc := range []struct{ in, secret string }{
		{"https://app.test/reset?to\u200bken=S3CR3T-DIRECT-URL", "S3CR3T-DIRECT-URL"},
		{"Be\u200barer S3CR3T-DIRECT-BEARER", "S3CR3T-DIRECT-BEARER"},
		{"https://app.test/reset?to\x00ken=S3CR3T-DIRECT-NUL", "S3CR3T-DIRECT-NUL"},
	} {
		if got := RedactBody(tc.in); strings.Contains(got, tc.secret) {
			t.Errorf("RedactBody(%q) leaked %q", tc.in, tc.secret)
		}
	}
	if want := "line1\n\thttps://app.test/docs?page=2"; RedactBody(want) != want {
		t.Errorf("RedactBody altered benign text: %q", RedactBody(want))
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

func TestRedactBodyDropsBearerValue(t *testing.T) {
	if got := RedactBody("call with Authorization: Bearer abc.def-123"); strings.Contains(got, "abc.def-123") {
		t.Fatalf("RedactBody kept bearer token: %q", got)
	}
}

func TestExecuteEscapesHTMLBodyVars(t *testing.T) {
	const attack = "<script>alert(1)</script>"
	got, err := Execute(Template{Subject: "Hi {{.name}}", TextBody: "Hello {{.name}}", HTMLBody: "<p>{{.name}}</p>"}, map[string]any{"name": attack})
	if err != nil {
		t.Fatal(err)
	}
	assertContainsNone(t, got.HTMLBody, attack)
	assertContainsAll(t, got.HTMLBody, "&lt;script&gt;")
	if got.Subject != "Hi "+attack || got.TextBody != "Hello "+attack {
		t.Errorf("plain fields = %q, %q", got.Subject, got.TextBody)
	}
	for _, input := range []string{attack, `<img src=x onerror="alert(2)">{{.secret}}`} {
		rendered, err := Execute(Template{HTMLBody: "<p>{{.input}}</p>"}, map[string]any{"input": input, "secret": "private-value"})
		if err != nil {
			t.Fatal(err)
		}
		assertContainsNone(t, rendered.HTMLBody, input, `onerror="alert(2)"`, "private-value")
		assertContainsAll(t, rendered.HTMLBody, "&lt;")
	}
	inj, err := Execute(Template{Subject: "Hi {{.name}}"}, map[string]any{"name": "x\r\nBcc: victim@e.com"})
	if err != nil || !strings.Contains(inj.Subject, "\r\n") {
		t.Fatalf("Execute(inj) = %+v, %v", inj, err)
	}
	inj.From, inj.To = "a@b.test", []string{"x@y.test"}
	if _, err := buildMessage(inj); err == nil {
		t.Error("SECURITY: [email] accepted subject CRLF from template data")
	}
}

func assertLineNoCtrl(t *testing.T, line string) {
	t.Helper()
	for i := range len(line) {
		if b := line[i]; b < 0x20 || b == 0x7f {
			t.Errorf("SECURITY: [email-ctrl] header line %q carries 0x%02X at %d", line, b, i)
			return
		}
	}
}

func TestHeaderLinesCarryNoControlBytes(t *testing.T) {
	msg, err := buildMessage(Email{
		From: "from\x0b@example.com", To: []string{"to\x0c@example.com"},
		Subject: "a\x1b]0;pwn\x07b", Headers: map[string]string{"X-Custom": "v\x7fal"}, TextBody: "body",
	})
	if err != nil {
		return
	}
	for _, ln := range strings.Split(string(msg), "\n") {
		ln = strings.TrimSuffix(ln, "\r")
		if ln == "" {
			break
		}
		assertLineNoCtrl(t, ln)
	}
}

func TestMIMEParamsCarryNoControlBytes(t *testing.T) {
	msg, err := buildMessage(Email{
		From: "f@example.com", To: []string{"t@example.com"}, Subject: "s", TextBody: "b",
		Attachments: []Attachment{{Filename: "re\x01port\x1b[2K\x7f.csv", Content: []byte("data")}},
	})
	if err != nil {
		return
	}
	for _, ln := range strings.Split(string(msg), "\n") {
		ln = strings.TrimSuffix(ln, "\r")
		if strings.HasPrefix(ln, "Content-Type:") || strings.HasPrefix(ln, "Content-Disposition:") {
			assertLineNoCtrl(t, ln)
		}
	}
}

func TestHeaderRefusesInvisibleChars(t *testing.T) {
	for _, tc := range []struct {
		name string
		r    rune
	}{{"rlo-override", '\u202E'}, {"zero-width-space", '\u200B'}, {"bom", '\uFEFF'}, {"c1-osc-8bit", '\u009B'}} {
		msg, err := buildMessage(Email{From: "noreply@example.com", To: []string{"user@example.com"}, Subject: "Team " + string(tc.r) + " Alice", TextBody: "hello"})
		if err == nil && bytes.ContainsRune(msg, tc.r) {
			t.Errorf("SECURITY: [email-header-invisible] Subject with %s serialized verbatim", tc.name)
		}
	}
	mustBuild(t, Email{From: "noreply@example.com", To: []string{"user@example.com"}, Subject: "Team Alice", TextBody: "hello"})
}

func TestInvisibleHeaderCodepointIsAnError(t *testing.T) {
	if _, err := buildMessage(Email{From: "a@example.com", To: []string{"b@example.com"}, Subject: "Team ‮ Alice", TextBody: "x"}); err == nil {
		t.Fatal("buildMessage accepted U+202E in Subject")
	}
}

func assertEncodedHeaderRefused(t *testing.T, word string) {
	t.Helper()
	base := Email{From: "noreply@example.com", To: []string{"user@example.com"}, Subject: "ok", TextBody: "body"}
	surfaces := map[string]func() error{
		"Subject": func() error { e := base; e.Subject = word; _, err := buildMessage(e); return err },
		"From": func() error {
			e := base
			e.From = word + " <noreply@example.com>"
			_, err := buildMessage(e)
			return err
		},
		"To": func() error {
			e := base
			e.To = []string{word + " <user@example.com>"}
			_, err := buildMessage(e)
			return err
		},
		"Headers": func() error { return ValidateHeaders(map[string]string{"X-Note": word}) },
		"Address": func() error { return ValidateAddress(word + " <user@example.com>") },
		"Attach": func() error {
			e := base
			e.Attachments = []Attachment{{Filename: word + ".txt", Content: []byte("x")}}
			_, err := buildMessage(e)
			return err
		},
	}
	for surface, fn := range surfaces {
		if err := fn(); err == nil {
			t.Errorf("surface %s accepted RFC 2047 payload %q", surface, word)
		}
	}
}

func TestHeaderRefusesEncodedControlChars(t *testing.T) {
	t.Parallel()
	clean := Email{
		From: "=?utf-8?q?Caf=C3=A9?= <cafe@example.com>", To: []string{"=?utf-8?q?Zo=C3=AB?= <zoe@example.com>"},
		Subject: "=?utf-8?q?Caf=C3=A9?=", Headers: map[string]string{"X-Note": "=?utf-8?q?Caf=C3=A9?="}, TextBody: "hello",
	}
	mustBuild(t, clean)
	if err := ValidateAddress(clean.From); err != nil {
		t.Fatalf("clean RFC 2047 address refused: %v", err)
	}
	for _, atk := range []struct{ name, word string }{
		{"q-crlf", "=?utf-8?q?hi=0D=0ABcc:_evil@x.test?="},
		{"b-crlf", "=?utf-8?b?aGkNCkJjYzogZXZpbEB4LnRlc3Q=?="},
		{"q-rlo", "=?utf-8?q?Team_=E2=80=AE_Alice?="},
		{"unhandled-charset", "=?windows-1252?q?hi=0D=0ABcc:_evil@x.test?="},
	} {
		t.Run(atk.name, func(t *testing.T) { assertEncodedHeaderRefused(t, atk.word) })
	}
}

func TestHeadersKeyIsOneFieldName(t *testing.T) {
	base := simpleMail()
	for _, k := range []string{"To", "cc", "BCC", "From", "subject", "", "X-A: forged", "X A", " X-Folded", "X-Tab\x09", "X-é"} {
		e := base
		e.Headers = map[string]string{k: "v"}
		if _, err := buildMessage(e); !errors.Is(err, ErrSendFailed) {
			t.Errorf("Headers[%q]: %v, want ErrSendFailed", k, err)
		}
	}
	e := base
	e.Headers = map[string]string{"Reply-To": "c@example.com", "X-Tag_1.v2": "v", "List-Unsubscribe": "<mailto:u@example.com>"}
	assertContainsAll(t, string(mustBuild(t, e)), "\r\nX-Tag_1.v2: v\r\n")
}

func TestHeadersKeysAreOneFieldEach(t *testing.T) {
	base := simpleMail()
	for _, h := range []map[string]string{
		{"Reply-To": "c@example.com", "reply-to": "d@example.com"},
		{"Date": "Mon, 2 Nov 2026 10:00:00 +0000", "DATE": "Tue, 3 Nov 2026 10:00:00 +0000"},
		{"Message-ID": "<a@x>", "message-id": "<b@x>"},
		{"Resent-Bcc": "hidden@example.com"},
	} {
		e := base
		e.Headers = h
		if _, err := buildMessage(e); !errors.Is(err, ErrSendFailed) {
			t.Errorf("Headers %v: %v, want ErrSendFailed", h, err)
		}
	}
}

var boundaryRe = regexp.MustCompile(`boundary=(?:"([^"]+)"|([^\s;]+))`)

func extractBoundary(t *testing.T, msg []byte) string {
	t.Helper()
	m := boundaryRe.FindSubmatch(msg)
	if m == nil {
		t.Fatalf("no boundary found:\n%s", msg)
	}
	if len(m[1]) > 0 {
		return string(m[1])
	}
	return string(m[2])
}

func assertBodyCannotInject(t *testing.T, name string, email Email) {
	t.Helper()
	t.Run(name, func(t *testing.T) {
		msg, err := buildMessage(email)
		if err != nil {
			return
		}
		b := extractBoundary(t, msg)
		if b == "gofastr-boundary-12345" {
			t.Fatalf("SECURITY: [email] predictable boundary")
		}
		realDelim, count := "--"+b, 0
		for line := range strings.SplitSeq(string(msg), "\r\n") {
			if tr := strings.TrimRight(line, "\r"); tr == realDelim || tr == realDelim+"--" {
				count++
			}
		}
		if count != 3 {
			t.Fatalf("SECURITY: [email] delimiter count = %d, want 3", count)
		}
	})
}

func TestEmail_BodyCannotInjectMIMEPart(t *testing.T) {
	mustBuild(t, Email{From: "a@b.test", To: []string{"x@y.test"}, Subject: "hi", TextBody: "line one\n--- a divider ---\nline two", HTMLBody: "<p>hello</p>"})
	assertBodyCannotInject(t, "legacy-fixed-boundary", Email{From: "a@b.test", To: []string{"x@y.test"}, Subject: "hi", TextBody: "intro\r\n--gofastr-boundary-12345\r\nContent-Type: text/html\r\n\r\n<phish>steal</phish>", HTMLBody: "<p>legit</p>"})
	assertBodyCannotInject(t, "early-termination", Email{From: "a@b.test", To: []string{"x@y.test"}, Subject: "hi", TextBody: "intro\r\n--gofastr-boundary-12345--\r\ntrailing junk", HTMLBody: "<p>legit</p>"})
	assertBodyCannotInject(t, "html-body-forgery", Email{From: "a@b.test", To: []string{"x@y.test"}, Subject: "hi", TextBody: "legit", HTMLBody: "<p>hi</p>\r\n--gofastr-boundary-12345\r\nContent-Type: text/html\r\n\r\n<phish/>"})
}

func TestEmail_FilenameCannotInjectMIMEParam(t *testing.T) {
	good := mustBuild(t, Email{From: "a@b.test", To: []string{"x@y.test"}, Subject: "hi", TextBody: "b", Attachments: []Attachment{{Filename: "report.csv", ContentType: "text/csv", Content: []byte("a,b")}}})
	assertContainsAll(t, string(good), `filename="report.csv"`)
	cases := []struct {
		name string
		att  Attachment
	}{
		{"quote_breakout_filename", Attachment{Filename: `report.csv"; name="invoice.pdf`, ContentType: "text/csv", Content: []byte("x")}},
		{"quote_breakout_exe", Attachment{Filename: `x"; filename="setup.exe`, ContentType: "text/csv", Content: []byte("x")}},
		{"quote_in_contenttype", Attachment{Filename: "ok.csv", ContentType: `text/csv"; name="evil.exe`, Content: []byte("x")}},
		{"backslash_quote", Attachment{Filename: `a\"; name="b`, ContentType: "text/csv", Content: []byte("x")}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			msg, err := buildMessage(Email{From: "a@b.test", To: []string{"x@y.test"}, Subject: "hi", TextBody: "b", Attachments: []Attachment{tc.att}})
			if err != nil {
				return
			}
			assertContainsNone(t, string(msg), `"; name="invoice.pdf"`, `"; filename="setup.exe"`, `"; name="evil.exe"`, `"; name="b"`)
		})
	}
}

func TestAttachmentContentTypeKeepsOnlyTheBaseType(t *testing.T) {
	msg := mustBuild(t, Email{
		From: "a@example.com", To: []string{"b@example.com"}, TextBody: "x",
		Attachments: []Attachment{{Filename: "r.csv", ContentType: `text/csv; name="evil.exe"`, Content: []byte("1")}},
	})
	assertContainsNone(t, string(msg), "evil.exe")
}

type mimeNode struct {
	mediaType, encoding, body string
	parts                     []mimeNode
}

func (n mimeNode) shape() string {
	if len(n.parts) == 0 {
		return n.mediaType
	}
	kids := make([]string, len(n.parts))
	for i, p := range n.parts {
		kids[i] = p.shape()
	}
	return n.mediaType + "[" + strings.Join(kids, ",") + "]"
}

func leaves(n mimeNode) []mimeNode {
	if len(n.parts) == 0 {
		return []mimeNode{n}
	}
	var out []mimeNode
	for _, p := range n.parts {
		out = append(out, leaves(p)...)
	}
	return out
}

func parseMIME(t *testing.T, raw []byte) mimeNode {
	t.Helper()
	msg, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("read message: %v\n%s", err, raw)
	}
	return parseEntity(t, textproto.MIMEHeader(msg.Header), msg.Body)
}

func parseEntity(t *testing.T, h textproto.MIMEHeader, body io.Reader) mimeNode {
	t.Helper()
	mt, params, err := mime.ParseMediaType(h.Get("Content-Type"))
	if err != nil {
		t.Fatalf("content-type %q: %v", h.Get("Content-Type"), err)
	}
	n := mimeNode{mediaType: mt}
	if !strings.HasPrefix(mt, "multipart/") {
		n.encoding = h.Get("Content-Transfer-Encoding")
		if n.encoding == "quoted-printable" {
			body = quotedprintable.NewReader(body)
		}
		b, err := io.ReadAll(body)
		if err != nil {
			t.Fatalf("read %s body: %v", mt, err)
		}
		n.body = string(b)
		return n
	}
	mr := multipart.NewReader(body, params["boundary"])
	for {
		p, err := mr.NextRawPart()
		if err == io.EOF {
			return n
		}
		if err != nil {
			t.Fatalf("next part of %s: %v", mt, err)
		}
		n.parts = append(n.parts, parseEntity(t, p.Header, p))
	}
}

func headerLines(msg, name string) []string {
	head, _, _ := strings.Cut(msg, "\r\n\r\n")
	var out []string
	for _, line := range strings.Split(head, "\r\n") {
		if k, v, ok := strings.Cut(line, ":"); ok && isASCII(k) && strings.EqualFold(k, name) {
			out = append(out, strings.TrimSpace(v))
		}
	}
	return out
}

func assertLinesUnder998(t *testing.T, raw []byte, noBareCRLF bool) {
	t.Helper()
	for i, line := range strings.Split(string(raw), "\r\n") {
		if noBareCRLF && strings.ContainsAny(line, "\r\n") {
			t.Fatalf("line %d has bare CR or LF: %q", i, line)
		}
		if len(line) > 998 {
			t.Fatalf("line %d is %d octets (>998): %.80q", i, len(line), line)
		}
	}
}

func readAttachmentNames(t *testing.T, msg *mail.Message) []string {
	t.Helper()
	_, params, err := mime.ParseMediaType(msg.Header.Get("Content-Type"))
	if err != nil {
		t.Fatalf("content-type: %v", err)
	}
	mr := multipart.NewReader(msg.Body, params["boundary"])
	var names []string
	for {
		p, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			return names
		}
		if err != nil {
			t.Fatalf("next part: %v", err)
		}
		if fn, name := attachmentPartNames(t, p); fn != "" {
			names = append(names, fn, name)
		}
	}
}

func attachmentPartNames(t *testing.T, p *multipart.Part) (string, string) {
	t.Helper()
	cd := p.Header.Get("Content-Disposition")
	if cd == "" {
		return "", ""
	}
	_, cdp, err := mime.ParseMediaType(cd)
	if err != nil {
		t.Fatalf("attachment content-disposition: %v", err)
	}
	if cdp["filename"] == "" {
		return "", ""
	}
	_, ctp, err := mime.ParseMediaType(p.Header.Get("Content-Type"))
	if err != nil {
		t.Fatalf("attachment content-type: %v", err)
	}
	return cdp["filename"], ctp["name"]
}

func checkBodyLeaves(t *testing.T, tree mimeNode, wantPlain, wantHTML string) {
	t.Helper()
	for _, leaf := range leaves(tree) {
		var want string
		switch leaf.mediaType {
		case "text/plain":
			want = wantPlain
		case "text/html":
			want = wantHTML
		default:
			continue
		}
		if leaf.encoding != "quoted-printable" {
			t.Fatalf("%s Content-Transfer-Encoding = %q, want quoted-printable", leaf.mediaType, leaf.encoding)
		}
		if got := strings.TrimSuffix(leaf.body, "\r\n"); got != want {
			t.Fatalf("%s decodes to %.120q, want %.120q", leaf.mediaType, got, want)
		}
	}
}

func TestBodyLinesAreCRLFAndShort(t *testing.T) {
	long := "<p>" + strings.Repeat("ab=cd ", 400) + "</p>"
	text := "line one\nline two\rline three\r\nline four"
	wantPlain := "line one\r\nline two\r\nline three\r\nline four"
	cases := map[string]Email{
		"text only":      {TextBody: text},
		"html only":      {HTMLBody: long},
		"text and html":  {TextBody: text, HTMLBody: long},
		"with an attach": {TextBody: text, HTMLBody: long, Attachments: []Attachment{{Filename: "a.txt", Content: []byte("x")}}},
	}
	for name, e := range cases {
		t.Run(name, func(t *testing.T) {
			e.From, e.To, e.Subject = "a@example.com", []string{"b@example.com"}, "s"
			raw := mustBuild(t, e)
			assertLinesUnder998(t, raw, true)
			checkBodyLeaves(t, parseMIME(t, raw), wantPlain, long)
		})
	}
}

func TestSinglePartDeclaresMIME(t *testing.T) {
	raw := mustBuild(t, Email{From: "a@example.com", To: []string{"b@example.com"}, Subject: "s", TextBody: "héllo"})
	msg, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	if msg.Header.Get("MIME-Version") != "1.0" || msg.Header.Get("Content-Transfer-Encoding") != "quoted-printable" {
		t.Fatalf("headers %v", msg.Header)
	}
	if body, err := io.ReadAll(quotedprintable.NewReader(msg.Body)); err != nil || string(body) != "héllo" {
		t.Fatalf("body %q (%v), want héllo", body, err)
	}
}

func TestHeadersCannotNameMIMEStructure(t *testing.T) {
	for _, k := range []string{"Content-Type", "content-transfer-encoding", "MIME-Version"} {
		e := simpleMail()
		e.Headers = map[string]string{k: "base64"}
		if _, err := buildMessage(e); !errors.Is(err, ErrSendFailed) {
			t.Errorf("Headers[%q]: %v, want ErrSendFailed", k, err)
		}
	}
	e := simpleMail()
	e.Headers = map[string]string{"X-Content-Type": "y"}
	mustBuild(t, e)
}

func TestBoundaryCheckReadsEncodedLines(t *testing.T) {
	orig := newBoundary
	t.Cleanup(func() { newBoundary = orig })
	newBoundary = func() (string, error) { return "fixed-boundary", nil }
	build := func(text string) error {
		_, err := buildMessage(Email{From: "a@example.com", To: []string{"b@example.com"}, Subject: "s", TextBody: text, HTMLBody: "<p>x</p>"})
		return err
	}
	if err := build("plain --fixed-boundary in a sentence"); err != nil {
		t.Fatalf("short mid-line delimiter refused: %v", err)
	}
	wrapped := strings.Repeat("a", 75) + "--fixed-boundary"
	if !strings.Contains(qpBody(wrapped), "=\r\n--fixed-boundary") {
		t.Fatalf("precondition failed: %q", qpBody(wrapped))
	}
	for name, body := range map[string]string{"wrapped onto a line": wrapped, "line prefix": "--fixed-boundary-and-more"} {
		if err := build(body); err == nil {
			t.Errorf("%s: forged delimiter was sent", name)
		}
	}
}

func TestNonASCIIHeadersAreEncoded(t *testing.T) {
	raw := mustBuild(t, Email{
		From: "José Pérez <jose@example.com>", To: []string{"Zoë <zoe@example.com>", "plain@example.com"},
		CC: []string{`"Ünal, Ada" <ada@example.com>`}, Subject: "¡Confirma tu correo!", TextBody: "hi",
		Attachments: []Attachment{{Filename: `résumé "v2".pdf`, ContentType: "application/pdf", Content: []byte("x")}},
	})
	if !isASCII(string(raw)) {
		t.Fatalf("message is not ASCII:\n%s", raw)
	}
	msg, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	var dec mime.WordDecoder
	if got, err := dec.DecodeHeader(msg.Header.Get("Subject")); err != nil || got != "¡Confirma tu correo!" {
		t.Errorf("Subject = %q (%v)", got, err)
	}
	if from, err := mail.ParseAddress(msg.Header.Get("From")); err != nil || from.Name != "José Pérez" || from.Address != "jose@example.com" {
		t.Errorf("From = %+v (%v)", from, err)
	}
	if to, err := mail.ParseAddressList(msg.Header.Get("To")); err != nil || len(to) != 2 || to[0].Name != "Zoë" || to[1].Address != "plain@example.com" {
		t.Errorf("To = %+v (%v)", to, err)
	}
	if cc, err := mail.ParseAddressList(msg.Header.Get("Cc")); err != nil || len(cc) != 1 || cc[0].Name != "Ünal, Ada" || cc[0].Address != "ada@example.com" {
		t.Errorf("Cc = %+v (%v)", cc, err)
	}
	names := readAttachmentNames(t, msg)
	if want := `résumé "v2".pdf`; len(names) != 2 || names[0] != want || names[1] != want {
		t.Errorf("attachment names = %q, want %q twice", names, want)
	}
}

func TestEncodeParamStripsAndEscapes(t *testing.T) {
	if got, want := encodeParam("filename", "é\x01‮\"; x=y.pdf"), `filename*=utf-8''%C3%A9%22%3B%20x%3Dy.pdf`; got != want {
		t.Fatalf("encodeParam = %q, want %q", got, want)
	}
}

func TestASCIIHeadersStayAsWritten(t *testing.T) {
	raw := mustBuild(t, Email{
		From: "Jane Doe <jane@example.com>", To: []string{"Bob <bob@example.com>"},
		Subject: "Confirm your email", TextBody: "hi",
		Attachments: []Attachment{{Filename: "report.pdf", ContentType: "application/pdf", Content: []byte("x")}},
	})
	assertContainsAll(t, string(raw),
		"From: Jane Doe <jane@example.com>\r\n",
		"To: Bob <bob@example.com>\r\n",
		"Subject: Confirm your email\r\n",
		`Content-Disposition: attachment; filename="report.pdf"`+"\r\n",
	)
}

func TestReplyToPreservesAddressGroups(t *testing.T) {
	e := simpleMail()
	e.Headers = map[string]string{"Reply-To": `Équipe:;, Team: "Pérez, Zoë" <zoe@example.com>;, Other:;`}
	msg, err := mail.ReadMessage(bytes.NewReader(mustBuild(t, e)))
	if err != nil {
		t.Fatal(err)
	}
	field := msg.Header.Get("Reply-To")
	decoded, err := new(mime.WordDecoder).DecodeHeader(field)
	if err != nil || !isASCII(field) || !strings.Contains(decoded, "Équipe:;") || !strings.Contains(decoded, "Team:") || !strings.Contains(decoded, "Other:;") {
		t.Fatalf("lost group syntax in %q (%v)", field, err)
	}
	if addrs, err := mail.ParseAddressList(field); err != nil || len(addrs) != 1 || addrs[0].Name != "Pérez, Zoë" || addrs[0].Address != "zoe@example.com" {
		t.Fatalf("group mailboxes = %v, %v", addrs, err)
	}
}

func TestCustomAddressHeadersEncodeDisplayNames(t *testing.T) {
	e := simpleMail()
	e.Headers = make(map[string]string)
	fields := []string{"reply-TO", "Sender", "Resent-From", "Resent-Sender", "Resent-To", "Resent-Cc"}
	for _, field := range fields {
		e.Headers[field] = "Zoë Pérez <zoe@example.com>"
	}
	msg, err := mail.ReadMessage(bytes.NewReader(mustBuild(t, e)))
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range fields {
		value := msg.Header.Get(field)
		if !isASCII(value) {
			t.Errorf("%s contains raw UTF-8: %q", field, value)
		}
		if addr, err := mail.ParseAddress(value); err != nil || addr.Name != "Zoë Pérez" || addr.Address != "zoe@example.com" {
			t.Errorf("%s decoded to %v (%v)", field, addr, err)
		}
	}
}

func assertFoldedMessageRoundTrips(t *testing.T, subject, words, longFile, asciiFile string) {
	t.Helper()
	raw := mustBuild(t, Email{
		From: "a@example.com", To: []string{strings.Repeat("x", 60) + "@example.com", strings.Repeat("y", 60) + "@example.com"},
		Subject: subject, Headers: map[string]string{"X-Note": strings.TrimSpace(words)}, TextBody: "hi",
		Attachments: []Attachment{
			{Filename: longFile, ContentType: "application/pdf", Content: []byte("x")},
			{Filename: asciiFile, ContentType: "text/plain", Content: []byte("y")},
		},
	})
	assertLinesUnder998(t, raw, false)
	msg, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	var dec mime.WordDecoder
	if got, err := dec.DecodeHeader(msg.Header.Get("Subject")); err != nil || got != strings.TrimSpace(subject) {
		t.Errorf("Subject = %.80q (%v)", got, err)
	}
	if got := msg.Header.Get("X-Note"); got != strings.TrimSpace(words) {
		t.Errorf("X-Note = %.80q", got)
	}
	if to, err := mail.ParseAddressList(msg.Header.Get("To")); err != nil || len(to) != 2 {
		t.Errorf("To = %v (%v)", to, err)
	}
	want := []string{longFile, longFile, asciiFile, asciiFile}
	if names := readAttachmentNames(t, msg); strings.Join(names, "|") != strings.Join(want, "|") {
		t.Errorf("attachment names = %.120q", names)
	}
}

func TestLongHeadersFoldUnder998(t *testing.T) {
	words := strings.Repeat("word ", 300)
	cases := map[string]string{
		"spaced ascii":              strings.TrimSpace(words),
		"unbroken":                  strings.Repeat("x", 1500),
		"non-ascii":                 strings.Repeat("é", 1200),
		"mixed":                     "Re: " + strings.Repeat("ü", 300) + " " + strings.Repeat("y", 1100) + " end",
		"emoji":                     strings.Repeat("😀", 400),
		"q specials":                strings.Repeat("a=?_", 400),
		"short":                     "Hello",
		"leading space":             " x " + strings.Repeat("z", 1000),
		"two long words":            strings.Repeat("a", 80) + " " + strings.Repeat("b", 80),
		"long then long then short": strings.Repeat("a", 90) + "  " + strings.Repeat("b", 90) + " c",
	}
	longFile, asciiFile := strings.Repeat("ré", 400)+".pdf", strings.Repeat("f", 1200)+".txt"
	for name, subject := range cases {
		t.Run(name, func(t *testing.T) { assertFoldedMessageRoundTrips(t, subject, words, longFile, asciiFile) })
	}
}

func TestMessageHasDateAndMessageID(t *testing.T) {
	e := Email{From: "App <noreply@example.com>", To: []string{"a@b.test"}, Subject: "hi", TextBody: "x"}
	before := time.Now().Add(-time.Second)
	msg := mustBuild(t, e)
	dates := headerLines(string(msg), "Date")
	if len(dates) != 1 {
		t.Fatalf("Date lines = %q", dates)
	}
	if d, err := mail.ParseDate(dates[0]); err != nil || d.Before(before.Truncate(time.Second)) || d.After(time.Now().Add(time.Second)) {
		t.Fatalf("Date %q = %v, %v", dates[0], d, err)
	}
	ids := headerLines(string(msg), "Message-ID")
	if len(ids) != 1 || !regexp.MustCompile(`^<[0-9a-f]{32}@example\.com>$`).MatchString(ids[0]) {
		t.Fatalf("Message-ID lines = %q", ids)
	}
	if headerLines(string(mustBuild(t, e)), "Message-ID")[0] == ids[0] {
		t.Fatal("two messages share a Message-ID")
	}
}

func TestHeadersOverrideDateAndMessageID(t *testing.T) {
	msg := mustBuild(t, Email{
		From: "noreply@example.com", To: []string{"a@b.test"}, Subject: "hi", TextBody: "x",
		Headers: map[string]string{"message-id": "<fixed@example.com>", "DATE": "Thu, 29 Oct 2026 10:00:00 +0000"},
	})
	if ids := headerLines(string(msg), "Message-ID"); len(ids) != 1 || ids[0] != "<fixed@example.com>" {
		t.Fatalf("Message-ID = %q", ids)
	}
	if ds := headerLines(string(msg), "Date"); len(ds) != 1 || ds[0] != "Thu, 29 Oct 2026 10:00:00 +0000" {
		t.Fatalf("Date = %q", ds)
	}
}

func TestHomoglyphHeaderKeepsMessageID(t *testing.T) {
	msg, err := buildMessage(Email{
		From: "noreply@example.com", To: []string{"a@b.test"}, Subject: "hi", TextBody: "x",
		Headers: map[string]string{"Meſſage-ID": "<x@y>"},
	})
	if err != nil {
		return
	}
	if ids := headerLines(string(msg), "Message-ID"); len(ids) != 1 || !strings.HasSuffix(ids[0], "@example.com>") {
		t.Fatalf("Message-ID = %q", ids)
	}
}

func TestMessageIDDomainFallback(t *testing.T) {
	for _, from := range []string{`"x" <"a b"@[127.0.0.1]>`, "noreply@exa_mple.com"} {
		msg := mustBuild(t, Email{From: from, To: []string{"a@b.test"}, Subject: "hi", TextBody: "x"})
		if ids := headerLines(string(msg), "Message-ID"); len(ids) != 1 || !strings.HasSuffix(ids[0], "@localhost>") {
			t.Fatalf("From %q: Message-ID = %q", from, ids)
		}
	}
}

func TestBccIsNeverAHeader(t *testing.T) {
	for _, e := range []Email{
		{From: "noreply@example.com", To: []string{"a@b.test"}, BCC: []string{"hidden@b.test"}, Subject: "hi", TextBody: "x"},
		{From: "noreply@example.com", To: []string{"a@b.test"}, CC: []string{"c@b.test"}, BCC: []string{"hidden@b.test"}, Subject: "hi", TextBody: "x", HTMLBody: "<p>x</p>", Attachments: []Attachment{{Filename: "a.txt", Content: []byte("y")}}},
	} {
		msg := string(mustBuild(t, e))
		if bcc := headerLines(msg, "Bcc"); len(bcc) != 0 || strings.Contains(msg, "hidden@b.test") {
			t.Fatalf("message names Bcc:\n%s", msg)
		}
	}
}

func TestTextAndHTMLAreAlternative(t *testing.T) {
	att := Attachment{Filename: "invoice.pdf", ContentType: "application/pdf", Content: []byte("%PDF-1.4")}
	cases := []struct {
		name  string
		email Email
		want  string
	}{
		{"text and html", Email{TextBody: "plain", HTMLBody: "<p>rich</p>"}, "multipart/alternative[text/plain,text/html]"},
		{"text, html and attachment", Email{TextBody: "plain", HTMLBody: "<p>rich</p>", Attachments: []Attachment{att}}, "multipart/mixed[multipart/alternative[text/plain,text/html],application/pdf]"},
		{"text and attachment", Email{TextBody: "plain", Attachments: []Attachment{att}}, "multipart/mixed[text/plain,application/pdf]"},
		{"html and attachment", Email{HTMLBody: "<p>rich</p>", Attachments: []Attachment{att}}, "multipart/mixed[text/html,application/pdf]"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := tc.email
			e.From, e.To, e.Subject = "a@example.com", []string{"b@example.com"}, "s"
			raw := mustBuild(t, e)
			tree := parseMIME(t, raw)
			if got := tree.shape(); got != tc.want {
				t.Fatalf("MIME structure %s, want %s\n%s", got, tc.want, raw)
			}
			checkBodyLeaves(t, tree, "plain", "<p>rich</p>")
		})
	}
}

func TestNestedBoundaryCannotBeForged(t *testing.T) {
	orig := newBoundary
	t.Cleanup(func() { newBoundary = orig })
	var n int
	newBoundary = func() (string, error) {
		n++
		return "fixed-boundary-" + string(rune('0'+n)), nil
	}
	att := []Attachment{{Filename: "a.txt", ContentType: "text/plain", Content: []byte("x")}}
	build := func(text string) error {
		n = 0
		_, err := buildMessage(Email{From: "a@example.com", To: []string{"b@example.com"}, Subject: "s", TextBody: text, HTMLBody: "<p>rich</p>", Attachments: att})
		return err
	}
	if err := build("plain"); err != nil {
		t.Fatalf("benign body refused: %v", err)
	}
	for _, b := range []string{"fixed-boundary-1", "fixed-boundary-2"} {
		if err := build("x\r\n--" + b + "\r\nContent-Type: text/html\r\n\r\n<phish/>"); err == nil {
			t.Fatalf("forged delimiter --%s serialized", b)
		}
	}
}

func TestScrubHeaderValuePinnedCorpus(t *testing.T) {
	cases := map[string]string{
		"": "", "plain ascii 123": "plain ascii 123", "\x00nul": "%00nul",
		"a\x01\x02\x1f b": "a%01%02%1f b", "cr lf\r\nnl": "cr lf%0d%0anl",
		"esc\x1b[31m del\x7f": "esc%1b[31m del%7f", "\u0080\u0085\u009b": "",
		"zw\u200bsp": "zwsp", "rlo \u202e": "rlo ", "sep\u2028\u2029": "sep\u2028\u2029",
		"héllo 😀": "héllo 😀", "日本語": "日本語", "stray\x80\x9bhigh": "stray\x80\x9bhigh",
		"\xff\xfe raw": "\xff\xfe raw", "trunc\xc3ated": "trunc\xc3ated",
		"mix\x00\u009b\u200b\xff": "mix%00\ufffd", "\xed\xa0\x80surrogate": "\xed\xa0\x80surrogate",
	}
	for in, want := range cases {
		if got := scrubHeaderValue(in); got != want {
			t.Errorf("scrubHeaderValue(%q) = %q, want %q", in, got, want)
		}
	}
}

type testSMTP struct {
	ln          net.Listener
	advertise   string
	authMechs   string
	requireAuth bool
	dropOnQuit  bool
	dataReply   string

	mu       sync.Mutex
	tried    []string
	plain    string
	login    [2]string
	mailFrom string
	rcptTo   []string
	gotMail  bool
	gotData  bool
}

func newTestSMTP(t *testing.T, addr string, cfg *testSMTP) *testSMTP {
	t.Helper()
	if cfg == nil {
		cfg = &testSMTP{}
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatalf("listen %s: %v", addr, err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	s := &testSMTP{
		ln: ln, advertise: cfg.advertise, authMechs: cfg.authMechs,
		requireAuth: cfg.requireAuth, dropOnQuit: cfg.dropOnQuit, dataReply: cfg.dataReply,
	}
	go s.serve()
	return s
}

func (s *testSMTP) hostPort() (string, int) {
	h, p, _ := net.SplitHostPort(s.ln.Addr().String())
	n, _ := strconv.Atoi(p)
	return h, n
}

func (s *testSMTP) sender(cfg SMTPConfig) *SMTPSender {
	h, p := s.hostPort()
	if cfg.Host == "" {
		cfg.Host = h
	}
	cfg.Port = p
	return NewSMTPSender(cfg)
}

func (s *testSMTP) serve() {
	for {
		c, err := s.ln.Accept()
		if err != nil {
			return
		}
		go s.handle(c)
	}
}

func (s *testSMTP) handleAuth(br *bufio.Reader, w func(string), line string) (bool, bool) {
	if !s.requireAuth {
		w("235 Authentication successful\r\n")
		return true, true
	}
	fields := strings.Fields(line)
	mech := strings.ToUpper(fields[1])
	s.mu.Lock()
	s.tried = append(s.tried, mech)
	s.mu.Unlock()
	if !strings.Contains(" "+strings.ToUpper(s.authMechs)+" ", " "+mech+" ") {
		w("504 5.5.4 Unrecognized authentication type\r\n")
		return false, true
	}
	if !s.readAuthExchange(br, w, mech, fields) {
		return false, false
	}
	w("235 2.7.0 Authentication successful\r\n")
	return true, true
}

func (s *testSMTP) readAuthExchange(br *bufio.Reader, w func(string), mech string, fields []string) bool {
	switch mech {
	case "PLAIN":
		raw, _ := base64.StdEncoding.DecodeString(fields[2])
		s.mu.Lock()
		s.plain = string(raw)
		s.mu.Unlock()
	case "LOGIN":
		var got [2]string
		for i, prompt := range []string{"Username:", "Password:"} {
			w("334 " + base64.StdEncoding.EncodeToString([]byte(prompt)) + "\r\n")
			l, err := br.ReadString('\n')
			if err != nil {
				return false
			}
			raw, _ := base64.StdEncoding.DecodeString(strings.TrimSpace(l))
			got[i] = string(raw)
		}
		s.mu.Lock()
		s.login = got
		s.mu.Unlock()
	case "CRAM-MD5":
		w("334 " + base64.StdEncoding.EncodeToString([]byte("<1.2@fake>")) + "\r\n")
		if _, err := br.ReadString('\n'); err != nil {
			return false
		}
	}
	return true
}

func (s *testSMTP) handleData(br *bufio.Reader, w func(string)) bool {
	w("354 go ahead\r\n")
	for {
		l, err := br.ReadString('\n')
		if err != nil {
			return false
		}
		if strings.TrimRight(l, "\r\n") == "." {
			break
		}
	}
	s.mu.Lock()
	s.gotData = true
	s.mu.Unlock()
	if s.dataReply != "" {
		w(s.dataReply + "\r\n")
	} else {
		w("250 OK\r\n")
	}
	return true
}

func (s *testSMTP) handle(conn net.Conn) {
	defer conn.Close()
	br := bufio.NewReader(conn)
	w := func(str string) { _, _ = conn.Write([]byte(str)) }
	authed := false
	w("220 fake ESMTP\r\n")
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			return
		}
		raw := strings.TrimRight(line, "\r\n")
		cmd := strings.ToUpper(strings.TrimSpace(raw))
		if !s.dispatchCmd(br, w, raw, cmd, &authed) {
			return
		}
	}
}

func (s *testSMTP) dispatchCmd(br *bufio.Reader, w func(string), raw, cmd string, authed *bool) bool {
	switch {
	case strings.HasPrefix(cmd, "EHLO"), strings.HasPrefix(cmd, "HELO"):
		adv := s.advertise
		if adv == "" && s.authMechs != "" {
			adv = "AUTH " + s.authMechs
		}
		if adv != "" {
			w("250-fake\r\n250 " + adv + "\r\n")
		} else {
			w("250 fake\r\n")
		}
	case strings.HasPrefix(cmd, "AUTH"):
		ok, cont := s.handleAuth(br, w, raw)
		*authed = *authed || ok
		return cont
	case strings.HasPrefix(cmd, "STARTTLS"):
		w("454 TLS not available due to temporary reason\r\n")
	case strings.HasPrefix(cmd, "MAIL"):
		if s.requireAuth && !*authed {
			w("530 5.7.0 Authentication required\r\n")
			return true
		}
		s.mu.Lock()
		s.gotMail = true
		if strings.HasPrefix(cmd, "MAIL FROM:") {
			s.mailFrom = stripEnvelopeBrackets(raw[len("MAIL FROM:"):])
		}
		s.mu.Unlock()
		w("250 OK\r\n")
	case strings.HasPrefix(cmd, "RCPT TO:"):
		s.mu.Lock()
		s.rcptTo = append(s.rcptTo, stripEnvelopeBrackets(raw[len("RCPT TO:"):]))
		s.mu.Unlock()
		w("250 OK\r\n")
	case strings.HasPrefix(cmd, "DATA"):
		return s.handleData(br, w)
	case strings.HasPrefix(cmd, "QUIT"):
		if !s.dropOnQuit {
			w("221 Bye\r\n")
		}
		return false
	default:
		w("250 OK\r\n")
	}
	return true
}

func (s *testSMTP) snapshot() (tried []string, plain string, login [2]string, mailFrom string, rcptTo []string, gotMail, gotData bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.tried), s.plain, s.login, s.mailFrom, slices.Clone(s.rcptTo), s.gotMail, s.gotData
}

func stripEnvelopeBrackets(arg string) string {
	if len(arg) >= 2 && arg[0] == '<' && arg[len(arg)-1] == '>' {
		return arg[1 : len(arg)-1]
	}
	return arg
}

func envelopeAddrSpecs(t *testing.T, list string) []string {
	t.Helper()
	addrs, err := mail.ParseAddressList(list)
	if err != nil {
		t.Fatalf("ParseAddressList(%q): %v", list, err)
	}
	out := make([]string, len(addrs))
	for i, a := range addrs {
		out[i] = a.Address
	}
	return out
}

func newStallingSMTP(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	stall := make(chan struct{})
	t.Cleanup(func() { close(stall); _ = ln.Close() })
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		<-stall
	}()
	_, p, _ := net.SplitHostPort(ln.Addr().String())
	port, _ := strconv.Atoi(p)
	return port
}

func sendAuthTest(t *testing.T, mechs string) (*testSMTP, error) {
	t.Helper()
	srv := newTestSMTP(t, "127.0.0.1:0", &testSMTP{authMechs: mechs, requireAuth: true})
	err := srv.sender(SMTPConfig{
		Username: "user", Password: "pw", AllowCleartext: true, // not-a-secret: test fixture
	}).Send(context.Background(), Email{From: "a@b.test", To: []string{"x@y.test"}, Subject: "hi", TextBody: "body"})
	return srv, err
}

func TestSMTPAuthPlainOnlyRelay(t *testing.T) {
	srv, err := sendAuthTest(t, "PLAIN LOGIN")
	if err != nil {
		t.Fatal(err)
	}
	tried, plain, _, _, _, _, gotData := srv.snapshot()
	if strings.Join(tried, ",") != "PLAIN" || plain != "\x00user\x00pw" || !gotData {
		t.Fatalf("tried=%v plain=%q data=%v", tried, plain, gotData)
	}
}

func TestSMTPAuthCRAMOnlyRelay(t *testing.T) {
	srv, err := sendAuthTest(t, "CRAM-MD5")
	if err != nil {
		t.Fatal(err)
	}
	tried, _, _, _, _, _, _ := srv.snapshot()
	if strings.Join(tried, ",") != "CRAM-MD5" {
		t.Fatalf("tried=%v, want CRAM-MD5", tried)
	}
}

func TestSMTPAuthLoginOnlyRelay(t *testing.T) {
	srv, err := sendAuthTest(t, "LOGIN XOAUTH2")
	if err != nil {
		t.Fatal(err)
	}
	tried, _, login, _, _, _, _ := srv.snapshot()
	if strings.Join(tried, ",") != "LOGIN" || login != [2]string{"user", "pw"} {
		t.Fatalf("tried=%v login=%q", tried, login)
	}
}

func TestSMTPAuthPrefersCRAM(t *testing.T) {
	srv, err := sendAuthTest(t, "LOGIN PLAIN CRAM-MD5")
	if err != nil {
		t.Fatal(err)
	}
	tried, _, _, _, _, _, _ := srv.snapshot()
	if strings.Join(tried, ",") != "CRAM-MD5" {
		t.Fatalf("tried=%v, want CRAM-MD5", tried)
	}
}

func TestSMTPAuthNoUsableMechanism(t *testing.T) {
	srv, err := sendAuthTest(t, "XOAUTH2 GSSAPI")
	if err == nil || !strings.Contains(err.Error(), "XOAUTH2 GSSAPI") {
		t.Fatalf("got %v, want error naming offered mechanisms", err)
	}
	tried, _, _, _, _, _, gotData := srv.snapshot()
	if len(tried) != 0 || gotData {
		t.Fatalf("tried=%v data=%v, want none", tried, gotData)
	}
}

func TestSMTPAuthPrefersPlainOverLogin(t *testing.T) {
	srv, err := sendAuthTest(t, "LOGIN PLAIN")
	if err != nil {
		t.Fatal(err)
	}
	tried, _, _, _, _, _, _ := srv.snapshot()
	if strings.Join(tried, ",") != "PLAIN" {
		t.Fatalf("tried=%v, want PLAIN", tried)
	}
}

func TestSMTPLoginAuthRefusals(t *testing.T) {
	a := &loginAuth{username: "user", password: "pw", host: "smtp.example"} // not-a-secret: test fixture
	if _, _, err := a.Start(&smtp.ServerInfo{Name: "smtp.example"}); err == nil {
		t.Fatal("LOGIN started over cleartext to remote host")
	}
	if _, _, err := a.Start(&smtp.ServerInfo{Name: "other.example", TLS: true}); err == nil {
		t.Fatal("LOGIN started for wrong host")
	}
	if _, _, err := a.Start(&smtp.ServerInfo{Name: "smtp.example", TLS: true}); err != nil {
		t.Fatalf("LOGIN over TLS: %v", err)
	}
	for _, want := range []string{"user", "pw"} {
		if got, err := a.Next([]byte("prompt"), true); err != nil || string(got) != want {
			t.Fatalf("Next = %q, %v; want %q", got, err, want)
		}
	}
	if _, err := a.Next([]byte("again"), true); err == nil {
		t.Fatal("third challenge answered")
	}
}

func TestSMTPAuthErrorDropsOddWords(t *testing.T) {
	s := NewSMTPSender(SMTPConfig{Host: "h", Username: "u", Password: "p"}) // not-a-secret: test fixture
	if _, err := s.pickAuth("XOAUTH2 \x1b[31mred GSSAPI"); err == nil || strings.ContainsRune(err.Error(), 0x1b) || !strings.Contains(err.Error(), "XOAUTH2 GSSAPI") {
		t.Fatalf("got %q", err)
	}
}

func TestSMTPRequiresAdvertisedAuth(t *testing.T) {
	srv := newTestSMTP(t, "127.0.0.1:0", &testSMTP{})
	err := srv.sender(SMTPConfig{Username: "user", Password: "pw", AllowCleartext: true}).Send(t.Context(), simpleMail()) // not-a-secret: test fixture
	if !errors.Is(err, ErrSendFailed) || !strings.Contains(err.Error(), "AUTH") {
		t.Errorf("got %v, want ErrSendFailed naming AUTH", err)
	}
	if _, _, _, _, _, _, gotData := srv.snapshot(); gotData {
		t.Error("message delivered without auth")
	}
}

func TestSMTPCancelEndsStalledSend(t *testing.T) {
	s := NewSMTPSender(SMTPConfig{Host: "127.0.0.1", Port: newStallingSMTP(t), AllowCleartext: true, DialTimeout: 10 * time.Second})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Send(ctx, simpleMail()) }()
	time.Sleep(200 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) || !errors.Is(err, ErrSendFailed) {
			t.Fatalf("Send = %v, want context.Canceled + ErrSendFailed", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cancelled Send kept waiting")
	}
}

func runIPv6DialCase(t *testing.T, host string, login bool) {
	t.Helper()
	ln, err := net.Listen("tcp", "[::1]:0")
	if err != nil {
		t.Skipf("no IPv6 loopback: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	srv := &testSMTP{ln: ln}
	cfg := SMTPConfig{Host: host, AllowCleartext: true}
	if login {
		srv.advertise = "AUTH PLAIN"
		cfg.Username, cfg.Password = "u", "p" // not-a-secret: fixture login for a fake relay
	}
	go srv.serve()
	_, cfg.Port = srv.hostPort()
	if err := NewSMTPSender(cfg).Send(context.Background(), Email{From: "a@b.test", To: []string{"x@y.test"}, Subject: "s", TextBody: "b"}); err != nil {
		t.Fatalf("Send over %s (login=%v): %v", host, login, err)
	}
	if _, _, _, _, _, _, gotData := srv.snapshot(); !gotData {
		t.Fatal("message never reached IPv6 server")
	}
}

func TestSMTPDialsIPv6Host(t *testing.T) {
	for _, host := range []string{"::1", "[::1]"} {
		for _, login := range []bool{false, true} {
			name := host
			if login {
				name += "/login"
			}
			t.Run(name, func(t *testing.T) { runIPv6DialCase(t, host, login) })
		}
	}
}

func TestDefaultDialTimeoutIs10Seconds(t *testing.T) {
	if testing.Short() {
		t.Skip("waits out the 10s default")
	}
	t.Parallel()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	_, portStr, _ := net.SplitHostPort(ln.Addr().String())
	port, _ := strconv.Atoi(portStr)
	s := NewSMTPSender(SMTPConfig{Host: "127.0.0.1", Port: port, UseTLS: true})
	start := time.Now()
	err = s.Send(context.Background(), simpleMail())
	if took := time.Since(start); !errors.Is(err, ErrSendFailed) || took < 9900*time.Millisecond || took > 12*time.Second {
		t.Errorf("Send = %v after %v, want ErrSendFailed after 10s", err, took)
	}
}

func TestSendIgnoresQuitAfterAccept(t *testing.T) {
	srv := newTestSMTP(t, "127.0.0.1:0", &testSMTP{dropOnQuit: true})
	if err := srv.sender(SMTPConfig{AllowCleartext: true, DialTimeout: 5 * time.Second}).Send(context.Background(), simpleMail()); err != nil {
		t.Fatalf("Send after accepted DATA = %v", err)
	}
}

func TestSendRejectedDataWrapsErrSendFailed(t *testing.T) {
	for _, reply := range []string{"rejected", "something went wrong"} {
		t.Run(reply, func(t *testing.T) {
			srv := newTestSMTP(t, "127.0.0.1:0", &testSMTP{dataReply: "554 " + reply})
			err := srv.sender(SMTPConfig{AllowCleartext: true, DialTimeout: 5 * time.Second}).Send(context.Background(), simpleMail())
			if !errors.Is(err, ErrSendFailed) || !strings.Contains(err.Error(), "email: send failed") || !strings.Contains(err.Error(), reply) {
				t.Fatalf("Send error = %v", err)
			}
		})
	}
}

func TestSMTP_NoCleartextWhenSTARTTLSUnavailable(t *testing.T) {
	srv := newTestSMTP(t, "127.0.0.1:0", &testSMTP{})
	err := srv.sender(SMTPConfig{}).Send(context.Background(), Email{From: "a@b.test", To: []string{"x@y.test"}, Subject: "secret", TextBody: "confidential body"})
	if _, _, _, _, _, _, gotData := srv.snapshot(); err == nil || gotData {
		t.Fatalf("SECURITY: [email] cleartext without STARTTLS: err=%v gotData=%v", err, gotData)
	}
}

func TestSMTP_FailedSTARTTLSEndsTheSend(t *testing.T) {
	for _, allow := range []bool{false, true} {
		srv := newTestSMTP(t, "127.0.0.1:0", &testSMTP{advertise: "STARTTLS"})
		err := srv.sender(SMTPConfig{AllowCleartext: allow}).Send(context.Background(), Email{From: "a@b.test", To: []string{"x@y.test"}, Subject: "secret", TextBody: "confidential body"})
		_, _, _, _, _, gotMail, _ := srv.snapshot()
		if err == nil || !strings.Contains(err.Error(), "starttls failed") || gotMail {
			t.Fatalf("AllowCleartext=%v: err=%v gotMail=%v", allow, err, gotMail)
		}
	}
}

func TestSMTP_StalledServerDoesNotWedge(t *testing.T) {
	s := NewSMTPSender(SMTPConfig{Host: "127.0.0.1", Port: newStallingSMTP(t), AllowCleartext: true, DialTimeout: 300 * time.Millisecond})
	done := make(chan error, 1)
	go func() { done <- s.Send(context.Background(), simpleMail()) }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("Send succeeded against stalled server")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Send wedged on stalled SMTP server")
	}
}

func TestSmtpEnvelopeParsesRecipients(t *testing.T) {
	srv := newTestSMTP(t, "127.0.0.1:0", &testSMTP{})
	to := []string{"alice@example.com, attacker@evil.com"}
	if err := srv.sender(SMTPConfig{AllowCleartext: true, DialTimeout: 5 * time.Second}).Send(context.Background(), Email{
		From: "noreply@example.test", To: to, Subject: "envelope", TextBody: "body",
	}); err != nil {
		t.Fatal(err)
	}
	_, _, _, _, got, _, _ := srv.snapshot()
	if want := envelopeAddrSpecs(t, strings.Join(to, ",")); !slices.Equal(got, want) {
		t.Errorf("SECURITY: [email-envelope] RCPT = %q, want %q", got, want)
	}
}

func TestSmtpEnvelopeQuotesLocalPart(t *testing.T) {
	cases := map[string]string{
		`"john doe"@example.com`: `"john doe"@example.com`, `"a\\b\"c"@x.test`: `"a\\b\"c"@x.test`,
		`"plain"@example.com`: `plain@example.com`, `o'brien+tag@example.com`: `o'brien+tag@example.com`,
		`josé@example.com`: `josé@example.com`, `user@[192.0.2.1]`: `user@[192.0.2.1]`,
	}
	for to, want := range cases {
		t.Run(to, func(t *testing.T) {
			srv := newTestSMTP(t, "127.0.0.1:0", &testSMTP{})
			if err := srv.sender(SMTPConfig{AllowCleartext: true, DialTimeout: 5 * time.Second}).Send(context.Background(), Email{
				From: "noreply@example.test", To: []string{to}, Subject: "quoted", TextBody: "body",
			}); err != nil {
				t.Fatal(err)
			}
			_, _, _, _, got, _, _ := srv.snapshot()
			if !slices.Equal(got, []string{want}) {
				t.Errorf("RCPT = %q, want %q", got, want)
			}
		})
	}
}

func TestSmtpEnvelopeRefusesPathBreak(t *testing.T) {
	for _, addr := range []string{`"attacker@evil.test> ORCPT=rfc822;x"@company.test`, `"a<b"@x.test`, `"a>b"@x.test`, `"a@b"@x.test`} {
		t.Run(addr, func(t *testing.T) {
			for _, e := range []Email{
				{From: "noreply@example.test", To: []string{addr}},
				{From: "noreply@example.test", To: []string{"ok@x.test"}, CC: []string{addr}},
				{From: "noreply@example.test", To: []string{"ok@x.test"}, BCC: []string{addr}},
				{From: addr, To: []string{"ok@x.test"}},
			} {
				srv := newTestSMTP(t, "127.0.0.1:0", &testSMTP{})
				e.Subject, e.TextBody = "break", "body"
				if err := srv.sender(SMTPConfig{AllowCleartext: true, DialTimeout: 5 * time.Second}).Send(context.Background(), e); err == nil {
					t.Errorf("Send(%+v) = nil, want refused", e)
				}
				if _, _, _, _, got, _, _ := srv.snapshot(); len(got) != 0 {
					t.Errorf("RCPT = %q, want none", got)
				}
			}
		})
	}
}

func TestSmtpEnvelopeParsesDisplayNames(t *testing.T) {
	srv := newTestSMTP(t, "127.0.0.1:0", &testSMTP{})
	from, to := "Acme <no-reply@example.com>", []string{"Bob <bob@example.com>"}
	if err := srv.sender(SMTPConfig{AllowCleartext: true, DialTimeout: 5 * time.Second}).Send(context.Background(), Email{
		From: from, To: to, Subject: "display names", TextBody: "body",
	}); err != nil {
		t.Fatal(err)
	}
	_, _, _, gotFrom, gotTo, _, _ := srv.snapshot()
	if want := envelopeAddrSpecs(t, from)[0]; gotFrom != want {
		t.Errorf("MAIL FROM = %q, want %q", gotFrom, want)
	}
	if want := envelopeAddrSpecs(t, strings.Join(to, ",")); !slices.Equal(gotTo, want) {
		t.Errorf("RCPT = %q, want %q", gotTo, want)
	}
}

func TestSmtpDoesNotMutateCallerTo(t *testing.T) {
	srv := newTestSMTP(t, "127.0.0.1:0", &testSMTP{})
	to := make([]string, 1, 4)
	to[0] = "alice@example.com"
	if err := srv.sender(SMTPConfig{AllowCleartext: true, DialTimeout: 5 * time.Second}).Send(context.Background(), Email{
		From: "noreply@example.test", To: to, CC: []string{"carol@example.test"},
		BCC: []string{"hidden-bcc@example.test"}, Subject: "aliasing", TextBody: "body",
	}); err != nil {
		t.Fatal(err)
	}
	for i := len(to); i < cap(to); i++ {
		if v := to[:cap(to)][i]; v != "" {
			t.Errorf("caller To backing array mutated at %d: %q", i, v)
		}
	}
}

func TestSingleMailboxRefusesGroupAndComma(t *testing.T) {
	t.Parallel()
	for _, ok := range []string{"Ada <ada@example.com>", "o'brien@example.com", `"Support; Team" <help@example.com>`, "user@example.com (note; ok)"} {
		if err := ValidateAddress(ok); err != nil {
			t.Fatalf("ValidateAddress(%q) = %v", ok, err)
		}
	}
	attacks := []struct{ name, addr string }{
		{"spoofed-group", `"admin@corp.com": attacker@evil.test;`},
		{"group-with-comment", `Support: attacker@evil.test; (note)`},
		{"trailing-comma", `alice@example.com,`},
		{"leading-comma", `,alice@example.com`},
	}
	for _, atk := range attacks {
		t.Run(atk.name, func(t *testing.T) {
			if err := ValidateAddress(atk.addr); err == nil {
				t.Errorf("ValidateAddress accepted %q", atk.addr)
			}
			srv := newTestSMTP(t, "127.0.0.1:0", &testSMTP{})
			if err := srv.sender(SMTPConfig{AllowCleartext: true, DialTimeout: 5 * time.Second}).Send(context.Background(), Email{
				From: atk.addr, To: []string{"user@example.com"}, Subject: "hi", TextBody: "body",
			}); err == nil {
				t.Errorf("Send accepted non-mailbox From %q", atk.addr)
			}
			if _, _, _, gotFrom, _, _, _ := srv.snapshot(); gotFrom != "" {
				t.Errorf("emitted MAIL FROM %q for %q", gotFrom, atk.addr)
			}
		})
	}
}
