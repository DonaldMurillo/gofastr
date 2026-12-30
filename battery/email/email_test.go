package email

//gofastr:test-reads agents.md

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

func simpleMail() Email {
	return Email{From: "a@example.com", To: []string{"b@example.com"}, Subject: "s", TextBody: "hi"}
}

func mustBuild(t *testing.T, e Email) []byte {
	t.Helper()
	msg, err := buildMessage(e)
	if err != nil {
		t.Fatalf("buildMessage: %v", err)
	}
	return msg
}

func sendLog(t *testing.T, e Email) string {
	t.Helper()
	var buf bytes.Buffer
	if err := NewLogSender(&buf).Send(context.Background(), e); err != nil {
		t.Fatalf("LogSender.Send: %v", err)
	}
	return buf.String()
}

func assertContainsAll(t *testing.T, got string, wants ...string) {
	t.Helper()
	for _, w := range wants {
		if !strings.Contains(got, w) {
			t.Errorf("missing %q in:\n%s", w, got)
		}
	}
}

func assertContainsNone(t *testing.T, got string, bads ...string) {
	t.Helper()
	for _, b := range bads {
		if strings.Contains(got, b) {
			t.Errorf("unexpected %q in:\n%s", b, got)
		}
	}
}

func TestLogSenderDefault(t *testing.T) {
	sender := NewLogSender()
	if sender == nil || sender.w != os.Stdout {
		t.Fatalf("NewLogSender() = %#v, want os.Stdout writer", sender)
	}
}

func TestLogSenderCustomWriter(t *testing.T) {
	out := sendLog(t, Email{
		From: "sender@example.com", To: []string{"alice@example.com"},
		Subject: "Test Log", TextBody: "Hello from log sender",
	})
	assertContainsAll(t, out, "sender@example.com", "alice@example.com", "Test Log", "Hello from log sender")
}

func TestLogSenderHTMLBody(t *testing.T) {
	out := sendLog(t, Email{
		From: "sender@example.com", To: []string{"alice@example.com"},
		Subject: "HTML Test", HTMLBody: "<h1>Hello HTML</h1>",
	})
	assertContainsAll(t, out, "<h1>Hello HTML</h1>")
}

func TestLogSenderWithAttachments(t *testing.T) {
	out := sendLog(t, Email{
		From: "sender@example.com", To: []string{"alice@example.com"}, Subject: "With Attachment",
		Attachments: []Attachment{{Filename: "doc.pdf", Content: []byte("PDF content here"), ContentType: "application/pdf"}},
	})
	assertContainsAll(t, out, "doc.pdf", "application/pdf")
}

func TestLogSenderWithCCandBCC(t *testing.T) {
	out := sendLog(t, Email{
		From: "sender@example.com", To: []string{"alice@example.com"},
		CC: []string{"cc1@example.com", "cc2@example.com"}, BCC: []string{"bcc@example.com"},
		Subject: "CC and BCC",
	})
	assertContainsAll(t, out, "cc1@example.com")
	assertContainsNone(t, out, "bcc@example.com")
}

func TestTemplateExecution(t *testing.T) {
	email, err := Execute(Template{
		Subject:  "Welcome, {{.Name}}!",
		TextBody: "Hello {{.Name}},\nYour account is ready.",
		HTMLBody: "<h1>Welcome, {{.Name}}!</h1><p>Your account is ready.</p>",
	}, map[string]any{"Name": "Alice"})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if email.Subject != "Welcome, Alice!" {
		t.Errorf("subject = %q", email.Subject)
	}
	assertContainsAll(t, email.TextBody, "Hello Alice,")
	assertContainsAll(t, email.HTMLBody, "<h1>Welcome, Alice!</h1>")
}

func TestTemplateExecutionMultipleVariables(t *testing.T) {
	email, err := Execute(Template{
		Subject:  "Order #{{.OrderID}} confirmed",
		TextBody: "Hi {{.Name}}, your order of ${{.Amount}} is confirmed.",
		HTMLBody: "<p>Hi {{.Name}}, your order of ${{.Amount}} is confirmed.</p>",
	}, map[string]any{"Name": "Bob", "OrderID": "12345", "Amount": "49.99"})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if email.Subject != "Order #12345 confirmed" {
		t.Errorf("subject = %q", email.Subject)
	}
	assertContainsAll(t, email.TextBody, "Hi Bob,", "$49.99")
}

