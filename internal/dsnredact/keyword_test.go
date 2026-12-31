package dsnredact

import (
	"strings"
	"testing"

	"github.com/lib/pq"
)

func TestAssignmentsReadAsTheDriver(t *testing.T) {
	for _, dsn := range []string{
		"user=app host=h",
		"user = 'my app'\thost\n=\nh",
		`user='it\'s' host=h`,
		`user=a\ b\'c host=h`,
		"user=a'b host=h",
		"user='a'host=h",
		"user=old user=new host=h",
		"host=h user=",
	} {
		want, err := pq.NewConfig(dsn)
		if err != nil {
			t.Fatalf("lib/pq refuses %q: %v", dsn, err)
		}
		all, err := Assignments(dsn)
		got := map[string]string{}
		for _, a := range all {
			got[a.Key] = a.Value
		}
		if err != nil || got["user"] != want.User || got["host"] != want.Host {
			t.Errorf("Assignments(%q) = %q, %v; lib/pq reads user %q and host %q", dsn, got, err, want.User, want.Host)
		}
	}
}

func TestAssignmentsRefuseWithoutQuoting(t *testing.T) {
	for _, dsn := range []string{"host=h password=a hunter2", "password='hunter2", "=hunter2", `password='hunter2\'`} { // not-a-secret: test fixture
		if all, err := Assignments(dsn); err == nil || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("Assignments(%q) = %q, %v; want an error that quotes nothing", dsn, all, err)
		}
	}
}

func TestQuoteInsideAnUnquotedPassword(t *testing.T) {
	got := Redact("password=se'cret host=db")
	if strings.Contains(got, "cret") || !strings.Contains(got, "host=db") {
		t.Fatalf("Redact = %q", got)
	}
}
