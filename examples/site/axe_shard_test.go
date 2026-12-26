package main

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/remote"
	"golang.org/x/net/websocket"
)

// TestParseAxeShard pins the shard knob's contract: empty is the whole gate,
// "k/n" with 0 <= k < n selects a slice, and every other spelling is an
// error. The error arm is the one that matters: a CI matrix entry with a
// typo must fail loudly, not scan an empty slice and report green.
func TestParseAxeShard(t *testing.T) {
	t.Parallel()
	valid := map[string][2]int{
		"":    {0, 1},
		"0/1": {0, 1},
		"0/2": {0, 2},
		"1/2": {1, 2},
		"3/4": {3, 4},
	}
	for in, want := range valid {
		k, n, err := parseAxeShard(in)
		if err != nil {
			t.Errorf("%q: unexpected error %v", in, err)
			continue
		}
		if k != want[0] || n != want[1] {
			t.Errorf("%q: got %d/%d, want %d/%d", in, k, n, want[0], want[1])
		}
	}
	for _, in := range []string{"2/2", "-1/2", "0/0", "1", "a/2", "1/b", "1/2/3", "/", " 0/2"} {
		if _, _, err := parseAxeShard(in); err == nil {
			t.Errorf("%q: accepted, want an error", in)
		}
	}
}

// TestAxeShardsPartitionTheWork proves the interleaved selection is a
// partition: over any item count, every item lands in exactly one shard.
// A shard left with nothing (more shards than items) reports an error and
// contributes no items; the partition still has to cover every item once.
func TestAxeShardsPartitionTheWork(t *testing.T) {
	t.Parallel()
	for _, total := range []int{1, 2, 7, 100} {
		items := make([]pageResult, total)
		for i := range items {
			items[i] = pageResult{path: fmt.Sprintf("/%d", i)}
		}
		for shards := 1; shards <= 4; shards++ {
			seen := map[string]int{}
			for shard := 0; shard < shards; shard++ {
				got, err := shardItems(items, shard, shards)
				if err != nil {
					continue
				}
				for _, it := range got {
					seen[it.path]++
				}
			}
			for _, it := range items {
				if seen[it.path] != 1 {
					t.Fatalf("total=%d shards=%d: item %s selected %d times", total, shards, it.path, seen[it.path])
				}
			}
		}
	}
}

// TestShardItemsRefusesEmptySelection makes the empty-shard guard fail: one
// item under 1/2 leaves shard 1 nothing to scan, and that is an error, not
// a pass. Shard 0 of the same split gets the item.
func TestShardItemsRefusesEmptySelection(t *testing.T) {
	t.Parallel()
	one := []pageResult{{path: "/"}}
	if got, err := shardItems(one, 1, 2); err == nil {
		t.Fatalf("shard 1/2 over one item: selected %d items and returned no error", len(got))
	}
	got, err := shardItems(one, 0, 2)
	if err != nil || len(got) != 1 {
		t.Fatalf("shard 0/2 over one item: got %d items, err %v", len(got), err)
	}
}

// TestParseAxeWorkers pins GOFASTR_AXE_WORKERS: empty defaults to
// min(defaultMaxAxeWorkers, max(1, procs)), positive integers override, and
// every other spelling returns an error so a mistyped CI setting fails loudly.
func TestParseAxeWorkers(t *testing.T) {
	valid := []struct {
		raw   string
		procs int
		want  int
	}{
		{"", 0, 1},
		{"", 1, 1},
		{"", 2, 2},
		{"", 4, 4},
		{"", 16, defaultMaxAxeWorkers},
		{"1", 8, 1},
		{"3", 8, 3},
		{"6", 2, 6},
	}
	for _, tc := range valid {
		got, err := parseAxeWorkers(tc.raw, tc.procs)
		if err != nil {
			t.Errorf("parseAxeWorkers(%q, %d): unexpected error %v", tc.raw, tc.procs, err)
			continue
		}
		if got != tc.want {
			t.Errorf("parseAxeWorkers(%q, %d) = %d, want %d", tc.raw, tc.procs, got, tc.want)
		}
	}
	for _, raw := range []string{"0", "-1", "abc", " 2", "2/4"} {
		if _, err := parseAxeWorkers(raw, 4); err == nil {
			t.Errorf("parseAxeWorkers(%q, 4): accepted, want error", raw)
		}
	}
}

