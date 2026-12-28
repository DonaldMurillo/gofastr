// Package gzembed decompresses gzip-packed embedded bytes and tar.gz archives
// lazily on first access with zero package init work.
package gzembed

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"io/fs"
	"path"
	"slices"
	"strings"
	"sync"
	"time"
)

// Bytes gunzips an embedded gzip payload, panicking if the embedded archive is corrupt.
func Bytes(gz []byte) []byte {
	zr, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		panic("gzembed: gzip header: " + err.Error())
	}
	raw, err := io.ReadAll(zr)
	if err != nil {
		_ = zr.Close()
		panic("gzembed: gzip body: " + err.Error())
	}
	if err := zr.Close(); err != nil {
		panic("gzembed: gzip close: " + err.Error())
	}
	return raw
}

// String gunzips an embedded gzip payload as a string.
func String(gz []byte) string {
	return string(Bytes(gz))
}

type tarSpan struct {
	off int
	end int
}

// TarFS is a lazy, read-only fs.FS backed by an embedded .tar.gz archive.
type TarFS struct {
	Data    []byte
	DataPtr *[]byte

	once    sync.Once
	arena   string
	files   map[string]tarSpan
	dirs    map[string][]string
	loadErr error
}

func (t *TarFS) load() {
	t.once.Do(func() {
		raw := t.Data
		if len(raw) == 0 && t.DataPtr != nil {
			raw = *t.DataPtr
		}
		t.arena, t.files, t.dirs, t.loadErr = loadTarGZ(raw)
	})
	if t.loadErr != nil {
		panic(t.loadErr.Error())
	}
}

func loadTarGZ(raw []byte) (string, map[string]tarSpan, map[string][]string, error) {
	zr, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return "", nil, nil, fmt.Errorf("gzembed: tar.gz header: %w", err)
	}
	arena, files, dirSet, err := readTarEntries(tar.NewReader(zr))
	if err != nil {
		_ = zr.Close()
		return "", nil, nil, err
	}
	if _, err := io.Copy(io.Discard, zr); err != nil {
		_ = zr.Close()
		return "", nil, nil, fmt.Errorf("gzembed: tar.gz trailer: %w", err)
	}
	if err := zr.Close(); err != nil {
		return "", nil, nil, fmt.Errorf("gzembed: tar.gz close: %w", err)
	}
	return arena, files, sortDirIndex(dirSet), nil
}

func readTarEntries(tr *tar.Reader) (string, map[string]tarSpan, map[string]map[string]struct{}, error) {
	files := map[string]tarSpan{}
	dirSet := map[string]map[string]struct{}{".": {}}
	var buf bytes.Buffer
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return string(buf.Bytes()), files, dirSet, nil
		}
		if err != nil {
			return "", nil, nil, fmt.Errorf("gzembed: tar entry: %w", err)
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		name, err := cleanTarPath(hdr.Name)
		if err != nil {
			return "", nil, nil, err
		}
		off := buf.Len()
		if hdr.Size > 0 {
			buf.Grow(int(hdr.Size))
		}
		if _, err := io.Copy(&buf, tr); err != nil {
			return "", nil, nil, fmt.Errorf("gzembed: read tar entry %s: %w", name, err)
		}
		files[name] = tarSpan{off: off, end: buf.Len()}
		recordAncestors(dirSet, name)
	}
}

func cleanTarPath(raw string) (string, error) {
	name := strings.TrimPrefix(path.Clean(raw), "./")
	if name == "" || name == "." || !fs.ValidPath(name) {
		return "", fmt.Errorf("gzembed: invalid tar entry path: %s", raw)
	}
	return name, nil
}

func sortDirIndex(dirSet map[string]map[string]struct{}) map[string][]string {
	dirs := make(map[string][]string, len(dirSet))
	for dir, children := range dirSet {
		names := make([]string, 0, len(children))
		for child := range children {
			names = append(names, child)
		}
		slices.Sort(names)
		dirs[dir] = names
	}
	return dirs
}

func recordAncestors(dirSet map[string]map[string]struct{}, name string) {
	cur := name
	for {
		parent := path.Dir(cur)
		base := path.Base(cur)
		if dirSet[parent] == nil {
			dirSet[parent] = map[string]struct{}{}
		}
		dirSet[parent][base] = struct{}{}
		if parent == "." {
			break
		}
		cur = parent
	}
}

// Open implements fs.FS.
func (t *TarFS) Open(name string) (fs.File, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrInvalid}
	}
	t.load()
	if sp, ok := t.files[name]; ok {
		return &memFile{name: path.Base(name), data: t.arena[sp.off:sp.end]}, nil
	}
	if entries, ok := t.dirs[name]; ok {
		return &memDir{name: path.Base(name), dirPath: name, t: t, children: entries}, nil
	}
	return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
}

