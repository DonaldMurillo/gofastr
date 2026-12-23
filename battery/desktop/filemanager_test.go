package desktop

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestCheckFileManagerPath(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, path string
		folder     bool
		want, code string
	}{
		{"file", dir + "/./a.txt", false, file, ""},
		{"folder revealed", dir, false, dir, ""},
		{"folder shown", dir + "/", true, dir, ""},
		{"relative", "a.txt", false, "", CodeInvalidInput},
		{"NUL", dir + "/a\x00.txt", false, "", CodeInvalidInput},
		{"not UTF-8", dir + "/\xff", false, "", CodeInvalidInput},
		{"missing file", dir + "/none", false, "", CodeNotFound},
		{"missing folder", dir + "/none", true, "", CodeNotFound},
		{"file shown as a folder", file, true, "", CodeInvalidInput},
	} {
		got, err := CheckFileManagerPath(tc.path, tc.folder)
		code := ""
		if de, ok := err.(*Error); ok {
			code = de.Code
		} else if err != nil {
			t.Errorf("%s: %T, want *Error", tc.name, err)
		}
		if got != tc.want || code != tc.code {
			t.Errorf("%s: %q %q, want %q %q", tc.name, got, code, tc.want, tc.code)
		}
	}
}

func TestFSShowsOnlyGrantedPaths(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	picked, outside := filepath.Join(dir, "picked"), filepath.Join(dir, "outside")
	inside, saved, link := filepath.Join(picked, "sub"), filepath.Join(outside, "saved.txt"), filepath.Join(picked, "link")
	b, shell := newTestBattery(t)
	if err := errors.Join(
		os.MkdirAll(inside, 0o700), os.Mkdir(outside, 0o700), os.WriteFile(saved, []byte("x"), 0o600),
		b.AllowFolder(picked), b.AllowPath(saved),
	); err != nil {
		t.Fatal(err)
	}
	calls := []struct{ method, path, code string }{
		{"reveal", outside, CodeDenied},
		{"showFolder", outside, CodeDenied},
		{"reveal", picked + "/none", CodeNotFound},
		{"reveal", picked + "/../outside", CodeDenied},
		{"showFolder", saved, CodeInvalidInput},
		{"reveal", "", CodeInvalidInput},
		{"reveal", saved, ""},
		{"reveal", inside, ""},
		{"showFolder", picked, ""},
		{"showFolder", inside, ""},
	}
	if os.Symlink(outside, link) == nil { // Windows needs a privilege for links
		calls = append(calls, []struct{ method, path, code string }{
			{"reveal", link, CodeDenied}, {"showFolder", link, CodeDenied},
		}...)
	}
	for _, c := range calls {
		if got := showCode(t, b, c.method, c.path); got != c.code {
			t.Errorf("%s %s = %q, want %q", c.method, c.path, got, c.code)
		}
	}
	if want := []string{"reveal " + saved, "reveal " + inside, "folder " + picked, "folder " + inside}; !slices.Equal(shell.shown, want) {
		t.Errorf("shown = %q, want %q", shell.shown, want)
	}
	shell.showErr = &Error{Code: CodeUnsupported, Message: "no file manager"}
	if got := showCode(t, b, "reveal", saved); got != CodeUnsupported {
		t.Errorf("reveal with no file manager = %q, want unsupported", got)
	}
}

// showCode calls fs.<method> on path as the page does and answers its error code, "" when it was shown.
func showCode(t *testing.T, b *Battery, method, path string) string {
	t.Helper()
	_, err := callMethod(t, b, "fs", method, `{"path":`+quoteJSON(path)+`}`)
	if err == nil {
		return ""
	}
	var de *Error
	if !errors.As(err, &de) {
		t.Fatalf("%s: %T, want *Error", method, err)
	}
	return de.Code
}
