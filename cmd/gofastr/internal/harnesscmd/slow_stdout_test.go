package harnesscmd

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
)

type modelFunc func(*http.Request) (*http.Response, error)

func (f modelFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

// The answer is longer than a pipe holds and nothing reads the pipe until the model has said it all, as with a pager that shows one screen.
func TestPromptPrintsAllOfALongAnswerToASlowReader(t *testing.T) {
	const deltas, delta = 500, "%08192d "
	answered := make(chan struct{})
	saved, savedOut := http.DefaultTransport, os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { http.DefaultTransport, os.Stdout = saved, savedOut; _ = r.Close() })
	home := credsHome(t)
	t.Setenv("ZAI_API_KEY", "test-key")
	t.Setenv("OPENROUTER_API_KEY", "")
	t.Chdir(home)

	var want strings.Builder
	http.DefaultTransport = modelFunc(func(req *http.Request) (*http.Response, error) {
		body, model := io.Pipe()
		go func() {
			defer close(answered)
			for i := range deltas {
				fmt.Fprintf(model, `data: {"choices":[{"delta":{"content":"`+delta+`"}}]}`+"\n\n", i)
			}
			fmt.Fprint(model, says("end"))
			_ = model.Close()
		}()
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Request: req, Body: body}, nil
	})
	for i := range deltas {
		fmt.Fprintf(&want, delta, i)
	}
	want.WriteString("end\n")

	os.Stdout = w
	exited := make(chan int, 1)
	go func() {
		code := clitest.CovT_capExit(t, func() { RunHarness([]string{"--prompt", "ping"}) })
		_ = w.Close()
		exited <- code
	}()
	select {
	case <-answered:
	case code := <-exited:
		t.Fatalf("exit %d before the model answered", code)
	case <-time.After(30 * time.Second):
		t.Fatal("the model was not asked within 30s")
	}
	printed := make(chan string, 1)
	go func() {
		out, _ := io.ReadAll(r)
		printed <- string(out)
	}()
	select {
	case got := <-printed:
		if got != want.String() {
			t.Errorf("printed %d bytes of the %d the model said", len(got), want.Len())
		}
		if code := <-exited; code != -1 {
			t.Errorf("exit %d, want a normal return", code)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("still waiting for the end of the turn 30s after the model finished")
	}
}
