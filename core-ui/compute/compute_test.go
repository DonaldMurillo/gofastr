package compute

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

func TestRegisterWorker(t *testing.T) {
	reset()
	js := []byte(`self.onmessage = function () {}`)
	RegisterWorker("sum-worker", js)

	asset, ok := LookupWorker("sum-worker")
	if !ok {
		t.Fatal("LookupWorker miss")
	}
	var got bytes.Buffer
	if _, err := asset.WriteTo(&got); err != nil {
		t.Fatalf("WriteTo: %v", err)
	}
	if !bytes.Equal(got.Bytes(), js) {
		t.Fatalf("content=%q want %q", got.Bytes(), js)
	}
	sum := sha256.Sum256(js)
	if want := hex.EncodeToString(sum[:]); asset.Hash() != want {
		t.Fatalf("Hash=%q want %q", asset.Hash(), want)
	}
}

func TestRegisterWASM(t *testing.T) {
	reset()
	wasm := []byte("\x00asm\x01\x00\x00\x00")
	RegisterWASM("sum", wasm)

	asset, ok := LookupWASM("sum")
	if !ok {
		t.Fatal("LookupWASM miss")
	}
	var got bytes.Buffer
	if _, err := asset.WriteTo(&got); err != nil {
		t.Fatalf("WriteTo: %v", err)
	}
	if !bytes.Equal(got.Bytes(), wasm) {
		t.Fatalf("content=%q want %q", got.Bytes(), wasm)
	}
}

func TestRegistrationCopiesBytes(t *testing.T) {
	reset()
	js := []byte("original")
	RegisterWorker("stable", js)
	asset, _ := LookupWorker("stable")
	wantHash := asset.Hash()
	js[0] = 'X'

	asset, _ = LookupWorker("stable")
	var got bytes.Buffer
	_, _ = asset.WriteTo(&got)
	if got.String() != "original" {
		t.Fatalf("content changed to %q", got.String())
	}
	if asset.Hash() != wantHash {
		t.Fatalf("hash changed to %q", asset.Hash())
	}
}

func TestRegistrationRejectsInvalidNames(t *testing.T) {
	invalid := []string{"", "Upper", "has/slash", "has.dot", "has space", strings.Repeat("a", 65)}
	for _, name := range invalid {
		t.Run(name, func(t *testing.T) {
			reset()
			defer func() {
				if recover() == nil {
					t.Fatal("expected panic")
				}
			}()
			RegisterWorker(name, []byte("x"))
		})
	}
}

func TestRegistrationConflictPanics(t *testing.T) {
	reset()
	RegisterWorker("worker", []byte("one"))
	RegisterWorker("worker", []byte("one"))

	defer func() {
		if recover() == nil {
			t.Fatal("expected panic")
		}
	}()
	RegisterWorker("worker", []byte("two"))
}

func TestWorkerAndWASMShareName(t *testing.T) {
	reset()
	RegisterWorker("sum", []byte("worker"))
	RegisterWASM("sum", []byte("wasm"))

	manifest := Manifest()
	entry, ok := manifest["sum"]
	if !ok {
		t.Fatal("manifest missing sum")
	}
	if entry.JS == "" || entry.WASM == "" {
		t.Fatalf("manifest entry=%+v", entry)
	}
	if _, ok := LookupWorker("sum"); !ok {
		t.Fatal("worker missing")
	}
	if _, ok := LookupWASM("sum"); !ok {
		t.Fatal("wasm missing")
	}
}

type shortAssetWriter struct{}

func (shortAssetWriter) Write(p []byte) (int, error) { return len(p) - 1, nil }

func TestWriteToReportsShortWrite(t *testing.T) {
	asset := &Asset{content: []byte("abc")}
	n, err := asset.WriteTo(shortAssetWriter{})
	if n != 2 || err != io.ErrShortWrite {
		t.Fatalf("WriteTo = (%d, %v), want (2, %v)", n, err, io.ErrShortWrite)
	}
}

