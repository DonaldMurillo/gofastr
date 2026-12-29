package notify

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"unicode/utf8"

	"github.com/DonaldMurillo/gofastr/battery/email"
	"github.com/DonaldMurillo/gofastr/core/i18n"
)

// ----- routing --------------------------------------------------------------

func TestDefaultRouter_SelectsByRecipientFields(t *testing.T) {
	all := []string{"log", "email", "sms", "webhook", "push", "inapp"}

	cases := []struct {
		name string
		to   Recipient
		want []string
	}{
		{"emailOnly", Recipient{Email: "a@b.c"}, []string{"log", "email", "inapp"}},
		{"smsOnly", Recipient{Phone: "+1"}, []string{"log", "sms", "inapp"}},
		{"webhookOnly", Recipient{Webhook: "https://x"}, []string{"log", "webhook", "inapp"}},
		{"pushOnly", Recipient{PushTokens: []string{"t1"}}, []string{"log", "push", "inapp"}},
		{"none", Recipient{UserID: "u1"}, []string{"log", "inapp"}},
		{"all", Recipient{Email: "a", Phone: "p", Webhook: "w", PushTokens: []string{"t"}}, all},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := DefaultRouter("anything", tc.to, all)
			if strings.Join(got, ",") != strings.Join(tc.want, ",") {
				t.Errorf("got %v want %v", got, tc.want)
			}
		})
	}
}

// ----- MapTemplater --------------------------------------------------------

func TestMapTemplater_InterpolatesPlaceholders(t *testing.T) {
	m := NewMapTemplater()
	m.Set("order.shipped", "email", Template{
		Subject:  "Order #{{id}} shipped",
		TextBody: "Hi {{name}}, your order is on its way.",
	})
	r, err := m.Render(context.Background(), "order.shipped", "email", map[string]any{
		"id":   42,
		"name": "Alice",
	})
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	if r.Subject != "Order #42 shipped" {
		t.Fatalf("subject: %q", r.Subject)
	}
	if r.TextBody != "Hi Alice, your order is on its way." {
		t.Fatalf("text: %q", r.TextBody)
	}
}

func TestMapTemplater_MissingTemplateError(t *testing.T) {
	m := NewMapTemplater()
	if _, err := m.Render(context.Background(), "no.such", "email", nil); err == nil {
		t.Fatal("expected error for missing template")
	}
}

// ----- Notifier end-to-end --------------------------------------------------

// recordingChannel captures every Send for assertions in tests.
type recordingChannel struct {
	mu       sync.Mutex
	name     string
	calls    []Notification
	rendered []Rendered
	failWith error
}

func (c *recordingChannel) Name() string { return c.name }
func (c *recordingChannel) Send(_ context.Context, n Notification, r Rendered) error {
	c.mu.Lock()
	c.calls = append(c.calls, n)
	c.rendered = append(c.rendered, r)
	c.mu.Unlock()
	return c.failWith
}

func TestNotifier_FansOutToSelectedChannels(t *testing.T) {
	emailCh := &recordingChannel{name: "email"}
	smsCh := &recordingChannel{name: "sms"}
	logCh := &recordingChannel{name: "log"}

	tmpl := NewMapTemplater()
	tmpl.Set("welcome", "email", Template{Subject: "Hi {{name}}", TextBody: "Welcome!"})
	tmpl.Set("welcome", "sms", Template{TextBody: "Welcome, {{name}}"})
	tmpl.Set("welcome", "log", Template{TextBody: "log: welcome"})

	n := New(
		WithTemplater(tmpl),
		WithChannel(emailCh),
		WithChannel(smsCh),
		WithChannel(logCh),
	)

	err := n.Send(context.Background(), Notification{
		Type: "welcome",
		To:   Recipient{Email: "a@b.c", Phone: "+1", UserID: "u"},
		Data: map[string]any{"name": "Alice"},
	})
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	if len(emailCh.calls) != 1 || emailCh.rendered[0].Subject != "Hi Alice" {
		t.Fatalf("email not delivered: %+v", emailCh.rendered)
	}
	if len(smsCh.calls) != 1 || smsCh.rendered[0].TextBody != "Welcome, Alice" {
		t.Fatalf("sms not delivered: %+v", smsCh.rendered)
	}
	if len(logCh.calls) != 1 {
		t.Fatalf("log not delivered")
	}
}