func TestTemplateExecutionSingleBody(t *testing.T) {
	cases := []struct {
		name               string
		tmpl               Template
		data               map[string]any
		wantText, wantHTML string
	}{
		{"TextOnly", Template{Subject: "Hello {{.Name}}", TextBody: "Text only body for {{.Name}}."}, map[string]any{"Name": "Charlie"}, "Text only body for Charlie.", ""},
		{"HTMLOnly", Template{Subject: "HTML Only", HTMLBody: "<p>Hello {{.Name}}</p>"}, map[string]any{"Name": "Dave"}, "", "<p>Hello Dave</p>"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			email, err := Execute(tc.tmpl, tc.data)
			if err != nil {
				t.Fatalf("Execute: %v", err)
			}
			if email.TextBody != tc.wantText || email.HTMLBody != tc.wantHTML {
				t.Errorf("got (%q, %q), want (%q, %q)", email.TextBody, email.HTMLBody, tc.wantText, tc.wantHTML)
			}
		})
	}
}

func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestLoadFromDir(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"welcome.txt":  "Subject: Welcome!\nHello {{.Name}}, welcome aboard!",
		"welcome.html": "<h1>Welcome!</h1><p>Hello {{.Name}}, welcome aboard!</p>",
	})
	templates, err := LoadFromDir(dir)
	if err != nil || len(templates) != 1 {
		t.Fatalf("LoadFromDir = %v, %v", templates, err)
	}
	tmpl, ok := templates["welcome"]
	if !ok || tmpl.Subject != "Welcome!" {
		t.Fatalf("welcome = %+v (ok=%v)", tmpl, ok)
	}
	assertContainsAll(t, tmpl.TextBody, "Hello {{.Name}}")
	assertContainsAll(t, tmpl.HTMLBody, "<h1>Welcome!</h1>")
}

func TestLoadFromDirWithSubjectFile(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"reset.subject": "Password Reset",
		"reset.txt":     "Click here to reset: {{.URL}}",
	})
	templates, err := LoadFromDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if tmpl, ok := templates["reset"]; !ok || tmpl.Subject != "Password Reset" {
		t.Fatalf("reset = %+v (ok=%v)", tmpl, ok)
	}
}

func TestLoadFromDirEmpty(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"README.md": "x"})
	if err := os.Mkdir(filepath.Join(dir, "sub.txt"), 0o700); err != nil {
		t.Fatal(err)
	}
	got, err := LoadFromDir(dir)
	if err == nil || got != nil || !strings.Contains(err.Error(), "no templates found in "+dir) {
		t.Fatalf("LoadFromDir(empty) = %v, %v", got, err)
	}
}

func TestLoadFromDirNonexistent(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "missing")
	got, err := LoadFromDir(dir)
	if err == nil || got != nil || !errors.Is(err, fs.ErrNotExist) || !strings.Contains(err.Error(), dir) {
		t.Fatalf("LoadFromDir(missing) = %v, %v", got, err)
	}
}

func TestLoadFromDirHTMLOnly(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"promo.html": "Subject: HTML Only\n<p>Hello {{.Name}}</p>"})
	templates, err := LoadFromDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	tmpl, ok := templates["promo"]
	if !ok || tmpl.TextBody != "" || !strings.Contains(tmpl.HTMLBody, "<p>Hello {{.Name}}</p>") {
		t.Fatalf("promo = %+v (ok=%v)", tmpl, ok)
	}
}

func TestLoadFromFSCRLFSubject(t *testing.T) {
	templates, err := LoadFromFS(fstest.MapFS{
		"welcome.txt":  {Data: []byte("Subject: Welcome {{.Name}}\r\nHello {{.Name}},\r\nwelcome aboard.\r\n")},
		"receipt.html": {Data: []byte("Subject: Your receipt\r\n<p>Thanks</p>\r\n")},
	})
	if err != nil {
		t.Fatal(err)
	}
	welcome := templates["welcome"]
	if welcome.Subject != "Welcome {{.Name}}" || welcome.TextBody != "Hello {{.Name}},\r\nwelcome aboard.\r\n" || templates["receipt"].Subject != "Your receipt" {
		t.Fatalf("templates = %+v", templates)
	}
	email, err := Execute(welcome, map[string]any{"Name": "Ada"})
	if err != nil {
		t.Fatal(err)
	}
	email.From, email.To = "a@example.com", []string{"b@example.com"}
	mustBuild(t, email)
}