func TestRegisterWorkerWithOptions(t *testing.T) {
	reset()
	js := []byte(`export {}; self.onmessage = () => {};`)
	RegisterWorkerWithOptions("mod-worker", js, WorkerOptions{Module: true, Timeout: 2 * time.Minute})
	RegisterWorkerWithOptions("mod-worker", js, WorkerOptions{Module: true, Timeout: 2 * time.Minute})

	asset, ok := LookupWorker("mod-worker")
	if !ok {
		t.Fatal("LookupWorker miss")
	}
	if !asset.Module() {
		t.Fatal("Module() = false, want true")
	}
	ms, set := asset.TimeoutMS()
	if !set || ms != 120000 {
		t.Fatalf("TimeoutMS() = (%d, %v), want (120000, true)", ms, set)
	}

	manifest := Manifest()
	entry := manifest["mod-worker"]
	if !entry.Module || entry.TimeoutMS == nil || *entry.TimeoutMS != 120000 {
		t.Fatalf("manifest entry = %+v", entry)
	}
}

func TestRegisterWorkerWithOptionsManifestEncoding(t *testing.T) {
	reset()
	RegisterWorker("classic", []byte("a"))
	RegisterWorkerWithOptions("notimeout", []byte("b"), WorkerOptions{Module: true, Timeout: NoTimeout})
	RegisterWorkerWithOptions("subms", []byte("c"), WorkerOptions{Timeout: 500 * time.Microsecond})

	raw, err := json.Marshal(Manifest())
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	var got map[string]map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if _, has := got["classic"]["module"]; has {
		t.Fatalf("classic worker should omit module: %v", got["classic"])
	}
	if _, has := got["classic"]["timeoutMs"]; has {
		t.Fatalf("classic worker should omit timeoutMs: %v", got["classic"])
	}
	if got["notimeout"]["module"] != true || got["notimeout"]["timeoutMs"] != float64(0) {
		t.Fatalf("notimeout manifest = %v", got["notimeout"])
	}
	if got["subms"]["timeoutMs"] != float64(1) {
		t.Fatalf("subms timeoutMs = %v, want 1", got["subms"]["timeoutMs"])
	}
}

func TestRegisterWorkerWithOptionsRejectsConflictsAndNegativeTimeout(t *testing.T) {
	t.Run("negative timeout panics", func(t *testing.T) {
		reset()
		defer func() {
			if recover() == nil {
				t.Fatal("expected panic")
			}
		}()
		RegisterWorkerWithOptions("bad-timeout", []byte("x"), WorkerOptions{Timeout: -2 * time.Second})
	})

	t.Run("different module flag panics", func(t *testing.T) {
		reset()
		RegisterWorker("flip-mod", []byte("x"))
		defer func() {
			if recover() == nil {
				t.Fatal("expected panic")
			}
		}()
		RegisterWorkerWithOptions("flip-mod", []byte("x"), WorkerOptions{Module: true})
	})

	t.Run("different timeout panics", func(t *testing.T) {
		reset()
		RegisterWorkerWithOptions("flip-timeout", []byte("x"), WorkerOptions{Timeout: time.Second})
		defer func() {
			if recover() == nil {
				t.Fatal("expected panic")
			}
		}()
		RegisterWorkerWithOptions("flip-timeout", []byte("x"), WorkerOptions{Timeout: 2 * time.Second})
	})
}

func TestRegisterFS(t *testing.T) {
	reset()
	dir := t.TempDir()
	RegisterFS("models", os.DirFS(dir))
	RegisterFS("models", os.DirFS(dir))

	got, ok := LookupFS("models")
	if !ok || got == nil {
		t.Fatal("LookupFS miss")
	}
	assertConfinedDirFSRead(t, dir, got)
	if got, ok := LookupFS("missing"); ok || got != nil {
		t.Fatalf("LookupFS(missing) = (%v, %v), want (nil, false)", got, ok)
	}
	if _, ok := LookupWorker("bad/name"); ok {
		t.Fatal("LookupWorker accepted invalid name")
	}
	if _, ok := LookupWASM("bad/name"); ok {
		t.Fatal("LookupWASM accepted invalid name")
	}
	RegisterWorker("models", []byte("w"))
	asset, _ := LookupWorker("models")
	if asset.Len() != 1 {
		t.Fatalf("Asset.Len() = %d, want 1", asset.Len())
	}
	entry := Manifest()["models"]
	if !entry.FS || entry.JS == "" {
		t.Fatalf("manifest entry = %+v, want FS=true and JS set", entry)
	}

	// Idempotent MapFS and fs.Sub re-registrations succeed.
	assertRegisterFSSubAndConfinement(t, dir)
	assertRegisterFSPanics(t)
}