func TestNotifier_SkipsChannelsWithoutAddress(t *testing.T) {
	emailCh := &recordingChannel{name: "email"}
	smsCh := &recordingChannel{name: "sms"}
	tmpl := NewMapTemplater()
	tmpl.Set("x", "email", Template{TextBody: "e"})
	tmpl.Set("x", "sms", Template{TextBody: "s"})

	n := New(WithTemplater(tmpl), WithChannel(emailCh), WithChannel(smsCh))
	_ = n.Send(context.Background(), Notification{
		Type: "x",
		To:   Recipient{Email: "a@b.c"}, // no phone
		Data: map[string]any{},
	})
	if len(emailCh.calls) != 1 {
		t.Fatalf("expected email delivery")
	}
	if len(smsCh.calls) != 0 {
		t.Fatalf("sms should NOT fire without phone; got %d", len(smsCh.calls))
	}
}

func TestNotifier_PerChannelErrorIsObservableAndContinues(t *testing.T) {
	good := &recordingChannel{name: "log"}
	bad := &recordingChannel{name: "email", failWith: errors.New("smtp down")}
	tmpl := NewMapTemplater()
	tmpl.Set("x", "email", Template{TextBody: "e"})
	tmpl.Set("x", "log", Template{TextBody: "l"})

	var observed atomic.Int32
	n := New(
		WithTemplater(tmpl),
		WithChannel(good),
		WithChannel(bad),
		WithErrorCallback(func(channel string, _ Notification, err error) {
			if channel == "email" && err != nil {
				observed.Add(1)
			}
		}),
	)
	err := n.Send(context.Background(), Notification{
		Type: "x",
		To:   Recipient{Email: "a@b.c"},
	})
	if err == nil {
		t.Fatalf("expected Send to surface the email error")
	}
	if !strings.Contains(err.Error(), "smtp down") {
		t.Fatalf("error should wrap channel error: %v", err)
	}
	if observed.Load() != 1 {
		t.Fatalf("error callback never fired")
	}
	if len(good.calls) != 1 {
		t.Fatalf("log channel should still have fired despite email failure")
	}
}

func TestNotifier_NoChannelsSelectedReturnsErr(t *testing.T) {
	tmpl := NewMapTemplater()
	tmpl.Set("x", "email", Template{TextBody: "e"})
	n := New(
		WithTemplater(tmpl),
		WithChannel(&recordingChannel{name: "email"}),
	)
	err := n.Send(context.Background(), Notification{Type: "x", To: Recipient{UserID: "u1"}})
	if !errors.Is(err, ErrNoChannels) {
		t.Fatalf("expected ErrNoChannels, got %v", err)
	}
}

func TestNotifier_PreRenderedPayloadShortCircuitsTemplater(t *testing.T) {
	ch := &recordingChannel{name: "log"}
	// No templater installed, pre-rendered payload must be used.
	n := New(WithChannel(ch))
	err := n.Send(context.Background(), Notification{
		Type: "anything",
		To:   Recipient{UserID: "u"},
		Data: map[string]any{
			"_rendered": Rendered{TextBody: "pre-rendered hello"},
		},
	})
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	if ch.rendered[0].TextBody != "pre-rendered hello" {
		t.Fatalf("pre-rendered payload not used: %+v", ch.rendered[0])
	}
}

type fallbackTemplater struct{}

func (fallbackTemplater) Render(context.Context, string, string, map[string]any) (Rendered, error) {
	return Rendered{TextBody: "templated fallback"}, nil
}

