package dsnredact_test

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"strings"
	"testing"

	"github.com/lib/pq"

	"github.com/DonaldMurillo/gofastr/internal/dsnredact"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
)

// net/url and lib/pq quote an address they cannot read, and a "#" or a
// space in the password is enough to make it unreadable.
func TestErrorHidesTheAddress(t *testing.T) {
	for _, dsn := range pgtest.UnreadableDSNs {
		_, err := pq.NewConfig(dsn)
		if err == nil || !strings.Contains(err.Error(), "hunter2") {
			t.Fatalf("%s: lib/pq said %v, so this checks nothing", dsn, err)
		}
		got := dsnredact.Error(fmt.Errorf("migrate lock: %w", err))
		pgtest.HidesUnreadableDSN(t, dsn, got.Error())
		if !strings.HasPrefix(got.Error(), "migrate lock: ") {
			t.Errorf("%s: %q lost what the caller said before it", dsn, got)
		}
		pgtest.HidesUnreadableDSN(t, dsn+" as text", dsnredact.Text("build: "+err.Error()))
	}
	for _, text := range []string{
		// What a server says when the whole address became a setting's name.
		`pq: unrecognized configuration parameter ""postgres://u:hunter2@h/db?sslmode" (42704)`,
		`pq: unrecognized configuration parameter "POSTGRES://u:hunter2@h/db?sslmode" (42704)`,
		`missing "=" after "hunter2" in connection info string`,
		`cannot use postgres://u:hunter2@h/db`,
	} {
		pgtest.HidesUnreadableDSN(t, text, dsnredact.Text(text))
	}
}

func TestErrorKeepsWhatIsNotTheAddress(t *testing.T) {
	_, parseErr := url.Parse(pgtest.UnreadableDSNs[0])
	got := dsnredact.Error(errors.Join(fmt.Errorf("open: %w", parseErr), &fs.PathError{Op: "read", Path: "x", Err: context.Canceled}))
	var path *fs.PathError
	if !errors.Is(got, context.Canceled) || !errors.As(got, &path) || !strings.Contains(got.Error(), "read x: ") {
		t.Errorf("%v lost the error beside the address", got)
	}
	var address *url.Error
	if errors.As(got, &address) {
		t.Errorf("errors.As still hands out the address: %v", address)
	}
	for _, err := range []error{
		nil,
		context.Canceled,
		&url.Error{Op: "Get", URL: "https://api.example/x", Err: context.DeadlineExceeded},
		errors.New("cannot reach postgres://u@h:5432/db: connection refused"),
		errors.New(`pq: unrecognized configuration parameter "timezon" (42704)`),
	} {
		if got := dsnredact.Error(err); got != err {
			t.Errorf("Error(%v) = %v, want it unchanged", err, got)
		}
	}
}
