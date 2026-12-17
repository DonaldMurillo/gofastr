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

func TestStatusMapsToSentinel(t *testing.T) {
	for status, want := range map[int]error{
		201: ai.ErrUnavailable,
		204: ai.ErrUnavailable,
		307: ai.ErrUnavailable,
		400: ai.ErrUnsupported,
		401: ai.ErrUnauthorized,
		403: ai.ErrUnsupported,
		404: ai.ErrUnsupported,
		429: ai.ErrLimit,
		500: ai.ErrUnavailable,
		503: ai.ErrUnavailable,
	} {
		c := Client{Transport: mock(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(`{"data":[{"id":"m"}]}`))}, nil
		})}
		if _, err := c.Models(t.Context(), "k", false); err != want {
			t.Errorf("%d: %v, want %v", status, err, want)
		}
	}
}

func TestTransportFailures(t *testing.T) {
	calls := 0
	c := Client{Transport: mock(func(*http.Request) (*http.Response, error) {
		calls++
		return nil, errors.New("dial tcp: sensitive")
	})}
	if _, err := c.Models(t.Context(), "", false); err != ai.ErrUnauthorized || calls != 0 {
		t.Fatalf("empty key: %v after %d calls", err, calls)
	}
	if _, err := c.Models(t.Context(), "k", false); err != ai.ErrUnavailable {
		t.Fatalf("transport error: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := c.Models(ctx, "k", false); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled: %v", err)
	}
}

func TestStreamRequiresEventStream(t *testing.T) {
	for ct, want := range map[string]error{
		"application/json":                 ai.ErrIncomplete,
		"text/html; charset=utf-8":         ai.ErrIncomplete,
		"text/event-stream; charset=utf-8": nil,
	} {
		c := Client{Transport: mock(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {ct}}, Body: io.NopCloser(strings.NewReader(delta + completed))}, nil
		})}
		yields := 0
		err := c.Stream(t.Context(), "k", ai.Request{Model: "m", Input: "q"}, func(string) error { yields++; return nil })
		if err != want || (want != nil && yields != 0) {
			t.Errorf("%q: %v after %d yields, want %v", ct, err, yields, want)
		}
	}
}

func TestFailureEventsBeforeCompletion(t *testing.T) {
	for _, typ := range []string{"response.refusal.delta", "response.refusal.done", "response.failed", "response.error"} {
		ev := "data: {\"type\":\"" + typ + "\",\"delta\":\"no\"}\n\n"
		if err := consume(t.Context(), strings.NewReader(delta+ev+completed), func(string) error { return nil }); err != ai.ErrIncomplete {
			t.Errorf("%s: %v", typ, err)
		}
	}
}

func TestConsumeStopsOnCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	yields := 0
	err := consume(ctx, strings.NewReader(delta+completed), func(string) error { yields++; return nil })
	if !errors.Is(err, context.Canceled) || yields != 0 {
		t.Fatalf("%v after %d yields", err, yields)
	}
}

func TestAPIKeyCatalogDropsMalformedListings(t *testing.T) {
	long := strings.Repeat("m", 201)
	for body, want := range map[string]string{
		`{"data":[{"id":"m"},{"id":""},{"id":"` + long + `"}]}`: "m",
		`{"data":[{"id":"` + long[:200] + `"}]}`:                long[:200],
	} {
		c := Client{Transport: mock(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
		})}
		ms, err := c.Models(t.Context(), "k", false)
		if err != nil || len(ms) != 1 || ms[0].ID != want {
			t.Errorf("%.40s: %v %v", body, ms, err)
		}
	}
	for _, body := range []string{`{}`, `{"data":null}`, `not json`} {
		c := Client{Transport: mock(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
		})}
		if _, err := c.Models(t.Context(), "k", false); err != ai.ErrUnavailable {
			t.Errorf("%s: %v, want ErrUnavailable", body, err)
		}
	}
}

func TestConsumeReportsAnOverlongLineAsUnavailable(t *testing.T) {
	line := "data: " + strings.Repeat("a", 2<<20) + "\n\n"
	if err := consume(t.Context(), strings.NewReader(delta+line+completed), func(string) error { return nil }); err != ai.ErrUnavailable {
		t.Fatalf("%v, want ErrUnavailable", err)
	}
}

func TestStreamValidatesRequestBeforeSending(t *testing.T) {
	calls := 0
	c := Client{Transport: mock(func(*http.Request) (*http.Response, error) {
		calls++
		return nil, errors.New("unexpected request")
	})}
	for name, q := range map[string]ai.Request{
		"empty input":       {Model: "m"},
		"invalid UTF-8":     {Model: "m", Input: "\xff"},
		"bad instructions":  {Model: "m", Input: "q", Instructions: "\xff"},
		"oversized input":   {Model: "m", Input: strings.Repeat("a", 1<<20+1)},
		"unnamed schema":    {Model: "m", Input: "q", Schema: &ai.Schema{Definition: []byte(`{}`)}},
		"non-object schema": {Model: "m", Input: "q", Schema: &ai.Schema{Name: "s", Definition: []byte(`[]`)}},
	} {
		if err := c.Stream(t.Context(), "k", q, func(string) error { return nil }); err != ai.ErrInvalid {
			t.Errorf("%s: %v", name, err)
		}
	}
	if calls != 0 {
		t.Fatalf("%d requests sent", calls)
	}
}
