package email

import (
	"bytes"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/mail"
	"strings"
	"testing"
)

// Long header fields are folded (RFC 5322 2.2.3) so no line of the
// message passes 998 octets, and each reads back unchanged. A
// 1000-character subject went out as one line, which a relay may
// refuse or truncate. Encoded words are never split mid-character.
func TestLongHeadersFoldUnder998(t *testing.T) {
	words := strings.Repeat("word ", 300)
	cases := map[string]string{
		"spaced ascii":  strings.TrimSpace(words),
		"unbroken":      strings.Repeat("x", 1500),
		"non-ascii":     strings.Repeat("é", 1200),
		"mixed":         "Re: " + strings.Repeat("ü", 300) + " " + strings.Repeat("y", 1100) + " end",
		"emoji":         strings.Repeat("😀", 400),
		"q specials":    strings.Repeat("a=?_", 400),
		"short":         "Hello",
		"leading space": " x " + strings.Repeat("z", 1000),
		// Two long words in a row: RFC 2047 drops the space between two
		// adjacent encoded words, so the space must travel inside one.
		"two long words":            strings.Repeat("a", 80) + " " + strings.Repeat("b", 80),
		"long then long then short": strings.Repeat("a", 90) + "  " + strings.Repeat("b", 90) + " c",
	}
	longFile := strings.Repeat("ré", 400) + ".pdf"
	asciiFile := strings.Repeat("f", 1200) + ".txt"
	for name, subject := range cases {
		t.Run(name, func(t *testing.T) {
			assertFoldedMessageRoundTrips(t, subject, words, longFile, asciiFile)
		})
	}
}

func assertFoldedMessageRoundTrips(t *testing.T, subject, words, longFile, asciiFile string) {
	t.Helper()
	raw, err := buildMessage(Email{
		From:     "a@example.com",
		To:       []string{strings.Repeat("x", 60) + "@example.com", strings.Repeat("y", 60) + "@example.com"},
		Subject:  subject,
		Headers:  map[string]string{"X-Note": strings.TrimSpace(words)},
		TextBody: "hi",
		Attachments: []Attachment{
			{Filename: longFile, ContentType: "application/pdf", Content: []byte("x")},
			{Filename: asciiFile, ContentType: "text/plain", Content: []byte("y")},
		},
	})
	if err != nil {
		t.Fatalf("buildMessage: %v", err)
	}
	assertLinesUnder998(t, raw)
	msg, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("read message: %v", err)
	}
	assertFoldedHeaders(t, msg, subject, words)
	names := readAttachmentNames(t, msg)
	want := []string{longFile, longFile, asciiFile, asciiFile}
	if strings.Join(names, "|") != strings.Join(want, "|") {
		t.Errorf("attachment names = %.120q", names)
	}
}

func assertLinesUnder998(t *testing.T, raw []byte) {
	t.Helper()
	for i, line := range strings.Split(string(raw), "\r\n") {
		if len(line) > 998 {
			t.Fatalf("line %d is %d octets: %.80q", i, len(line), line)
		}
	}
}

func assertFoldedHeaders(t *testing.T, msg *mail.Message, subject, words string) {
	t.Helper()
	var dec mime.WordDecoder
	got, err := dec.DecodeHeader(msg.Header.Get("Subject"))
	if want := strings.TrimSpace(subject); err != nil || got != want {
		t.Errorf("Subject decodes to %.80q (%v), want %.80q", got, err, want)
	}
	if got := msg.Header.Get("X-Note"); got != strings.TrimSpace(words) {
		t.Errorf("X-Note reads back as %.80q", got)
	}
	if to, err := mail.ParseAddressList(msg.Header.Get("To")); err != nil || len(to) != 2 {
		t.Errorf("To = %v (%v)", to, err)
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
	// Parse with mime.ParseMediaType rather than p.FileName(): Go 1.27.5's
	// multipart.Part.FileName dropped RFC 2231 continuation decoding
	// (filename*0*=...; filename*1*=...) for HTTP form-data, while email
	// MIME attachments rely on it to stay under RFC 5322's 998-octet limit.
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