func TestLoadPairedTemplateSubjects(t *testing.T) {
	cases := []struct {
		name, text, html, subject string
		want                      Template
	}{
		{"text subject wins", "Subject: Text subject\nplain body", "Subject: HTML subject\n<p>HTML body</p>", "",
			Template{Subject: "Text subject", TextBody: "plain body", HTMLBody: "<p>HTML body</p>"}},
		{"subject file wins with CRLF", "Subject: Text subject\r\nplain body\r\n", "Subject: HTML subject\r\n<p>HTML body</p>\r\n", " File subject\r\n",
			Template{Subject: "File subject", TextBody: "plain body\r\n", HTMLBody: "<p>HTML body</p>\r\n"}},
		{"fall back to HTML subject", "Subject: \nplain body", "Subject: HTML subject\r\n<p>HTML body</p>\r\n", "",
			Template{Subject: "HTML subject", TextBody: "plain body", HTMLBody: "<p>HTML body</p>\r\n"}},
		{"HTML without a leading subject is unchanged", "Subject: Text subject\nplain body", "\r\nSubject: HTML content\r\n<p>HTML body</p>\r\n", "",
			Template{Subject: "Text subject", TextBody: "plain body", HTMLBody: "\r\nSubject: HTML content\r\n<p>HTML body</p>\r\n"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			files := fstest.MapFS{"welcome.txt": {Data: []byte(tc.text)}, "welcome.html": {Data: []byte(tc.html)}}
			if tc.subject != "" {
				files["welcome.subject"] = &fstest.MapFile{Data: []byte(tc.subject)}
			}
			check := func(t *testing.T, templates map[string]Template, err error) {
				t.Helper()
				if err != nil || templates["welcome"] != tc.want {
					t.Fatalf("got %#v (%v), want %#v", templates["welcome"], err, tc.want)
				}
			}
			t.Run("dir", func(t *testing.T) {
				dir := t.TempDir()
				if err := os.CopyFS(dir, files); err != nil {
					t.Fatal(err)
				}
				tmpls, err := LoadFromDir(dir)
				check(t, tmpls, err)
			})
			t.Run("fs", func(t *testing.T) {
				tmpls, err := LoadFromFS(files)
				check(t, tmpls, err)
			})
		})
	}
}

