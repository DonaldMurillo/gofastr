// Package providertest contains shared checks for provider adapters.
package providertest

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/provider"
)

type (
	// CapturedChat records the one chat request a CaptureChatServer saw.
	CapturedChat struct {
		Headers map[string]string
		Body    RequestBody
	}
	// RequestBody is the subset of an OpenAI Chat Completions request the adapter tests check.
	RequestBody struct {
		Model    string `json:"model"`
		Stream   bool   `json:"stream"`
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
	}
)

// CaptureChatServer serves a single chat request, recording headerNames and the decoded body, then responds with stop+usage SSE.
func CaptureChatServer(t testing.TB, headerNames ...string) (string, *CapturedChat) {
	t.Helper()
	got := &CapturedChat{Headers: map[string]string{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, name := range headerNames {
			got.Headers[name] = r.Header.Get(name)
		}
		got.Body = DecodeRequestBody(t, r.Body)
		w.Header().Set("Content-Type", "text/event-stream") //gofastr:allow(unseated) test-only SSE fixture; no production stream surface
		fmt.Fprint(w, StopUsageSSE(1, 1))
	}))
	t.Cleanup(srv.Close)
	return srv.URL, got
}

// AssertChatRequestBody checks the wire shape every provider adapter
// must send: the request's model, streaming mode, the system prompt as
// the first message, and the user text block as a user message.
func AssertChatRequestBody(t testing.TB, body RequestBody) {
	t.Helper()
	if body.Model != "m" || !body.Stream || len(body.Messages) != 2 ||
		body.Messages[0].Role != "system" || body.Messages[0].Content != "sys" ||
		body.Messages[1].Role != "user" || body.Messages[1].Content != "hello world" {
		t.Fatalf("unexpected request body: %+v", body)
	}
}
func AssertChatHTTPError401(t testing.TB, newProvider func(baseURL string) provider.Provider, name string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(401)
		_, _ = w.Write([]byte("invalid key"))
	}))
	defer srv.Close()
	if _, err := newProvider(srv.URL).Chat(context.Background(), &provider.Request{Model: "m"}); err == nil || err.Error() != name+": HTTP 401: invalid key" {
		t.Fatalf("err = %v", err)
	}
}

// DecodeRequestBody reads r into a RequestBody, failing t on error.
func DecodeRequestBody(t testing.TB, r io.Reader) RequestBody {
	t.Helper()
	raw, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if err := handler.CheckObjectKeys(raw, strings.ToLower); err != nil {
		t.Fatalf("ambiguous body %q: %v", raw, err)
	}
	var body RequestBody
	//gofastr:allow(GOFASTR1407) subset decode, guarded by the CheckObjectKeys walk above
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("unmarshal body %q: %v", raw, err)
	}
	return body
}
func StopUsageSSE(prompt, completion int) string {
	return fmt.Sprintf("data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":%d,\"completion_tokens\":%d}}\n\ndata: [DONE]\n\n", prompt, completion)
}

// AssertStreamingParse checks the text, stop and usage events a provider streams from a scripted SSE body.
func AssertStreamingParse(t testing.TB, newProvider func(baseURL string) provider.Provider) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream") //gofastr:allow(unseated) test-only SSE fixture; no production stream surface
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Hel\"}}]}\n\ndata: {\"choices\":[{\"delta\":{\"content\":\"lo\"}}]}\n\n"+StopUsageSSE(12, 3))
	}))
	defer srv.Close()
	ch, err := newProvider(srv.URL).Chat(context.Background(), &provider.Request{Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	var text strings.Builder
	var deltas, stops int
	var usage *provider.Usage
	for ev := range ch {
		switch ev.Kind {
		case provider.KindTextDelta:
			deltas++
			text.WriteString(ev.Text)
		case provider.KindStop:
			stops++
		case provider.KindUsage:
			usage = ev.Usage
		case provider.KindError:
			t.Fatalf("unexpected KindError: %v", ev.Err)
		}
	}
	if deltas < 1 || text.String() != "Hello" || stops < 1 || usage == nil || usage.InputTokens != 12 || usage.OutputTokens != 3 {
		t.Fatalf("deltas=%d text=%q stops=%d usage=%+v", deltas, text.String(), stops, usage)
	}
}
