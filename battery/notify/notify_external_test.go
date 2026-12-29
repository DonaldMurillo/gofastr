package notify_test

import (
	"bytes"
	"context"
	"errors"
	"html/template"
	"log"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/email"
	"github.com/DonaldMurillo/gofastr/battery/notify"
)

func TestBadAttachmentsPreventSend(t *testing.T) {
	for _, value := range []any{"report.pdf", []string{"report.pdf"}, nil} {
		sender := &captureSender{}
		ch := notify.NewEmailChannel(sender, "from@example.com")
		err := ch.Send(context.Background(), notify.Notification{To: notify.Recipient{Email: "to@example.com"}}, notify.Rendered{Subject: "hello", Extra: map[string]any{"attachments": value}})
		if !errors.Is(err, notify.ErrInvalidAttachments) {
			t.Errorf("%T attachments: error %v", value, err)
		}
		if len(sender.last.To) > 0 {
			t.Error("invalid attachment request sent email")
		}
	}
}

func TestEmailChannelCarriesAttachments(t *testing.T) {
	attachments := []email.Attachment{
		{Filename: "report.csv", Content: []byte("a,b\n1,2"), ContentType: "text/csv"},
		{Filename: "photo.png", Content: []byte{1, 2, 3}, ContentType: "image/png"},
	}
	sender := &captureSender{}
	ch := notify.NewEmailChannel(sender, "from@example.com")
	err := ch.Send(context.Background(), notify.Notification{To: notify.Recipient{Email: "to@example.com"}}, notify.Rendered{Extra: map[string]any{"attachments": attachments}})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(sender.last.Attachments, attachments) {
		t.Fatalf("attachments = %#v, want %#v", sender.last.Attachments, attachments)
	}
}

func TestNilAttachmentSliceIsAccepted(t *testing.T) {
	sender := &captureSender{}
	ch := notify.NewEmailChannel(sender, "from@example.com")
	err := ch.Send(context.Background(), notify.Notification{To: notify.Recipient{Email: "to@example.com"}}, notify.Rendered{Extra: map[string]any{"attachments": []email.Attachment(nil)}})
	if err != nil || len(sender.last.To) != 1 {
		t.Fatalf("typed nil attachments: %v, email %#v", err, sender.last)
	}
}

// The email channel accepts every address the SMTP battery sends to:
// an apostrophe is legal in a local part (o'brien@example.com) and a
// From may carry a display name. The channel's own list of refused
// characters dropped both before the sender saw them. It still refuses
// anything that is not exactly one mailbox.
func TestEmailChannelAcceptsSMTPAddresses(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ to, from string }{
		{"o'brien@example.com", "from@example.com"},
		{"Ada O'Neil <ada@example.com>", "App <noreply@example.com>"},
		{"first.last+tag@example.com", `"Support Team" <help@example.com>`},
	} {
		sender := &captureSender{}
		ch := notify.NewEmailChannel(sender, c.from)
		err := ch.Send(context.Background(), notify.Notification{To: notify.Recipient{Email: c.to}}, notify.Rendered{Subject: "hi"})
		if err != nil {
			t.Errorf("to %q from %q: %v", c.to, c.from, err)
			continue
		}
		if len(sender.last.To) != 1 || sender.last.To[0] != c.to || sender.last.From != c.from {
			t.Errorf("sender got to=%q from=%q", sender.last.To, sender.last.From)
		}
	}
	for _, to := range []string{"a@example.com, b@example.com", "no-at-sign", `"a>b"@example.com`, ""} {
		sender := &captureSender{}
		ch := notify.NewEmailChannel(sender, "from@example.com")
		err := ch.Send(context.Background(), notify.Notification{To: notify.Recipient{Email: to}}, notify.Rendered{Subject: "hi"})
		if to == "" {
			continue // no recipient: the channel skips the send
		}
		if !errors.Is(err, notify.ErrUnsafeRecipient) || len(sender.last.To) != 0 {
			t.Errorf("to %q: err = %v, sender got %q; want ErrUnsafeRecipient and no send", to, err, sender.last.To)
		}
	}
}

