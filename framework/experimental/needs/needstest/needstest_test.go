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

func checkSealed(t *testing.T, want int, extra ...string) {
	t.Helper()
	s := &spy{TB: t}
	Sealed(s, extra...)
	if s.failed != want {
		t.Errorf("got %d refusals, want %d (extra=%v)", s.failed, want, extra)
	}
}

func TestSealedRefusesAnImportOutsideTheList(t *testing.T) {
	base := []string{"go/ast", "go/parser", "go/token", "path/filepath", "testing"}
	checkSealed(t, 1, base...)
	checkSealed(t, 0, append(base, "os")...)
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
			checkSealed(t, len(want))
			checkSealed(t, 0, want...)
		})
	}
}
