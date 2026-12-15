package openai

import (
	"fmt"
	"github.com/DonaldMurillo/gofastr/battery/ai"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestExplicitBilling(t *testing.T) {
	if _, err := New(""); err == nil {
		t.Fatal("missing key")
	}
	m := ai.Model{ID: "m"}
	if _, err := New("sample", m, m); err == nil {
		t.Fatal("ambiguous model")
	}
	p, err := New("sample", m)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(fmt.Sprintf("%v %#v", p, p), "sample") {
		t.Fatal("key formatted")
	}
	if err = p.Stream(t.Context(), ai.Request{Model: "other"}, nil); err != ai.ErrUnsupported {
		t.Fatal(err)
	}
}

type mockAPI func(*http.Request) (*http.Response, error)

func (m mockAPI) RoundTrip(r *http.Request) (*http.Response, error) { return m(r) }
func TestBilledSchema(t *testing.T) {
	p, err := New("sample", ai.Model{ID: "allowed", JSONSchema: true})
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	p.(*provider).client.Transport = mockAPI(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Header.Get("Authorization") != "Bearer sample" {
			t.Fatal("authorization")
		}
		data := `{"data":[{"id":"unapproved"},{"id":"allowed"}]}`
		if r.Method == "POST" {
			b, err := io.ReadAll(r.Body)
			if err != nil || !strings.Contains(string(b), `"text":{"format":{"name":"test","schema":{"type":"object"},"strict":true,"type":"json_schema"}}`) {
				t.Fatal("format")
			}
			data = "data: {\"type\":\"response.output_text.delta\",\"delta\":\"{}\"}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"error\":null}}\n\n"
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(data))}, nil
	})
	q := ai.Request{Model: "allowed", Input: "query", Schema: &ai.Schema{Name: "test", Definition: []byte(`{"type":"object"}`)}}
	if p.Stream(t.Context(), q, nil) != ai.ErrInvalid || calls != 0 {
		t.Fatal("nil callback reached network")
	}
	result, err := ai.Registry{"api": p}.Run(t.Context(), "api", q, nil)
	if err != nil || result != "{}" || calls != 2 {
		t.Fatal(result, err, calls)
	}
}
