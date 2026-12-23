package linuxbundle_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/linuxbundle"
	"github.com/DonaldMurillo/gofastr/internal/linuxbundle/linuxbundletest"
)

func testDeb() linuxbundle.Deb {
	return linuxbundle.Deb{
		Manifest:   linuxbundle.Manifest{ID: "dev.Example.notes", Name: `Notes 100% "Pro"`, Version: "1.2.3", Platform: "linux-arm64", EmbeddedScheme: "notes"},
		Maintainer: "Ada Lovelace <ada@example.com>",
	}
}

var debExe = linuxbundle.Entry{Name: "bin/dev.Example.notes", Mode: 0o755, Data: []byte("exe")}

func writeDeb(t *testing.T, deb linuxbundle.Deb, payload ...linuxbundle.Entry) ([]byte, error) {
	t.Helper()
	name := filepath.Join(t.TempDir(), "out.deb")
	f, err := os.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	werr := deb.Write(f, linuxbundletest.PNG(), payload)
	data, rerr := os.ReadFile(name)
	if err := errors.Join(f.Close(), rerr); err != nil {
		t.Fatal(err)
	}
	return data, werr
}

// arMembers splits an ar archive by its headers.
func arMembers(t *testing.T, data []byte) (names []string, bodies map[string][]byte) {
	t.Helper()
	rest, ok := bytes.CutPrefix(data, []byte("!<arch>\n"))
	if !ok {
		t.Fatalf("not an ar archive: %q", data[:min(len(data), 16)])
	}
	bodies = map[string][]byte{}
	for len(rest) > 0 {
		header := rest[:60]
		size, err := strconv.Atoi(strings.TrimSpace(string(header[48:58])))
		if err != nil || string(header[58:]) != "`\n" || 60+size > len(rest) {
			t.Fatalf("bad member header %q", header)
		}
		name := strings.TrimSpace(string(header[:16]))
		names, bodies[name] = append(names, name), rest[60:60+size]
		rest = rest[60+size:]
		if size%2 == 1 {
			if rest[0] != '\n' {
				t.Fatalf("%s is not padded to an even length", name)
			}
			rest = rest[1:]
		}
	}
	return names, bodies
}

func tarGzMembers(t *testing.T, data []byte) (headers []*tar.Header, bodies map[string]string) {
	t.Helper()
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	bodies = map[string]string{}
	for tr := tar.NewReader(gz); ; {
		h, err := tr.Next()
		if err == io.EOF {
			return headers, bodies
		}
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		headers, bodies[h.Name] = append(headers, h), string(body)
	}
}

func TestDebInstallsTheAppUnderUsr(t *testing.T) {
	long := "resources/déjà vu/" + strings.Repeat("n", 150) + ".txt"
	data, err := writeDeb(t, testDeb(), debExe, linuxbundle.Entry{Name: long, Mode: 0o644, Data: []byte("x")}, linuxbundle.Entry{Name: "resources/cc", Mode: 0o755, Data: []byte("cc")})
	if err != nil {
		t.Fatal(err)
	}
	names, members := arMembers(t, data)
	if want := []string{"debian-binary", "control.tar.gz", "data.tar.gz"}; !slices.Equal(names, want) || string(members["debian-binary"]) != "2.0\n" {
		t.Fatalf("members %q, version %q", names, members["debian-binary"])
	}
	const lib = "./usr/lib/dev.example.notes/"
	want := map[string]int64{
		"./": 0o755, "./usr/": 0o755, "./usr/bin/": 0o755, "./usr/lib/": 0o755, lib: 0o755, lib + "bin/": 0o755, lib + "resources/": 0o755, lib + "resources/déjà vu/": 0o755,
		"./usr/share/": 0o755, "./usr/share/applications/": 0o755, "./usr/share/pixmaps/": 0o755,
		lib + "bin/dev.Example.notes": 0o755, lib + "resources/cc": 0o755, lib + long: 0o644,
		"./usr/share/applications/dev.Example.notes.desktop": 0o644, "./usr/share/pixmaps/dev.Example.notes.png": 0o644,
		"./usr/bin/dev.Example.notes": 0o777,
	}
	headers, bodies := tarGzMembers(t, members["data.tar.gz"])
	got := map[string]int64{}
	for _, h := range headers {
		if got[h.Name] = h.Mode; h.Uid != 0 || h.Gid != 0 || h.Uname != "root" || h.Gname != "root" || h.Format == tar.FormatPAX || len(h.PAXRecords) != 0 {
			t.Errorf("%s: %+v; want a root-owned GNU header, the only long names dpkg reads", h.Name, h)
		}
		if h.Typeflag == tar.TypeSymlink && h.Linkname != "../lib/dev.example.notes/bin/dev.Example.notes" {
			t.Errorf("%s links to %s", h.Name, h.Linkname)
		}
	}
	if !maps.Equal(got, want) {
		t.Errorf("installs %v\nwant %v", got, want)
	}
	const entry = "[Desktop Entry]\nType=Application\nVersion=1.0\nName=Notes\\s100%\\s\"Pro\"\nExec=/usr/bin/dev.Example.notes %u\nIcon=dev.Example.notes\nTerminal=false\nMimeType=x-scheme-handler/notes;\n"
	if got := bodies["./usr/share/applications/dev.Example.notes.desktop"]; got != entry {
		t.Errorf("desktop entry:\n%s\nwant:\n%s", got, entry)
	}
}

