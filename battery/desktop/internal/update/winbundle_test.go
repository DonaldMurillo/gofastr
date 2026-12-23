package update

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/winversion"
	"github.com/DonaldMurillo/gofastr/internal/winversion/winversiontest"
)

// windowsBundle writes the root folder of a Windows archive whose
// executable names the resources folder holding helper, "" for none.
func windowsBundle(t *testing.T, helper string) string {
	t.Helper()
	dir := t.TempDir()
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	info := winversion.Info{Name: "Notes", ID: "dev.gofastr.notes", Version: "1.2.0"}
	if helper != "" {
		folder := filepath.Join(dir, "Notes.resources")
		if err := os.Mkdir(folder, 0o700); err != nil {
			t.Fatal(err)
		}
		write("Notes.resources/helper.exe", helper)
		var err error
		if info.Resources, err = folderDigest(folder); err != nil {
			t.Fatal(err)
		}
	}
	write(WebView2LoaderName, "loader")
	write("Notes.exe", string(winversiontest.PE(0x20b, winversion.Render(info), 0)))
	return dir
}

func checkBundle(dir string) (BundleInfo, error) {
	if err := CheckWindowsBundle(dir, "Notes"); err != nil {
		return BundleInfo{}, err
	}
	return ReadWindowsBundleInfo(dir, "Notes")
}

func TestWindowsBundleHoldsTheFolderItsExecutableNames(t *testing.T) {
	for _, helper := range []string{"", "helper 1.2.0"} {
		info, err := checkBundle(windowsBundle(t, helper))
		if err != nil || info.Identifier != "dev.gofastr.notes" || info.ShortVersion != "1.2.0" || (info.Resources != "") != (helper != "") {
			t.Errorf("helper %q: %+v, %v", helper, info, err)
		}
	}
	for name, change := range map[string]func(dir string) error{
		"a changed helper": func(dir string) error {
			return os.WriteFile(filepath.Join(dir, "Notes.resources", "helper.exe"), []byte("evil"), 0o600)
		},
		"a helper added": func(dir string) error {
			return os.WriteFile(filepath.Join(dir, "Notes.resources", "evil.exe"), nil, 0o600)
		},
		"no folder":       func(dir string) error { return os.RemoveAll(filepath.Join(dir, "Notes.resources")) },
		"another file":    func(dir string) error { return os.WriteFile(filepath.Join(dir, "README.txt"), nil, 0o600) },
		"another folder":  func(dir string) error { return os.Mkdir(filepath.Join(dir, "Other.resources"), 0o700) },
		"no loader":       func(dir string) error { return os.Remove(filepath.Join(dir, WebView2LoaderName)) },
		"a loader folder": func(dir string) error { return replaceWithFolder(filepath.Join(dir, WebView2LoaderName)) },
	} {
		dir := windowsBundle(t, "helper 1.2.0")
		if err := change(dir); err != nil {
			t.Fatal(err)
		}
		if info, err := checkBundle(dir); !errors.Is(err, ErrBadArchive) {
			t.Errorf("%s: %+v, %v; want ErrBadArchive", name, info, err)
		}
	}
	undeclared := windowsBundle(t, "")
	if err := os.Mkdir(filepath.Join(undeclared, "Notes.resources"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(undeclared, "Notes.resources", "evil.exe"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if info, err := checkBundle(undeclared); !errors.Is(err, ErrBadArchive) {
		t.Errorf("a folder the executable does not name: %+v, %v; want ErrBadArchive", info, err)
	}
}

func replaceWithFolder(name string) error { return errors.Join(os.Remove(name), os.Mkdir(name, 0o700)) }