func assertConfinedDirFSRead(t *testing.T, dir string, got fs.FS) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "ok.txt"), []byte("hello"), 0o600); err != nil {
		t.Fatalf("write ok.txt: %v", err)
	}
	if data, err := fs.ReadFile(got, "ok.txt"); err != nil || string(data) != "hello" {
		t.Fatalf("confined dir ReadFile(ok.txt) = (%q, %v), want (hello, nil)", data, err)
	}
	if info, err := fs.Stat(got, "ok.txt"); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("confined dir Stat(ok.txt) = (%v, %v), want regular file", info, err)
	}
	if _, err := fs.Stat(got, "no-such-file.txt"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("confined dir missing Stat err = %v, want fs.ErrNotExist", err)
	}
	if ents, err := fs.ReadDir(got, "."); err != nil || len(ents) == 0 {
		t.Fatalf("confined dir ReadDir(.) = (%d, %v), want >=1", len(ents), err)
	}
	if f, err := got.Open("ok.txt"); err == nil {
		if rs, ok := f.(io.ReadSeeker); ok {
			_, _ = rs.Seek(0, io.SeekStart)
		}
		_ = f.Close()
	}
	if _, err := got.Open("no-such-file.txt"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("confined dir missing Open err = %v, want fs.ErrNotExist", err)
	}
}

func assertRegisterFSSubAndConfinement(t *testing.T, dir string) {
	t.Helper()
	mem := fstest.MapFS{"sub/a.txt": {Data: []byte("ok")}}
	RegisterFS("mem", mem)
	RegisterFS("mem", mem)
	plain := plainFS{mem}
	sub1, _ := fs.Sub(plain, "sub")
	sub2, _ := fs.Sub(plain, "sub")
	RegisterFS("memsub", sub1)
	RegisterFS("memsub", sub2)

	// fs.Sub(os.DirFS) is confined and idempotent.
	subDir := filepath.Join(dir, "nested")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	diskSub1, _ := fs.Sub(os.DirFS(dir), "nested")
	diskSub2, _ := fs.Sub(os.DirFS(dir), "nested")
	RegisterFS("disksub", diskSub1)
	RegisterFS("disksub", diskSub2)

	assertRegisterFSFailClosedCases(t, dir)

	// Struct FS with unexported scalar/array fields re-registers idempotently without panicking.
	rich := richStructFS{f: mem, ok: true, n: -3, u: 7, fl: 1.5, cx: 1 + 2i, arr: [2]int{4, 5}}
	RegisterFS("rich", rich)
	RegisterFS("rich", rich)
	expectPanic(t, func() {
		RegisterFS("rich", richStructFS{f: mem, ok: false, n: -3, u: 7, fl: 1.5, cx: 1 + 2i, arr: [2]int{4, 5}})
	})
}

func assertRegisterFSFailClosedCases(t *testing.T, dir string) {
	t.Helper()
	// Unopenable sub-directory fails closed without panicking at registration.
	missingSub, _ := fs.Sub(os.DirFS(filepath.Join(dir, "does-not-exist")), "nested")
	RegisterFS("missingsub", missingSub)
	assertFailClosedLookup(t, "missingsub", "a.txt")

	// Empty os.DirFS("") fails closed and never exposes the working directory.
	RegisterFS("emptydir", os.DirFS(""))
	assertFailClosedLookup(t, "emptydir", "compute.go")

	emptySub, _ := fs.Sub(os.DirFS(""), "sub")
	RegisterFS("emptysub", emptySub)
	assertFailClosedLookup(t, "emptysub", ".")

	// Missing subdirectory under an existing os.DirFS fails closed.
	missingChild, _ := fs.Sub(os.DirFS(dir), "no-such-child")
	RegisterFS("missingchild", missingChild)
	assertFailClosedLookup(t, "missingchild", "a.txt")
}

