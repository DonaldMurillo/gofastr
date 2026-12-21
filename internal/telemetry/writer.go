package telemetry

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/fileperm"
)

// ErrClosed is returned by a write after Close.
var ErrClosed = errors.New("telemetry: writer closed")

// ErrDiskFull is returned while the current day's files alone fill
// MaxDiskBytes; the line is dropped and counted.
var ErrDiskFull = errors.New("telemetry: disk cap reached")

const pruneEvery = 8 << 20

// Writer appends log lines and traces to the day's files and keeps the
// directory inside Retention and MaxDiskBytes.
type Writer struct {
	cfg  Config
	root *os.Root
	now  func() time.Time

	logs, traces, stats, host, visitors dayFileWriter

	sinceCheck atomic.Int64
	pruning    sync.Mutex
	full       atomic.Bool
	closed     atomic.Bool
	trimmed    atomic.Int64
	lastPrune  atomic.Int64
	bgMu       sync.Mutex

	sealing  sync.Mutex
	flushing sync.Mutex
	bg       sync.WaitGroup
	sealed   atomic.Int64
	noSeal   bool

	logLines, logBytes     atomic.Int64
	traceLines, traceBytes atomic.Int64
	dropped, removed       atomic.Int64
}

// WriterStats counts what a Writer has done since it was opened.
type WriterStats struct {
	LogLines, LogBytes int64
	Traces, TraceBytes int64
	// Dropped is the lines refused for the disk cap or a failed write.
	Dropped int64
	// FilesRemoved is the day files deleted for age or for the cap.
	FilesRemoved int64
	// DaysSealed is the finished days of one kind packed into blocks.
	DaysSealed int64
	// Trimmed is the traces cut down to fit the longest line a reader
	// returns.
	Trimmed int64
}

type dayFileWriter struct {
	kind string
	mu   sync.Mutex
	day  int64
	f    *os.File
}

// NewWriter opens cfg.Dir for writing, creating it owner-only if it is
// missing, and removes what Retention and MaxDiskBytes no longer allow.
func NewWriter(cfg Config) (*Writer, error) {
	return newWriter(cfg, time.Now, true)
}

func newWriter(cfg Config, now func() time.Time, seal bool) (*Writer, error) {
	cfg, err := cfg.Resolve()
	if err != nil {
		return nil, err
	}
	if err := fileperm.MkdirPrivate(cfg.Dir); err != nil {
		return nil, fmt.Errorf("telemetry: mkdir %s: %w", cfg.Dir, err)
	}
	root, err := os.OpenRoot(cfg.Dir)
	if err != nil {
		return nil, fmt.Errorf("telemetry: open %s: %w", cfg.Dir, err)
	}
	w := &Writer{cfg: cfg, root: root, now: now, noSeal: !seal}
	w.logs.kind, w.traces.kind, w.stats.kind, w.host.kind, w.visitors.kind = KindLogs, KindTraces, KindStats, KindHost, KindVisitors
	if err := w.prune(); err != nil {
		_ = root.Close()
		return nil, err
	}
	w.sealPast()
	return w, nil
}

// Stats returns the counters.
func (w *Writer) Stats() WriterStats {
	return WriterStats{
		LogLines: w.logLines.Load(), LogBytes: w.logBytes.Load(),
		Traces: w.traceLines.Load(), TraceBytes: w.traceBytes.Load(),
		Dropped: w.dropped.Load(), FilesRemoved: w.removed.Load(), DaysSealed: w.sealed.Load(),
		Trimmed: w.trimmed.Load(),
	}
}

// WriteLog appends one log entry: a JSON object with "time" first and
// no newline. It keeps entry.
func (w *Writer) WriteLog(entry []byte) error {
	n, err := w.write(&w.logs, append(entry, '\n'))
	if err == nil {
		w.logLines.Add(1)
		w.logBytes.Add(int64(n))
	}
	return err
}

var lineBufs = sync.Pool{New: func() any { return new([]byte) }}

