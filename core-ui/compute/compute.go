// Package compute registers content-addressed Web Worker and WebAssembly assets.
package compute

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/rootfs"
)

// NoTimeout disables the default per-task timeout for a registered worker.
const NoTimeout time.Duration = -1

// WorkerOptions configures a Web Worker registered with RegisterWorkerWithOptions.
type WorkerOptions struct {
	// Module loads the worker with `{ type: "module" }` so it can use ES module imports.
	Module bool
	// Timeout sets the default per-task timeout for this worker.
	// Zero uses the runtime default (30s). NoTimeout disables the default timeout.
	// Any other negative duration panics.
	Timeout time.Duration
}

// Asset is an immutable registered compute asset.
type Asset struct {
	content    []byte
	hash       string
	module     bool
	hasTimeout bool
	timeoutMS  int64
}

// Hash returns the asset's SHA-256 content hash as lowercase hexadecimal.
func (a *Asset) Hash() string { return a.hash }

// Module reports whether a worker asset is registered as an ES module worker.
func (a *Asset) Module() bool { return a.module }

// TimeoutMS returns the worker's configured default timeout in milliseconds
// (0 means no timeout) and whether an explicit timeout was configured.
func (a *Asset) TimeoutMS() (int64, bool) { return a.timeoutMS, a.hasTimeout }

// Len returns the asset's byte length.
func (a *Asset) Len() int { return len(a.content) }

// WriteTo writes the registered bytes without copying them.
func (a *Asset) WriteTo(w io.Writer) (int64, error) {
	n, err := w.Write(a.content)
	if err == nil && n != len(a.content) {
		err = io.ErrShortWrite
	}
	return int64(n), err
}

// Versions contains the registered hashes and metadata for one compute asset name.
type Versions struct {
	JS        string `json:"js,omitempty"`
	WASM      string `json:"wasm,omitempty"`
	FS        bool   `json:"fs,omitempty"`
	Module    bool   `json:"module,omitempty"`
	TimeoutMS *int64 `json:"timeoutMs,omitempty"`
}

type entry struct {
	worker *Asset
	wasm   *Asset
	fsys   fs.FS
	rawFS  fs.FS
}

var (
	mu      sync.RWMutex
	entries = map[string]*entry{}
)

// RegisterWorker registers a self-contained classic Web Worker script under name.
func RegisterWorker(name string, js []byte) {
	RegisterWorkerWithOptions(name, js, WorkerOptions{})
}

// RegisterWorkerWithOptions registers a Web Worker script with module and timeout options.
func RegisterWorkerWithOptions(name string, js []byte, opts WorkerOptions) {
	hasTimeout, timeoutMS := normalizeTimeout(name, opts.Timeout)
	register(name, js, true, opts.Module, hasTimeout, timeoutMS)
}

// RegisterWASM registers a WebAssembly module under name.
func RegisterWASM(name string, wasm []byte) {
	register(name, wasm, false, false, false, 0)
}

// RegisterFS registers a read-only filesystem served under /__gofastr/compute/<name>/.
// Use it for multi-file compute assets such as ML runtimes, WASM sidecars, or model weights
// supplied via embed.FS or os.DirFS. Panics if name is invalid, fsys is nil, or a different
// filesystem is already registered under name.
func RegisterFS(name string, fsys fs.FS) {
	if !ValidName(name) {
		panic(fmt.Sprintf("compute: invalid asset name %q (use 1-64 lowercase letters, digits, '-' or '_')", name))
	}
	if isNilFS(fsys) {
		panic(fmt.Sprintf("compute.RegisterFS: nil fs.FS for %q", name))
	}
	mu.Lock()
	defer mu.Unlock()
	e := entries[name]
	if e == nil {
		e = &entry{}
		entries[name] = e
	}
	if e.fsys != nil {
		if sameFS(e.rawFS, fsys) {
			return
		}
		panic(fmt.Sprintf("compute.RegisterFS: duplicate name %q with different filesystem", name))
	}
	e.rawFS = fsys
	e.fsys = confineComputeFS(fsys)
}

func isNilFS(fsys fs.FS) bool {
	if fsys == nil {
		return true
	}
	switch v := reflect.ValueOf(fsys); v.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice, reflect.UnsafePointer:
		return v.IsNil()
	}
	return false
}

var dirFSType = reflect.TypeOf(os.DirFS(""))