// Pins that the development log channel never writes a live credential URL
// from a rendered notification into the log, found by the 2026-09-04
// red-probe round; fixed by passing LoggerChannel's subject and text body
// through email.RedactBody — the same helper battery/email's LogSender uses
// (TestLogSender_DoesNotExposeLiveResetLinks/text_body), not a forked copy
// of the patterns.
// Family: F15 Secret lifecycle (credential URLs in logs via the dev log channel)
// Property: a development log channel never writes a live credential URL from
// a rendered notification body into the log — the same contract
// battery/email's LogSender pins.
// Surfaces: notify.go::LoggerChannel.Send — the bundled log channel, routed
// unconditionally by DefaultRouter ("log"/"inapp" always apply). It writes
// the rendered Subject and TextBody through email.RedactBody.

// TestLoggerChannelRedactsCredentialURLs renders a reset-style notification
// through the LoggerChannel and asserts the live token never reaches the log.
func TestLoggerChannelRedactsCredentialURLs(t *testing.T) {
	var buf bytes.Buffer
	logger := log.New(&buf, "", 0)

	tmpl := notify.NewMapTemplater()
	tmpl.Set("password.reset", "log", notify.Template{
		Subject:  "Reset your password",
		TextBody: "Visit {{url}} to choose a new password.",
	})
	n := notify.New(
		notify.WithTemplater(tmpl),
		notify.WithChannel(notify.NewLoggerChannel(logger)),
	)

	const liveToken = "live-secret-token-9f8e7d" // not-a-secret: test fixture, never a live credential
	resetURL := "https://app.example.com/auth/reset-password?token=" + liveToken
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := n.Send(ctx, notify.Notification{
		Type: "password.reset",
		To:   notify.Recipient{UserID: "u-1"},
		Data: map[string]any{"url": resetURL},
	}); err != nil {
		t.Fatalf("Send: %v", err)
	}

	out := buf.String()
	if strings.Contains(out, liveToken) || strings.Contains(out, "/reset-password?token=") {
		t.Errorf("SECURITY: [notify-log] LoggerChannel wrote a live credential URL into the log "+
			"(output: %q): battery/email's LogSender redacts exactly this shape "+
			"(TestLogSender_DoesNotExposeLiveResetLinks/text_body, battery/email/log.go RedactBody); "+
			"notify's bundled log channel must not be the one sink in the flow that leaks it", out)
	}
}

type panicPayloadChannel struct{ payload any }

func (p panicPayloadChannel) Name() string { return "log" }
func (p panicPayloadChannel) Send(context.Context, notify.Notification, notify.Rendered) error {
	panic(p.payload)
}

type panicPayloadTemplater struct{ payload any }

func (p panicPayloadTemplater) Render(context.Context, string, string, map[string]any) (notify.Rendered, error) {
	panic(p.payload)
}

type panicPayloadSender struct{ payload any }

func (p panicPayloadSender) Send(context.Context, email.Email) error { panic(p.payload) }

// TestNotifyLogsAndPanicsScrubbed pins that LoggerChannel scrubs Notification.Type
// and every recover() boundary in battery/notify scrubs panic payloads through
// textsafe.Recovered.
func TestNotifyLogsAndPanicsScrubbed(t *testing.T) {
	t.Run("logger_type_scrubbed", func(t *testing.T) {
		var buf bytes.Buffer
		ch := notify.NewLoggerChannel(log.New(&buf, "", 0))
		_ = ch.Send(context.Background(), notify.Notification{
			Type: "login\n[notify] type=admin\x1b]0;pwned\x07\u202e",
			To:   notify.Recipient{UserID: "u1"},
		}, notify.Rendered{Subject: "hi", TextBody: "ok"})
		out := strings.TrimSuffix(buf.String(), "\n")
		if strings.ContainsAny(out, "\r\n\x1b\x07") || strings.ContainsRune(out, '\u202e') {
			t.Errorf("LoggerChannel wrote raw control/newline/bidi from Notification.Type: %q", out)
		}
	})
	t.Run("panics_scrubbed_all_sites", assertNotifyPanicsScrubbed)
}