func TestNotifier_RejectsMalformedPreRenderedPayload(t *testing.T) {
	for _, key := range []string{"_rendered_log", "_rendered"} {
		t.Run(key, func(t *testing.T) {
			ch := &recordingChannel{name: "log"}
			n := New(WithChannel(ch), WithTemplater(fallbackTemplater{}))
			data := map[string]any{key: "wrong type"}
			if key == "_rendered_log" {
				data["_rendered"] = Rendered{TextBody: "pre-rendered fallback"}
			}
			err := n.Send(context.Background(), Notification{Type: "test", To: Recipient{UserID: "u"}, Data: data})
			if err == nil || !strings.Contains(err.Error(), key+" must be notify.Rendered") {
				t.Fatalf("Send with malformed %s returned %v", key, err)
			}
			if len(ch.rendered) != 0 {
				t.Fatalf("sent a fallback for malformed %s", key)
			}
		})
	}
}

// ----- LoggerChannel --------------------------------------------------------

func TestNotifier_ReportsLoggerWriteFailure(t *testing.T) {
	reader, writer := io.Pipe()
	reader.Close()
	defer writer.Close()

	var observed error
	n := New(
		WithChannel(NewLoggerChannel(log.New(writer, "", 0))),
		WithTemplater(fallbackTemplater{}),
		WithErrorCallback(func(channel string, _ Notification, err error) {
			if channel == "log" {
				observed = err
			}
		}),
	)
	err := n.Send(t.Context(), Notification{Type: "welcome"})
	if !errors.Is(err, io.ErrClosedPipe) || !errors.Is(observed, io.ErrClosedPipe) {
		t.Fatalf("Send returned %v, log callback received %v, want io.ErrClosedPipe for both", err, observed)
	}
}

func TestLoggerChannel_WritesToProvidedLogger(t *testing.T) {
	var buf bytes.Buffer
	l := log.New(&buf, "", 0)
	c := NewLoggerChannel(l)
	if c.Name() != "log" {
		t.Fatalf("name: %q", c.Name())
	}
	_ = c.Send(context.Background(), Notification{
		Type: "evt",
		To:   Recipient{UserID: "private-id", Email: "private@example.test"},
	}, Rendered{Subject: "hi", TextBody: "body"})
	if got := buf.String(); strings.Contains(got, "private-id") || strings.Contains(got, "private@example.test") || !strings.Contains(got, "has_user=true has_email=true") {
		t.Errorf("unexpected recipient metadata: %q", got)
	}
	if !strings.Contains(buf.String(), "type=evt") || !strings.Contains(buf.String(), "subject=\"hi\"") {
		t.Fatalf("log channel didn't write expected line: %q", buf.String())
	}
	buf.Reset()
	_ = c.Send(t.Context(), Notification{To: Recipient{UserID: "private-id"}}, Rendered{})
	if !strings.Contains(buf.String(), "has_user=true has_email=false") {
		t.Errorf("unexpected user-only recipient flags: %q", buf.String())
	}
}

func templated(t *testing.T, body string, data map[string]any) string {
	t.Helper()
	tm := NewMapTemplater()
	tm.Set("t", "email", Template{HTMLBody: body})
	r, err := tm.Render(context.Background(), "t", "email", data)
	if err != nil {
		t.Fatalf("Render(%q): %v", body, err)
	}
	return r.HTMLBody
}

// Every placeholder was escaped for element text, so in an unquoted
// attribute a value with a space added an attribute of its own.
func TestUnquotedAttrValueStaysOneAttr(t *testing.T) {
	got := templated(t, `<img src={{avatar}} alt="a">`, map[string]any{"avatar": "x onerror=alert(1)"})
	if strings.Contains(got, " onerror=") {
		t.Errorf("value injected an attribute: %s", got)
	}
}

// A quoted href got no scheme filtering, so javascript: arrived live.
func TestHrefValueRefusesJavascriptURL(t *testing.T) {
	got := templated(t, `<a href="{{url}}">open</a>`, map[string]any{"url": "javascript:alert(1)"})
	if strings.Contains(got, "javascript:") {
		t.Errorf("javascript: URL arrived in the href: %s", got)
	}
	ok := templated(t, `<a href="{{url}}">open</a>`, map[string]any{"url": "https://shop.example/o/1?a=1&b=2"})
	if !strings.Contains(ok, `href="https://shop.example/o/1?a=1&amp;b=2"`) {
		t.Errorf("an https URL did not survive: %s", ok)
	}
}

