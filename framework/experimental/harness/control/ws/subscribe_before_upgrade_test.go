package ws

import (
	"bufio"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control/auth"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control/multiplex"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/engine"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/ids"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/tool"
)

// upgradeHook runs onUpgrade as the 101 answer is written.
type upgradeHook struct {
	http.ResponseWriter
	onUpgrade func()
}

type upgradeHookConn struct {
	net.Conn
	once      sync.Once
	onUpgrade func()
}

func (h upgradeHook) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, rw, err := h.ResponseWriter.(http.Hijacker).Hijack()
	if err != nil {
		return nil, nil, err
	}
	hooked := &upgradeHookConn{Conn: conn, onUpgrade: h.onUpgrade}
	return hooked, bufio.NewReadWriter(rw.Reader, bufio.NewWriter(hooked)), nil
}

func (c *upgradeHookConn) Write(p []byte) (int, error) {
	c.once.Do(c.onUpgrade)
	return c.Conn.Write(p)
}

// A client that has its 101 was still not subscribed, so an event published
// right after it was lost.
func TestWSSubscribesBeforeItAnswersTheUpgrade(t *testing.T) {
	sess := ids.NewSessionID()
	bus := engine.NewBus(sess)
	t.Cleanup(bus.Close)
	mux := multiplex.New()
	mux.RegisterEngine(engine.NewEngine(sess, bus, nil, "fake", engine.NewDispatcher(bus, tool.NewRegistry())))
	secret, err := auth.GenerateSecret()
	if err != nil {
		t.Fatal(err)
	}
	enc := auth.NewEncoder(secret)
	tok, err := enc.Encode(auth.Claims{
		Ver: auth.VerCurrent, JTI: ids.NewJTI(), Sessions: []ids.SessionID{sess},
		IdentityClass: control.IdentityHuman, ExpiresAt: time.Now().Add(time.Hour).Unix(),
	})
	if err != nil {
		t.Fatal(err)
	}
	h := &Handler{Mux: mux, Encoder: enc}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeHTTP(upgradeHook{ResponseWriter: w, onUpgrade: func() {
			if _, err := bus.Publish(control.TextDelta{Text: "sent-with-the-101"}, ""); err != nil {
				t.Errorf("publish: %v", err)
			}
		}}, r)
	}))
	t.Cleanup(srv.Close)

	conn := requestUpgrade(t, strings.TrimPrefix(srv.URL, "http://"), sess, tok)
	defer conn.Close()
	if got := readUntilContains(t, conn, "sent-with-the-101"); !strings.Contains(got, "sent-with-the-101") {
		t.Fatalf("event published as the 101 was written never arrived: %q", got)
	}
}
