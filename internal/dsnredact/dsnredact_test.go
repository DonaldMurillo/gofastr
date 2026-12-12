package dsnredact

import (
	"strings"
	"testing"
)

// TestRedact is the canonical table for the one DSN redactor, lifted from
// cmd/gofastr's proven rules plus every probe shape the round-5 red tests
// pinned on the drifted twins (testdb cut at the FIRST '@' so an '@'
// inside the password leaked its tail; pgtest returned key=value DSNs
// verbatim).
func TestRedact(t *testing.T) {
	cases := []struct {
		name string
		in   string
		// want, when non-empty, is the exact expected output.
		want string
		// leaks, when non-empty, are substrings that must NOT appear.
		leaks []string
		// keeps, when non-empty, are substrings that MUST appear.
		keeps []string
	}{
		{
			name: "url password masked, host kept",
			in:   "postgres://admin:hunter2@db.example:5432/app",
			want: "postgres://admin@db.example:5432/app",
		},
		{
			name:  "at inside password fully masked (last-@ cut)",
			in:    "postgres://admin:p@ss@db.example:5432/app",
			leaks: []string{"p@ss", "ss@", "hunter"},
			keeps: []string{"db.example:5432/app"},
		},
		{
			name:  "unparsable url userinfo cut textually",
			in:    "postgres://admin:bad%zz@db.example:5432/app",
			leaks: []string{"bad%zz"},
			keeps: []string{"db.example"},
		},
		{
			name: "passwordless url round-trips verbatim",
			in:   "postgres://admin@db.example:5432/app",
			want: "postgres://admin@db.example:5432/app",
		},
		{
			name: "key=value password pair dropped",
			in:   "host=localhost user=admin password=hunter2 dbname=app",
			want: "host=localhost user=admin dbname=app",
		},
		{
			name:  "single-quoted password with space dropped whole",
			in:    "host=localhost password='quoted secret' user=admin", // not-a-secret: redaction fixture, the password is the thing being scrubbed
			leaks: []string{"quoted secret"},
			keeps: []string{"host=localhost", "user=admin"},
		},
		{
			name: "passwordless key=value round-trips verbatim",
			in:   "host=localhost user=admin dbname=app sslmode=disable",
			want: "host=localhost user=admin dbname=app sslmode=disable",
		},
		{
			name: "sqlite file dsn untouched",
			in:   "file:/var/lib/app/data.db?_fk=1",
			want: "file:/var/lib/app/data.db?_fk=1",
		},
		{
			name: "url with query after path cuts userinfo at last @ before path",
			in:   "postgres://u:p@h.io:5432/db?sslmode=disable",
			want: "postgres://u@h.io:5432/db?sslmode=disable",
		},
		{
			name: "empty dsn untouched",
			in:   "",
			want: "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Redact(tc.in)
			if tc.want != "" && got != tc.want {
				t.Errorf("Redact(%q) = %q, want %q", tc.in, got, tc.want)
			}
			for _, leak := range tc.leaks {
				if strings.Contains(got, leak) {
					t.Errorf("SECURITY: [dsnredact] Redact(%q) = %q leaks %q", tc.in, got, leak)
				}
			}
			for _, keep := range tc.keeps {
				if !strings.Contains(got, keep) {
					t.Errorf("SECURITY: [dsnredact] Redact(%q) = %q lost %q (the redactor strips credentials, not configuration)", tc.in, got, keep)
				}
			}
		})
	}
}

func TestRedactNetworkPathUserinfo(t *testing.T) {
	for _, test := range []struct{ dsn, want string }{
		{"//user:secret@db", "//user@db"},
		{"//user:secret@db/app?password=querysecret&sslmode=require", "//user@db/app?sslmode=require"},
	} {
		if !HasSecret(test.dsn) {
			t.Fatalf("credentialed network path classified as public: %q", test.dsn)
		}
		got := Redact(test.dsn)
		if got != test.want {
			t.Errorf("Redact(%q) = %q, want %q", test.dsn, got, test.want)
		}
		if Redact(got) != got {
			t.Errorf("redaction is not idempotent: %q", got)
		}
	}
}

// TestRedactIdempotent: redacting an already-redacted DSN is a no-op (a
// logged-then-redacted-again value must not keep shrinking).
func TestRedactIdempotent(t *testing.T) {
	once := Redact("postgres://admin:hunter2@db.example:5432/app")
	if again := Redact(once); again != once {
		t.Errorf("Redact not idempotent: %q → %q", once, again)
	}
	kv := Redact("host=localhost password=hunter2 user=admin")
	if again := Redact(kv); again != kv {
		t.Errorf("Redact not idempotent on key=value: %q → %q", kv, again)
	}
}

func TestQueryPasswords(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"file:/tmp/my  data.db?password=one&_fk=1", "file:/tmp/my%20%20data.db?_fk=1"},
		{"//db/app?PASSWORD=one", "//db/app"},
		{"//db/app password=fixture", "//db/app"},
		{"//db password=fixture", "//db"},
		{"postgres://user:fixture password=part@db/app", "postgres://"},
		{"//user:1234 sslpassword=part@db/app", "//"},
		{"postgres://db:5432/app password=part@example.test", "postgres://"},
		{"postgres://user:1234/fixture password=part@db/app", "postgres://"},
		{"//user:first@second/fixture password=part@db/app", "//"},
		{"DATABASE_URL=postgres://user:fixture@db/app", "[REDACTED]"},
		{"host=db postgres://user:fixture@db/app", "[REDACTED]"},
		{"host=db other='postgres://user:fixture@db/app'", "[REDACTED]"},
		{"//u:bad%zz@db/app sslpassword=fixture", "//u@db/app"},
		{"//u:fixture@db/app?password=one PASSWORD = 'two words'", "//u@db/app"}, // not-a-secret: mixed DSN fixture
		{"//u:bad%zz@db/app?password=one", "//u@db/app"},
		{"//db/app?password=one%zz", "//db/app"},
		{"//u:bad/part@db/app", "//"},
		{"postgres://db/app?SSLPASSWORD=one", "postgres://db/app"},
		{"postgres://db/app?password=one", "postgres://db/app"},
		{"postgres://db/app?%70assword=two&sslmode=require", "postgres://db/app?sslmode=require"},
		{"postgres://u:p=@db/app?password=one&opt=a%20b&PASSWORD=two", "postgres://u@db/app?opt=a+b"},
		{"postgres://u:bad%zz@db/app?password=x%zz&sslmode=require", "postgres://u@db/app"},
		{"host=db password='https://example.test/?password=one' user=u", "host=db user=u"}, // not-a-secret: quoted URL fixture
	} {
		if !HasSecret(tc.in) {
			t.Errorf("missed credential in %q", tc.in)
		}
		if got := Redact(tc.in); got != tc.want || Redact(got) != got {
			t.Errorf("Redact(%q) = %q, want stable %q", tc.in, got, tc.want)
		}
	}
}
