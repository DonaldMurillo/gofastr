package needstest

import (
	"slices"
	"testing"
)

type spy struct {
	testing.TB
	failed int
}

func (*spy) Helper()                 {}
func (s *spy) Errorf(string, ...any) { s.failed++ }

// This package reads files, so it is not sealed itself.
func TestSealedRefusesAnImportOutsideTheList(t *testing.T) {
	s := &spy{TB: t}
	Sealed(s, "go/ast", "go/parser", "go/token", "path/filepath", "testing")
	if s.failed != 1 {
		t.Errorf("os is imported and not allowed: %d refusals, want 1", s.failed)
	}
	s = &spy{TB: t}
	Sealed(s, "go/ast", "go/parser", "go/token", "os", "path/filepath", "testing")
	if s.failed != 0 {
		t.Errorf("every import is allowed: %d refusals, want 0", s.failed)
	}
	for _, reach := range []string{"database/sql", "net/http", "os", module + "framework", module + "framework/db"} {
		if slices.Contains(Allowed, reach) {
			t.Errorf("Allowed holds %s", reach)
		}
	}
}

func TestSealedRefusesTheEnvironmentsLocale(t *testing.T) {
	t.Chdir("testdata/envlocale")
	s := &spy{TB: t}
	Sealed(s)
	if s.failed != 1 {
		t.Errorf("i18n.EnvLocale reads the environment: %d refusals, want 1", s.failed)
	}
}
