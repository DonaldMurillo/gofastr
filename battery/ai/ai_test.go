package ai

import (
	"context"
	"errors"
	"strings"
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

// scripted is a misbehaving Provider: it lists models, yields chunks,
// ignores yield's errors unless honor is set, and returns ret.
type scripted struct {
	models  []Model
	chunks  []string
	honor   bool
	ret     error
	streams *int
	after   func()
}

func (s scripted) Models(ctx context.Context) ([]Model, error) { return s.models, ctx.Err() }
func (s scripted) Stream(_ context.Context, _ Request, yield Yield) error {
	if s.streams != nil {
		*s.streams++
	}
	for _, d := range s.chunks {
		if err := yield(d); err != nil && s.honor {
			return err
		}
	}
	if s.after != nil {
		s.after()
	}
	return s.ret
}

func TestRunDiscardsResultWhenProviderMisbehaves(t *testing.T) {
	m := []Model{{ID: "m"}}
	q := Request{Model: "m", Input: "q"}
	stop := errors.New("caller stopped")

	// The caller stops once and would accept later deltas: the stop must
	// stick even though the provider swallows it and keeps yielding.
	swallow := Registry{"p": scripted{models: m, chunks: []string{"partial", "more", "rest"}}}
	calls := 0
	once := func(string) error {
		if calls++; calls == 1 {
			return stop
		}
		return nil
	}
	if out, err := swallow.Run(t.Context(), "p", q, once); out != "" || err != stop || calls != 1 {
		t.Fatalf("provider swallowed the yield error: %q %v after %d yields", out, err, calls)
	}
	for name, chunks := range map[string][]string{
		"invalid then valid":   {"\xff", "ok"},
		"oversized then valid": {strings.Repeat("a", 1<<20+1), "ok"},
	} {
		r := Registry{"p": scripted{models: m, chunks: chunks}}
		if out, err := r.Run(t.Context(), "p", q, nil); out != "" || err != ErrInvalid {
			t.Errorf("%s: %q %v, want ErrInvalid", name, out, err)
		}
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	late := Registry{"p": scripted{models: m, chunks: []string{"partial"}, after: cancel}}
	if out, err := late.Run(ctx, "p", q, nil); out != "" || !errors.Is(err, context.Canceled) {
		t.Fatalf("provider returned nil after cancellation: %q %v", out, err)
	}

	ctx, cancel = context.WithCancel(t.Context())
	defer cancel()
	calls = 0
	cancelling := func(string) error { calls++; cancel(); return nil }
	keepsGoing := Registry{"p": scripted{models: m, chunks: []string{"a", "b", "c"}}}
	if out, err := keepsGoing.Run(ctx, "p", q, cancelling); out != "" || !errors.Is(err, context.Canceled) || calls != 1 {
		t.Fatalf("caller's yield ran after cancellation: %q %v after %d yields", out, err, calls)
	}
}

func TestRunBoundsOutput(t *testing.T) {
	m := []Model{{ID: "m"}}
	q := Request{Model: "m", Input: "q"}
	full := strings.Repeat("a", 1<<20)
	for name, tc := range map[string]struct {
		chunks []string
		want   error
	}{
		"exactly 1 MiB":   {[]string{full}, nil},
		"over 1 MiB":      {[]string{full, "a"}, ErrInvalid},
		"over in one go":  {[]string{full + "a"}, ErrInvalid},
		"invalid UTF-8":   {[]string{"ok", "\xff"}, ErrInvalid},
		"no output":       {nil, ErrIncomplete},
		"only empty text": {[]string{"", ""}, ErrIncomplete},
	} {
		r := Registry{"p": scripted{models: m, chunks: tc.chunks, honor: true}}
		out, err := r.Run(t.Context(), "p", q, nil)
		if err != tc.want || (err != nil) != (out == "") {
			t.Errorf("%s: len %d, %v; want %v", name, len(out), err, tc.want)
		}
	}
}

func TestRunRefusesInvalidRequestsBeforeTheProvider(t *testing.T) {
	ok := Request{Model: "m", Input: "q"}
	schema := func(name, def string) Request {
		return Request{Model: "m", Input: "q", Schema: &Schema{Name: name, Definition: []byte(def)}}
	}
	bad := map[string]Request{
		"empty input":             {Model: "m"},
		"input over 1 MiB":        {Model: "m", Input: strings.Repeat("a", 1<<20+1)},
		"instructions over 64KiB": {Model: "m", Input: "q", Instructions: strings.Repeat("a", 1<<16+1)},
		"input not UTF-8":         {Model: "m", Input: "\xff"},
		"instructions not UTF-8":  {Model: "m", Input: "q", Instructions: "\xff"},
		"schema without name":     schema("", `{}`),
		"schema name over 64":     schema(strings.Repeat("n", 65), `{}`),
		"schema over 64KiB":       schema("s", `{"a":"`+strings.Repeat("a", 65536)+`"}`),
		"schema not an object":    schema("s", `[]`),
		"schema not JSON":         schema("s", `{"a":`),
		"schema duplicate keys":   schema("s", `{"a":1,"a":2}`),
	}
	good := map[string]Request{
		"plain":                     ok,
		"input at 1 MiB":            {Model: "m", Input: strings.Repeat("a", 1<<20)},
		"instructions at 64KiB":     {Model: "m", Input: "q", Instructions: strings.Repeat("a", 1<<16)},
		"schema name at 64":         schema(strings.Repeat("n", 64), `{}`),
		"schema at 64KiB":           schema("s", `{"a":"`+strings.Repeat("a", 65536-8)+`"}`),
		"schema with leading space": schema("s", ` {"type":"object"}`),
	}
	streams := 0
	r := Registry{"p": scripted{models: []Model{{ID: "m", JSONSchema: true}}, chunks: []string{"x"}, streams: &streams}}
	for name, q := range bad {
		if _, err := r.Run(t.Context(), "p", q, nil); err != ErrInvalid {
			t.Errorf("%s: %v, want ErrInvalid", name, err)
		}
	}
	if streams != 0 {
		t.Fatalf("an invalid request reached the provider %d times", streams)
	}
	for name, q := range good {
		if _, err := r.Run(t.Context(), "p", q, nil); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestRunChecksModelSupportBeforeTheProvider(t *testing.T) {
	q := Request{Model: "m", Input: "q"}
	withSchema := Request{Model: "m", Input: "q", Schema: &Schema{Name: "s", Definition: []byte(`{}`)}}
	for name, tc := range map[string]struct {
		models []Model
		q      Request
	}{
		"schema on a model without it": {[]Model{{ID: "m"}}, withSchema},
		"model listed twice":           {[]Model{{ID: "m"}, {ID: "m", JSONSchema: true}}, q},
		"model not listed":             {[]Model{{ID: "other"}}, q},
		"empty model id":               {[]Model{{ID: ""}}, Request{Input: "q"}},
	} {
		streams := 0
		r := Registry{"p": scripted{models: tc.models, chunks: []string{"x"}, streams: &streams}}
		if _, err := r.Run(t.Context(), "p", tc.q, nil); err != ErrUnsupported || streams != 0 {
			t.Errorf("%s: %v after %d streams, want ErrUnsupported before any", name, err, streams)
		}
	}
}

func TestFakeReportsCancellation(t *testing.T) {
	f := Fake{Model: Model{ID: "m"}, Chunks: []string{"a"}}
	q := Request{Model: "m", Input: "q"}
	ctx, cancel := context.WithCancel(t.Context())
	if err := f.Stream(ctx, q, func(string) error { cancel(); return nil }); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel in last yield: %v", err)
	}
	f.Chunks = nil
	if err := f.Stream(ctx, q, func(string) error { return nil }); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled before any chunk: %v", err)
	}
}