func TestLoadFromFSUTF8BOM(t *testing.T) {
	templates, err := LoadFromFS(fstest.MapFS{
		"welcome.txt":  {Data: []byte("\ufeffSubject: Welcome\nHello\n")},
		"welcome.html": {Data: []byte("\ufeff<p>Hello</p>")},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := templates["welcome"]; got.Subject != "Welcome" || got.TextBody != "Hello\n" || got.HTMLBody != "<p>Hello</p>" {
		t.Fatalf("template = %+v", got)
	}
}

func TestSMTPConfigValidation(t *testing.T) {
	tests := []struct {
		name    string
		config  SMTPConfig
		wantErr bool
	}{
		{"valid config", SMTPConfig{Host: "smtp.example.com", Port: 587, Username: "user@example.com", Password: "password"}, false}, // not-a-secret: dummy SMTP fixture
		{"missing host", SMTPConfig{Port: 587, Username: "user@example.com", Password: "password"}, true},                            // not-a-secret: dummy SMTP fixture
		{"port zero", SMTPConfig{Host: "smtp.example.com", Port: 0}, true},
		{"port too large", SMTPConfig{Host: "smtp.example.com", Port: 70000}, true},
		{"valid with TLS", SMTPConfig{Host: "smtp.gmail.com", Port: 465, UseTLS: true}, false},
		{"valid without auth", SMTPConfig{Host: "localhost", Port: 1025}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.config.Validate(); (err != nil) != tt.wantErr {
				t.Errorf("Validate() = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func TestSMTPConfigAddr(t *testing.T) {
	if got := (SMTPConfig{Host: "smtp.example.com", Port: 587}).addr(); got != "smtp.example.com:587" {
		t.Errorf("addr() = %q", got)
	}
}

func TestSMTPSenderNew(t *testing.T) {
	sender := NewSMTPSender(SMTPConfig{Host: "smtp.example.com", Port: 587})
	if sender == nil || sender.config.Host != "smtp.example.com" {
		t.Fatalf("sender = %#v", sender)
	}
}

func TestSMTPSenderNoRecipients(t *testing.T) {
	sender := NewSMTPSender(SMTPConfig{Host: "localhost", Port: 1025})
	err := sender.Send(context.Background(), Email{From: "sender@example.com", Subject: "No recipients"})
	if err == nil || !strings.Contains(err.Error(), "at least one recipient") {
		t.Errorf("Send = %v, want recipient error", err)
	}
}

func TestAttachmentEncoding(t *testing.T) {
	wire := string(mustBuild(t, Email{
		From: "sender@example.com", To: []string{"alice@example.com"}, Subject: "Test Attachments", TextBody: "See attached.",
		Attachments: []Attachment{{Filename: "hello.txt", Content: []byte("Hello, World!"), ContentType: "text/plain"}},
	}))
	assertContainsAll(t, wire, base64.StdEncoding.EncodeToString([]byte("Hello, World!")), `name="hello.txt"`, "text/plain", "Content-Transfer-Encoding: base64")
}

func TestBuildMessageSimple(t *testing.T) {
	wire := string(mustBuild(t, Email{From: "sender@example.com", To: []string{"alice@example.com"}, Subject: "Simple", TextBody: "Just text."}))
	assertContainsAll(t, wire, "From: sender@example.com", "To: alice@example.com", "Subject: Simple", "Just text.")
	t.Run("minimal", func(t *testing.T) {
		wire := string(mustBuild(t, Email{From: "sender@example.com", To: []string{"alice@example.com"}, Subject: "Minimal"}))
		assertContainsAll(t, wire, "From: sender@example.com", "To: alice@example.com", "Subject: Minimal")
		assertContainsNone(t, wire, "\r\nCc:", "\r\nBcc:", "multipart/", "Content-Disposition:")
	})
}

func TestBuildMessageWithCC(t *testing.T) {
	wire := string(mustBuild(t, Email{From: "sender@example.com", To: []string{"alice@example.com"}, CC: []string{"bob@example.com"}, Subject: "With CC"}))
	assertContainsAll(t, wire, "Cc: bob@example.com")
}

func TestBuildMessageCustomHeaders(t *testing.T) {
	wire := string(mustBuild(t, Email{
		From: "sender@example.com", To: []string{"alice@example.com"}, Subject: "Custom Headers",
		Headers: map[string]string{"X-Mailer": "GoFastr", "X-Priority": "1"},
	}))
	assertContainsAll(t, wire, "X-Mailer: GoFastr", "X-Priority: 1")
}

func TestBuildMessageMultipart(t *testing.T) {
	wire := string(mustBuild(t, Email{
		From: "sender@example.com", To: []string{"alice@example.com"}, Subject: "Multipart",
		TextBody: "Plain text version.", HTMLBody: "<p>HTML version.</p>",
	}))
	assertContainsAll(t, wire, "Content-Type: multipart/alternative;", "Plain text version.", "<p>HTML version.</p>")
	assertContainsNone(t, wire, "multipart/mixed")
	t.Run("populated", func(t *testing.T) {
		wire := string(mustBuild(t, Email{
			From: "sender@example.com", To: []string{"alice@example.com", "bob@example.com"},
			CC: []string{"cc@example.com"}, BCC: []string{"bcc@example.com"},
			Subject: "Test Subject", TextBody: "Hello, World!", HTMLBody: "<h1>Hello, World!</h1>",
			Attachments: []Attachment{{Filename: "test.txt", Content: []byte("test content"), ContentType: "text/plain"}},
			Headers:     map[string]string{"X-Custom": "value"},
		}))
		assertContainsAll(t, wire,
			"From: sender@example.com", "To: alice@example.com, bob@example.com",
			"Cc: cc@example.com", "Subject: Test Subject", "X-Custom: value",
			"multipart/mixed", "multipart/alternative", "\r\nHello, World!\r\n", "<h1>Hello, World!</h1>",
			`Content-Disposition: attachment; filename="test.txt"`,
			base64.StdEncoding.EncodeToString([]byte("test content")),
		)
		assertContainsNone(t, wire, "bcc@example.com")
	})
}

func TestSMTPAgentExampleCompiles(t *testing.T) {
	document, err := os.ReadFile("agents.md")
	if err != nil {
		t.Fatal(err)
	}
	_, section, ok1 := strings.Cut(string(document), "**Shape (prod, SMTP):**")
	_, section, ok2 := strings.Cut(section, "```go\n")
	snippet, _, ok3 := strings.Cut(section, "```")
	if !ok1 || !ok2 || !ok3 {
		t.Fatal("SMTP example missing or malformed in agents.md")
	}
	source := "package sample\nimport \"github.com/DonaldMurillo/gofastr/battery/email\"\nfunc sample(u, p string) {\n" + snippet + "\n_ = s\n}\n"
	filename := filepath.Join(t.TempDir(), "sample_test.go")
	if err := os.WriteFile(filename, []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	if output, err := exec.CommandContext(t.Context(), "go", "test", "-run", "^$", filename).CombinedOutput(); err != nil {
		t.Fatalf("SMTP example does not compile: %v\n%s", err, output)
	}
}

var (
	_ Sender = (*SMTPSender)(nil)
	_ Sender = (*LogSender)(nil)
)

func TestExecuteNamesTheBodyThatFailed(t *testing.T) {
	data := map[string]any{"Items": []string{"one"}}
	for want, tmpl := range map[string]Template{
		"email: render subject: ":   {Subject: "Hi {{", TextBody: "ok"},
		"email: render text body: ": {Subject: "Hi", TextBody: "{{index .Items 5}}"},
		"email: render html body: ": {Subject: "Hi", TextBody: "ok", HTMLBody: "<p>{{.Items | nosuchfunc}}</p>"},
	} {
		if got, err := Execute(tmpl, data); err == nil || !strings.HasPrefix(err.Error(), want) || got.Subject != "" || got.TextBody != "" {
			t.Errorf("Execute = %+v, %v; want %q", got, err, want)
		}
	}
}

func TestAttachmentBase64IsWrappedAt76Columns(t *testing.T) {
	content := bytes.Repeat([]byte("gofastr!"), 20)
	var log bytes.Buffer
	mail := simpleMail()
	mail.Attachments = []Attachment{{Filename: "blob.bin", Content: content}}
	if err := NewLogSender(&log).Send(context.Background(), mail); err != nil || !strings.Contains(log.String(), "  - blob.bin (application/octet-stream, 160 bytes)\n") {
		t.Fatalf("log of an untyped attachment: %v\n%s", err, log.String())
	}
	encoded := base64.StdEncoding.EncodeToString(content)
	wrapped := insertLineBreaks(encoded, 76)
	if !bytes.Contains(mustBuild(t, mail), []byte(wrapped+"\r\n")) || strings.ReplaceAll(wrapped, "\r\n", "") != encoded {
		t.Fatalf("message does not carry the wrapped attachment:\n%s", wrapped)
	}
	for _, line := range strings.Split(wrapped, "\r\n") {
		if len(line) > 76 || line == "" {
			t.Fatalf("wrapped line of %d octets", len(line))
		}
	}
	if got := insertLineBreaks("abcdef", 3); got != "abc\r\ndef" || insertLineBreaks("abc", 3) != "abc" {
		t.Fatalf("insertLineBreaks = %q", got)
	}
}

func TestAddressHelpersKeepGroupsAndRefuseControlBytes(t *testing.T) {
	for in, want := range map[string]string{
		"a@example.com":                               "a@example.com",
		"Zoë <z@example.com>, b@example.com":          "=?utf-8?q?Zo=C3=AB?= <z@example.com>, <b@example.com>",
		"Équipe: Zoë <z@example.com>, b@example.com;": "=?utf-8?b?w4lxdWlwZQ==?=: =?utf-8?q?Zo=C3=AB?= <z@example.com>, <b@example.com>;",
		`"Équipe \"A\"": a@example.com;`:              `=?utf-8?b?w4lxdWlwZSAiQSI=?=: <a@example.com>;`,
		"Zoë <not an address":                         "Zoë <not an address",
		"Team: Zoë (a, b; c) <z@example.com>;":        "Team: =?utf-8?q?Zo=C3=AB?= <z@example.com>;",
	} {
		if got := encodeAddrHeader(in); got != want {
			t.Errorf("encodeAddrHeader(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestEnvelopeAddressesRefuseControlBytes(t *testing.T) {
	if (SMTPConfig{Host: "[::1]"}).hostname() != "::1" || (SMTPConfig{Host: "mail.example.com"}).hostname() != "mail.example.com" {
		t.Error("hostname does not strip IPv6 brackets only")
	}
	for name, err := range map[string]error{
		"sender":     func() error { _, err := scrubSingleMailbox("From", "a\x01@example.com"); return err }(),
		"recipients": func() error { _, err := scrubEnvelopeAddrs("To", "a@example.com,\x7fb@example.com"); return err }(),
	} {
		if err == nil || !strings.Contains(err.Error(), "contains illegal control byte 0x") {
			t.Errorf("%s with a control byte: %v", name, err)
		}
	}
	for raw, want := range map[string]string{"not an address": "is not a valid address", "a@example.com": ""} {
		specs, err := scrubEnvelopeAddrs("To", raw)
		if (err == nil) != (want == "") || err != nil && !strings.Contains(err.Error(), want) || err == nil && (len(specs) != 1 || specs[0] != raw) {
			t.Errorf("scrubEnvelopeAddrs(%q) = %v, %v", raw, specs, err)
		}
	}
}
