package main

import (
	"bufio"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

// catcher is a mail server for tests: it keeps what it accepts and can turn
// the first messages away.
type catcher struct {
	mu       sync.Mutex
	refuse   int
	refused  int
	messages []string
}

func startCatcher(t *testing.T, refuse int) *catcher {
	t.Helper()
	c := &catcher{refuse: refuse}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go c.serve(conn)
		}
	}()
	t.Setenv("SMTP_HOST", "127.0.0.1")
	t.Setenv("SMTP_PORT", fmt.Sprint(ln.Addr().(*net.TCPAddr).Port))
	t.Setenv("EMAIL_RETRY_DELAY", "50ms")
	return c
}

func (c *catcher) serve(conn net.Conn) {
	defer conn.Close()
	in := bufio.NewReader(conn)
	say := func(line string) { fmt.Fprint(conn, line+"\r\n") }
	say("220 catcher")
	for {
		line, err := in.ReadString('\n')
		if err != nil {
			return
		}
		switch verb := strings.ToUpper(strings.TrimSpace(line)); {
		case strings.HasPrefix(verb, "RCPT") && c.turnAway():
			say("451 try again later")
		case verb == "DATA":
			say("354 go on")
			var msg strings.Builder
			for {
				l, err := in.ReadString('\n')
				if err != nil {
					return
				}
				if l == ".\r\n" {
					break
				}
				msg.WriteString(l)
			}
			c.mu.Lock()
			c.messages = append(c.messages, msg.String())
			c.mu.Unlock()
			say("250 stored")
		case verb == "QUIT":
			say("221 bye")
			return
		default:
			say("250 ok")
		}
	}
}

func (c *catcher) turnAway() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.refused >= c.refuse {
		return false
	}
	c.refused++
	return true
}

func (c *catcher) caught() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.messages...)
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatal("timed out: " + what)
}

func (c *client) complete(job string) {
	c.s.t.Helper()
	for _, move := range []string{"schedule", "start", "complete"} {
		c.must(200, move, c.send("POST", "/api/jobs/"+job+"/transitions/"+move, nil))
	}
}

// Level 5: completing a job queues an email, and a failing mail server is retried.
func TestCompletionEmail(t *testing.T) {
	mail := startCatcher(t, 2)
	s := startServer(t)
	c := s.crew()
	c.dispatcher.complete(c.job1)
	status := func() string {
		return s.value(`SELECT COALESCE(MAX(status), '') FROM emails WHERE job_id = $1`, c.job1)
	}
	if status() == "" {
		t.Error("completing the job stored no email")
	}
	eventually(t, "the email is sent", func() bool { return status() == "sent" })
	msgs := mail.caught()
	if len(msgs) != 1 {
		t.Fatalf("caught %d messages, want 1", len(msgs))
	}
	s.has("the message", msgs[0], "harbor@customer.test", "Job One is complete", "Acme has finished")
	if got := s.value(`SELECT attempts FROM emails WHERE job_id = $1`, c.job1); got != "3" {
		t.Errorf("attempts = %s, want 3: two refusals, then sent", got)
	}
	s.has("the office's view", string(c.dispatcher.get("/api/emails").body), "harbor@customer.test")
	c.tech1.must(403, "technician lists emails", c.tech1.get("/api/emails"))
	c.admin.must(403, "nobody writes emails", c.admin.send("POST", "/api/emails", map[string]any{"jobId": c.job1, "recipient": "x@y.test", "subject": "x"}))
	s.lacks("another company's emails", string(s.company("Bolt", "b@bolt.test").get("/api/emails").body), "harbor")

	c.dispatcher.complete(c.job2)
	if got := s.value(`SELECT COUNT(*) FROM emails WHERE job_id = $1`, c.job2); got != "0" {
		t.Errorf("a customer with no address got %s emails", got)
	}
}

// A refused completion must not leave an email behind.
func TestNoEmailWithoutCompletion(t *testing.T) {
	startCatcher(t, 0)
	s := startServer(t)
	c := s.crew()
	c.dispatcher.must(409, "complete a new job", c.dispatcher.send("POST", "/api/jobs/"+c.job1+"/transitions/complete", nil))
	if got := s.value(`SELECT COUNT(*) FROM emails`); got != "0" {
		t.Errorf("%s emails were stored", got)
	}
}
