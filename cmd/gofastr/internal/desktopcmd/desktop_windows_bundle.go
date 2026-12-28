package desktopcmd

import (
	"archive/zip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/internal/appresources"
)

func installWindowsDesktop(stage, outDir, name string) error {
	previous, err := os.MkdirTemp(outDir, ".windows-previous-*")
	if err != nil {
		return err
	}
	exe := name + ".exe"
	var moved fileMoves
	if err := moved.replaceBuild(stage, outDir, previous, exe); err != nil {
		err = errors.Join(fmt.Errorf("replace %s: %w", filepath.Join(outDir, exe), err), moved.undo())
		os.Remove(previous) // stays when a file could not go back
		return err
	}
	os.RemoveAll(previous)
	return nil
}

type fileMoves [][2]string

func (m *fileMoves) replaceBuild(stage, outDir, previous, exe string) error {
	folder, loader := appresources.BesideExe(exe), "WebView2Loader.dll"
	if err := m.moveAny(outDir, previous, folder, loader, exe); err != nil {
		return err
	}
	if err := m.moveAny(stage, outDir, folder); err != nil {
		return err
	}
	for _, name := range []string{loader, exe} {
		if err := m.move(stage, outDir, name); err != nil {
			return err
		}
	}
	// Windows renames a running program but does not delete it.
	if err := os.Remove(filepath.Join(previous, exe)); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func (m *fileMoves) moveAny(from, to string, names ...string) error {
	for _, name := range names {
		if err := m.move(from, to, name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

func (m *fileMoves) move(from, to, name string) error {
	pair := [2]string{filepath.Join(from, name), filepath.Join(to, name)}
	if err := os.Rename(pair[0], pair[1]); err != nil {
		return err
	}
	*m = append(*m, pair)
	return nil
}

func (m fileMoves) undo() (err error) {
	for _, pair := range slices.Backward(m) {
		err = errors.Join(err, os.Rename(pair[1], pair[0]))
	}
	return err
}

func replaceArtifact(from, to string) error {
	if err := os.Remove(to); err != nil && !os.IsNotExist(err) {
		return err
	}
	return os.Rename(from, to)
}

func zipWindowsBundle(outDir, name, dest string) error {
	root := path.Clean(name)
	if root != name || root == "." || root == ".." || strings.ContainsAny(root, `/\:`) {
		return fmt.Errorf("app name %q cannot name an archive directory", name)
	}
	f, err := os.CreateTemp(filepath.Dir(dest), ".zip-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp) // gone once renamed over dest
	if err := errors.Join(writeWindowsZip(f, outDir, root), f.Close()); err != nil {
		return err
	}
	//gofastr:allow(worldreadable) a distributed archive is a public artifact: it is the update download, holds no state or secret
	if err := os.Chmod(tmp, 0o644); err != nil {
		return err
	}
	return replaceArtifact(tmp, dest)
}

func writeWindowsZip(dst io.Writer, outDir, name string) error {
	files, err := windowsBundleFiles(outDir, name)
	if err != nil {
		return err
	}
	zw := zip.NewWriter(dst)
	dir := &zip.FileHeader{Name: path.Clean(name) + "/"}
	dir.SetMode(os.ModeDir | 0o755)
	if _, err := zw.CreateHeader(dir); err != nil {
		return err
	}
	for _, file := range files {
		if err := addToWindowsZip(zw, filepath.Join(outDir, filepath.FromSlash(file)), path.Join(name, file)); err != nil {
			return err
		}
	}
	return zw.Close()
}

func windowsBundleFiles(outDir, name string) ([]string, error) {
	files := []string{name + ".exe", "WebView2Loader.dll"}
	folder := appresources.BesideExe(name + ".exe")
	root, err := os.OpenRoot(filepath.Join(outDir, folder))
	if errors.Is(err, fs.ErrNotExist) {
		return files, nil
	}
	if err != nil {
		return nil, err
	}
	defer root.Close()
	resources, err := appresources.List(root)
	if err != nil {
		return nil, err
	}
	for _, f := range resources {
		files = append(files, path.Join(folder, f.Path))
	}
	return files, nil
}

func addToWindowsZip(zw *zip.Writer, file, entry string) error {
	hdr := &zip.FileHeader{Name: entry, Method: zip.Deflate}
	hdr.SetMode(0o755)
	w, err := zw.CreateHeader(hdr)
	if err != nil {
		return err
	}
	src, err := os.Open(file)
	if err != nil {
		return err
	}
	defer src.Close()
	_, err = io.Copy(w, src)
	return err
}
