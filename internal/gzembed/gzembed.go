// Package gzembed decompresses gzip-packed embedded bytes and tar.gz archives
// lazily on first access with zero package init work.
package gzembed

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"io"
	"io/fs"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/memtrim"
)

// Bytes gunzips an embedded gzip payload, panicking if the embedded archive is corrupt.
func Bytes(gz []byte) []byte {
	zr, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		panic("gzembed: gzip header: " + err.Error())
	}
	var buf bytes.Buffer
	if len(gz) >= 18 {
		if isize := int64(binary.LittleEndian.Uint32(gz[len(gz)-4:])); isize > 0 && isize <= 16<<20 && isize <= int64(len(gz))*64 {
			buf.Grow(int(isize))
		}
	}
	if _, err := buf.ReadFrom(zr); err != nil {
		_ = zr.Close()
		panic("gzembed: gzip body: " + err.Error())
	}
	if err := zr.Close(); err != nil {
		panic("gzembed: gzip close: " + err.Error())
	}
	return buf.Bytes()
}

// String gunzips an embedded gzip payload as a string.
func String(gz []byte) string {
	return string(Bytes(gz))
}

type tarCache struct {
	files map[string][]byte
	dirs  map[string][]string
}

// TarFS is a lazy, read-only fs.FS backed by an embedded .tar.gz archive.
type TarFS struct {
	Data    []byte
	DataPtr *[]byte

	cache memtrim.IdleCache[tarCache]
}

func (t *TarFS) rawBytes() []byte {
	raw := t.Data
	if len(raw) == 0 && t.DataPtr != nil {
		raw = *t.DataPtr
	}
	return raw
}

func (t *TarFS) load() *tarCache {
	return t.cache.Get(func() *tarCache {
		zr, err := gzip.NewReader(bytes.NewReader(t.rawBytes()))
		if err != nil {
			panic("gzembed: tar.gz header: " + err.Error())
		}
		defer zr.Close()
		files, dirSet := readTarEntries(tar.NewReader(zr))
		return &tarCache{
			files: files,
			dirs:  sortDirIndex(dirSet),
		}
	})
}

// ReadOne reads a single file from the archive, using the active cache if warm
// or streaming the archive without populating the full-archive cache when cold.
func (t *TarFS) ReadOne(name string) ([]byte, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: "read", Path: name, Err: fs.ErrInvalid}
	}
	if c := t.cache.Peek(); c != nil {
		if data, ok := c.files[name]; ok {
			return slices.Clone(data), nil
		}
		if _, ok := c.dirs[name]; ok {
			return nil, &fs.PathError{Op: "read", Path: name, Err: fs.ErrInvalid}
		}
		return nil, &fs.PathError{Op: "read", Path: name, Err: fs.ErrNotExist}
	}
	res, err := t.streamSelect(map[string]struct{}{name: {}})
	if err != nil {
		return nil, err
	}
	if data, ok := res[name]; ok {
		return data, nil
	}
	return nil, &fs.PathError{Op: "read", Path: name, Err: fs.ErrNotExist}
}

// MustStringOne reads a single file as a string without retaining the rest of the archive.
func (t *TarFS) MustStringOne(name string) string {
	b, err := t.ReadOne(name)
	if err != nil {
		panic("gzembed: read " + name + ": " + err.Error())
	}
	return string(b)
}

// ReadBatch reads the requested files in a single streaming pass without caching unselected entries.
func (t *TarFS) ReadBatch(names ...string) (map[string][]byte, error) {
	want := make(map[string]struct{}, len(names))
	for _, name := range names {
		if !fs.ValidPath(name) {
			return nil, &fs.PathError{Op: "read", Path: name, Err: fs.ErrInvalid}
		}
		want[name] = struct{}{}
	}
	if c := t.cache.Peek(); c != nil {
		out := make(map[string][]byte, len(want))
		for name := range want {
			if data, ok := c.files[name]; ok {
				out[name] = slices.Clone(data)
			}
		}
		return out, nil
	}
	return t.streamSelect(want)
}

// WalkPrefix streams every regular file whose path begins with prefix without
// populating the full-archive cache when cold.
func (t *TarFS) WalkPrefix(prefix string, fn func(name string, data []byte)) {
	if c := t.cache.Peek(); c != nil {
		walkCachedPrefix(c, prefix, fn)
		return
	}
	zr, err := gzip.NewReader(bytes.NewReader(t.rawBytes()))
	if err != nil {
		panic("gzembed: tar.gz header: " + err.Error())
	}
	defer zr.Close()
	walkTarPrefix(tar.NewReader(zr), prefix, fn)
}

func walkCachedPrefix(c *tarCache, prefix string, fn func(name string, data []byte)) {
	for name, data := range c.files {
		if strings.HasPrefix(name, prefix) {
			fn(name, data)
		}
	}
}

func walkTarPrefix(tr *tar.Reader, prefix string, fn func(name string, data []byte)) {
	var scratch []byte
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return
		}
		if err != nil {
			panic("gzembed: tar entry: " + err.Error())
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		name := cleanTarPath(hdr.Name)
		if !strings.HasPrefix(name, prefix) {
			continue
		}
		var data []byte
		data, scratch = readTarEntryScratch(tr, hdr, name, scratch)
		fn(name, data)
	}
}

func readTarEntryScratch(tr *tar.Reader, hdr *tar.Header, name string, scratch []byte) ([]byte, []byte) {
	if hdr.Size < 0 || hdr.Size > 64<<20 {
		return readTarPayload(tr, hdr, name), scratch
	}
	if cap(scratch) < int(hdr.Size) {
		scratch = make([]byte, hdr.Size)
	} else {
		scratch = scratch[:hdr.Size]
	}
	if _, err := io.ReadFull(tr, scratch); err != nil {
		panic("gzembed: read tar entry " + name + ": " + err.Error())
	}
	return scratch, scratch
}