// A huge value is cut off at the output cap, as in TextBody.
func TestHTMLBodyOutputIsCapped(t *testing.T) {
	big := strings.Repeat("a", 2*MaxInterpolatedOutputBytes)
	if got := templated(t, `<p>{{v}}</p>`, map[string]any{"v": big}); len(got) != MaxInterpolatedOutputBytes {
		t.Errorf("HTMLBody = %d bytes, want the %d cap", len(got), MaxInterpolatedOutputBytes)
	}
}

// Literal braces and a placeholder the data does not fill stay as the
// host wrote them, as in Subject and TextBody.
func TestHTMLBodyKeepsUnfilledPlaceholder(t *testing.T) {
	got := templated(t, `<p>{{name}} has {{missing}} {{ </p>`, map[string]any{"name": "Al & Bo"})
	if got != `<p>Al &amp; Bo has {{missing}} {{ </p>` {
		t.Errorf("rendered %q", got)
	}
}

var welcomeSubject = i18n.Define("notify_test.welcome", "Welcome")

type phraseTemplater struct{}

func (phraseTemplater) Render(ctx context.Context, _, _ string, _ map[string]any) (Rendered, error) {
	return Rendered{Subject: welcomeSubject.Text(ctx, nil)}, nil
}

type subjectChannel struct{ subject, tag string }

func (c *subjectChannel) Name() string { return "log" }
func (c *subjectChannel) Send(ctx context.Context, _ Notification, r Rendered) error {
	c.subject, c.tag = r.Subject, i18n.FromContext(ctx).Tag
	return nil
}

// The message speaks the recipient's language, not the sender's: a
// French admin notifying a German user sends German. A tag the catalog
// lacks falls back; no tag keeps the sender's.
func TestRecipientLocaleWins(t *testing.T) {
	cat := i18n.NewMapCatalog()
	cat.Set("fr", "notify_test.welcome", i18n.Message{Text: "Bienvenue"})
	cat.Set("de", "notify_test.welcome", i18n.Message{Text: "Willkommen"})
	ctx := i18n.WithTranslator(context.Background(), i18n.NewTranslator(cat, "en"))
	ctx = i18n.WithContext(ctx, i18n.Locale{Tag: "fr"})

	for locale, want := range map[string]string{"de-AT": "Willkommen", "ja": "Welcome", "": "Bienvenue"} {
		c := &subjectChannel{}
		n := New(WithChannel(c), WithTemplater(phraseTemplater{}))
		if err := n.Send(ctx, Notification{Type: "welcome", To: Recipient{Locale: locale}}); err != nil {
			t.Fatal(err)
		}
		if c.subject != want {
			t.Errorf("Locale %q: subject = %q, want %q", locale, c.subject, want)
		}
	}
}

type scopeChannel struct{ calls atomic.Int32 }

func (c *scopeChannel) Name() string { return "log" }
func (c *scopeChannel) Send(context.Context, Notification, Rendered) error {
	c.calls.Add(1)
	return nil
}
func TestRouterSelectionValidated(t *testing.T) {
	for _, names := range [][]string{{"missing"}, {"log", "log"}} {
		c := &scopeChannel{}
		n := New(WithChannel(c), WithRouter(func(string, Recipient, []string) []string { return names }))
		e := n.Send(context.Background(), Notification{Data: map[string]any{"_rendered": Rendered{}}})
		if names[0] == "missing" {
			if !errors.Is(e, ErrNoChannels) {
				t.Fatalf("unknown channel: %v", e)
			}
		} else if c.calls.Load() != 1 {
			t.Fatalf("duplicate sends=%d", c.calls.Load())
		}
	}
}
func TestTemplaterOwnsExtraMaps(t *testing.T) {
	m := NewMapTemplater()
	extra := map[string]any{"x": "old"}
	m.Set("a", "log", Template{Extra: extra})
	extra["x"] = "new"
	v, _ := m.Render(context.Background(), "a", "log", nil)
	if v.Extra["x"] != "old" {
		t.Fatal(v.Extra)
	}
	v.Extra["x"] = "bad"
	v, _ = m.Render(context.Background(), "a", "log", nil)
	if v.Extra["x"] != "old" {
		t.Fatal(v.Extra)
	}
}

