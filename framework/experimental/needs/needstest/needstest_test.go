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

func TestSealedRefusesWhatReadsTheEnvironment(t *testing.T) {
	for dir, want := range map[string][]string{
		"envlocale": {module + "core/i18n.EnvLocale"},
		"timezone":  {"time.LoadLocation", "time.Local"},
		"dotimport": {"time.Local"},
		"namesake":  nil,
	} {
		t.Run(dir, func(t *testing.T) {
			t.Chdir("testdata/" + dir)
			s := &spy{TB: t}
			Sealed(s)
			if s.failed != len(want) {
				t.Errorf("%d refusals, want %d for %v", s.failed, len(want), want)
			}
			s = &spy{TB: t}
			Sealed(s, want...)
			if s.failed != 0 {
				t.Errorf("%v is allowed: %d refusals, want 0", want, s.failed)
			}
		})
	}
}
