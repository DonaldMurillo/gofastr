package email

import (
	"bytes"
	"strings"
	"testing"
)

// SECURITY TEST — fixed 2026-09-05, red-probe round 4.
// Family: F25 Bidi, invisible, and confusable characters
// Property: a header value built from caller-influenced data carries no
// invisible, bidi, or C1 codepoints — the wire-side contract
// assertNoHeaderInjection already declared for C0+DEL ("MUA, spam filters
// and archive tooling render header bytes verbatim... smuggled onto the
// wire") extended to the codepoints that spoof the rendered header instead
// of breaking the line.
// Surfaces: smtp.go::assertNoHeaderInjection (refuses C0/DEL plus the C1
// block in both the UTF-8 and raw-byte spellings and the invisible/bidi
// set via core/textsafe), smtp.go::scrubHeaderValue (strips C1+invisible,
// percent-encodes C0/DEL — the wire-side backstop), smtp.go::buildMessage
// (Subject/From/To/Cc/Bcc/custom-header slots), smtp.go::quoteParamValue
// (attachment filename slot, same widened strip).
// Fix: the assert refuses the whole spoofing set and invalid UTF-8; the
// scrub drops invisible/C1 runes so nothing that slips a future gate can
// serialise a reversed or hidden header payload.

// TestHeaderRefusesInvisibleChars builds one message per invisible shape; the
// serialiser must refuse or scrub each, and a clean subject must still build.
func TestHeaderRefusesInvisibleChars(t *testing.T) {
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
		msg, err := buildMessage(Email{
			From:     "noreply@example.com",
			To:       []string{"user@example.com"},
			Subject:  "Team " + string(tc.r) + " Alice",
			TextBody: "hello",
		})
		if err == nil && bytes.ContainsRune(msg, tc.r) {
			t.Errorf("SECURITY: [email-header-invisible] Subject with %s (U+%04X) serialised onto the wire verbatim: %q", tc.name, tc.r, firstHeaderLine(msg))
		}
	}

	// Positive control: a clean subject builds fine.
	if _, err := buildMessage(Email{
		From:     "noreply@example.com",
		To:       []string{"user@example.com"},
		Subject:  "Team Alice",
		TextBody: "hello",
	}); err != nil {
		t.Fatalf("positive control: clean subject refused: %v", err)
	}
}

// firstHeaderLine trims the message to its Subject line for a readable
// failure message.
func firstHeaderLine(msg []byte) string {
	s := string(msg)
	if i := strings.Index(s, "Subject:"); i >= 0 {
		if j := strings.IndexByte(s[i:], '\n'); j > 0 {
			return s[i : i+j]
		}
	}
	return s
}

// TestHeaderRefusesEncodedControlChars pins that RFC 2047 encoded-words cannot
// smuggle CR/LF, invisible/bidi codepoints, or uninspectable charsets past
// assertNoHeaderInjection across every header and validation surface.
func TestHeaderRefusesEncodedControlChars(t *testing.T) {
	t.Parallel()
	clean := Email{
		From:     "=?utf-8?q?Caf=C3=A9?= <cafe@example.com>",
		To:       []string{"=?utf-8?q?Zo=C3=AB?= <zoe@example.com>"},
		Subject:  "=?utf-8?q?Caf=C3=A9?=",
		Headers:  map[string]string{"X-Note": "=?utf-8?q?Caf=C3=A9?="},
		TextBody: "hello",
	}
	if _, err := buildMessage(clean); err != nil {
		t.Fatalf("clean RFC 2047 email refused: %v", err)
	}
	if err := ValidateAddress(clean.From); err != nil {
		t.Fatalf("clean RFC 2047 address refused: %v", err)
	}

	attacks := []struct {
		name string
		word string
	}{
		{"q-crlf", "=?utf-8?q?hi=0D=0ABcc:_evil@x.test?="},
		{"b-crlf", "=?utf-8?b?aGkNCkJjYzogZXZpbEB4LnRlc3Q=?="},
		{"q-rlo", "=?utf-8?q?Team_=E2=80=AE_Alice?="},
		{"unhandled-charset", "=?windows-1252?q?hi=0D=0ABcc:_evil@x.test?="},
	}
	for _, atk := range attacks {
		t.Run(atk.name, func(t *testing.T) {
			assertEncodedHeaderRefused(t, atk.word)
		})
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
			t.Errorf("surface %s accepted RFC 2047 smuggling payload %q", surface, word)
		}
	}
}