func (t *TarFS) lookupFile(op, name string) (string, error) {
	if !fs.ValidPath(name) {
		return "", &fs.PathError{Op: op, Path: name, Err: fs.ErrInvalid}
	}
	t.load()
	if sp, ok := t.files[name]; ok {
		return t.arena[sp.off:sp.end], nil
	}
	if _, ok := t.dirs[name]; ok {
		return "", &fs.PathError{Op: op, Path: name, Err: fs.ErrInvalid}
	}
	return "", &fs.PathError{Op: op, Path: name, Err: fs.ErrNotExist}
}

// ReadFile implements fs.ReadFileFS.
func (t *TarFS) ReadFile(name string) ([]byte, error) {
	data, err := t.lookupFile("read", name)
	if err != nil {
		return nil, err
	}
	return []byte(data), nil
}

// MustString returns the contents of name as a string, panicking if missing or invalid.
func (t *TarFS) MustString(name string) string {
	data, err := t.lookupFile("read", name)
	if err != nil {
		panic("gzembed: read " + name + ": " + err.Error())
	}
	return data
}

// ReadDir implements fs.ReadDirFS.
func (t *TarFS) ReadDir(name string) ([]fs.DirEntry, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: "readdir", Path: name, Err: fs.ErrInvalid}
	}
	t.load()
	children, ok := t.dirs[name]
	if !ok {
		if _, isFile := t.files[name]; isFile {
			return nil, &fs.PathError{Op: "readdir", Path: name, Err: fs.ErrInvalid}
		}
		return nil, &fs.PathError{Op: "readdir", Path: name, Err: fs.ErrNotExist}
	}
	return t.dirEntries(name, children), nil
}

// Stat implements fs.StatFS.
func (t *TarFS) Stat(name string) (fs.FileInfo, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: "stat", Path: name, Err: fs.ErrInvalid}
	}
	t.load()
	if sp, ok := t.files[name]; ok {
		return memFileInfo{name: path.Base(name), size: int64(sp.end - sp.off)}, nil
	}
	if _, ok := t.dirs[name]; ok {
		return memFileInfo{name: path.Base(name), isDir: true}, nil
	}
	return nil, &fs.PathError{Op: "stat", Path: name, Err: fs.ErrNotExist}
}

func (t *TarFS) dirEntries(dirPath string, children []string) []fs.DirEntry {
	out := make([]fs.DirEntry, len(children))
	for i, child := range children {
		full := child
		if dirPath != "." {
			full = dirPath + "/" + child
		}
		if sp, ok := t.files[full]; ok {
			out[i] = memFileInfo{name: child, size: int64(sp.end - sp.off)}
		} else {
			out[i] = memFileInfo{name: child, isDir: true}
		}
	}
	return out
}

type memFile struct {
	name string
	data string
	off  int
}

func (f *memFile) Stat() (fs.FileInfo, error) {
	return memFileInfo{name: f.name, size: int64(len(f.data))}, nil
}

func (f *memFile) Read(p []byte) (int, error) {
	if f.off >= len(f.data) {
		return 0, io.EOF
	}
	n := copy(p, f.data[f.off:])
	f.off += n
	return n, nil
}

func (f *memFile) Close() error { return nil }

type memDir struct {
	name     string
	dirPath  string
	t        *TarFS
	children []string
	off      int
}

func (d *memDir) Stat() (fs.FileInfo, error) {
	return memFileInfo{name: d.name, isDir: true}, nil
}

func (d *memDir) Read([]byte) (int, error) {
	return 0, &fs.PathError{Op: "read", Path: d.dirPath, Err: fs.ErrInvalid}
}

func (d *memDir) ReadDir(n int) ([]fs.DirEntry, error) {
	rem := d.children[d.off:]
	if n <= 0 {
		d.off = len(d.children)
		return d.t.dirEntries(d.dirPath, rem), nil
	}
	if len(rem) == 0 {
		return nil, io.EOF
	}
	if n > len(rem) {
		n = len(rem)
	}
	out := d.t.dirEntries(d.dirPath, rem[:n])
	d.off += n
	return out, nil
}

func (d *memDir) Close() error { return nil }

type memFileInfo struct {
	name  string
	size  int64
	isDir bool
}

func (i memFileInfo) Name() string { return i.name }
func (i memFileInfo) Size() int64  { return i.size }
func (i memFileInfo) Mode() fs.FileMode {
	if i.isDir {
		return fs.ModeDir | 0o555
	}
	return 0o444
}
func (i memFileInfo) ModTime() time.Time { return time.Time{} }
func (i memFileInfo) IsDir() bool        { return i.isDir }
func (i memFileInfo) Sys() any           { return nil }
func (i memFileInfo) Type() fs.FileMode  { return i.Mode().Type() }
func (i memFileInfo) Info() (fs.FileInfo, error) {
	return i, nil
}