// SECURITY TEST — fixed 2026-09-05, red-probe round 4.
// Family: F25 Bidi, invisible, and confusable characters
// Property: a rendered value bound for a header slot carries no invisible or
// bidi codepoints — the same {{placeholder}} scrubbing contract
// stripHeaderUnsafe already declared for CR/LF/NUL ("a user-controlled
// {{placeholder}} can't inject ... when downstream transports treat Subject
// as a header value") extended to the characters that spoof rather than
// break the header.
// Surfaces: notify.go::MapTemplater.Render → stripHeaderUnsafe (Subject —
// now the C0/DEL/C1/invisible set via core/textsafe); the rendered Subject
// flows onward through EmailChannel into battery/email headers and into
// push-provider titles; LoggerChannel logs it verbatim.
// Fix: stripHeaderUnsafe drops the invisible/bidi set and the C1 control
// block alongside C0/DEL, so an RLO/ZWSP/BOM payload in a placeholder
// cannot reach a mail header or push title verbatim.

// TestSubjectScrubbedOfInvisible renders one template with four invisible
// attack shapes in a placeholder value; none may reach the Subject.
func TestSubjectScrubbedOfInvisible(t *testing.T) {
	tmpl := NewMapTemplater()
	tmpl.Set("acct.notice", "email", Template{
		Subject:  "Hello {{name}}",
		TextBody: "Hi {{name}}",
	})

	bad := []struct {
		name string
		r    rune
	}{
		{"rlo-override", '\u202E'},
		{"zero-width-space", '\u200B'},
		{"bom", '\uFEFF'},
		{"c1-osc-8bit", '\u009B'},
	}
	for _, tc := range bad {
		r, err := tmpl.Render(context.Background(), "acct.notice", "email",
			map[string]any{"name": "Alice" + string(tc.r) + "bob"})
		if err != nil {
			t.Fatalf("render with %s: %v", tc.name, err)
		}
		if strings.ContainsRune(r.Subject, tc.r) {
			t.Errorf("SECURITY: [notify-subject-invisible] Subject still carries %s (U+%04X): %q — an invisible/bidi codepoint in a user-controlled placeholder reaches the mail header verbatim", tc.name, tc.r, r.Subject)
		}
	}

	// Positive control: a clean value renders unchanged — the scrub must not
	// mutate legible subjects.
	r, err := tmpl.Render(context.Background(), "acct.notice", "email",
		map[string]any{"name": "Alicebob"})
	if err != nil {
		t.Fatal(err)
	}
	if r.Subject != "Hello Alicebob" {
		t.Fatalf("positive control: Subject = %q, want %q", r.Subject, "Hello Alicebob")
	}
}

type panicChannel struct{}

func (panicChannel) Name() string { return "log" }
func (panicChannel) Send(context.Context, Notification, Rendered) error {
	panic("channel boom")
}

type panicTemplater struct{}

func (panicTemplater) Render(context.Context, string, string, map[string]any) (Rendered, error) {
	panic("templater boom")
}

type panicSender struct{}

func (panicSender) Send(context.Context, email.Email) error { panic("sender boom") }

func TestPanickingHostCodeBecomesAnError(t *testing.T) {
	ctx := context.Background()
	pre := map[string]any{"_rendered": Rendered{Subject: "s"}}
	msg := Notification{Type: "t", To: Recipient{Email: "a@example.com"}, Data: pre}
	cases := map[string]struct {
		n    *Notifier
		msg  Notification
		want string
	}{
		"router": {New(WithChannel(NewLoggerChannel(nil)), WithRouter(func(string, Recipient, []string) []string {
			panic("router boom")
		})), msg, "router panic"},
		"templater": {New(WithChannel(NewLoggerChannel(nil)), WithTemplater(panicTemplater{})),
			Notification{Type: "t"}, "templater panicked"},
		"channel":  {New(WithChannel(panicChannel{})), msg, "channel send panicked"},
		"sender":   {New(WithChannel(NewEmailChannel(panicSender{}, "from@example.com"))), msg, "sender panicked"},
		"callback": {New(WithChannel(panicChannel{}), WithErrorCallback(func(string, Notification, error) { panic("cb boom") })), msg, "error callback"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			err := tc.n.Send(ctx, tc.msg)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Send = %v, want an error naming %q", err, tc.want)
			}
		})
	}
}

