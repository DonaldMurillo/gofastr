package notify_test

import (
	"bytes"
	"context"
	"log"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/email"
	"github.com/DonaldMurillo/gofastr/battery/notify"
)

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
