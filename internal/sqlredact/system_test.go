package sqlredact

import (
	"strings"
	"testing"
)

func TestForSystemKnowsDriverNames(t *testing.T) {
	for in, want := range map[string]Dialect{"pgx": Postgres, "pgx/v5": Postgres, "sqlite": SQLite, "mysql": MySQL} {
		if got := ForSystem(in); got != want {
			t.Errorf("ForSystem(%q) = %d, want %d", in, got, want)
		}
	}
}

func TestTextEscapesControlBytes(t *testing.T) {
	if got := Text("SELECT a\x1b FROM t", Postgres); strings.ContainsRune(got, 0x1b) {
		t.Fatalf("Text kept a raw escape: %q", got)
	}
}