func assertNotifyPanicsScrubbed(t *testing.T) {
	poison := "boom\r\nforged\x1b]0;pwned\x07\u202e"
	pre := map[string]any{"_rendered": notify.Rendered{Subject: "s"}}
	msg := notify.Notification{Type: "t", To: notify.Recipient{Email: "a@example.com"}, Data: pre}
	cases := map[string]struct {
		n   *notify.Notifier
		msg notify.Notification
	}{
		"router": {notify.New(notify.WithChannel(notify.NewLoggerChannel(nil)), notify.WithRouter(func(string, notify.Recipient, []string) []string {
			panic(poison)
		})), msg},
		"templater": {notify.New(notify.WithChannel(notify.NewLoggerChannel(nil)), notify.WithTemplater(panicPayloadTemplater{poison})),
			notify.Notification{Type: "t"}},
		"channel":  {notify.New(notify.WithChannel(panicPayloadChannel{poison})), msg},
		"sender":   {notify.New(notify.WithChannel(notify.NewEmailChannel(panicPayloadSender{poison}, "from@example.com"))), msg},
		"callback": {notify.New(notify.WithChannel(panicPayloadChannel{"x"}), notify.WithErrorCallback(func(string, notify.Notification, error) { panic(poison) })), msg},
	}
	for name, tc := range cases {
		err := tc.n.Send(context.Background(), tc.msg)
		if err == nil {
			t.Fatalf("%s: expected error", name)
		}
		got := err.Error()
		if strings.ContainsAny(got, "\r\n\x1b\x07") || strings.ContainsRune(got, '\u202e') {
			t.Errorf("%s: recovered panic leaked raw control/bidi bytes: %q", name, got)
		}
	}
}

// captureSender records whether Send ran and the last email it received.
type captureSender struct {
	called bool
	last   email.Email
	err    error
}

func (c *captureSender) Send(_ context.Context, e email.Email) error {
	c.called = true
	c.last = e
	return c.err
}

// TestEmailChannel_RejectsCRLFRecipient verifies CR/LF/NUL in the
// recipient address is rejected before reaching the SMTP layer.
func TestEmailChannel_RejectsCRLFRecipient(t *testing.T) {
	t.Parallel()
	for _, addr := range []string{
		"alice\r\nBcc: attacker@evil.com",
		"alice@example.com\nX-Injected: 1",
		"alice@example.com\x00",
	} {
		sender := &captureSender{}
		ch := notify.NewEmailChannel(sender, "from@example.com")
		err := ch.Send(context.Background(), notify.Notification{To: notify.Recipient{Email: addr}}, notify.Rendered{})
		if !errors.Is(err, notify.ErrUnsafeRecipient) {
			t.Errorf("SECURITY: [notify-email] address %q: err = %v; want ErrUnsafeRecipient", addr, err)
		}
		if sender.last.Subject != "" || len(sender.last.To) != 0 {
			t.Errorf("SECURITY: [notify-email] sender invoked despite unsafe address %q", addr)
		}
	}
}

// TestEmailChannel_RejectsHTMLInAddress catches obvious XSS-shaped
// addresses early. An RFC 5321 address never contains `<` or `>`.
func TestEmailChannel_RejectsHTMLInAddress(t *testing.T) {
	t.Parallel()
	for _, addr := range []string{
		"<script>alert('xss')</script>@evil.com",
		"bob<img src=x>@example.com",
	} {
		sender := &captureSender{}
		ch := notify.NewEmailChannel(sender, "from@example.com")
		err := ch.Send(context.Background(), notify.Notification{To: notify.Recipient{Email: addr}}, notify.Rendered{})
		if !errors.Is(err, notify.ErrUnsafeRecipient) {
			t.Errorf("SECURITY: [notify-email] address %q: err = %v; want ErrUnsafeRecipient", addr, err)
		}
	}
}

