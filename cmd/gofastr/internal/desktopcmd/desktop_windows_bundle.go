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
	"strings"

	"github.com/DonaldMurillo/gofastr/internal/appresources"
)

func installWindowsDesktop(stage, outDir, name string) error {
	exe := name + ".exe"
	folder := appresources.BesideExe(exe)
	if err := os.RemoveAll(filepath.Join(outDir, folder)); err != nil {
		return fmt.Errorf("remove the previous %s: %w", folder, err)
	}
	for _, file := range []string{folder, "WebView2Loader.dll", exe} {
		err := replaceArtifact(filepath.Join(stage, file), filepath.Join(outDir, file))
		if err != nil && !(file == folder && errors.Is(err, fs.ErrNotExist)) {
			return fmt.Errorf("install %s: %w", filepath.Join(outDir, file), err)
		}
	}
	return nil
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
