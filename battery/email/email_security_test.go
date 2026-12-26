package email

import (
	"bytes"
	"errors"
	"regexp"
	"strings"
	"testing"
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
		Headers:  map[string]string{"X-Reset-Link": "https://app.test/reset?token=" + secret, "X-Note": "a\x1b[2Jb", "X-\x1bKey": "v"},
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
			"\nhttps://app.test/cb#access_token=" + secrets[8] + "\nhttps://app.test/docs?page=2",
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