func TestPerChannelPreRenderedWinsOverShared(t *testing.T) {
	ch := &recordingChannel{name: "log"}
	err := New(WithChannel(ch)).Send(context.Background(), Notification{Type: "t", Data: map[string]any{
		"_rendered":     Rendered{TextBody: "shared"},
		"_rendered_log": Rendered{TextBody: "per-channel"},
	}})
	if err != nil || ch.rendered[0].TextBody != "per-channel" {
		t.Fatalf("Send = %v, rendered %+v, want the _rendered_log payload", err, ch.rendered)
	}
}

func TestHTMLBodyWithNULIsRefused(t *testing.T) {
	m := NewMapTemplater()
	m.Set("t", "email", Template{HTMLBody: "\x00[ print \"injected\" ]\x00 {{name}}"})
	r, err := m.Render(context.Background(), "t", "email", map[string]any{"name": "a"})
	if err == nil {
		t.Fatalf("Render = %q, want an error for a NUL in host markup", r.HTMLBody)
	}
}

func TestEmailChannelRejectsColonInHeaderName(t *testing.T) {
	ch := NewEmailChannel(panicSender{}, "from@example.com")
	err := ch.Send(context.Background(), Notification{To: Recipient{Email: "a@example.com"}}, Rendered{
		Extra: map[string]any{"headers": map[string]string{"X-A: b\tBcc": "1"}},
	})
	if err == nil || !strings.Contains(err.Error(), "unsafe header") {
		t.Fatalf("Send = %v, want ErrUnsafeHeader for a colon in a header name", err)
	}
}

func TestInterpolationCapsAtUTF8Boundary(t *testing.T) {
	data := map[string]any{"message": strings.Repeat("x", MaxInterpolatedOutputBytes-1) + "é"}
	html, err := renderHTMLBody("{{message}}suffix", data)
	if err != nil {
		t.Fatal(err)
	}
	for _, rendered := range []string{interpolate("{{message}}suffix", data), html} {
		if !utf8.ValidString(rendered) || len(rendered) != MaxInterpolatedOutputBytes-1 {
			t.Fatalf("rendered malformed or overlong output of %d bytes", len(rendered))
		}
	}
}

func TestZeroMapTemplaterStoresTemplates(t *testing.T) {
	var templates MapTemplater
	templates.Set("message", "log", Template{Subject: "hello"})
	rendered, err := templates.Render(t.Context(), "message", "log", nil)
	if err != nil || rendered.Subject != "hello" {
		t.Fatalf("rendered = %+v, %v", rendered, err)
	}
}

func TestNotifierNamesItsChannelsAndNeedsATemplater(t *testing.T) {
	logCh := &recordingChannel{name: "log"}
	n := New(WithChannel(&recordingChannel{name: "sms"}), WithChannel(logCh))
	if got := n.Channels(); len(got) != 2 || got[0] != "sms" || got[1] != "log" {
		t.Fatalf("Channels = %v, want sms then log", got)
	}
	n.Channels()[0] = "changed"
	if n.Channels()[0] != "sms" {
		t.Fatal("Channels handed out the notifier's own slice")
	}
	err := n.Send(context.Background(), Notification{Type: "welcome", To: Recipient{UserID: "u"}})
	if !errors.Is(err, ErrNoTemplater) || len(logCh.calls) != 0 {
		t.Fatalf("Send with no templater = %v after %d deliveries, want ErrNoTemplater and none", err, len(logCh.calls))
	}
}
