package moduleproto

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"
)

// A module that answers its last request and exits right away ends the read
// loop behind the answer. Call then saw the answer and the exit together and
// reported either one, so the host's proxy could answer 503 with Retry-After
// for a write the module had made. The rounds make either pick show.
func TestAnswerBeforeExitIsReturned(t *testing.T) {
	for name, exit := range map[string]error{
		"clean exit":  io.EOF,
		"broken pipe": errors.New("file already closed"),
	} {
		t.Run(name, func(t *testing.T) {
			for range 30 {
				callThenExit(t, exit)
			}
		})
	}
}

func callThenExit(t *testing.T, exit error) {
	t.Helper()
	inR, inW := io.Pipe()
	w := &answerThenExitWriter{in: inW, exit: exit}
	codec, err := NewCodec(inR, w, 0)
	if err != nil {
		t.Fatal(err)
	}
	peer := NewPeer(codec, RoleHost)
	w.exited = peer.Done()
	peer.Start()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	raw, err := peer.Call(ctx, "echo", nil)
	if err != nil || string(raw) != "1" {
		t.Fatalf("Call = %s, %v; want the answer 1", raw, err)
	}
	if _, err := peer.Call(ctx, "echo", nil); err == nil {
		t.Fatal("a Call after the exit succeeded")
	}
}

// answerThenExitWriter answers the request and exits before the Write of
// that request returns.
type answerThenExitWriter struct {
	in     *io.PipeWriter
	exit   error
	exited <-chan struct{}
}

func (w *answerThenExitWriter) Write(b []byte) (int, error) {
	if _, err := io.WriteString(w.in, `{"jsonrpc":"2.0","id":1,"result":1}`+"\n"); err != nil {
		return 0, err
	}
	_ = w.in.CloseWithError(w.exit)
	<-w.exited
	return len(b), nil
}
