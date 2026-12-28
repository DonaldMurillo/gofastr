//go:build (darwin || linux) && (amd64 || arm64)

package ffi

import (
	"math/rand/v2"
	"runtime"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"
)

// TestNewCallbackSlotExhaustion pins the fixed-slot contract: the
// registry is bounded by MaxCallbacks and says so loudly. Pure Go: no C
// call. The registry is implemented per OS (callback_darwin.go,
// callback_linux.go); the contract is one, so the test lives once.
func TestNewCallbackSlotExhaustion(t *testing.T) {
	used := callbackLen
	for callbackLen < MaxCallbacks {
		NewCallback(func(a *Args) uintptr { return 0 })
	}
	defer func() {
		if r := recover(); r == nil {
			t.Error("NewCallback did not panic at slot exhaustion")
		} else if _, ok := r.(string); !ok {
			t.Errorf("panic value is %T (%v), want string", r, r)
		}
		callbackLen = used // not a real free; keeps other tests runnable
	}()
	NewCallback(func(a *Args) uintptr { return 0 })
}

// newGCComparator returns the qsort comparator callback shared by the
// per-OS TestGCCallbackSurvival regression tests: it counts invocations,
// drops a few KB of young garbage, recurses deep enough to grow the
// goroutine stack, and returns the three-way comparison of the two
// int64s the caller passed by pointer.
func newGCComparator(t *testing.T, comparisons *atomic.Int64) uintptr {
	return NewCallback(func(a *Args) uintptr {
		c := comparisons.Add(1)
		x := *(*int64)(*(*unsafe.Pointer)(unsafe.Pointer(&a.Int[0])))
		y := *(*int64)(*(*unsafe.Pointer)(unsafe.Pointer(&a.Int[1])))
		// A few KB of young garbage per callback, plus stack growth:
		// the recursion runs ~60-360 frames deep (well past the 8 KiB
		// initial stack), and the GC goroutine's FreeOSMemory hammers
		// the shrink direction between callbacks.
		_ = make([]byte, 4<<10)
		depth := 60 + int(c%300)
		if growStack(depth) != depth {
			t.Error("growStack lost count")
		}
		switch {
		case x < y:
			return ^uintptr(0) // -1
		case x > y:
			return 1
		}
		return 0
	})
}

func startGCLoop(t *testing.T, stop <-chan struct{}, wg *sync.WaitGroup, logCycles bool) {
	wg.Add(1)
	go func() {
		defer wg.Done()
		cycles := 0
		for {
			select {
			case <-stop:
				if logCycles {
					t.Logf("GC goroutine: %d cycles", cycles)
				}
				return
			default:
			}
			runtime.GC()
			debug.FreeOSMemory()
			cycles++
		}
	}()
}

func startAllocLoop(stop <-chan struct{}, wg *sync.WaitGroup) {
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			b := make([]byte, 1<<20)
			b[0] = 1
			b[len(b)-1] = 2
		}
	}()
}

func runGCCallbackSurvival(t *testing.T, qsortAddr uintptr) {
	t.Helper()
	debug.SetGCPercent(100)

	const n = 4096
	data := make([]int64, n)
	seedA, seedB := rand.Uint64(), rand.Uint64()
	r := rand.New(rand.NewPCG(seedA, seedB))
	for i := range data {
		data[i] = r.Int64()
	}

	var comparisons atomic.Int64
	compar := newGCComparator(t, &comparisons)

	stop := make(chan struct{})
	var wg sync.WaitGroup
	startGCLoop(t, stop, &wg, true)
	startAllocLoop(stop, &wg)

	done := make(chan struct{})
	go func() {
		defer close(done)
		runtime.LockOSThread()
		Call(qsortAddr, []uintptr{
			uintptr(unsafe.Pointer(&data[0])), uintptr(n), 8, compar,
		}, nil)
		runtime.UnlockOSThread()
	}()
	select {
	case <-done:
	case <-time.After(120 * time.Second):
		t.Fatal("qsort did not finish in 120s")
	}
	close(stop)
	wg.Wait()
	runtime.KeepAlive(data)

	if c := comparisons.Load(); c < 10000 {
		t.Errorf("only %d comparator invocations, want >= 10000", c)
	}
	for i := 1; i < len(data); i++ {
		if data[i-1] > data[i] {
			t.Fatalf("array not sorted at %d (pcg seeds %d/%d): %d > %d — a comparator return value was lost", i, seedA, seedB, data[i-1], data[i])
		}
	}
}