func confineComputeFS(fsys fs.FS) fs.FS {
	baseVal, parts := unwrapSubFSChain(reflect.ValueOf(fsys))
	if !baseVal.IsValid() || baseVal.Type() != dirFSType {
		return fsys
	}
	root, err := rootfs.Open(baseVal.String())
	if err != nil {
		return failClosedFS{err: normalizeRootErr(err)}
	}
	for _, dir := range parts {
		root, err = root.Sub(dir)
		if err != nil {
			return failClosedFS{err: normalizeRootErr(err)}
		}
	}
	return confinedRootFS{fsys: root.FS()}
}

func unwrapSubFSChain(v reflect.Value) (reflect.Value, []string) {
	var parts []string
	for {
		dir, inner, ok := unwrapSubFS(v)
		if !ok {
			break
		}
		if dir != "." {
			parts = append([]string{dir}, parts...)
		}
		v = inner
	}
	return v, parts
}

func normalizeRootErr(err error) error {
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrInvalid) || strings.Contains(err.Error(), "escapes from parent") {
		return fs.ErrNotExist
	}
	return err
}

// confinedRootFS hides raw *os.File handles so static handlers route every Open
// through the kernel-confined os.Root FS, preserves kernel Stat so FIFOs are
// rejected without blocking on Open, and normalizes root-escape errors to
// fs.ErrNotExist so escaping symlinks answer 404 instead of 500.
type confinedRootFS struct{ fsys fs.FS }

func (c confinedRootFS) Open(name string) (fs.File, error) {
	f, err := c.fsys.Open(name)
	if err != nil {
		return nil, normalizeRootErr(err)
	}
	if of, ok := f.(*os.File); ok {
		return confinedRootFile{f: of}, nil
	}
	return f, nil
}

func (c confinedRootFS) Stat(name string) (fs.FileInfo, error) {
	info, err := fs.Stat(c.fsys, name)
	if err != nil {
		return nil, normalizeRootErr(err)
	}
	return info, nil
}

type confinedRootFile struct{ f *os.File }

func (c confinedRootFile) Stat() (fs.FileInfo, error)         { return c.f.Stat() }
func (c confinedRootFile) Read(p []byte) (int, error)         { return c.f.Read(p) }
func (c confinedRootFile) Close() error                       { return c.f.Close() }
func (c confinedRootFile) Seek(o int64, w int) (int64, error) { return c.f.Seek(o, w) }
func (c confinedRootFile) ReadDir(n int) ([]fs.DirEntry, error) {
	return c.f.ReadDir(n)
}

type failClosedFS struct{ err error }

func (f failClosedFS) Open(string) (fs.File, error)     { return nil, f.err }
func (f failClosedFS) Stat(string) (fs.FileInfo, error) { return nil, f.err }

func sameFS(a, b fs.FS) bool {
	return sameFSValue(reflect.ValueOf(a), reflect.ValueOf(b))
}

func sameFSValue(va, vb reflect.Value) bool {
	if !va.IsValid() || !vb.IsValid() || va.Type() != vb.Type() {
		return false
	}
	if dirA, innerA, okA := unwrapSubFS(va); okA {
		dirB, innerB, okB := unwrapSubFS(vb)
		return okB && dirA == dirB && sameFSValue(innerA, innerB)
	}
	switch va.Kind() {
	case reflect.Interface:
		return sameInterfaceFS(va, vb)
	case reflect.Struct:
		return sameStructFS(va, vb)
	case reflect.Array:
		return sameArrayFS(va, vb)
	default:
		return sameScalarFS(va, vb)
	}
}

func sameInterfaceFS(va, vb reflect.Value) bool {
	if va.IsNil() || vb.IsNil() {
		return va.IsNil() && vb.IsNil()
	}
	return sameFSValue(va.Elem(), vb.Elem())
}

func sameStructFS(va, vb reflect.Value) bool {
	for i := range va.NumField() {
		if !sameFSValue(va.Field(i), vb.Field(i)) {
			return false
		}
	}
	return true
}

func sameArrayFS(va, vb reflect.Value) bool {
	for i := range va.Len() {
		if !sameFSValue(va.Index(i), vb.Index(i)) {
			return false
		}
	}
	return true
}

func sameScalarFS(va, vb reflect.Value) bool {
	switch va.Kind() {
	case reflect.String:
		return va.String() == vb.String()
	case reflect.Bool:
		return va.Bool() == vb.Bool()
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return va.Int() == vb.Int()
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return va.Uint() == vb.Uint()
	case reflect.Float32, reflect.Float64:
		return va.Float() == vb.Float()
	case reflect.Complex64, reflect.Complex128:
		return va.Complex() == vb.Complex()
	case reflect.Pointer, reflect.Map, reflect.Chan, reflect.UnsafePointer:
		return va.Pointer() == vb.Pointer()
	}
	return false
}

