package openai

import (
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/battery/ai"
)

func TestNewRefusesBadKeysAndModels(t *testing.T) {
	m := ai.Model{ID: "m"}
	for _, key := range []string{"", "a b", "a\nb", "a\rb", "a\tb", "key\n"} {
		if _, err := New(key, m); err != ai.ErrUnauthorized {
			t.Errorf("key %q: %v", key, err)
		}
	}
	for name, models := range map[string][]ai.Model{
		"none":     nil,
		"empty id": {{ID: ""}},
		"twice":    {m, {ID: "m", JSONSchema: true}},
	} {
		if _, err := New("k", models...); err != ai.ErrUnsupported {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestModelsIntersectAccountCatalog(t *testing.T) {
	p, err := New("k", ai.Model{ID: "absent"}, ai.Model{ID: "listed", JSONSchema: true})
	if err != nil {
		t.Fatal(err)
	}
	p.(*provider).client.Transport = mockAPI(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"data":[{"id":"listed"},{"id":"unapproved"}]}`))}, nil
	})
	got, err := p.Models(t.Context())
	if err != nil || !slices.Equal(got, []ai.Model{{ID: "listed", JSONSchema: true}}) {
		t.Fatal(got, err)
	}
}

func TestStreamRefusesSchemaOnPlainModel(t *testing.T) {
	p, err := New("k", ai.Model{ID: "m"})
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	p.(*provider).client.Transport = mockAPI(func(*http.Request) (*http.Response, error) {
		calls++
		return nil, http.ErrHandlerTimeout
	})
	q := ai.Request{Model: "m", Input: "q", Schema: &ai.Schema{Name: "s", Definition: []byte(`{}`)}}
	if err := p.Stream(t.Context(), q, func(string) error { return nil }); err != ai.ErrUnsupported || calls != 0 {
		t.Fatalf("%v after %d calls", err, calls)
	}
}

func TestStreamRefusesInvalidRequestWithoutNetwork(t *testing.T) {
	p, err := New("k", ai.Model{ID: "m"})
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	p.(*provider).client.Transport = mockAPI(func(*http.Request) (*http.Response, error) {
		calls++
		return nil, http.ErrHandlerTimeout
	})
	q := ai.Request{Model: "m", Input: "\xff"}
	if err := p.Stream(t.Context(), q, func(string) error { return nil }); err != ai.ErrInvalid || calls != 0 {
		t.Fatalf("%v after %d calls", err, calls)
	}
}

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