// WriteTrace appends one complete trace.
func (w *Writer) WriteTrace(t Trace) error {
	bp := lineBufs.Get().(*[]byte)
	*bp = AppendTrace((*bp)[:0], t)
	if len(*bp) > maxLine {
		w.trimmed.Add(1)
		t.Spans = slices.Clone(t.Spans)
		for i := range t.Spans {
			t.Spans[i].Attrs = nil
		}
		*bp = AppendTrace((*bp)[:0], t)
		for len(*bp) > maxLine && len(t.Spans) > 1 {
			t.Spans = t.Spans[:(len(t.Spans)+1)/2]
			*bp = AppendTrace((*bp)[:0], t)
		}
	}
	n, err := w.write(&w.traces, *bp)
	if cap(*bp) <= 64<<10 {
		lineBufs.Put(bp)
	}
	if err == nil {
		w.traceLines.Add(1)
		w.traceBytes.Add(int64(n))
	}
	return err
}

// WriteStats appends the lines Rollup.Take returned.
func (w *Writer) WriteStats(lines []byte) error {
	if len(lines) == 0 {
		return nil
	}
	_, err := w.write(&w.stats, lines)
	return err
}

// FlushStats writes r's finished minutes, or every minute when all is
// set, to the day's stats file.
func (w *Writer) FlushStats(r *Rollup, all bool) error {
	w.flushing.Lock()
	defer w.flushing.Unlock()
	if w.closed.Load() {
		return ErrClosed
	}
	if w.full.Load() && !all {
		if stale := r.Take(w.now().Add(-time.Hour), false); len(stale) > 0 {
			w.dropped.Add(int64(bytes.Count(stale, []byte{'\n'})))
		}
		if w.remeasure(w.now()); w.full.Load() {
			return ErrDiskFull
		}
	}
	return w.WriteStats(r.Take(w.now(), all))
}

// FlushVisitors writes finished visitor minutes (or all when all=true) to
// the day's visitors file.
func (w *Writer) FlushVisitors(vt *VisitorTracker, all bool) error {
	if vt == nil {
		return nil
	}
	w.flushing.Lock()
	defer w.flushing.Unlock()
	if w.closed.Load() {
		return ErrClosed
	}
	if w.full.Load() && !all {
		if stale := vt.Take(w.now().Add(-time.Hour), false); len(stale) > 0 {
			w.dropped.Add(int64(bytes.Count(stale, []byte{'\n'})))
		}
		if w.remeasure(w.now()); w.full.Load() {
			return ErrDiskFull
		}
	}
	lines := vt.Take(w.now(), all)
	if len(lines) == 0 {
		return nil
	}
	_, err := w.write(&w.visitors, lines)
	return err
}

func (w *Writer) write(d *dayFileWriter, line []byte) (int, error) {
	d.mu.Lock()
	if w.closed.Load() {
		d.mu.Unlock()
		return 0, ErrClosed
	}
	now := w.now().UTC()
	day := now.Unix() / 86400
	if d.f != nil && day < d.day {
		day = d.day
	}
	turned := d.f != nil && d.day != day
	if w.full.Load() && !turned {
		d.mu.Unlock()
		w.dropped.Add(1)
		w.remeasure(now)
		return 0, ErrDiskFull
	}
	if d.f == nil || turned {
		if d.f != nil {
			_ = d.f.Close()
			d.f = nil
		}
		f, err := w.root.OpenFile(FileName(d.kind, now), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			d.mu.Unlock()
			w.dropped.Add(1)
			return 0, fmt.Errorf("telemetry: open day file: %w", err)
		}
		d.f, d.day = f, day
	}
	n, err := d.f.Write(line)
	d.mu.Unlock()
	if err != nil {
		w.dropped.Add(1)
		return n, fmt.Errorf("telemetry: write: %w", err)
	}
	if turned || w.sinceCheck.Add(int64(n)) >= pruneEvery {
		w.sinceCheck.Store(0)
		_ = w.prune()
	}
	if turned {
		w.sealPast()
	}
	return n, nil
}

func (w *Writer) remeasure(now time.Time) {
	if last := w.lastPrune.Load(); now.Unix()-last >= 60 && w.lastPrune.CompareAndSwap(last, now.Unix()) {
		_ = w.prune()
	}
}

var errSealStopped = errors.New("telemetry: sealing stopped")

