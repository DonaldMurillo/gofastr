package linuxbundle

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/mail"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Deb is a Debian package that installs a bundle's app under /usr.
type Deb struct {
	Manifest   Manifest // ID, Name, Version, Platform and EmbeddedScheme
	Maintainer string   // Name <email>
}

var debPackage = regexp.MustCompile(`^[a-z0-9][a-z0-9+.-]+$`)

var debTime = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)

const debRuntime = `Depends: libc6 (>= 2.34), libgtk-3-0t64 | libgtk-3-0, libwebkit2gtk-4.1-0 (>= 2.40)
Recommends: libnotify4
Section: misc
Priority: optional
`

func (d Deb) Package() string { return strings.ToLower(d.Manifest.ID) }

func (d Deb) arch() string { return strings.TrimPrefix(d.Manifest.Platform, "linux-") }

func (d Deb) FileName() string {
	return d.Package() + "_" + d.Manifest.Version + "_" + d.arch() + ".deb"
}

func (d Deb) Check() error {
	if err := CheckIdentity(d.Manifest); err != nil {
		return err
	}
	if !debPackage.MatchString(d.Package()) {
		return fmt.Errorf("app id %q must start with a letter or a digit to name a Debian package", d.Manifest.ID)
	}
	_, err := d.maintainer()
	return err
}

func (d Deb) maintainer() (string, error) {
	addr, err := mail.ParseAddress(d.Maintainer)
	if err != nil || addr.Name == "" || !utf8.ValidString(addr.Name) || strings.ContainsFunc(addr.Name+addr.Address, unicode.IsControl) {
		return "", fmt.Errorf("the maintainer must be a name and an address, such as \"Ada Lovelace <ada@example.com>\", not %q", d.Maintainer)
	}
	return addr.Name + " <" + addr.Address + ">", nil
}

// Write writes the package to the empty file dst.
func (d Deb) Write(dst io.WriteSeeker, icon []byte, payload []Entry) error {
	if err := d.Check(); err != nil {
		return err
	}
	files, err := d.files(icon, payload)
	if err != nil {
		return err
	}
	control, err := d.control(files)
	if err != nil {
		return err
	}
	if _, err := io.WriteString(dst, "!<arch>\n"); err != nil {
		return err
	}
	for _, member := range []struct {
		name  string
		write func(io.Writer) error
	}{
		{"debian-binary", func(w io.Writer) error { _, err := io.WriteString(w, "2.0\n"); return err }},
		{"control.tar.gz", func(w io.Writer) error {
			return writeDebTar(w, []Entry{{Name: "control", Mode: 0o644, Data: control}}, "", "")
		}},
		{"data.tar.gz", func(w io.Writer) error {
			return writeDebTar(w, files, "usr/bin/"+d.Manifest.ID, "../lib/"+d.Package()+"/bin/"+d.Manifest.ID)
		}},
	} {
		if err := writeArMember(dst, member.name, member.write); err != nil {
			return err
		}
	}
	return nil
}

func (d Deb) files(icon []byte, payload []Entry) ([]Entry, error) {
	id := d.Manifest.ID
	files := []Entry{
		{Name: "usr/share/applications/" + id + ".desktop", Mode: 0o644, Data: renderDesktopEntry(d.Manifest, "/usr/bin/"+id, id)},
		{Name: "usr/share/pixmaps/" + id + ".png", Mode: 0o644, Data: icon},
	}
	hasExecutable := false
	for _, e := range payload {
		hasExecutable = hasExecutable || e.Name == "bin/"+id && e.Mode == 0o755
		e.Name = "usr/lib/" + d.Package() + "/" + e.Name
		files = append(files, e)
	}
	if !hasExecutable {
		return nil, fmt.Errorf("the package has no executable bin/%s", id)
	}
	return checkEntries(files)
}

func (d Deb) control(files []Entry) ([]byte, error) {
	maintainer, err := d.maintainer()
	if err != nil {
		return nil, err
	}
	kib := int64(len(parentDirs(files)) + 1) // and the link
	for _, f := range files {
		size, err := f.size()
		if err != nil {
			return nil, err
		}
		kib += (size + 1023) / 1024
	}
	return fmt.Appendf(nil, "Package: %s\nVersion: %s\nArchitecture: %s\nMaintainer: %s\nInstalled-Size: %d\n%sDescription: %s desktop app\n",
		d.Package(), d.Manifest.Version, d.arch(), maintainer, kib, debRuntime, d.Manifest.Name), nil
}

// parentDirs is every directory files sit in, a parent before its children.
func parentDirs(files []Entry) []string {
	dirs := map[string]bool{}
	for _, f := range files {
		for dir := path.Dir(f.Name); dir != "."; dir = path.Dir(dir) {
			dirs[dir] = true
		}
	}
	return slices.Sorted(maps.Keys(dirs))
}

// writeDebTar adds a symlink to target when link is set.
func writeDebTar(dst io.Writer, files []Entry, link, target string) error {
	gz := gzip.NewWriter(dst)
	tw := tar.NewWriter(gz)
	header := func(name string) tar.Header {
		return tar.Header{Name: "./" + name, ModTime: debTime, Uname: "root", Gname: "root", Format: tar.FormatGNU}
	}
	all := files
	if link != "" {
		all = append(slices.Clone(files), Entry{Name: link})
	}
	for _, dir := range append([]string{""}, parentDirs(all)...) {
		h := header(strings.TrimPrefix(dir+"/", "/"))
		h.Typeflag, h.Mode = tar.TypeDir, 0o755
		if err := tw.WriteHeader(&h); err != nil {
			return err
		}
	}
	for _, f := range files {
		if err := f.writeTar(tw, header(f.Name)); err != nil {
			return err
		}
	}
	if link != "" {
		h := header(link)
		h.Typeflag, h.Mode, h.Linkname = tar.TypeSymlink, 0o777, target
		if err := tw.WriteHeader(&h); err != nil {
			return err
		}
	}
	return errors.Join(tw.Close(), gz.Close())
}

// writeArMember fills in the header's size once write has returned.
func writeArMember(dst io.WriteSeeker, name string, write func(io.Writer) error) error {
	const headerSize = 60
	start, err := dst.Seek(0, io.SeekCurrent)
	if err != nil {
		return err
	}
	header := func(size int64) error {
		_, err := fmt.Fprintf(dst, "%-16s%-12d%-6d%-6d%-8o%-10d`\n", name, debTime.Unix(), 0, 0, 0o100644, size)
		return err
	}
	if err := errors.Join(header(0), write(dst)); err != nil {
		return err
	}
	end, err := dst.Seek(0, io.SeekCurrent)
	if err != nil {
		return err
	}
	size := end - start - headerSize
	if size%2 == 1 {
		if _, err := io.WriteString(dst, "\n"); err != nil {
			return err
		}
	}
	if _, err := dst.Seek(start, io.SeekStart); err != nil {
		return err
	}
	if err := header(size); err != nil {
		return err
	}
	_, err = dst.Seek(0, io.SeekEnd)
	return err
}