// ar members start on an even offset, whatever the size before them.
func TestDebPadsItsMembers(t *testing.T) {
	odd := 0
	for i := range 8 {
		deb := testDeb()
		deb.Manifest.Name = strings.Repeat("Notes ", i) + "Pro"
		data, err := writeDeb(t, deb, debExe)
		if err != nil {
			t.Fatal(err)
		}
		_, members := arMembers(t, data)
		odd += len(members["control.tar.gz"])%2 + len(members["data.tar.gz"])%2
	}
	if odd == 0 {
		t.Fatal("no member had an odd size, so nothing here needed padding")
	}
}

func TestDebControl(t *testing.T) {
	deb := testDeb()
	data, err := writeDeb(t, deb, debExe)
	if err != nil {
		t.Fatal(err)
	}
	_, members := arMembers(t, data)
	_, control := tarGzMembers(t, members["control.tar.gz"])
	// Installed-Size counts seven directories, the link and three files of at most 1 KiB.
	const want = `Package: dev.example.notes
Version: 1.2.3
Architecture: arm64
Maintainer: Ada Lovelace <ada@example.com>
Installed-Size: 11
Depends: libc6 (>= 2.34), libgtk-3-0t64 | libgtk-3-0, libwebkit2gtk-4.1-0 (>= 2.40)
Recommends: libnotify4
Section: misc
Priority: optional
Description: Notes 100% "Pro" desktop app
`
	if got := control["./control"]; got != want {
		t.Errorf("control:\n%s\nwant:\n%s", got, want)
	}
	if deb.FileName() != "dev.example.notes_1.2.3_arm64.deb" {
		t.Errorf("FileName = %s", deb.FileName())
	}
	again, err := writeDeb(t, deb, debExe)
	if err != nil || !bytes.Equal(data, again) {
		t.Errorf("two builds of the same app differ (%v)", err)
	}
}

func TestDebRefusesWhatItCannotCarry(t *testing.T) {
	for name, change := range map[string]func(d *linuxbundle.Deb){
		"no maintainer":            func(d *linuxbundle.Deb) { d.Maintainer = "" },
		"no maintainer name":       func(d *linuxbundle.Deb) { d.Maintainer = "ada@example.com" },
		"a line break":             func(d *linuxbundle.Deb) { d.Maintainer = "Ada\nDepends: evil <ada@example.com>" },
		"an encoded line break":    func(d *linuxbundle.Deb) { d.Maintainer = "=?utf-8?q?Ada=0AEssential?= <ada@example.com>" },
		"an id starting with a -":  func(d *linuxbundle.Deb) { d.Manifest.ID = "-dev.example" },
		"a version with a hyphen":  func(d *linuxbundle.Deb) { d.Manifest.Version = "1.2.3-1" },
		"an architecture we lack":  func(d *linuxbundle.Deb) { d.Manifest.Platform = "linux-386" },
		"a scheme off the grammar": func(d *linuxbundle.Deb) { d.Manifest.EmbeddedScheme = "a b" },
	} {
		deb := testDeb()
		change(&deb)
		exe := debExe
		exe.Name = "bin/" + deb.Manifest.ID
		if data, err := writeDeb(t, deb, exe); err == nil || len(data) != 0 {
			t.Errorf("%s: %d bytes, %v; want a refusal before anything is written", name, len(data), err)
		}
	}
	for name, payload := range map[string][]linuxbundle.Entry{
		"no executable":            {{Name: "resources/a", Mode: 0o644}},
		"a plain executable":       {{Name: debExe.Name, Mode: 0o644}},
		"a path out of the folder": {debExe, {Name: "../../../etc/a", Mode: 0o644}},
		"a set-user-id file":       {debExe, {Name: "resources/a", Mode: 0o4755}},
		"a repeated file":          {debExe, debExe},
	} {
		if data, err := writeDeb(t, testDeb(), payload...); err == nil || len(data) != 0 {
			t.Errorf("%s: %d bytes, %v; want a refusal before anything is written", name, len(data), err)
		}
	}
}
