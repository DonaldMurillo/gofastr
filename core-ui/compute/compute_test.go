package compute

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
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
	RegisterWorker("models", []byte("w"))
	entry := Manifest()["models"]
	if !entry.FS || entry.JS == "" {
		t.Fatalf("manifest entry = %+v, want FS=true and JS set", entry)
	}

	t.Run("nil fs panics", func(t *testing.T) {
		reset()
		defer func() {
			if recover() == nil {
				t.Fatal("expected panic")
			}
		}()
		RegisterFS("empty", nil)
	})

	t.Run("invalid name panics", func(t *testing.T) {
		reset()
		defer func() {
			if recover() == nil {
				t.Fatal("expected panic")
			}
		}()
		RegisterFS("Bad/Name", fstest.MapFS{})
	})

	t.Run("conflict panics", func(t *testing.T) {
		reset()
		RegisterFS("dup", os.DirFS(t.TempDir()))
		defer func() {
			if recover() == nil {
				t.Fatal("expected panic")
			}
		}()
		RegisterFS("dup", os.DirFS(t.TempDir()))
	})
}