func assertFailClosedLookup(t *testing.T, name, path string) {
	t.Helper()
	fsGot, _ := LookupFS(name)
	if fsGot == nil {
		t.Fatalf("LookupFS(%q) = nil", name)
	}
	if _, err := fsGot.Open(path); err == nil {
		t.Fatalf("%s unexpectedly opened %q", name, path)
	}
	if _, err := fs.Stat(fsGot, path); err == nil {
		t.Fatalf("%s unexpectedly stated %q", name, path)
	}
}

func assertRegisterFSPanics(t *testing.T) {
	t.Helper()
	t.Run("nil fs panics", func(t *testing.T) {
		reset()
		expectPanic(t, func() { RegisterFS("empty", nil) })
	})
	t.Run("typed nil fs panics", func(t *testing.T) {
		reset()
		var nilMap fstest.MapFS
		expectPanic(t, func() { RegisterFS("nilmap", nilMap) })
		var typedNil fs.FS = (*nonComparableFS)(nil)
		expectPanic(t, func() { RegisterFS("typednil", typedNil) })
		var nilFunc funcFS
		expectPanic(t, func() { RegisterFS("nilfunc", nilFunc) })
		var nilSlice sliceFS
		expectPanic(t, func() { RegisterFS("nilslice", nilSlice) })
	})
	t.Run("invalid name panics", func(t *testing.T) {
		reset()
		expectPanic(t, func() { RegisterFS("Bad/Name", fstest.MapFS{"a": {}}) })
	})
	t.Run("conflict panics", func(t *testing.T) {
		reset()
		RegisterFS("dup", os.DirFS(t.TempDir()))
		expectPanic(t, func() { RegisterFS("dup", os.DirFS(t.TempDir())) })
	})
	t.Run("different type conflict panics", func(t *testing.T) {
		reset()
		RegisterFS("mix", os.DirFS(t.TempDir()))
		expectPanic(t, func() { RegisterFS("mix", fstest.MapFS{"a": {}}) })
	})
	t.Run("non-comparable non-map conflict panics", func(t *testing.T) {
		reset()
		RegisterFS("nc", nonComparableFS{tags: []string{"a"}})
		expectPanic(t, func() { RegisterFS("nc", nonComparableFS{tags: []string{"a"}}) })
	})
	t.Run("distinct closures from same factory panic", func(t *testing.T) {
		reset()
		makeFS := func(tag string) funcFS {
			return func(string) (fs.File, error) {
				_ = tag
				return nil, fs.ErrNotExist
			}
		}
		RegisterFS("fn", makeFS("one"))
		expectPanic(t, func() { RegisterFS("fn", makeFS("two")) })
	})
}

type plainFS struct{ f fs.FS }

func (p plainFS) Open(name string) (fs.File, error) { return p.f.Open(name) }

type nonComparableFS struct{ tags []string }

func (nonComparableFS) Open(string) (fs.File, error) { return nil, fs.ErrNotExist }

type funcFS func(string) (fs.File, error)

func (fn funcFS) Open(name string) (fs.File, error) { return fn(name) }

type sliceFS []fs.FS

func (sliceFS) Open(string) (fs.File, error) { return nil, fs.ErrNotExist }

type richStructFS struct {
	f   fs.FS
	ok  bool
	n   int
	u   uint
	fl  float64
	cx  complex128
	arr [2]int
}

func (r richStructFS) Open(name string) (fs.File, error) { return r.f.Open(name) }

func expectPanic(t *testing.T, fn func()) {
	t.Helper()
	defer func() {
		if recover() == nil {
			t.Fatal("expected panic")
		}
	}()
	fn()
}
