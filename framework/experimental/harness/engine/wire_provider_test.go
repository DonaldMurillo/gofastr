package engine

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/ids"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/provider/zai"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/tool"
)

// wireEngine runs on the shipped ZAI adapter against a local server that answers every request with chunks, and returns the bodies it got.
func wireEngine(t *testing.T, chunks string) (*Engine, *[]string) {
	t.Helper()
	bodies := &[]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		*bodies = append(*bodies, string(raw))
		fmt.Fprint(w, chunks)
	}))
	t.Cleanup(srv.Close)
	bus := NewBus(ids.NewSessionID())
	t.Cleanup(bus.Close)
	return NewEngine(bus.Session(), bus, &zai.Provider{BaseURL: srv.URL, APIKey: "k"}, "m", NewDispatcher(bus, tool.NewRegistry())), bodies
}

func TestSpawnHintsReachTheModel(t *testing.T) {
	e, bodies := wireEngine(t, `data: {"choices":[{"delta":{"content":"oui"},"finish_reason":"stop"}]}`+"\n\ndata: [DONE]\n\n")
	if _, err := e.Spawn(context.Background(), "Answer in French.", "say yes"); err != nil {
		t.Fatal(err)
	}
	body := (*bodies)[0]
	for _, want := range []string{"You are a focused sub-agent.", "Answer in French.", "say yes"} {
		if !strings.Contains(body, want) {
			t.Errorf("the model was not sent %q; the request was %s", want, body)
		}
	}
	if n := strings.Count(body, `"role":"system"`); n != 1 {
		t.Errorf("the request has %d system messages, want one: some models take no second; it was %s", n, body)
	}
}
