// Package appresources is the --resources folder a desktop build packages.
package appresources

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// Dir is the packaged folder's name, and on Windows its extension.
	Dir         = "resources"
	MaxFiles    = 20_000
	MaxFileSize = 1 << 30
)

type File struct {
	Path string // relative to the folder, slash separated
	Exec bool   // an execute bit is set; never on a Windows disk
}

// BesideExe is <Name>.resources beside the Windows executable <Name>.exe.
func BesideExe(exe string) string {
	return strings.TrimSuffix(exe, filepath.Ext(exe)) + "." + Dir
}

func CheckPath(name string) error {
	if !fs.ValidPath(name) || name == "." || !utf8.ValidString(name) || strings.ContainsRune(name, '\\') || strings.ContainsFunc(name, unicode.IsControl) {
		return fmt.Errorf("%q cannot be packaged: a name must be printable UTF-8 without a backslash", name)
	}
	return nil
}

// List names every file under root, sorted by path.
func List(root *os.Root) ([]File, error) { return list(root.FS()) }

func list(fsys fs.FS) ([]File, error) {
	var files []File
	err := fs.WalkDir(fsys, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if err := CheckPath(name); err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		switch {
		case !info.Mode().IsRegular():
			return fmt.Errorf("%q cannot be packaged: only regular files and folders are, so replace a link with a copy of what it names", name)
		case info.Size() > MaxFileSize:
			return fmt.Errorf("%q cannot be packaged: it is larger than %d bytes", name, MaxFileSize)
		case len(files) == MaxFiles:
			return fmt.Errorf("the folder holds more than %d files", MaxFiles)
		}
		files = append(files, File{Path: name, Exec: info.Mode()&0o111 != 0})
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, errors.New("the folder holds no files")
	}
	return files, nil
}

func Copy(src, dst *os.Root, files []File) error {
	for _, f := range files {
		if dir := path.Dir(f.Path); dir != "." {
			//gofastr:allow(worldreadable) a packaged app is a public artifact: it holds no state or secret
			if err := dst.MkdirAll(dir, 0o755); err != nil {
				return err
			}
		}
		if err := copyFile(src, dst, f); err != nil {
			return fmt.Errorf("copy %s: %w", f.Path, err)
		}
	}
	return nil
}

func copyFile(src, dst *os.Root, f File) error {
	in, err := src.Open(f.Path)
	if err != nil {
		return err
	}
	defer in.Close()
	mode := fs.FileMode(0o644)
	if f.Exec {
		mode = 0o755
	}
	out, err := dst.OpenFile(f.Path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	return errors.Join(err, out.Close())
}

func Digest(root *os.Root) (string, error) {
	files, err := List(root)
	if err != nil {
		return "", err
	}
	all := sha256.New()
	for _, f := range files {
		sum, err := fileDigest(root, f.Path)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(all, "%s  %s\n", sum, f.Path)
	}
	return hex.EncodeToString(all.Sum(nil)), nil
}

func fileDigest(root *os.Root, name string) (string, error) {
	f, err := root.Open(name)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
