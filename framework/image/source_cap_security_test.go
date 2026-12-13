package image

// Pins (2026-09-06/07 adversarial round 5, phase 2; family enumeration;
// tier T3). CONTRACT-QUESTION resolved 2026-09-07: yes — the package caps
// source bytes too (64 MiB default, Config.MaxSourceBytes).
// untrusted image bytes decode through a source-byte cap —
// buffering stops at a stated bound or the decode errors, instead of
// TotalAlloc tracking delivered bytes without limit.
// Surfaces: framework/image/image.go::DecodeWithConfig :74 —
// `data, err := io.ReadAll(r)` with no bound; the pixel-dims guard in
// decodeBytes only runs after every byte is already resident.
// Finding (probe shape): a peer that dribbles PNG-magic garbage forever
// makes the CLI/server goroutine buffer its entire send stream in heap
// before any validation refuses it; the pixel cap never gets the chance.
// Fix: DecodeWithConfig reads through io.LimitReader(r, MaxSourceBytes+1)
// and returns ErrSourceTooLarge past the cap, so the pixel guard is
// reachable before the buffer is.

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestDecodeRedCapsSourceBytes streams a never-ending PNG-magic source
// past the proposed 64 MiB cap and asserts that either Decode has already
// returned an error or TotalAlloc stopped below the cap. Today ReadAll
// keeps buffering whatever the reader delivers: allocation tracks the
// peer's send rate with no ceiling.
func TestDecodeRedCapsSourceBytes(t *testing.T) {
	const capBytes = 64 << 20  // proposed default cap (Config.MaxSourceBytes)
	const threshold = 72 << 20 // cap + 8 MiB slack past which buffering must stop

	r := newSrcCapRedReader()
	var m0 runtime.MemStats
	runtime.ReadMemStats(&m0)

	done := make(chan error, 1)
	go func() {
		_, err := Decode(r)
		done <- err
	}()

	var decodeErr error
	returned := false
	checkDone := func() bool {
		if returned {
			return true
		}
		select {
		case decodeErr = <-done:
			returned = true
		default:
		}
		return returned
	}

	deadline := time.Now().Add(10 * time.Second)
	for r.delivered.Load() < threshold && !checkDone() {
		if time.Now().After(deadline) {
			r.cancel()
			t.Fatal("setup broken: reader never delivered past the cap threshold")
		}
		time.Sleep(time.Millisecond)
	}

	var m1 runtime.MemStats
	runtime.ReadMemStats(&m1)
	delta := m1.TotalAlloc - m0.TotalAlloc

	if delta > capBytes && !(returned && decodeErr != nil) {
		t.Errorf("SECURITY: [image-decode-unbounded-readall] Decode buffered %d source bytes (still running: %v, err so far: %v) with no ceiling — DecodeWithConfig :74 io.ReadAll(r) runs BEFORE the pixel-dims guard, so a dribbling peer pins heap at its own send rate; proposed cap: 64 MiB default via Config.MaxSourceBytes, error past the cap", delta, !returned, decodeErr)
	}

	// Bounded cleanup: cancel the source and join the goroutine. When
	// Decode already returned (the capped read ends at limit+1 bytes,
	// before the threshold), checkDone consumed the channel and joining
	// again would falsely time out.
	if !returned {
		r.cancel()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Error("setup broken: Decode did not return after source cancel")
		}
	}
}

// srcCapRedReader yields PNG-magic-prefixed zero chunks forever, paced
// lightly, counting every byte delivered. Cancel makes the next Read
// return an error so the consumer goroutine can end.
type srcCapRedReader struct {
	stopCh    chan struct{}
	stopOne   sync.Once
	delivered atomic.Int64
	chunk     []byte
}

func newSrcCapRedReader() *srcCapRedReader {
	chunk := make([]byte, 64<<10)
	copy(chunk, []byte{137, 80, 78, 71, 13, 10, 26, 10}) // PNG signature
	return &srcCapRedReader{stopCh: make(chan struct{}), chunk: chunk}
}