func (w *Writer) sealPast() {
	if w.noSeal {
		return
	}
	w.bgMu.Lock()
	if w.closed.Load() || !w.sealing.TryLock() {
		w.bgMu.Unlock()
		return
	}
	w.bg.Add(1)
	w.bgMu.Unlock()
	go func() {
		defer w.bg.Done()
		defer w.sealing.Unlock()
		entries, err := fs.ReadDir(w.root.FS(), ".")
		if err != nil {
			return
		}
		today := w.now().UTC().Truncate(24 * time.Hour)
		rest := func(took time.Duration) error {
			if w.closed.Load() {
				return errSealStopped
			}
			time.Sleep(min(2*took, 200*time.Millisecond))
			return nil
		}
		repaired := false
		for _, e := range entries {
			kind, day, ext, ok := splitName(e.Name())
			if !ok || !day.Before(today) || w.closed.Load() {
				continue
			}
			switch ext {
			case extPlain:
				if err := sealDay(w.root, kind, day, rest); err == nil {
					w.sealed.Add(1)
				}
			case extData:
				if rebuilt, _ := repairDay(w.root, kind, day); rebuilt {
					repaired = true
				}
			}
		}
		if repaired {
			_ = w.prune()
		}
	}()
}

type pruneFile struct {
	name string
	kind string
	day  time.Time
	size int64
}

func (w *Writer) prune() error {
	w.pruning.Lock()
	defer w.pruning.Unlock()
	files, total, err := w.listPruneFiles()
	if err != nil {
		return err
	}
	now := w.now().UTC()
	today := now.Truncate(24 * time.Hour)
	for i := 0; i < len(files); {
		j := i + 1
		for j < len(files) && files[j].day.Equal(files[i].day) {
			j++
		}
		if files[i].day.Before(today) {
			if err := w.pruneDayFiles(files[i:j], now, &total); err != nil {
				return err
			}
		}
		i = j
	}
	w.full.Store(total > w.cfg.MaxDiskBytes)
	return nil
}

func (w *Writer) listPruneFiles() ([]pruneFile, int64, error) {
	entries, err := fs.ReadDir(w.root.FS(), ".")
	if err != nil {
		return nil, 0, fmt.Errorf("telemetry: list %s: %w", w.cfg.Dir, err)
	}
	var files []pruneFile
	var total int64
	for _, e := range entries {
		kind, day, _, ok := splitName(e.Name())
		if !ok || !e.Type().IsRegular() {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		files = append(files, pruneFile{e.Name(), kind, day, info.Size()})
		if !strings.HasSuffix(e.Name(), extTmp) {
			total += info.Size()
		}
	}
	slices.SortStableFunc(files, func(a, b pruneFile) int { return a.day.Compare(b.day) })
	return files, total, nil
}

func (w *Writer) retentionFor(kind string) time.Duration {
	if kind == KindVisitors {
		return max(w.cfg.Retention, DefaultVisitorRetention)
	}
	return w.cfg.Retention
}

func (w *Writer) pruneDayFiles(dayFiles []pruneFile, now time.Time, total *int64) error {
	day := dayFiles[0].day
	overCap := *total > w.cfg.MaxDiskBytes
	for _, f := range dayFiles {
		ret := w.retentionFor(f.kind)
		if !overCap && day.Add(24*time.Hour).After(now.Add(-ret)) {
			continue
		}
		if err := w.root.Remove(f.name); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("telemetry: remove %s: %w", f.name, err)
		}
		w.removed.Add(1)
		if !strings.HasSuffix(f.name, extTmp) {
			*total -= f.size
		}
	}
	return nil
}

// Close stops any sealing pass and closes the day files.
func (w *Writer) Close() error {
	if w.closed.Swap(true) {
		return nil
	}
	w.bgMu.Lock()
	w.bgMu.Unlock()
	w.bg.Wait()
	var errs []error
	for _, d := range []*dayFileWriter{&w.logs, &w.traces, &w.stats, &w.host, &w.visitors} {
		d.mu.Lock()
		if d.f != nil {
			errs = append(errs, d.f.Close())
			d.f = nil
		}
		d.mu.Unlock()
	}
	return errors.Join(append(errs, w.root.Close())...)
}