// TestMapTemplater_StripCRLFFromSubject verifies that a CR/LF/NUL slipped
// in via a {{placeholder}} value is removed from the rendered Subject,
// downstream transports treat Subject as a header.
func TestMapTemplater_StripCRLFFromSubject(t *testing.T) {
	t.Parallel()
	tpl := notify.NewMapTemplater()
	tpl.Set("welcome", "email", notify.Template{
		Subject:  "Hello {{name}}",
		TextBody: "body",
	})
	r, err := tpl.Render(context.Background(), "welcome", "email", map[string]any{
		"name": "alice\r\nBcc: attacker@evil.com",
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.ContainsAny(r.Subject, "\r\n\x00") {
		t.Errorf("SECURITY: [notify-template] Subject still contains CR/LF/NUL: %q", r.Subject)
	}
}

// TestMapTemplater_CapsInterpolatedOutput verifies the per-render output
// cap prevents a giant {{placeholder}} from producing an unbounded string.
func TestMapTemplater_CapsInterpolatedOutput(t *testing.T) {
	t.Parallel()
	tpl := notify.NewMapTemplater()
	tpl.Set("x", "email", notify.Template{TextBody: "{{big}}"})
	r, err := tpl.Render(context.Background(), "x", "email", map[string]any{
		"big": strings.Repeat("a", 10*1024*1024), // 10 MiB
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.TextBody) > notify.MaxInterpolatedOutputBytes {
		t.Errorf("SECURITY: [notify-template] interpolated TextBody = %d bytes, want <= %d", len(r.TextBody), notify.MaxInterpolatedOutputBytes)
	}
}

// The rendered Extra.headers map is the one place notification data can
// smuggle custom headers into an outgoing email, so every shape that
// could forge the envelope, the MIME structure or the header display is
// refused before the sender is invoked. The checks cover SMTP custom
// header validation and notify's reserved reply-routing fields.
func TestEmailChannel_RejectsUnsafeRenderedHeaders(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		header map[string]string
	}{
		{
			name:   "crlf_header_name",
			header: map[string]string{"X-Trace\r\nBcc: attacker@example.com": "1"},
		},
		{
			name:   "crlf_header_value",
			header: map[string]string{"X-Trace": "ok\r\nBcc: attacker@example.com"},
		},
		{
			name:   "reserved_bcc_override",
			header: map[string]string{"Bcc": "attacker@example.com"},
		},
		{
			name:   "reserved_content_type_override",
			header: map[string]string{"Content-Type": "multipart/alternative; boundary=evil"},
		},
		{
			name:   "reserved_from_override",
			header: map[string]string{"From": "ceo@company.example"},
		},
		{
			name:   "reserved_reply_to_override",
			header: map[string]string{"Reply-To": "attacker@example.com"},
		},
		{
			name:   "reserved_sender_override",
			header: map[string]string{"sender": "ceo@company.example"},
		},
		{
			name:   "esc_header_value",
			header: map[string]string{"X-Trace": "total:\x1b]0;pwned\x07"},
		},
		{
			name:   "bidi_header_value",
			header: map[string]string{"X-Trace": "user\u202Eadmin.com"},
		},
		{
			name:   "reserved_resent_bcc_override",
			header: map[string]string{"Resent-Bcc": "attacker@example.com"},
		},
		{
			name:   "empty_header_name",
			header: map[string]string{"": "custom"},
		},
		{
			name:   "space_in_header_name",
			header: map[string]string{" X-Trace": "custom"},
		},
		{
			name:   "non_ascii_header_name",
			header: map[string]string{"X-Café": "custom"},
		},
		{
			name:   "duplicate_header_name",
			header: map[string]string{"X-Trace": "first", "x-trace": "second"},
		},
		{
			name:   "unfoldable_header_value",
			header: map[string]string{"X-Trace": strings.Repeat("x", 998)},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assertEmailExtraRejected(t, map[string]any{"headers": tc.header})
		})
	}
}

// The email sender writes the transfer encoding of each body part, so
// a rendered copy is refused with the other structure headers.
func TestEmailChannel_RejectsTransferEncodingOverride(t *testing.T) {
	t.Parallel()
	assertEmailExtraRejected(t, map[string]any{"headers": map[string]string{"Content-Transfer-Encoding": "base64"}})
}

func TestEmailChannel_RejectsRenderedFromOverride(t *testing.T) {
	t.Parallel()
	assertEmailExtraRejected(t, map[string]any{"from": "ceo@company.example"})
}

func assertEmailExtraRejected(t *testing.T, extra map[string]any) {
	t.Helper()
	sender := &captureSender{}
	ch := notify.NewEmailChannel(sender, "from@example.com")
	err := ch.Send(context.Background(), notify.Notification{
		To: notify.Recipient{Email: "alice@example.com"},
	}, notify.Rendered{Subject: "hi", TextBody: "body", Extra: extra})
	if !errors.Is(err, notify.ErrUnsafeHeader) {
		t.Errorf("rendered Extra: err = %v, want ErrUnsafeHeader", err)
	}
	if sender.called {
		t.Error("sender invoked despite unsafe rendered Extra")
	}
}

// Pins HTML-body escaping at the interpolation sink, found by the
// 2026-09-04 red-probe round (html_body_red_test.go); fixed by rendering
// MapTemplater's HTMLBody through html/template's escaper (the
// battery/email.Execute posture), with html/template.HTML as the
// explicit per-value trust marker.
//
// Property: a user-controlled value interpolated into an HTML email
// body is escaped before the body reaches the sender — no layer in the
// pipeline may hand raw attacker bytes to the HTML body sink.
// Surfaces: notify.go::MapTemplater.Render (interpolate on HTMLBody)
// feeding notify.go::EmailChannel.Send (Rendered.HTMLBody →
// email.Email.HTMLBody). The package's own doc example interpolates
// {{name}}, and Data values are routinely user-controlled.
func TestMapTemplaterEscapesHTMLBody(t *testing.T) {
	tmpl := notify.NewMapTemplater()
	tmpl.Set("welcome", "email", notify.Template{
		Subject:  "Welcome",
		TextBody: "Hi {{name}}",
		HTMLBody: "<p>Welcome, {{name}}!</p>",
	})

	r, err := tmpl.Render(context.Background(), "welcome", "email",
		map[string]any{"name": `<script>alert("pwned")</script>`})
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	if strings.Contains(r.HTMLBody, "<script>") {
		t.Errorf("SECURITY: [notify-html] MapTemplater interpolated a user-controlled value into "+
			"HTMLBody unescaped (rendered %q): EmailChannel hands this straight to the SMTP HTML part, "+
			"and battery/email.Execute autoescapes the same shape — the escaping obligation fell "+
			"between the two batteries.", r.HTMLBody)
	}
	// The escaped body must still CARRY the value (escaped, not dropped).
	if !strings.Contains(r.HTMLBody, "alert(") {
		t.Errorf("escaped HTMLBody lost the value entirely: %q", r.HTMLBody)
	}
	// TextBody is plain text: unchanged, raw bytes are fine there.
	if r.TextBody != "Hi <script>alert(\"pwned\")</script>" {
		t.Errorf("TextBody should stay payload bytes, got %q", r.TextBody)
	}

	// End to end through the channel: the email that reaches the SMTP
	// layer must not contain live markup from the value.
	sender := &captureSender{}
	ch := notify.NewEmailChannel(sender, "no-reply@example.com")
	if err := ch.Send(context.Background(),
		notify.Notification{To: notify.Recipient{Email: "alice@example.com"}}, r); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if strings.Contains(sender.last.HTMLBody, "<script>") {
		t.Errorf("SECURITY: [notify-html] live <script> markup reached the SMTP HTML body: %q",
			sender.last.HTMLBody)
	}
}

// TestMapTemplaterTrustedHTMLMarker pins the escape hatch: a value the
// HOST generated (markup, not user input) is passed through verbatim
// when typed html/template.HTML — the documented opt-out.
func TestMapTemplaterTrustedHTMLMarker(t *testing.T) {
	tmpl := notify.NewMapTemplater()
	tmpl.Set("order", "email", notify.Template{
		HTMLBody: `<p>{{badge}}</p>`,
	})

	r, err := tmpl.Render(context.Background(), "order", "email",
		map[string]any{"badge": template.HTML(`<strong>shipped</strong>`)})
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	if !strings.Contains(r.HTMLBody, "<strong>shipped</strong>") {
		t.Errorf("template.HTML marker did not opt out of escaping: %q", r.HTMLBody)
	}

	// The same markup as a plain string IS escaped — only the explicit
	// type is trusted.
	r2, err := tmpl.Render(context.Background(), "order", "email",
		map[string]any{"badge": `<strong>shipped</strong>`})
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	if strings.Contains(r2.HTMLBody, "<strong>") {
		t.Errorf("plain-string markup was not escaped: %q", r2.HTMLBody)
	}
}

// TestEmailChannelScreensSubjectAndMeta pins that EmailChannel.Send refuses
// header injection in Subject and attachment metadata, plus reserved
// Resent-* and Return-Path overrides, before calling the wrapped sender.
func TestEmailChannelScreensSubjectAndMeta(t *testing.T) {
	t.Parallel()
	t.Run("unsafe_subject", assertUnsafeSubjectRefused)
	t.Run("unsafe_attachment_meta", assertUnsafeAttachmentMetaRefused)
	t.Run("reserved_routing_headers", assertReservedRoutingHeadersRefused)
}

func assertUnsafeSubjectRefused(t *testing.T) {
	for _, subj := range []string{
		"Reset\r\nBcc: attacker@evil.com",
		"Reset\x00evil",
		"Reset\x1b]0;pwned\x07",
		"Reset\u202eadmin",
	} {
		sender := &captureSender{}
		ch := notify.NewEmailChannel(sender, "from@example.com")
		n := notify.New(notify.WithChannel(ch))
		err := n.Send(context.Background(), notify.Notification{
			Type: "reset",
			To:   notify.Recipient{Email: "alice@example.com"},
			Data: map[string]any{"_rendered": notify.Rendered{Subject: subj, TextBody: "hi"}},
		})
		if !errors.Is(err, notify.ErrUnsafeHeader) || sender.called {
			t.Errorf("subject %q: err=%v called=%v, want ErrUnsafeHeader and no send", subj, err, sender.called)
		}
	}
}

func assertUnsafeAttachmentMetaRefused(t *testing.T) {
	bad := []email.Attachment{
		{Filename: "r.pdf\r\nBcc: attacker@evil.com", ContentType: "application/pdf", Content: []byte("1")},
		{Filename: "r\u202eexe.pdf", ContentType: "application/pdf", Content: []byte("1")},
		{Filename: "r.csv", ContentType: "text/csv\r\nX-Evil: 1", Content: []byte("1")},
	}
	for _, att := range bad {
		sender := &captureSender{}
		ch := notify.NewEmailChannel(sender, "from@example.com")
		err := ch.Send(context.Background(),
			notify.Notification{To: notify.Recipient{Email: "alice@example.com"}},
			notify.Rendered{Subject: "hi", Extra: map[string]any{"attachments": []email.Attachment{att}}})
		if !errors.Is(err, notify.ErrUnsafeHeader) || sender.called {
			t.Errorf("attachment %+v: err=%v called=%v, want ErrUnsafeHeader and no send", att, err, sender.called)
		}
	}
}

func assertReservedRoutingHeadersRefused(t *testing.T) {
	for _, hdr := range []map[string]string{
		{"Resent-From": "ceo@company.example"},
		{"Resent-Sender": "ceo@company.example"},
		{"Resent-To": "attacker@evil.com"},
		{"Resent-Cc": "attacker@evil.com"},
		{"Return-Path": "bounce@evil.com"},
	} {
		assertEmailExtraRejected(t, map[string]any{"headers": hdr})
	}
	// Happy path: clean subject, attachment, and custom header succeed.
	sender := &captureSender{}
	ch := notify.NewEmailChannel(sender, "from@example.com")
	err := ch.Send(context.Background(),
		notify.Notification{To: notify.Recipient{Email: "alice@example.com"}},
		notify.Rendered{
			Subject: "Invoice #42",
			Extra: map[string]any{
				"headers":     map[string]string{"X-Trace": "ok"},
				"attachments": []email.Attachment{{Filename: "inv.pdf", ContentType: "application/pdf", Content: []byte("1")}},
			},
		})
	if err != nil || !sender.called {
		t.Errorf("valid email refused: err=%v called=%v", err, sender.called)
	}
}

func TestEmailChannelTakesANameAndRefusesAnEnvelopeItCannotSend(t *testing.T) {
	sender := &captureSender{}
	named := notify.NewEmailChannel(sender, "from@example.com", notify.WithEmailChannelName("billing-email"))
	if named.Name() != "billing-email" || notify.NewEmailChannel(sender, "from@example.com").Name() != "email" {
		t.Fatalf("channel names = %q and %q", named.Name(), notify.NewEmailChannel(sender, "from@example.com").Name())
	}
	to := notify.Notification{To: notify.Recipient{Email: "alice@example.com"}}
	for name, tc := range map[string]struct {
		from  string
		extra map[string]any
		want  error
	}{
		"a from address with a line break":  {"from@example.com\r\nBcc: all@example.com", nil, notify.ErrUnsafeRecipient},
		"headers that are not a string map": {"from@example.com", map[string]any{"headers": map[string]any{"X-Tag": "a"}}, notify.ErrUnsafeHeader},
	} {
		err := notify.NewEmailChannel(sender, tc.from).Send(context.Background(), to, notify.Rendered{Subject: "hi", TextBody: "body", Extra: tc.extra})
		if !errors.Is(err, tc.want) || sender.called {
			t.Errorf("%s: err = %v, sender called %t; want %v and no send", name, err, sender.called, tc.want)
		}
	}
}
