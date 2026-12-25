package gate

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control"
)

func TestCheckHostOrigin(t *testing.T) {
	hosts, origins := []string{"127.0.0.1:9", "localhost:9"}, []string{"http://127.0.0.1:9", "http://localhost:9"}
	for _, tc := range []struct {
		host, origin string
		hosts        []string
		want         error
	}{
		{"127.0.0.1:9", "", hosts, nil}, {"127.0.0.1:9", "http://127.0.0.1:9", hosts, nil},
		{"LOCALHOST:9", "HTTP://LOCALHOST:9", hosts, nil}, {"localho\u017ft:9", "", hosts, ErrHostRefused},
		{"localhost:9", "http://localho\u017ft:9", hosts, ErrOriginRefused}, {"evil.example:9", "", hosts, ErrHostRefused},
		{"127.0.0.1:9", "http://evil.example", hosts, ErrOriginRefused}, {"127.0.0.1:9", "null", hosts, ErrOriginRefused},
		{"anything", "", nil, nil}, {"anything", "http://127.0.0.1:9", nil, nil},
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.Host = tc.host
		if tc.origin != "" {
			r.Header.Set("Origin", tc.origin)
		}
		if got := CheckHostOrigin(r, tc.hosts, origins); !errors.Is(got, tc.want) {
			t.Errorf("Host %q Origin %q: got %v, want %v", tc.host, tc.origin, got, tc.want)
		}
	}
	r := httptest.NewRequest("GET", "/", nil)
	r.Header.Set("Origin", "http://127.0.0.1:9")
	if CheckHostOrigin(r, nil, nil) == nil {
		t.Error("empty AllowedOrigins admitted a browser Origin")
	}
}

func TestTokenSourceOrder(t *testing.T) {
	r := httptest.NewRequest("GET", "/?token=q", nil)
	if Token(r) != "q" {
		t.Error("query token not read")
	}
	r.Header.Set("Authorization", "Bearer b")
	if Token(r) != "b" {
		t.Error("Bearer does not win over query")
	}
	r.Header.Set("X-Harness-Token", "x")
	if Token(r) != "x" {
		t.Error("X-Harness-Token does not win over Bearer")
	}
	r = httptest.NewRequest("GET", "/", nil)
	r.Header.Set("Authorization", "Basic abc")
	if Token(r) != "" {
		t.Error("non-Bearer Authorization read as token")
	}
}

func TestRevokedClosesOnFirstFailure(t *testing.T) {
	fail := make(chan struct{})
	ch := Revoked(t.Context(), time.Millisecond, func() error {
		select {
		case <-fail:
			return errors.New("revoked")
		default:
			return nil
		}
	})
	select {
	case <-ch:
		t.Fatal("closed while token still verifies")
	case <-time.After(20 * time.Millisecond):
	}
	close(fail)
	select {
	case <-ch:
	case <-time.After(2 * time.Second):
		t.Fatal("did not close once token stopped verifying")
	}
}

func TestRevokedNegativeIntervalIsAlreadyClosed(t *testing.T) {
	select {
	case <-Revoked(context.Background(), -time.Second, func() error { return nil }):
	case <-time.After(50 * time.Millisecond):
		t.Fatal("negative recheck interval did not return closed channel")
	}
}

func TestStreamEventsWithoutASeatOpensNothing(t *testing.T) {
	rec, ch := httptest.NewRecorder(), make(chan control.EventEnvelope)
	close(ch)
	StreamEvents(context.Background(), rec, rec, nil, ch, nil)
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" || rec.Header().Get("Content-Type") == "text/event-stream" {
		t.Fatalf("seatless stream answered %d Content-Type %q", rec.Code, rec.Header().Get("Content-Type"))
	}
}
