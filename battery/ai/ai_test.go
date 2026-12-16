package ai

import (
	"context"
	"errors"
	"testing"
)

func TestRun(t *testing.T) {
	f := Fake{Model: Model{ID: "m"}, Chunks: []string{"a", "b"}}
	r := Registry{"plan": f, "api": Fake{Model: f.Model, Chunks: []string{"billed"}}}
	q := Request{Model: "m", Input: "query"}
	if got, err := r.Run(t.Context(), "plan", q, nil); got != "ab" || err != nil {
		t.Fatal(got, err)
	}
	for _, id := range []string{"", "missing"} {
		if _, err := r.Run(t.Context(), id, q, nil); err != ErrUnsupported {
			t.Fatal(err)
		}
	}
	q.Schema = &Schema{Name: "draft", Definition: []byte("{}")}
	if _, err := r.Run(t.Context(), "plan", q, nil); err != ErrUnsupported {
		t.Fatal(err)
	}
	q.Schema = nil
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if out, err := r.Run(ctx, "plan", q, func(string) error { cancel(); return nil }); out != "" || !errors.Is(err, context.Canceled) {
		t.Fatal(out, err)
	}
	f.Failure = ErrLimit
	r["plan"] = f
	if out, err := r.Run(t.Context(), "plan", q, nil); out != "" || err != ErrLimit {
		t.Fatal(out, err)
	}
	f.Failure = ErrUnavailable
	r["plan"] = f
	if out, err := r.Run(t.Context(), "plan", q, nil); out != "" || err != ErrUnavailable {
		t.Fatal(out, err)
	}
}
func TestDecode(t *testing.T) {
	type ticket struct {
		Title string `json:"title"`
	}
	validate := func(v ticket) error {
		if v.Title == "" {
			return ErrInvalid
		}
		return nil
	}
	if v, err := Decode(`{"title":"x"}`, validate); err != nil || v.Title != "x" {
		t.Fatal(v, err)
	}
	for _, bad := range []string{`null`, `{}`, `{"title":"a","title":"b"}`, `{"title":"a","Title":"b"}`, `{"title":"a","owner":1}`, `{"title":"a"}{}`} {
		if _, err := Decode(bad, validate); err == nil {
			t.Fatal(bad)
		}
	}
}
