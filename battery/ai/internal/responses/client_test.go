package responses

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/battery/ai"
)

const delta = "data: {\"type\":\"response.output_text.delta\",\"delta\":\"ok\"}\n\n"
const completed = "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\"}}\n\n"

func TestRequireCompletion(t *testing.T) {
	for _, tail := range []string{"", "data: [DONE]\n\n", "event: error\n" + completed, "data: {}\n\n", strings.Replace(completed, "\"completed\"", "\"failed\"", 1), "data: {\"type\":\"response.incomplete\"}\n\n" + completed, "data: {\"type\":\"error\"}\n\n" + completed} {
		if err := consume(t.Context(), strings.NewReader(delta+tail), func(string) error { return nil }); err != ai.ErrIncomplete {
			t.Fatalf("%q: %v", tail, err)
		}
	}
	if err := consume(t.Context(), strings.NewReader(delta+completed), func(string) error { return context.Canceled }); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

type mock func(*http.Request) (*http.Response, error)

func (m mock) RoundTrip(r *http.Request) (*http.Response, error) { return m(r) }

func TestPlanCatalogAndRequest(t *testing.T) {
	c := Client{Transport: mock(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "api.openai.com" || r.URL.Scheme != "https" || r.Header.Get("Authorization") != "Bearer demo" {
			t.Fatal("wrong origin or authorization")
		}
		body := `{"models":[{"slug":"m","visibility":"list"},{"slug":"hidden"}]}`
		switch r.URL.Path {
		case "/v1/models":
		case "/v1/responses":
			data, err := io.ReadAll(r.Body)
			if err != nil || string(data) != `{"input":[{"content":"q","role":"user"}],"model":"m","store":false,"stream":true}` {
				t.Fatal(string(data), err)
			}
			body = delta + completed
		default:
			t.Fatal(r.URL.Path)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	ms, err := c.Models(t.Context(), "demo", true)
	if err != nil || len(ms) != 1 || ms[0].ID != "m" {
		t.Fatal(ms, err)
	}
	var result string
	err = c.Stream(t.Context(), "demo", ai.Request{Model: "m", Input: "q"}, func(s string) error { result += s; return nil })
	if err != nil || result != "ok" {
		t.Fatal(result, err)
	}
}
func TestRedirectAndProviderError(t *testing.T) {
	for _, status := range []int{307, 401, 429, 500} {
		calls := 0
		c := Client{Transport: mock(func(r *http.Request) (*http.Response, error) {
			calls++
			return &http.Response{StatusCode: status, Header: http.Header{"Location": {"https://example.org"}}, Body: io.NopCloser(strings.NewReader("sensitive"))}, nil
		})}
		_, err := c.Models(t.Context(), "sensitive", false)
		if err == nil || calls != 1 || strings.Contains(err.Error(), "sensitive") {
			t.Fatal(status)
		}
	}
}

func TestMalformedAfterDelta(t *testing.T) {
	for _, data := range []string{
		`{"type":"response.output_text.delta","delta":null}`,
		`{"type":"response.output_text.delta"}`,
		`{"type":"error","type":"response.completed","response":{"status":"completed"}}`,
		`{"type":"response.completed","response":{"status":"completed","error":{"code":"failed"}}}`,
		`{"type":"response.completed","response":{"status":"completed","incomplete_details":{}}}`,
	} {
		err := consume(t.Context(), strings.NewReader(delta+"data: "+data+"\n\n"+completed), func(string) error { return nil })
		if err != ai.ErrIncomplete {
			t.Fatal(data, err)
		}
	}
}
