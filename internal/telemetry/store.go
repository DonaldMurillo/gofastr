package telemetry

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"slices"
	"strings"
	"time"
)

// Store reads one directory of log and trace files. It is safe for
// concurrent use.
type Store struct {
	cfg  Config
	root *os.Root
}

// Open opens the store at cfg.Dir, which must exist.
func Open(cfg Config) (*Store, error) {
	cfg, err := cfg.Resolve()
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(cfg.Dir)
	if err != nil {
		return nil, fmt.Errorf("telemetry: open %s: %w", cfg.Dir, err)
	}
	return &Store{cfg: cfg, root: root}, nil
}

// Dir returns the directory the store reads.
func (s *Store) Dir() string { return s.cfg.Dir }

// Close releases the directory handle.
func (s *Store) Close() error { return s.root.Close() }

// DiskUsage summarizes the rotatable day files' size and retained day span
// (matching Writer's MaxDiskBytes scope; auxiliary state files are excluded).
func (s *Store) DiskUsage() (used int64, sealedDays int, oldest, newest time.Time) {
	entries, err := fs.ReadDir(s.root.FS(), ".")
	if err != nil {
		return 0, 0, time.Time{}, time.Time{}
	}
	sealedSet := map[time.Time]bool{}
	for _, e := range entries {
		if !e.Type().IsRegular() || strings.HasSuffix(e.Name(), extTmp) {
			continue
		}
		_, day, ext, ok := splitName(e.Name())
		if !ok {
			continue
		}
		if info, err := e.Info(); err == nil {
			used += info.Size()
		}
		oldest, newest = extendDaySpan(oldest, newest, day)
		if ext == extIndex {
			sealedSet[day] = true
		}
	}
	return used, len(sealedSet), oldest, newest
}

func extendDaySpan(oldest, newest, day time.Time) (time.Time, time.Time) {
	if oldest.IsZero() || day.Before(oldest) {
		oldest = day
	}
	if newest.IsZero() || day.After(newest) {
		newest = day
	}
	return oldest, newest
}

// MaxDiskBytes returns the configured disk budget.
func (s *Store) MaxDiskBytes() int64 { return s.cfg.MaxDiskBytes }

type dayRef struct {
	base   string
	day    time.Time
	sealed bool
}

func splitName(name string) (kind string, day time.Time, ext string, ok bool) {
	kind, rest, found := strings.Cut(name, "-")
	if !found || (kind != KindLogs && kind != KindTraces && kind != KindStats && kind != KindHost && kind != KindVisitors) || len(rest) < len(dayLayout) {
		return "", time.Time{}, "", false
	}
	day, err := time.Parse(dayLayout, rest[:len(dayLayout)])
	if err != nil {
		return "", time.Time{}, "", false
	}
	ext = rest[len(dayLayout):]
	switch strings.TrimSuffix(ext, extTmp) {
	case extPlain, extData, extHeads, extIndex:
		return kind, day, ext, true
	}
	return "", time.Time{}, "", false
}

func (s *Store) days(kind string, from, to time.Time) ([]dayRef, error) {
	days, err := listDays(func() ([]fs.DirEntry, error) { return fs.ReadDir(s.root.FS(), ".") }, kind, from, to)
	if err != nil {
		return nil, fmt.Errorf("telemetry: list %s: %w", s.cfg.Dir, err)
	}
	return days, nil
}

func listDays(list func() ([]fs.DirEntry, error), kind string, from, to time.Time) ([]dayRef, error) {
	first, err := list()
	if err != nil {
		return nil, err
	}
	second, err := list()
	if err != nil {
		return nil, err
	}
	found := map[time.Time]dayRef{}
	for _, e := range slices.Concat(first, second) {
		k, day, ext, ok := splitName(e.Name())
		if !ok || k != kind || !e.Type().IsRegular() || (ext != extPlain && ext != extIndex) || !dayIn(day, from, to) {
			continue
		}
		found[day] = dayRef{base: dayBase(kind, day), day: day, sealed: found[day].sealed || ext == extIndex}
	}
	return slices.SortedFunc(maps.Values(found), func(a, b dayRef) int { return b.day.Compare(a.day) }), nil
}

func dayIn(day, from, to time.Time) bool {
	return (to.IsZero() || !day.After(to)) && (from.IsZero() || day.Add(24*time.Hour).After(from))
}

func (s *Store) scan(kind string, from, to time.Time, newestFirst, summaries bool, fn func(line []byte) bool) error {
	days, err := s.days(kind, from, to)
	if err != nil {
		return err
	}
	if !newestFirst {
		slices.Reverse(days)
	}
	heads := kind == KindTraces && summaries
	for _, d := range days {
		more := true
		each := func(line []byte) bool {
			more = fn(line)
			return more
		}
		err := readDay(d,
			func() error { return s.scanPlain(d, from, to, newestFirst, each) },
			func() error { return s.scanSealed(d, heads, from, to, newestFirst, each) })
		if err != nil || !more {
			return err
		}
	}
	return nil
}

