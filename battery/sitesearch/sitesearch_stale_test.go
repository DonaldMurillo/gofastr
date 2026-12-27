package sitesearch

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type feed struct {
	word                   atomic.Value
	calls                  atomic.Int32
	hold, entered          chan struct{}
	enterOnce, releaseOnce sync.Once
	fail                   atomic.Bool
}

func (f *feed) release() {
	if f.hold != nil {
		f.releaseOnce.Do(func() { close(f.hold) })
	}
}

func newFeed(word string, blocking bool) *feed {
	f := &feed{}
	f.word.Store(word)
	if blocking {
		f.hold, f.entered = make(chan struct{}), make(chan struct{})
	}
	return f
}

func (f *feed) source(ctx context.Context) ([]Page, error) {
	if f.calls.Add(1) > 1 {
		if f.entered != nil {
			f.enterOnce.Do(func() { close(f.entered) })
		}
		if f.hold != nil {
			select {
			case <-f.hold:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		if f.fail.Load() {
			return nil, errors.New("feed down")
		}
	}
	return []Page{{URL: "/feed", Title: "Feed", Sections: []Section{{Text: f.word.Load().(string)}}}}, nil
}

func staleSite(t *testing.T, f *feed, maxAge time.Duration) *Battery {
	t.Helper()
	t.Cleanup(f.release)
	bat := New(Config{MaxAge: maxAge, Sources: []Source{f.source}})
	initSite(t, bat)
	_ = must(bat.Index(context.Background()))(t)
	return bat
}

func age(b *Battery) { b.mu.Lock(); b.builtAt = b.builtAt.Add(-24 * time.Hour); b.mu.Unlock() }

func settle(t *testing.T, b *Battery) {
	t.Helper()
	b.life.Lock()
	done := b.rebuilt
	b.life.Unlock()
	if done == nil {
		return
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("background rebuild never finished")
	}
}

func finds(t *testing.T, b *Battery, word string) bool {
	t.Helper()
	return len(must(b.Index(context.Background()))(t).Search(word, 5)) > 0
}

func findsSoon(t *testing.T, b *Battery, word, timeoutMsg string) bool {
	t.Helper()
	answered := make(chan bool, 1)
	go func() { answered <- finds(t, b, word) }()
	select {
	case ok := <-answered:
		return ok
	case <-time.After(2 * time.Second):
		t.Fatal(timeoutMsg)
		return false
	}
}

func TestStaleQueryServesOldIndex(t *testing.T) {
	f := newFeed("walrus", true)
	bat := staleSite(t, f, time.Minute)
	f.word.Store("narwhal")
	age(bat)
	expect(t, findsSoon(t, bat, "walrus", "stale query waited for rebuild"), "stale query lost old index")
	select {
	case <-f.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("stale query started no rebuild")
	}
	f.release()
	settle(t, bat)
	expect(t, finds(t, bat, "narwhal"), "rebuilt index lacks new content")
}

func TestFreshIndexDoesNotRebuild(t *testing.T) {
	for _, maxAge := range []time.Duration{0, time.Hour} {
		f := newFeed("walrus", false)
		bat := staleSite(t, f, maxAge)
		if maxAge == 0 {
			age(bat)
		}
		finds(t, bat, "walrus")
		settle(t, bat)
		expect(t, f.calls.Load() == 1, "MaxAge %v: %d builds", maxAge, f.calls.Load())
	}
}

func TestStaleQueriesStartOneBuild(t *testing.T) {
	f := newFeed("walrus", true)
	bat := staleSite(t, f, time.Minute)
	age(bat)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() { finds(t, bat, "walrus") })
	}
	wg.Wait()
	<-f.entered
	f.release()
	settle(t, bat)
	expect(t, f.calls.Load() == 2, "8 stale queries ran %d builds", f.calls.Load())
}

func TestFailedRebuildKeepsOldIndex(t *testing.T) {
	f := newFeed("walrus", false)
	bat := staleSite(t, f, time.Minute)
	f.fail.Store(true)
	age(bat)
	finds(t, bat, "walrus")
	settle(t, bat)
	expect(t, finds(t, bat, "walrus"), "failed rebuild dropped old index")
	settle(t, bat)
	expect(t, f.calls.Load() == 2, "%d builds, want 2", f.calls.Load())
}

func TestRefreshDoesNotBlockQueries(t *testing.T) {
	f := newFeed("walrus", true)
	bat := staleSite(t, f, 0)
	f.word.Store("narwhal")
	refreshed := make(chan error, 1)
	go func() { refreshed <- bat.Refresh(context.Background()) }()
	<-f.entered
	expect(t, findsSoon(t, bat, "walrus", "query waited for Refresh"), "query during Refresh lost old index")
	f.release()
	noErr(t, <-refreshed)
	expect(t, finds(t, bat, "narwhal"), "Refresh did not swap in new index")
}

func TestStopEndsRebuild(t *testing.T) {
	f := newFeed("walrus", true)
	bat := staleSite(t, f, time.Minute)
	age(bat)
	finds(t, bat, "walrus")
	<-f.entered
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	noErr(t, bat.OnStop(ctx))
	bat.life.Lock()
	before := bat.rebuilt
	bat.life.Unlock()
	finds(t, bat, "walrus")
	bat.life.Lock()
	after := bat.rebuilt
	bat.life.Unlock()
	expect(t, after == before, "stale query after OnStop started rebuild")
}

func TestNegativeMaxAgePanics(t *testing.T) {
	defer func() { expect(t, recover() != nil, "New accepted negative MaxAge") }()
	New(Config{MaxAge: -time.Second})
}

func panickySite(t *testing.T, good int32) (*Battery, *atomic.Int32) {
	t.Helper()
	calls := &atomic.Int32{}
	bat := New(Config{MaxAge: time.Minute, Sources: []Source{func(context.Context) ([]Page, error) {
		if calls.Add(1) > good {
			panic("feed blew up")
		}
		return []Page{{URL: "/feed", Title: "Feed", Sections: []Section{{Text: "walrus"}}}}, nil
	}}})
	initSite(t, bat)
	return bat, calls
}

func caught(build func(context.Context) error) (panicked any, err error) {
	defer func() { panicked = recover() }()
	return nil, build(context.Background())
}

func TestPanickedBuildWaitsToRetry(t *testing.T) {
	bat, calls := panickySite(t, 0)
	query := func(ctx context.Context) error { _, err := bat.Index(ctx); return err }
	p, _ := caught(query)
	assert(t, p != nil, "panic did not propagate")
	for range 2 {
		p, err := caught(query)
		expect(t, p == nil && err != nil, "after panic: p=%v err=%v", p, err)
	}
	expect(t, calls.Load() == 1, "calls = %d", calls.Load())
}

func TestPanickedRebuildWaitsToRetry(t *testing.T) {
	for name, fail := range map[string]func(*testing.T, *Battery){
		"rebuild": func(t *testing.T, bat *Battery) { age(bat); finds(t, bat, "walrus"); settle(t, bat) },
		"refresh": func(t *testing.T, bat *Battery) {
			p, _ := caught(bat.Refresh)
			assert(t, p != nil, "panic did not reach Refresh caller")
			age(bat)
		},
	} {
		t.Run(name, func(t *testing.T) {
			bat, calls := panickySite(t, 1)
			finds(t, bat, "walrus")
			fail(t, bat)
			expect(t, finds(t, bat, "walrus"), "panicked build dropped old index")
			settle(t, bat)
			expect(t, calls.Load() == 2, "calls = %d", calls.Load())
		})
	}
}
