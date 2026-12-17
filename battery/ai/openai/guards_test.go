package openai

import (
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
