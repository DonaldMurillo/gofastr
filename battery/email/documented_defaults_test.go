package email

import (
	"context"
	"errors"
	"net"
	"strconv"
	"testing"
	"time"
)

// The number is email.md's, written out. Sockets do not run on synctest's
// clock, so this waits the ten seconds.
func TestDefaultDialTimeoutIs10Seconds(t *testing.T) {
	if testing.Short() {
		t.Skip("waits out the 10s default")
	}
	t.Parallel()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close() // never accepted from: the TLS handshake gets no answer
	_, port, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	n, err := strconv.Atoi(port)
	if err != nil {
		t.Fatal(err)
	}
	s := NewSMTPSender(SMTPConfig{Host: "127.0.0.1", Port: n, UseTLS: true})
	start := time.Now()
	err = s.Send(context.Background(), Email{From: "a@example.com", To: []string{"b@example.com"}, Subject: "s", TextBody: "b"})
	if took := time.Since(start); !errors.Is(err, ErrSendFailed) || took < 9900*time.Millisecond || took > 14*time.Second {
		t.Errorf("Send to a silent server = %v after %v, want ErrSendFailed after 10s", err, took)
	}
}