// TestAxeTimeoutForDocs pins which pages get the longer scan budget: the docs,
// whose length nobody bounds, and nothing else, so a hung demo still fails fast.
func TestAxeTimeoutForDocs(t *testing.T) {
	for path, want := range map[string]time.Duration{
		docPagePath("runtime-contract"):     axeDocsTimeout,
		docPagePath("harness-architecture"): axeDocsTimeout,
		"/":                                 axePageTimeout,
		"/components/datatable":             axePageTimeout,
	} {
		if got := axeTimeoutFor(path); got != want {
			t.Errorf("axeTimeoutFor(%q) = %s, want %s", path, got, want)
		}
	}
}

// TestScanAxeItemBoundsStalledAttach proves that a Chrome that creates a window
// but stops answering Target.attachToTarget (and Target.closeTarget) fails
// within axePageTimeout + axeCleanupTimeout instead of hanging scanAxeItems.
func TestScanAxeItemBoundsStalledAttach(t *testing.T) {
	origPage, origCleanup := axePageTimeout, axeCleanupTimeout
	axePageTimeout, axeCleanupTimeout = 150*time.Millisecond, 100*time.Millisecond
	t.Cleanup(func() {
		axePageTimeout, axeCleanupTimeout = origPage, origCleanup
	})

	var sawAttach, sawClose atomic.Bool
	wsURL := startStalledAttachCDP(t, &sawAttach, &sawClose)
	alloc, allocCancel := remote.NewAllocator(context.Background(), wsURL)
	t.Cleanup(allocCancel)
	browser, browserCancel := chromedp.NewContext(alloc)
	t.Cleanup(browserCancel)
	if _, err := chromedp.Targets(browser); err != nil {
		t.Fatalf("connect fake DevTools browser: %v", err)
	}

	done := make(chan error, 1)
	go func() {
		_, err := scanAxeItemInContext(browser, chromedp.FromContext(browser).Browser, "bc-1", "http://127.0.0.1:0", pageResult{path: "/", viewport: "desktop"})
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("scanAxeItemInContext = %v, want context.DeadlineExceeded", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("scanAxeItemInContext hung on stalled Target.attachToTarget")
	}
	if !sawAttach.Load() {
		t.Fatal("fake CDP server never received Target.attachToTarget")
	}
	if !sawClose.Load() {
		t.Fatal("fake CDP server never received fallback Target.closeTarget")
	}
}

func startStalledAttachCDP(t *testing.T, sawAttach, sawClose *atomic.Bool) string {
	t.Helper()
	srv := httptest.NewServer(websocket.Server{
		Handler: func(ws *websocket.Conn) {
			var req struct {
				ID     int64  `json:"id"`
				Method string `json:"method"`
			}
			for websocket.JSON.Receive(ws, &req) == nil {
				switch req.Method {
				case "Target.getTargets":
					_ = websocket.JSON.Send(ws, map[string]any{"id": req.ID, "result": map[string]any{"targetInfos": []any{}}})
				case "Target.createTarget":
					_ = websocket.JSON.Send(ws, map[string]any{"id": req.ID, "result": map[string]any{"targetId": "stalled-target"}})
				case "Target.attachToTarget":
					sawAttach.Store(true)
				case "Target.closeTarget":
					sawClose.Store(true)
				}
			}
		},
	})
	t.Cleanup(srv.Close)
	return "ws" + strings.TrimPrefix(srv.URL, "http") + "/devtools/browser/fake"
}
