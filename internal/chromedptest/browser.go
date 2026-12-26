package chromedptest

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/chromedp/chromedp"
)

type browser struct {
	key         string
	ctx         context.Context
	cancel      context.CancelFunc
	allocCancel context.CancelFunc
	dataDir     string
	reaper      *exec.Cmd
	reaperIn    io.WriteCloser
	disarmOnce  sync.Once
	closeOnce   sync.Once
	windows     int
	retired     bool
	slotMu      sync.Mutex
	slots       []*windowSlot
}

var (
	poolMu    sync.Mutex
	pool      = map[string]*browser{}
	shellPath = sync.OnceValue(func() string { return reaperShell(runtime.GOOS) })
)

func reaperShell(goos string) string {
	if goos == "windows" {
		return ""
	}
	p, _ := exec.LookPath("sh")
	return p
}

const reaperScript = `trap '' HUP INT TERM; read -r _; kill -9 "$1" 2>/dev/null; sleep 1; rm -rf "$2"`

func acquire(cfg config) (*browser, error) {
	key, shareable := allocatorKey(cfg.extra)
	if !shareable || shellPath() == "" {
		b, err := launch(cfg, key, false)
		if err != nil {
			return nil, err
		}
		b.windows, b.retired = 1, true
		return b, nil
	}
	poolMu.Lock()
	defer poolMu.Unlock()
	return acquireLocked(cfg, key)
}

func acquireLocked(cfg config, key string) (*browser, error) {
	if b := pool[key]; b != nil {
		if b.alive() {
			b.windows++
			return b, nil
		}
		if b.retireLocked() {
			b.close()
		}
	}
	b, err := launch(cfg, key, true)
	if err != nil {
		return nil, err
	}
	go func() {
		<-b.lost()
		b.disarm()
		b.retire()
	}()
	b.windows = 1
	pool[key] = b
	return b, nil
}

func allocatorKey(extra []chromedp.ExecAllocatorOption) (key string, shareable bool) {
	ctx, cancel := chromedp.NewExecAllocator(context.Background(), extra...)
	defer cancel()
	alloc := chromedp.FromContext(ctx).Allocator
	v := reflect.ValueOf(alloc).Elem()
	for i := range v.NumField() {
		switch f := v.Field(i); f.Kind() {
		case reflect.Func, reflect.Interface, reflect.Pointer, reflect.Chan, reflect.UnsafePointer:
			if !f.IsNil() {
				return "", false
			}
		}
	}
	return fmt.Sprintf("%+v", alloc), true
}

func launch(cfg config, key string, reap bool) (*browser, error) {
	dir, err := os.MkdirTemp("", "chromedptest-")
	if err != nil {
		return nil, err
	}
	opts := append(slices.Clone(chromedp.DefaultExecAllocatorOptions[:]),
		chromedp.Flag("headless", true),
		chromedp.Flag("disable-gpu", true),
		chromedp.Flag("no-sandbox", true),
		chromedp.Flag("force-prefers-no-reduced-motion", true),
		chromedp.Flag("blink-settings", "preferredColorScheme=1"), // 1 is light
		chromedp.Flag("disable-background-timer-throttling", true),
		chromedp.Flag("disable-backgrounding-occluded-windows", true),
		chromedp.Flag("disable-renderer-backgrounding", true),
		chromedp.WSURLReadTimeout(cfg.startTimeout), chromedp.StartTimeout(cfg.startTimeout),
		chromedp.WindowSize(defaultWindowW, defaultWindowH),
		chromedp.UserDataDir(dir),
	)
	opts = append(opts, cfg.extra...)
	allocCtx, allocCancel := chromedp.NewExecAllocator(context.Background(), opts...)
	ctx, cancel := chromedp.NewContext(allocCtx)
	b := &browser{key: key, ctx: ctx, cancel: cancel, allocCancel: allocCancel, dataDir: dir}

	err = StartWithin(ctx, cfg.startTimeout)
	if err == nil && reap {
		err = b.startReaper()
	}
	if err != nil {
		b.close()
		return nil, err
	}
	return b, nil
}

func (b *browser) startReaper() error {
	proc := chromedp.FromContext(b.ctx).Browser.Process()
	if proc == nil {
		return errors.New("no chrome process to reap")
	}
	cmd := exec.Command(shellPath(), "-c", reaperScript, "chromedptest-reaper", strconv.Itoa(proc.Pid), b.dataDir)
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start reaper: %w", err)
	}
	b.reaper, b.reaperIn = cmd, in
	return nil
}

func (b *browser) disarm() {
	b.disarmOnce.Do(func() {
		if b.reaper != nil {
			_ = b.reaper.Process.Kill()
			_ = b.reaper.Wait()
		}
	})
}

func (b *browser) lost() <-chan struct{} {
	return chromedp.FromContext(b.ctx).Browser.LostConnection
}

func (b *browser) alive() bool {
	select {
	case <-b.lost():
		return false
	default:
		return true
	}
}

func (b *browser) retireLocked() bool {
	if pool[b.key] == b {
		delete(pool, b.key)
	}
	b.retired = true
	return b.windows == 0
}

func (b *browser) retire() {
	poolMu.Lock()
	closeNow := b.retireLocked()
	poolMu.Unlock()
	if closeNow {
		b.close()
	}
}

func (b *browser) release() {
	poolMu.Lock()
	b.windows--
	closeNow := b.retired && b.windows == 0
	poolMu.Unlock()
	if closeNow {
		b.close()
	}
}

func (b *browser) isRetired() bool {
	poolMu.Lock()
	defer poolMu.Unlock()
	return b.retired
}

func (b *browser) close() {
	b.closeOnce.Do(func() {
		b.drainSlots()
		b.disarm()
		b.cancel()
		b.allocCancel()
		_ = RemoveProfile(b.dataDir, profileRemoveWait, os.RemoveAll)
	})
}

const profileRemoveWait = 5 * time.Second

// RemoveProfile retries remove because a Chrome helper can hold a profile
// file for a moment after the browser exits, and Windows refuses to delete it.
func RemoveProfile(dir string, wait time.Duration, remove func(string) error) error {
	deadline := time.Now().Add(wait)
	for {
		err := remove(dir)
		if err == nil || time.Now().After(deadline) {
			return err
		}
		time.Sleep(50 * time.Millisecond)
	}
}