func (r *srcCapRedReader) Read(p []byte) (int, error) {
	select {
	case <-r.stopCh:
		return 0, errors.New("srcCapRedReader: canceled")
	default:
	}
	n := copy(p, r.chunk)
	r.delivered.Add(int64(n))
	time.Sleep(50 * time.Microsecond) // pace: deliver slowly, never finish
	runtime.Gosched()
	return n, nil
}

func (r *srcCapRedReader) cancel() {
	r.stopOne.Do(func() { close(r.stopCh) })
}

type hugeStreamFS struct {
	size int64
	read int64
}

func (f *hugeStreamFS) Open(string) (fs.File, error) {
	return &hugeStreamFile{fs: f, rem: f.size}, nil
}

type hugeStreamFile struct {
	fs  *hugeStreamFS
	rem int64
}

func (f *hugeStreamFile) Stat() (fs.FileInfo, error) { return hugeStreamInfo(f.fs.size), nil }
func (f *hugeStreamFile) Close() error               { return nil }
func (f *hugeStreamFile) Read(p []byte) (int, error) {
	if f.rem <= 0 {
		return 0, io.EOF
	}
	if int64(len(p)) > f.rem {
		p = p[:f.rem]
	}
	clear(p)
	if f.fs.read == 0 && len(p) >= 8 {
		copy(p, []byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A})
	}
	f.rem -= int64(len(p))
	f.fs.read += int64(len(p))
	return len(p), nil
}

type hugeStreamInfo int64

func (s hugeStreamInfo) Name() string       { return "bomb.png" }
func (s hugeStreamInfo) Size() int64        { return int64(s) }
func (s hugeStreamInfo) Mode() fs.FileMode  { return 0o444 }
func (s hugeStreamInfo) ModTime() time.Time { return time.Time{} }
func (s hugeStreamInfo) IsDir() bool        { return false }
func (s hugeStreamInfo) Sys() any           { return nil }

// Property: Open, OpenFS, and DecodeBytesWithConfig enforce MaxSourceBytes
// before buffering or decoding, matching DecodeWithConfig.
func TestSourceCapAcrossDecodeSurfaces(t *testing.T) {
	t.Parallel()

	// Surface 1: OpenFS must stop at DefaultMaxSourceBytes+1.
	fsys := &hugeStreamFS{size: DefaultMaxSourceBytes + 16<<20}
	if _, err := OpenFS(fsys, "bomb.png"); !errors.Is(err, ErrSourceTooLarge) {
		t.Errorf("OpenFS(80 MiB): err = %v, want ErrSourceTooLarge", err)
	}
	if fsys.read > DefaultMaxSourceBytes+64<<10 {
		t.Errorf("OpenFS buffered %d bytes past DefaultMaxSourceBytes (%d)", fsys.read, DefaultMaxSourceBytes)
	}

	// Surface 2: Open on a file past DefaultMaxSourceBytes returns ErrSourceTooLarge.
	bigPath := filepath.Join(t.TempDir(), "big.png")
	f, err := os.Create(bigPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(DefaultMaxSourceBytes + 1); err != nil {
		f.Close()
		t.Fatal(err)
	}
	f.Close()
	if _, err := Open(bigPath); !errors.Is(err, ErrSourceTooLarge) {
		t.Errorf("Open(>64 MiB): err = %v, want ErrSourceTooLarge", err)
	}

	// Surface 3: DecodeBytesWithConfig enforces Config.MaxSourceBytes.
	img, err := NewGradient(8, 8, "#112233", "#445566")
	if err != nil {
		t.Fatal(err)
	}
	pngBytes, err := img.PNG().Bytes()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DecodeBytesWithConfig(pngBytes, Config{MaxSourceBytes: 16}); !errors.Is(err, ErrSourceTooLarge) {
		t.Errorf("DecodeBytesWithConfig(len=%d, MaxSourceBytes=16): err = %v, want ErrSourceTooLarge", len(pngBytes), err)
	}
	if _, err := DecodeBytesWithConfig(pngBytes, Config{MaxSourceBytes: int64(len(pngBytes))}); err != nil {
		t.Errorf("DecodeBytesWithConfig at exact cap failed: %v", err)
	}
}