func readDay(d dayRef, plain, sealed func() error) error {
	var err error
	if d.sealed {
		err = sealed()
	} else if err = plain(); errors.Is(err, errDayMoved) {
		err = sealed()
	}
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

var errDayMoved = errors.New("telemetry: day file moved")

func (s *Store) scanPlain(d dayRef, from, to time.Time, newestFirst bool, fn func(line []byte) bool) error {
	f, err := s.root.Open(d.base + extPlain)
	if errors.Is(err, os.ErrNotExist) {
		return errDayMoved
	}
	if err != nil {
		return fmt.Errorf("telemetry: open %s: %w", d.base, err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return fmt.Errorf("telemetry: stat %s: %w", d.base, err)
	}
	start, end := int64(0), info.Size()
	if !from.IsZero() && from.Add(-timeSlop).After(d.day) {
		if start, err = seekTime(f, info.Size(), from.Add(-timeSlop)); err != nil {
			return fmt.Errorf("telemetry: seek %s: %w", d.base, err)
		}
	}
	if !to.IsZero() && to.Add(timeSlop).Before(d.day.Add(24*time.Hour)) {
		at, err := seekTime(f, info.Size(), to.Add(timeSlop))
		if err != nil {
			return fmt.Errorf("telemetry: seek %s: %w", d.base, err)
		}
		if end, err = firstLineAfter(f, info.Size(), at, to.Add(timeSlop)); err != nil {
			return fmt.Errorf("telemetry: seek %s: %w", d.base, err)
		}
	}
	seen := 0
	if newestFirst {
		return scanBackward(f, end, func(line []byte) bool {
			if seen++; seen%boundEvery == 0 && !from.IsZero() {
				if t, ok := lineTime(line); ok && t.Before(from.Add(-timeSlop)) {
					return false
				}
			}
			return fn(line)
		})
	}
	return scanForward(f, start, end, func(line []byte) bool {
		if seen++; seen%boundEvery == 0 && !to.IsZero() {
			if t, ok := lineTime(line); ok && t.After(to.Add(timeSlop)) {
				return false
			}
		}
		return fn(line)
	})
}

func (s *Store) openSealed(d dayRef, heads bool) (idx *sealedIndex, idxF, blocks *os.File, table []blockRef, err error) {
	idxF, err = s.root.Open(d.base + extIndex)
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("telemetry: open %s index: %w", d.base, err)
	}
	if idx, err = readIndex(idxF); err != nil {
		_ = idxF.Close()
		return nil, nil, nil, nil, fmt.Errorf("telemetry: %s: %w", d.base, err)
	}
	name, table := d.base+extData, idx.data
	if heads {
		name, table = d.base+extHeads, idx.heads
	}
	if blocks, err = s.root.Open(name); err != nil {
		_ = idxF.Close()
		return nil, nil, nil, nil, fmt.Errorf("telemetry: open %s blocks: %w", d.base, err)
	}
	return idx, idxF, blocks, table, nil
}

func (s *Store) scanSealed(d dayRef, heads bool, from, to time.Time, newestFirst bool, fn func(line []byte) bool) error {
	_, idxF, f, table, err := s.openSealed(d, heads)
	if err != nil {
		return err
	}
	defer idxF.Close()
	defer f.Close()
	lo, hi := int64(0), int64(1<<63-1)
	if !from.IsZero() {
		lo = from.Add(-timeSlop).UnixNano()
	}
	if !to.IsZero() {
		hi = to.Add(timeSlop).UnixNano()
	}
	var br blockReader
	visit := func(r blockRef) (bool, error) {
		if r.last < lo || r.first > hi {
			return true, nil
		}
		block, err := br.read(f, r)
		if err != nil {
			return false, fmt.Errorf("%s: %w", d.base, err)
		}
		if !newestFirst {
			for len(block) > 0 {
				i := bytes.IndexByte(block, '\n')
				if i < 0 {
					i = len(block)
				}
				if !fn(block[:i]) {
					return false, nil
				}
				block = block[min(i+1, len(block)):]
			}
			return true, nil
		}
		block = bytes.TrimSuffix(block, []byte{'\n'})
		for len(block) > 0 {
			i := bytes.LastIndexByte(block, '\n')
			if !fn(block[i+1:]) {
				return false, nil
			}
			block = block[:max(i, 0)]
		}
		return true, nil
	}
	if newestFirst {
		for _, r := range slices.Backward(table) {
			if more, err := visit(r); err != nil || !more {
				return err
			}
		}
		return nil
	}
	for _, r := range table {
		if more, err := visit(r); err != nil || !more {
			return err
		}
	}
	return nil
}

func (s *Store) findSealed(d dayRef, traceID string, needle []byte) ([]byte, error) {
	idx, idxF, f, table, err := s.openSealed(d, false)
	if err != nil {
		return nil, err
	}
	defer idxF.Close()
	defer f.Close()
	blocks, err := idx.blocksFor(idxF, idPrefix(traceID))
	if err != nil {
		return nil, fmt.Errorf("telemetry: %s index: %w", d.base, err)
	}
	var br blockReader
	for _, b := range blocks {
		block, err := br.read(f, table[b])
		if err != nil {
			return nil, fmt.Errorf("%s: %w", d.base, err)
		}
		for len(block) > 0 {
			i := bytes.IndexByte(block, '\n')
			if i < 0 {
				i = len(block)
			}
			if bytes.Contains(head(block[:i]), needle) {
				return bytes.Clone(block[:i]), nil
			}
			block = block[min(i+1, len(block)):]
		}
	}
	return nil, nil
}
