//go:build darwin && (arm64 || amd64)

package ffi

import (
	"runtime"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// The FFI self-test, the guard on the go:linkname runtime hooks: it
// drives every pulled runtime hook once — Call through
// runtime.cgocall into a trampoline entry, and runtime.cgocallback
// underneath it — and asserts the argument and return plumbing. A Go
// release that removes or reshapes either hook fails here first, in the
// untagged `go test ./battery/desktop/internal/...` lane, not in a
// user's app.
//
// The syscall9-era threading contract (a dedicated goroutine that
// locked its thread, worked, and parked forever because cgocallback
// left m.incgo set with no cgocall wrapper to clear it) is gone with
// syscall9: Call balances incgo in cgocall, so ordinary goroutines may
// make C calls and receive callbacks and then continue — exactly what
// cgo binaries do.
func TestCallbackRoundTrip(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	var mu sync.Mutex
	var gotA, gotB [8]uintptr

	// Slot 0: echoes registers 0 and 7 back as the return value.
	addr0 := NewCallback(func(a *Args) uintptr {
		mu.Lock()
		gotA = a.Int
		mu.Unlock()
		return a.Int[0] + a.Int[7]
	})

	// Slot 1 proves the 8-byte table stride: registering a second
	// callback must land exactly entrySize past the first.
	addr1 := NewCallback(func(a *Args) uintptr {
		mu.Lock()
		gotB = a.Int
		mu.Unlock()
		return a.Int[1] * 3
	})

	if addr1-addr0 != entrySize {
		t.Errorf("table stride: entry 1 at %#x, entry 0 at %#x, delta %d, want %d", addr1, addr0, addr1-addr0, entrySize)
	}
	if addr0 < callbackasmAddr || addr0 >= callbackasmAddr+MaxCallbacks*entrySize {
		t.Errorf("entry 0 address %#x outside table [%#x,%#x)", addr0, callbackasmAddr, callbackasmAddr+MaxCallbacks*entrySize)
	}

	// Call entry 0 as C would: (11, 22, ..., 88) in x0..x7.
	r0, _, _ := Call(addr0, []uintptr{11, 22, 33, 44, 55, 66, 77, 88}, nil)
	mu.Lock()
	seenA := gotA
	mu.Unlock()
	for i, w := range []uintptr{11, 22, 33, 44, 55, 66, 77, 88} {
		if seenA[i] != w {
			t.Errorf("entry 0 Int[%d]: got %#x, want %#x", i, seenA[i], w)
		}
	}
	if want := uintptr(11 + 88); r0 != want {
		t.Errorf("entry 0 return: got %#x, want %#x (a lost first-callback result reads as 0; see callback_darwin_arm64.s)", r0, want)
	}

	// Call entry 1 and confirm the index dispatch selects the right
	// closure under the same stride arithmetic Go used.
	r1, _, _ := Call(addr1, []uintptr{0, 7}, nil)
	mu.Lock()
	seenB := gotB
	mu.Unlock()
	if want := uintptr(7 * 3); r1 != want {
		t.Errorf("entry 1 return: got %#x, want %#x", r1, want)
	}
	if seenB[1] != 7 {
		t.Errorf("entry 1 Int[1]: got %#x, want 7", seenB[1])
	}

	// The float argument plumbing: d0 must arrive in the callback and
	// d0 must carry the callback's return bits back (the result slot is
	// mirrored into both x0 and d0 by the trampoline).
	var floatsSeen [8]float64
	rf := NewCallback(func(a *Args) uintptr {
		floatsSeen = a.Float
		return 0
	})
	Call(rf, nil, []float64{1.5, 0, 0, 2.5, 0, 0, 0, 4.25})
	want := [8]float64{1.5, 0, 0, 2.5, 0, 0, 0, 4.25}
	if floatsSeen != want {
		t.Errorf("float plumbing: callback saw %v, want %v", floatsSeen, want)
	}
}

// TestFirstCallbackReturnOnFreshM hunts the "first callback on an M
// loses its result write" anomaly documented in callback_darwin_arm64.s
// on the current (cgocall) path: it forces several brand-new Ms (a
// barrier of locked, busy goroutines exceeds GOMAXPROCS), then makes
// the FIRST trampoline call on each M return a known value.
func TestFirstCallbackReturnOnFreshM(t *testing.T) {
	const workers = 16
	entered := make(chan struct{}, workers)
	release := make(chan struct{})
	results := make(chan uintptr, workers)
	fail := make(chan string, workers)

	for range workers {
		go func() {
			runtime.LockOSThread()
			entered <- struct{}{}
			<-release
			fn := NewCallback(func(a *Args) uintptr { return 0xC0FFEE })
			r, _, _ := Call(fn, []uintptr{1}, nil)
			results <- r
			runtime.UnlockOSThread()
		}()
	}
	for range workers {
		<-entered
	}
	// All workers hold distinct locked Ms and are parked on release, so
	// their pending first calls will run on Ms that have never executed
	// a callback.
	close(release)
	for range workers {
		select {
		case r := <-results:
			if r != 0xC0FFEE {
				t.Fatalf("first callback on a fresh M returned %#x, want 0xC0FFEE (the callbackasm1 first-call anomaly)", r)
			}
		case msg := <-fail:
			t.Fatal(msg)
		}
	}
}

// A callback delivered on a thread Go never created (a dispatch global
// queue worker) enters the runtime through needm on the extra M the
// fake-cgo layer had it allocate at startup. UNUserNotificationCenter's
// completion handlers arrive exactly this way in a bundled app, and the
// first bundled build died there because every slot asserted the main
// thread. This pins both halves: NewCallbackAnyThread skips the
// assertion, and the runtime survives thousands of such entries under
// GC pressure.
func TestCallbackFromForeignThread(t *testing.T) {
	ThreadCheck = func() { panic("ffi: ThreadCheck ran for an any-thread slot") }
	defer func() { ThreadCheck = nil }()

	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	caller, _, _ := Call(libc_pthread_self_trampoline_addr, nil, nil)

	var ran atomic.Int64
	var foreign atomic.Int64
	done := make(chan struct{}, 4096)
	cb := NewCallbackAnyThread(func(a *Args) uintptr {
		tid, _, _ := Call(libc_pthread_self_trampoline_addr, nil, nil)
		if tid != caller {
			foreign.Add(1)
		}
		ran.Add(1)
		done <- struct{}{}
		return 0
	})

	stop := make(chan struct{})
	go func() {
		for {
			select {
			case <-stop:
				return
			default:
				runtime.GC()
				debug.FreeOSMemory()
			}
		}
	}()
	defer close(stop)

	q, _, _ := Call(libc_dispatch_get_global_queue_trampoline_addr, []uintptr{0, 0}, nil)
	if q == 0 {
		t.Fatal("dispatch_get_global_queue returned nil")
	}
	const n = 2000
	for i := 0; i < n; i++ {
		Call(libc_dispatch_async_f_trampoline_addr, []uintptr{q, uintptr(i), cb}, nil)
	}
	deadline := time.After(30 * time.Second)
	for i := 0; i < n; i++ {
		select {
		case <-done:
		case <-deadline:
			t.Fatalf("only %d of %d foreign-thread callbacks arrived", ran.Load(), n)
		}
	}
	if got := ran.Load(); got != n {
		t.Fatalf("ran %d callbacks, want %d", got, n)
	}
	if foreign.Load() == 0 {
		t.Fatal("every callback ran on the dispatching thread; the global queue did not deliver on a foreign thread")
	}
}

// TestGCCallbackSurvival is the regression test for the spike's GC
// hazard: a C call that parks the goroutine must be compatible with
// the garbage collector shrinking that goroutine's stack while a
// native callback runs Go code on it.
//
// The shape: one locked thread sorts 4096 int64s through libc qsort,
// so ONE C call invokes the Go comparator ~50k times; the comparator
// allocates several KB and grows the goroutine stack through a
// recursive helper, so both stack growth (morestack inside the
// callback) and stack shrink (GC scan of the parked, in-syscall
// goroutine) happen repeatedly. While the sort runs, one goroutine
// cycles runtime.GC() + debug.FreeOSMemory() and another allocates
// garbage.
//
// On the old syscall.syscall9/libcCall path this throws
//
//	runtime: shrinking stack in libcall
//
// from runtime/stack.go:1305: libcCall records m.libcallsp for the
// duration of the C call, the GC scan of the parked goroutine sets
// preemptShrink, and the comparator's next stack check resolves it
// with the record still live — before any GODEBUG escape is consulted.
// runtime.cgocall keeps no libcall record, and asmcgocall re-derives
// the goroutine SP from the stack bound after the call, so copies
// during callbacks are designed for. The throw was reproduced against
// syscall9 in this same test file (temporary linkname, since deleted;
// output in the phase report) before the path was removed.
//
// Run with -count=3 before believing any change here.
func TestGCCallbackSurvival(t *testing.T) {
	runGCCallbackSurvival(t, libc_qsort_trampoline_addr)
}

// growStack recurses depth frames with a per-frame live slice so the
// compiler cannot tail-call it away; the last frame reports the depth
// it reached.
func growStack(depth int) int {
	if depth <= 0 {
		return 0
	}
	var pad [64]byte // keeps a frame alive
	pad[0] = byte(depth)
	return growStack(depth-1) + 1
}

// TestCallRejectsTooManyArgs pins the other half of the stackargs fix
// proven per-arch by TestStackArgsReachC: past the MaxIntArgs integer
// or MaxFloatArgs float slots the callArgs block can carry, Call says
// so instead of silently dropping arguments on the floor. The limits
// are per-arch constants (IntRegs registers plus the eight stack words;
// eight float registers); the contract is one, so the test lives once.
// The trampoline address is never reached — the panic fires first.
func TestCallRejectsTooManyArgs(t *testing.T) {
	for _, tc := range []struct {
		name   string
		ints   []uintptr
		floats []float64
	}{
		{"ints", make([]uintptr, MaxIntArgs+1), nil},
		{"floats", nil, make([]float64, MaxFloatArgs+1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Error("Call accepted more arguments than the block can carry")
				}
			}()
			Call(libc_pthread_self_trampoline_addr, tc.ints, tc.floats)
		})
	}
}