func (t *TarFS) streamSelect(want map[string]struct{}) (map[string][]byte, error) {
	zr, err := gzip.NewReader(bytes.NewReader(t.rawBytes()))
	if err != nil {
		panic("gzembed: tar.gz header: " + err.Error())
	}
	defer zr.Close()
	tr := tar.NewReader(zr)
	out := make(map[string][]byte, len(want))
	for len(out) < len(want) {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			panic("gzembed: tar entry: " + err.Error())
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		name := cleanTarPath(hdr.Name)
		if _, ok := want[name]; !ok {
			continue
		}
		out[name] = readTarPayload(tr, hdr, name)
	}
	return out, nil
}

func readTarPayload(tr *tar.Reader, hdr *tar.Header, name string) []byte {
	var data []byte
	var err error
	if hdr.Size >= 0 && hdr.Size <= 64<<20 {
		data = make([]byte, hdr.Size)
		_, err = io.ReadFull(tr, data)
	} else {
		data, err = io.ReadAll(tr)
	}
	if err != nil {
		panic("gzembed: read tar entry " + name + ": " + err.Error())
	}
	return data
}

func readTarEntries(tr *tar.Reader) (map[string][]byte, map[string]map[string]struct{}) {
	files := map[string][]byte{}
	dirSet := map[string]map[string]struct{}{".": {}}
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return files, dirSet
		}
		if err != nil {
			panic("gzembed: tar entry: " + err.Error())
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		name := cleanTarPath(hdr.Name)
		files[name] = readTarPayload(tr, hdr, name)
		recordAncestors(dirSet, name)
	}
}

func cleanTarPath(raw string) string {
	name := strings.TrimPrefix(path.Clean(raw), "./")
	if name == "" || name == "." || !fs.ValidPath(name) {
		panic("gzembed: invalid tar entry path: " + raw)
	}
	return name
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
	c := t.load()
	if data, ok := c.files[name]; ok {
		return &memFile{name: path.Base(name), data: data}, nil
	}
	if entries, ok := c.dirs[name]; ok {
		return &memDir{name: path.Base(name), dirPath: name, c: c, children: entries}, nil
	}
	return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
}

// ReadFile implements fs.ReadFileFS.
func (t *TarFS) ReadFile(name string) ([]byte, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: "read", Path: name, Err: fs.ErrInvalid}
	}
	c := t.load()
	if data, ok := c.files[name]; ok {
		return slices.Clone(data), nil
	}
	if _, ok := c.dirs[name]; ok {
		return nil, &fs.PathError{Op: "read", Path: name, Err: fs.ErrInvalid}
	}
	return nil, &fs.PathError{Op: "read", Path: name, Err: fs.ErrNotExist}
}

// MustString returns the contents of name as a string, panicking if missing or invalid.
func (t *TarFS) MustString(name string) string {
	if !fs.ValidPath(name) {
		panic("gzembed: read " + name + ": " + (&fs.PathError{Op: "read", Path: name, Err: fs.ErrInvalid}).Error())
	}
	c := t.load()
	if data, ok := c.files[name]; ok {
		return string(data)
	}
	if _, ok := c.dirs[name]; ok {
		panic("gzembed: read " + name + ": " + (&fs.PathError{Op: "read", Path: name, Err: fs.ErrInvalid}).Error())
	}
	panic("gzembed: read " + name + ": " + (&fs.PathError{Op: "read", Path: name, Err: fs.ErrNotExist}).Error())
}

// ReadDir implements fs.ReadDirFS.
func (t *TarFS) ReadDir(name string) ([]fs.DirEntry, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: "readdir", Path: name, Err: fs.ErrInvalid}
	}
	c := t.load()
	children, ok := c.dirs[name]
	if !ok {
		if _, isFile := c.files[name]; isFile {
			return nil, &fs.PathError{Op: "readdir", Path: name, Err: fs.ErrInvalid}
		}
		return nil, &fs.PathError{Op: "readdir", Path: name, Err: fs.ErrNotExist}
	}
	return c.dirEntries(name, children), nil
}

// Stat implements fs.StatFS.
func (t *TarFS) Stat(name string) (fs.FileInfo, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: "stat", Path: name, Err: fs.ErrInvalid}
	}
	c := t.load()
	if data, ok := c.files[name]; ok {
		return memFileInfo{name: path.Base(name), size: int64(len(data))}, nil
	}
	if _, ok := c.dirs[name]; ok {
		return memFileInfo{name: path.Base(name), isDir: true}, nil
	}
	return nil, &fs.PathError{Op: "stat", Path: name, Err: fs.ErrNotExist}
}

func (c *tarCache) dirEntries(dirPath string, children []string) []fs.DirEntry {
	out := make([]fs.DirEntry, len(children))
	for i, child := range children {
		full := child
		if dirPath != "." {
			full = dirPath + "/" + child
		}
		if data, ok := c.files[full]; ok {
			out[i] = memFileInfo{name: child, size: int64(len(data))}
		} else {
			out[i] = memFileInfo{name: child, isDir: true}
		}
	}
	return out
}

type memFile struct {
	name string
	data []byte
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
	c        *tarCache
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
		return d.c.dirEntries(d.dirPath, rem), nil
	}
	if len(rem) == 0 {
		return nil, io.EOF
	}
	if n > len(rem) {
		n = len(rem)
	}
	out := d.c.dirEntries(d.dirPath, rem[:n])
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
