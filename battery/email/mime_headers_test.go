package email

import (
	"bytes"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/mail"
	"net/textproto"
	"regexp"
	"strings"
	"testing"
	"time"
)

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
