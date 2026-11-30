package dsnredact

import (
	"strings"
	"testing"
)

func TestQuoteInsideAnUnquotedPassword(t *testing.T) {
	got := Redact("password=se'cret host=db")
	if strings.Contains(got, "cret") || !strings.Contains(got, "host=db") {
		t.Fatalf("Redact = %q", got)
	}
}
