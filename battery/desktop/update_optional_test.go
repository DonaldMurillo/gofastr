package desktop

import (
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/battery/desktop/internal/update"
)

// optionalUnits is Notes.exe and its resources folder in a new directory,
// each at version have, with want staged beside them. "" is a version
// without the folder.
func optionalUnits(t *testing.T, have, want string) (dir, staged string, units []update.Unit) {
	t.Helper()
	dir, staged = t.TempDir(), t.TempDir()
	for at, version := range map[string]string{dir: have, staged: want} {
		files := map[string]string{"Notes.exe": "exe"}
		if version != "" {
			files["Notes.resources/helper"] = version
		}
		writeTree(t, at, files)
	}
	return dir, staged, []update.Unit{
		{Rel: "Notes.exe", Current: filepath.Join(dir, "Notes.exe")},
		{Rel: "Notes.resources", Current: filepath.Join(dir, "Notes.resources"), Optional: true},
	}
}

func writeTree(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, []byte(body), 0o600)); err != nil {
			t.Fatal(err)
		}
	}
}

// helpers is what each copy of the resources folder in dir holds, by its extension.
func helpers(t *testing.T, dir string) map[string]string {
	t.Helper()
	found, err := filepath.Glob(filepath.Join(dir, "Notes.resources*", "helper"))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, name := range found {
		body, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		out[strings.TrimPrefix(filepath.Base(filepath.Dir(name)), "Notes")] = string(body)
	}
	return out
}

func TestSwapTakesAnOptionalUnitEitherVersionLacks(t *testing.T) {
	for _, c := range []struct {
		have, want string
		after      map[string]string
	}{
		{"1", "2", map[string]string{".resources": "2", ".resources.old": "1"}},
		{"", "2", map[string]string{".resources": "2"}},
		{"1", "", map[string]string{".resources.old": "1"}},
		{"", "", map[string]string{}},
	} {
		b, _ := newTestBattery(t)
		u := &updater{b: b}
		dir, staged, units := optionalUnits(t, c.have, c.want)
		// What an interrupted update left must not come back.
		writeTree(t, dir, map[string]string{"Notes.resources.old/helper": "0", "Notes.resources.new/helper": "0"})
		if !u.swap(staged, units) {
			t.Fatalf("%q to %q: swap failed", c.have, c.want)
		}
		if got := helpers(t, dir); !maps.Equal(got, c.after) {
			t.Errorf("%q to %q: %v, want %v", c.have, c.want, got, c.after)
		}
	}
}

func TestSwapRollsBackAnOptionalUnit(t *testing.T) {
	for _, c := range []struct{ have, want string }{{"1", "2"}, {"", "2"}, {"1", ""}} {
		b, _ := newTestBattery(t)
		dir, staged, units := optionalUnits(t, c.have, c.want)
		units[0], units[1] = units[1], units[0] // the folder is swapped before the unit that fails
		u := &updater{b: b, rename: func(from, to string) error {
			if strings.HasSuffix(from, "Notes.exe.new") {
				return errors.New("in use")
			}
			return os.Rename(from, to)
		}}
		if u.swap(staged, units) {
			t.Fatalf("%q to %q: swap reported success", c.have, c.want)
		}
		if got := helpers(t, dir)[".resources"]; got != c.have {
			t.Errorf("%q to %q: the folder holds %q after the rollback, want %q", c.have, c.want, got, c.have)
		}
	}
}

// A copy to another disk can lose a file part way, to an antivirus program
// for example. That is not a version without the folder.
func TestSwapRefusesAHalfCopiedOptionalUnit(t *testing.T) {
	for _, have := range []string{"1", ""} {
		b, _ := newTestBattery(t)
		dir, staged, units := optionalUnits(t, have, "2")
		u := &updater{b: b, moveTree: func(src, dst string) error {
			if !strings.HasSuffix(src, "Notes.resources") {
				return update.MoveTree(src, dst)
			}
			writeTree(t, dst, map[string]string{"first": "2"})
			return &fs.PathError{Op: "open", Path: filepath.Join(src, "helper"), Err: fs.ErrNotExist}
		}}
		if u.swap(staged, units) {
			t.Errorf("from %q: swap reported success with half the folder", have)
		}
		if got := helpers(t, dir)[".resources"]; got != have {
			t.Errorf("from %q: the folder holds %q, want the installed copy", have, got)
		}
		if _, err := os.Lstat(filepath.Join(dir, "Notes.exe.old")); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("from %q: the executable was moved: %v", have, err)
		}
	}
}

func TestSwapStillNeedsARequiredUnit(t *testing.T) {
	b, _ := newTestBattery(t)
	dir, staged, units := optionalUnits(t, "1", "2")
	if err := os.Remove(filepath.Join(staged, "Notes.exe")); err != nil {
		t.Fatal(err)
	}
	if (&updater{b: b}).swap(staged, units) {
		t.Fatal("swap accepted an update without its executable")
	}
	if got := helpers(t, dir)[".resources"]; got != "1" {
		t.Fatalf("the folder holds %q, want the installed copy", got)
	}
}
