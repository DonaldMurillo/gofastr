// Package rootfs provides kernel-contained reads without idle directory handles.
package rootfs

import (
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
)

// Root remembers a directory's identity and reopens it for each operation.
type Root struct {
	path     string
	identity os.FileInfo
	parts    []string
	leafID   os.FileInfo
}

func Open(path string) (*Root, error) {
	if path == "" {
		return nil, fs.ErrInvalid
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	r, err := os.OpenRoot(abs)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	identity, err := directoryInfo(r)
	if err != nil {
		return nil, err
	}
	return &Root{path: abs, identity: identity}, nil
}

// Sub returns a kernel-confined Root for the subdirectory dir opened through r.
func (r *Root) Sub(dir string) (*Root, error) {
	if !fs.ValidPath(dir) {
		return nil, &fs.PathError{Op: "sub", Path: dir, Err: fs.ErrInvalid}
	}
	if dir == "." {
		return r, nil
	}
	cur, err := r.reopen()
	if err != nil {
		return nil, err
	}
	defer cur.Close()
	sub, err := openSubDirRoot(cur, dir)
	if err != nil {
		return nil, err
	}
	defer sub.Close()
	leafID, err := directoryInfo(sub)
	if err != nil {
		return nil, err
	}
	parts := append(append([]string(nil), r.parts...), dir)
	return &Root{path: r.path, identity: r.identity, parts: parts, leafID: leafID}, nil
}

func directoryInfo(r *os.Root) (os.FileInfo, error) {
	f, err := r.Open(".")
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return f.Stat()
}

func checkDirIdentity(r *os.Root, want os.FileInfo) error {
	info, err := directoryInfo(r)
	if err != nil {
		return err
	}
	if !os.SameFile(want, info) {
		return fs.ErrNotExist
	}
	return nil
}

func openSubDirRoot(parent *os.Root, dir string) (*os.Root, error) {
	rel := filepath.FromSlash(dir)
	info, err := parent.Stat(rel)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fs.ErrNotExist
	}
	return parent.OpenRoot(rel)
}

func (r *Root) reopen() (*os.Root, error) {
	cur, err := os.OpenRoot(r.path)
	if err != nil {
		return nil, err
	}
	if err := checkDirIdentity(cur, r.identity); err != nil {
		cur.Close()
		return nil, err
	}
	for _, seg := range r.parts {
		next, err := openSubDirRoot(cur, seg)
		cur.Close()
		if err != nil {
			return nil, err
		}
		cur = next
	}
	if r.leafID != nil {
		if err := checkDirIdentity(cur, r.leafID); err != nil {
			cur.Close()
			return nil, err
		}
	}
	return cur, nil
}

func (r *Root) Open(name string) (*os.File, error) {
	root, err := r.reopen()
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return root.Open(name)
}

func (r *Root) Stat(name string) (os.FileInfo, error) {
	root, err := r.reopen()
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return root.Stat(name)
}

func (r *Root) ReadFile(name string) ([]byte, error) {
	f, err := r.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(f)
}

func (r *Root) FS() fs.FS { return fileSystem{r} }

// Confined reports whether fsys is a [Root.FS] or an os.Root.FS view, whose
// opens the kernel holds inside the directory.
func Confined(fsys fs.FS) bool {
	if _, ok := fsys.(fileSystem); ok {
		return true
	}
	return fsys != nil && reflect.TypeOf(fsys) == osRootFSType
}

var osRootFSType = reflect.TypeOf((*os.Root)(nil).FS())

type fileSystem struct{ root *Root }

func (f fileSystem) Open(name string) (fs.File, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrInvalid}
	}
	return f.root.Open(filepath.FromSlash(name))
}

func (f fileSystem) Stat(name string) (fs.FileInfo, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: "stat", Path: name, Err: fs.ErrInvalid}
	}
	return f.root.Stat(filepath.FromSlash(name))
}

var dirFSType = reflect.TypeOf(os.DirFS(""))

// DiskFS reports whether fsys is an os.DirFS, directly or under fs.Sub,
// and returns the directory it was built with.
func DiskFS(fsys fs.FS) (dir string, ok bool) {
	return diskFS(reflect.ValueOf(fsys))
}

func diskFS(v reflect.Value) (string, bool) {
	if dir, ok := dirFSPath(v); ok {
		return dir, true
	}
	if v.Kind() != reflect.Pointer || v.IsNil() {
		return "", false
	}
	elem := v.Type().Elem()
	if elem.PkgPath() != "io/fs" || elem.Name() != "subFS" || elem.Kind() != reflect.Struct {
		return "", false
	}
	inner := v.Elem().FieldByName("fsys")
	if !inner.IsValid() || inner.Kind() != reflect.Interface || inner.IsNil() {
		return "", false
	}
	return diskFS(inner.Elem())
}

func dirFSPath(v reflect.Value) (string, bool) {
	if v.IsValid() && v.Type() == dirFSType {
		return v.String(), true
	}
	return "", false
}

// ConfineDirFS returns a plain os.DirFS as a [Root.FS] over its directory,
// failing every open when that cannot be opened, and any other fsys as it is.
func ConfineDirFS(fsys fs.FS) fs.FS {
	dir, ok := dirFSPath(reflect.ValueOf(fsys))
	if !ok {
		return fsys
	}
	root, err := Open(dir)
	if err != nil {
		return failClosedFS{err: fmt.Errorf("directory FS rooted at an unopenable directory: %w", err)}
	}
	return root.FS()
}

type failClosedFS struct{ err error }

func (m failClosedFS) Open(string) (fs.File, error) { return nil, m.err }
