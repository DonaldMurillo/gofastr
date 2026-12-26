package email

import (
	"bufio"
	"context"
	"encoding/base64"
	"errors"
	"net"
	"net/mail"
	"net/smtp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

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

func newTestSMTP(t *testing.T, addr string, cfg testSMTP) *testSMTP {
	t.Helper()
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
	srv := newTestSMTP(t, "127.0.0.1:0", testSMTP{authMechs: mechs, requireAuth: true})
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
	srv := newTestSMTP(t, "127.0.0.1:0", testSMTP{})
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
	srv := newTestSMTP(t, "127.0.0.1:0", testSMTP{dropOnQuit: true})
	if err := srv.sender(SMTPConfig{AllowCleartext: true, DialTimeout: 5 * time.Second}).Send(context.Background(), simpleMail()); err != nil {
		t.Fatalf("Send after accepted DATA = %v", err)
	}
}

func TestSendRejectedDataWrapsErrSendFailed(t *testing.T) {
	for _, reply := range []string{"rejected", "something went wrong"} {
		t.Run(reply, func(t *testing.T) {
			srv := newTestSMTP(t, "127.0.0.1:0", testSMTP{dataReply: "554 " + reply})
			err := srv.sender(SMTPConfig{AllowCleartext: true, DialTimeout: 5 * time.Second}).Send(context.Background(), simpleMail())
			if !errors.Is(err, ErrSendFailed) || !strings.Contains(err.Error(), "email: send failed") || !strings.Contains(err.Error(), reply) {
				t.Fatalf("Send error = %v", err)
			}
		})
	}
}

func TestSMTP_NoCleartextWhenSTARTTLSUnavailable(t *testing.T) {
	srv := newTestSMTP(t, "127.0.0.1:0", testSMTP{})
	err := srv.sender(SMTPConfig{}).Send(context.Background(), Email{From: "a@b.test", To: []string{"x@y.test"}, Subject: "secret", TextBody: "confidential body"})
	if _, _, _, _, _, _, gotData := srv.snapshot(); err == nil || gotData {
		t.Fatalf("SECURITY: [email] cleartext without STARTTLS: err=%v gotData=%v", err, gotData)
	}
}

func TestSMTP_FailedSTARTTLSEndsTheSend(t *testing.T) {
	for _, allow := range []bool{false, true} {
		srv := newTestSMTP(t, "127.0.0.1:0", testSMTP{advertise: "STARTTLS"})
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
	srv := newTestSMTP(t, "127.0.0.1:0", testSMTP{})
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
			srv := newTestSMTP(t, "127.0.0.1:0", testSMTP{})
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
				srv := newTestSMTP(t, "127.0.0.1:0", testSMTP{})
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
	srv := newTestSMTP(t, "127.0.0.1:0", testSMTP{})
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
	srv := newTestSMTP(t, "127.0.0.1:0", testSMTP{})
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
			srv := newTestSMTP(t, "127.0.0.1:0", testSMTP{})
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