func unwrapSubFS(v reflect.Value) (string, reflect.Value, bool) {
	if v.Kind() != reflect.Pointer || v.IsNil() {
		return "", reflect.Value{}, false
	}
	elem := v.Type().Elem()
	if elem.PkgPath() != "io/fs" || elem.Name() != "subFS" || elem.Kind() != reflect.Struct {
		return "", reflect.Value{}, false
	}
	dir := v.Elem().FieldByName("dir")
	inner := v.Elem().FieldByName("fsys")
	if !dir.IsValid() || dir.Kind() != reflect.String || !inner.IsValid() || inner.Kind() != reflect.Interface || inner.IsNil() {
		return "", reflect.Value{}, false
	}
	return dir.String(), inner.Elem(), true
}

func normalizeTimeout(name string, d time.Duration) (bool, int64) {
	switch {
	case d == 0:
		return false, 0
	case d == NoTimeout:
		return true, 0
	case d < 0:
		panic(fmt.Sprintf("compute.RegisterWorkerWithOptions: invalid negative timeout %v for %q (use compute.NoTimeout to disable)", d, name))
	default:
		ms := d.Milliseconds()
		if ms < 1 {
			ms = 1
		}
		return true, ms
	}
}

func register(name string, content []byte, worker, module, hasTimeout bool, timeoutMS int64) {
	if !ValidName(name) {
		panic(fmt.Sprintf("compute: invalid asset name %q (use 1-64 lowercase letters, digits, '-' or '_')", name))
	}
	sum := sha256.Sum256(content)
	hash := hex.EncodeToString(sum[:])

	mu.Lock()
	defer mu.Unlock()
	e := entries[name]
	if e == nil {
		e = &entry{}
		entries[name] = e
	}
	current := e.wasm
	kind := "WASM"
	if worker {
		current = e.worker
		kind = "worker"
	}
	if current != nil {
		if current.hash == hash && bytes.Equal(current.content, content) &&
			current.module == module && current.hasTimeout == hasTimeout && current.timeoutMS == timeoutMS {
			return
		}
		panic(fmt.Sprintf("compute.Register%s: duplicate name %q with different content or options", kind, name))
	}
	asset := &Asset{
		content:    bytes.Clone(content),
		hash:       hash,
		module:     module,
		hasTimeout: hasTimeout,
		timeoutMS:  timeoutMS,
	}
	if worker {
		e.worker = asset
	} else {
		e.wasm = asset
	}
}

// LookupWorker returns the registered worker asset for name.
func LookupWorker(name string) (*Asset, bool) {
	mu.RLock()
	defer mu.RUnlock()
	e := entries[name]
	if e == nil || e.worker == nil {
		return nil, false
	}
	return e.worker, true
}

// LookupWASM returns the registered WebAssembly asset for name.
func LookupWASM(name string) (*Asset, bool) {
	mu.RLock()
	defer mu.RUnlock()
	e := entries[name]
	if e == nil || e.wasm == nil {
		return nil, false
	}
	return e.wasm, true
}

// LookupFS returns the registered read-only asset filesystem for name.
func LookupFS(name string) (fs.FS, bool) {
	mu.RLock()
	defer mu.RUnlock()
	e := entries[name]
	if e == nil || e.fsys == nil {
		return nil, false
	}
	return e.fsys, true
}

// Manifest returns a snapshot of registered names and content hashes.
func Manifest() map[string]Versions {
	mu.RLock()
	defer mu.RUnlock()
	out := make(map[string]Versions, len(entries))
	for name, e := range entries {
		var versions Versions
		if e.worker != nil {
			versions.JS = e.worker.hash
			versions.Module = e.worker.module
			if e.worker.hasTimeout {
				ms := e.worker.timeoutMS
				versions.TimeoutMS = &ms
			}
		}
		if e.wasm != nil {
			versions.WASM = e.wasm.hash
		}
		if e.fsys != nil {
			versions.FS = true
		}
		out[name] = versions
	}
	return out
}

// ValidName reports whether name is 1-64 bytes of [a-z0-9_-].
func ValidName(name string) bool {
	if name == "" || len(name) > 64 {
		return false
	}
	for i := range len(name) {
		c := name[i]
		switch {
		case c >= 'a' && c <= 'z':
		case c >= '0' && c <= '9':
		case c == '-' || c == '_':
		default:
			return false
		}
	}
	return true
}

func reset() {
	mu.Lock()
	defer mu.Unlock()
	entries = map[string]*entry{}
}
