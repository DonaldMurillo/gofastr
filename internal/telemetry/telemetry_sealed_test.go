package telemetry

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"io/fs"
	"log/slog"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"
)

func checkSealedIndex(t *testing.T, root *os.Root, kind string, day time.Time, wantIDs int) {
	t.Helper()
	name := dayBase(kind, day) + extIndex
	f := must(root.Open(name))(t)
	idx, err := readIndex(f)
	f.Close()
	assert(t, err == nil && len(idx.data) >= 2 && checkIndex(root, name), "%s index: %+v, %v", kind, idx, err)
	assert(t, wantIDs == 0 || (idx.ids == wantIDs && len(idx.heads) > 0), "trace index: ids=%d heads=%d", idx.ids, len(idx.heads))
}

func TestSealedDayHoldsTheSameLinesAsOneGzipStream(t *testing.T) {
	dir := t.TempDir()
	logs, traces := dayOfLines(t, dir, day0, 12000)
	for _, kind := range []string{KindLogs, KindTraces} {
		mustSeal(t, dir, kind, day0)
	}
	want := []string{"logs-20261110.idx", "logs-20261110.jsonl.gz", "traces-20261110.heads.gz", "traces-20261110.idx", "traces-20261110.jsonl.gz"}
	assert(t, slices.Equal(names(t, dir), want), "files = %v, want %v", names(t, dir), want)
	for _, name := range want {
		assertOwnerOnly(t, filepath.Join(dir, name))
	}
	for name, orig := range map[string][]byte{"logs-20261110.jsonl.gz": logs, "traces-20261110.jsonl.gz": traces} {
		assert(t, bytes.Equal(gunzipAll(t, filepath.Join(dir, name)), orig), "%s unpack mismatch", name)
		info := must(os.Stat(filepath.Join(dir, name)))(t)
		expect(t, info.Size() <= int64(len(orig))/2, "%s size %d > %d/2", name, info.Size(), len(orig))
	}
	root := must(os.OpenRoot(dir))(t)
	defer root.Close()
	checkSealedIndex(t, root, KindLogs, day0, 0)
	checkSealedIndex(t, root, KindTraces, day0, 12000)
	heads := gunzipAll(t, filepath.Join(dir, "traces-20261110.heads.gz"))
	assert(t, bytes.Count(heads, []byte{'\n'}) == 12000 && !bytes.Contains(heads, []byte(`"spans"`)), "bad heads")
	for _, day := range []time.Time{day0, day0.Add(24 * time.Hour)} {
		mustSeal(t, dir, KindLogs, day)
	}
	assert(t, slices.Equal(names(t, dir), want), "files after re-seal = %v", names(t, dir))
}

func countDayEntries(t *testing.T, dir string) (int, int) {
	t.Helper()
	s := mustOpen(t, dir)
	return len(must(s.Logs(LogQuery{}, 1<<30))(t)), len(must(s.Traces(TraceQuery{}, 1<<30))(t))
}

func runInterruptedSealCase(t *testing.T, breakIt func(t *testing.T, dir string, root *os.Root)) {
	t.Helper()
	dir := t.TempDir()
	dayOfLines(t, dir, day0, 6000)
	root := must(os.OpenRoot(dir))(t)
	defer root.Close()
	breakIt(t, dir, root)
	l, tr := countDayEntries(t, dir)
	assert(t, l == 6000 && tr == 6000, "after interruption: %d/%d", l, tr)
	for _, kind := range []string{KindLogs, KindTraces} {
		noErr(t, sealDay(root, kind, day0, nil))
	}
	l, tr = countDayEntries(t, dir)
	assert(t, l == 6000 && tr == 6000, "after next pass: %d/%d", l, tr)
	for _, name := range names(t, dir) {
		expect(t, !strings.HasSuffix(name, extPlain) && !strings.HasSuffix(name, extTmp), "leftover %s", name)
	}
}

func TestInterruptedSealLeavesTheDayReadableOnce(t *testing.T) {
	cases := map[string]func(t *testing.T, dir string, root *os.Root){
		"stopped after its first block": func(t *testing.T, dir string, root *os.Root) {
			for _, kind := range []string{KindLogs, KindTraces} {
				assert(t, errors.Is(sealDay(root, kind, day0, func(time.Duration) error { return errSealStopped }), errSealStopped), "seal %s", kind)
			}
			for _, name := range names(t, dir) {
				assert(t, strings.HasSuffix(name, extPlain), "stopped pass left %s", name)
			}
		},
		"blocks renamed, index not yet": func(t *testing.T, dir string, _ *os.Root) {
			copyDir := t.TempDir()
			dayOfLines(t, copyDir, day0, 6000)
			mustSeal(t, copyDir, KindLogs, day0)
			mustWriteFile(t, filepath.Join(dir, "logs-20261110.jsonl.gz"), must(os.ReadFile(filepath.Join(copyDir, "logs-20261110.jsonl.gz")))(t))
			mustWriteFile(t, filepath.Join(dir, "logs-20261110.idx.tmp"), []byte("half an index"))
		},
		"index written, plain file not yet removed": func(t *testing.T, dir string, root *os.Root) {
			plain := must(os.ReadFile(filepath.Join(dir, "logs-20261110.jsonl")))(t)
			noErr(t, sealDay(root, KindLogs, day0, nil))
			plain = append(append(plain, logLine(day0.Add(time.Hour), "only in the leftover")...), '\n')
			mustWriteFile(t, filepath.Join(dir, "logs-20261110.jsonl"), plain)
		},
	}
	for name, breakIt := range cases {
		t.Run(name, func(t *testing.T) { runInterruptedSealCase(t, breakIt) })
	}
}

func TestSealedTraceLookup(t *testing.T) {
	dir := t.TempDir()
	dayOfLines(t, dir, day0, 12000)
	twins := []string{"00000000000000aa" + strings.Repeat("1", 16), "00000000000000aa" + strings.Repeat("2", 16)}
	path := filepath.Join(dir, FileName(KindTraces, day0))
	orig := must(os.ReadFile(path))(t)
	withTwins := AppendTrace(nil, Trace{Time: day0, TraceID: twins[0], Route: "GET /first"})
	withTwins = append(withTwins, orig...)
	withTwins = AppendTrace(withTwins, Trace{Time: day0.Add(23 * time.Hour), TraceID: twins[1], Route: "GET /second"})
	mustWriteFile(t, path, withTwins)
	mustSeal(t, dir, KindTraces, day0)
	s := mustOpen(t, dir)
	for _, i := range []int{0, 5999, 11999} {
		id := fmt.Sprintf("%016x%016x", i*7919+1, i)
		line, ok, err := s.TraceByID(id)
		assert(t, err == nil && ok && bytes.Contains(line, []byte(id)), "trace %d: ok=%v err=%v", i, ok, err)
	}
	for i, id := range twins {
		line, ok, err := s.TraceByID(id)
		assert(t, err == nil && ok && bytes.Contains(line, []byte([]string{"GET /first", "GET /second"}[i])), "twin %d: %v %v", i, ok, err)
	}
	for _, missing := range []string{"00000000000000aa" + strings.Repeat("3", 16), strings.Repeat("f", 32)} {
		_, ok, err := s.TraceByID(missing)
		assert(t, !ok && err == nil, "missing %s: ok=%v err=%v", missing, ok, err)
	}
	verifyTraceIndexBlocksAndHeads(t, dir, s)
}

func verifyTraceIndexBlocksAndHeads(t *testing.T, dir string, s *Store) {
	t.Helper()
	root := must(os.OpenRoot(dir))(t)
	defer root.Close()
	idxF := must(root.Open(dayBase(KindTraces, day0) + extIndex))(t)
	defer idxF.Close()
	idx := must(readIndex(idxF))(t)
	assert(t, len(idx.data) >= 4, "blocks = %d", len(idx.data))
	for prefix, want := range map[uint64]int{uint64(5999*7919 + 1): 1, 0xaa: 2, 0xdeadbeef: 0} {
		blocks, err := idx.blocksFor(idxF, prefix)
		expect(t, err == nil && len(blocks) == want, "prefix %x: %v %v want %d", prefix, blocks, err, want)
	}
	noErr(t, os.Remove(filepath.Join(dir, dayBase(KindTraces, day0)+extData)))
	assert(t, len(must(s.Traces(TraceQuery{MinDur: 899 * time.Millisecond}, 1<<30))(t)) > 0, "empty trace summary list")
	slow := must(s.SlowestTraces("GET /r", time.Time{}, time.Time{}, 5))(t)
	assert(t, len(slow) == 5 && slow[0].Dur == 899*time.Millisecond, "slowest = %+v", slow)
}

func TestRebuiltIndexMatchesTheSealedOne(t *testing.T) {
	dir := t.TempDir()
	dayOfLines(t, dir, day0, 12000)
	s, from, to := mustOpen(t, dir), day0.Add(time.Hour), day0.Add(2*time.Hour)
	windowed := func() (int, int) {
		return len(must(s.Logs(LogQuery{From: from, To: to, MinLevel: slog.LevelDebug}, 1<<20))(t)),
			len(must(s.Traces(TraceQuery{From: from, To: to}, 1<<20))(t))
	}
	for _, kind := range []string{KindLogs, KindTraces} {
		mustSeal(t, dir, kind, day0)
	}
	wantLogs, wantTraces := windowed()
	assert(t, wantLogs >= 3600 && wantTraces >= 3600, "second hour: %d logs %d traces", wantLogs, wantTraces)
	for _, kind := range []string{KindLogs, KindTraces} {
		base := filepath.Join(dir, dayBase(kind, day0))
		origIdx, _ := os.ReadFile(base + extIndex)
		origHeads, _ := os.ReadFile(base + extHeads)
		noErr(t, os.Remove(base+extIndex))
		noErr(t, RepairDay(dir, kind, day0))
		gotIdx, _ := os.ReadFile(base + extIndex)
		gotHeads, _ := os.ReadFile(base + extHeads)
		expect(t, bytes.Equal(gotIdx, origIdx) && bytes.Equal(gotHeads, origHeads), "%s rebuilt differs", kind)
	}
	l, tr := windowed()
	expect(t, l == wantLogs && tr == wantTraces, "after repair: %d/%d want %d/%d", l, tr, wantLogs, wantTraces)
}

func verifyUntimedBlocks(t *testing.T, idx *sealedIndex) {
	t.Helper()
	untimed := 0
	for _, r := range idx.data {
		if r.first == 0 && r.last == 0 {
			untimed++
		} else {
			expect(t, r.first != 0 && r.last != 0, "block %+v covers half a range", r)
		}
	}
	assert(t, untimed > 0 && untimed < len(idx.data), "%d of %d blocks untimed", untimed, len(idx.data))
}

func TestABlockWithNoTimedLineCoversNoTime(t *testing.T) {
	dir, pad := t.TempDir(), strings.Repeat("x", 180)
	var b []byte
	timed := 0
	for i := range 18100 {
		if i < 6000 || i >= 18000 {
			b = fmt.Appendf(b, `{"time":%q,"level":"INFO","msg":"line","pad":%q}`+"\n", day0.Add(time.Duration(i)*time.Second).Format(time.RFC3339Nano), pad)
			timed++
		} else {
			b = fmt.Appendf(b, `{"level":"INFO","msg":"no time","pad":%q}`+"\n", pad)
		}
	}
	mustWriteFile(t, filepath.Join(dir, FileName(KindLogs, day0)), b)
	mustSeal(t, dir, KindLogs, day0)
	path := filepath.Join(dir, dayBase(KindLogs, day0)+extIndex)
	sealed := must(os.ReadFile(path))(t)
	verifyUntimedBlocks(t, must(readIndexBytes(t, path))(t))
	_ = os.Remove(path)
	noErr(t, RepairDay(dir, KindLogs, day0))
	expect(t, bytes.Equal(must(os.ReadFile(path))(t), sealed), "rebuilt index differs")
	s := mustOpen(t, dir)
	count := func(from, to time.Time) int {
		n := 0
		noErr(t, s.scan(KindLogs, from, to, false, false, func([]byte) bool { n++; return true }))
		return n
	}
	expect(t, count(time.Time{}, time.Time{}) == 18100, "unwindowed != 18100")
	n := count(day0, day0.Add(24*time.Hour))
	expect(t, n >= timed && n < 18000, "windowed = %d, want [%d, 18000)", n, timed)
}

func readSealedSnapshot(t *testing.T, dir string) (int, int, string, error) {
	t.Helper()
	s := mustOpen(t, dir)
	logs, err1 := s.Logs(LogQuery{}, 1<<30)
	traces, err2 := s.Traces(TraceQuery{MinDur: 800 * time.Millisecond}, 1<<30)
	line, _, err3 := s.TraceByID(fmt.Sprintf("%016x%016x", 4321*7919+1, 4321))
	return len(logs), len(traces), string(line), errors.Join(err1, err2, err3)
}

func verifyIndexDamageCase(t *testing.T, dir, name string, good map[string][]byte, hurt func([]byte) []byte, wantLogs, wantTraces int, wantLine string) {
	t.Helper()
	for _, kind := range []string{KindLogs, KindTraces} {
		path := filepath.Join(dir, dayBase(kind, day0)+extIndex)
		if hurt == nil {
			_ = os.Remove(path)
		} else {
			mustWriteFile(t, path, hurt(good[kind]))
		}
	}
	if hurt != nil {
		_, _, _, err := readSealedSnapshot(t, dir)
		expect(t, err != nil, "%s: query read damaged index without error", name)
	}
	for _, kind := range []string{KindLogs, KindTraces} {
		noErr(t, RepairDay(dir, kind, day0))
	}
	for _, file := range []string{"logs-20261110.idx", "traces-20261110.idx", "traces-20261110.heads.gz"} {
		assertOwnerOnly(t, filepath.Join(dir, file))
	}
	l, tr, line, err := readSealedSnapshot(t, dir)
	expect(t, err == nil && l == wantLogs && tr == wantTraces && line == wantLine, "%s after repair: %d %d match=%v err=%v", name, l, tr, line == wantLine, err)
}

func TestDamagedIndexIsRefusedAndRebuilt(t *testing.T) {
	dir := t.TempDir()
	dayOfLines(t, dir, day0, 6000)
	for _, kind := range []string{KindLogs, KindTraces} {
		mustSeal(t, dir, kind, day0)
	}
	wantLogs, wantTraces, wantLine, err := readSealedSnapshot(t, dir)
	assert(t, err == nil && wantLogs == 6000 && wantTraces > 0 && wantLine != "", "setup failed: %v", err)
	good := map[string][]byte{
		KindLogs:   must(os.ReadFile(filepath.Join(dir, dayBase(KindLogs, day0)+extIndex)))(t),
		KindTraces: must(os.ReadFile(filepath.Join(dir, dayBase(KindTraces, day0)+extIndex)))(t),
	}
	huge := append(bytes.Clone(indexMagic[:]), 0xff, 0xff, 0xff, 0xff)
	for name, hurt := range map[string]func([]byte) []byte{
		"truncated": func(b []byte) []byte { return b[:len(b)/2] }, "not an index": func([]byte) []byte { return []byte("{}") },
		"empty": func([]byte) []byte { return nil }, "a huge count": func([]byte) []byte { return huge },
		"bytes appended": func(b []byte) []byte { return append(bytes.Clone(b), 1, 2, 3) }, "removed": nil,
	} {
		verifyIndexDamageCase(t, dir, name, good, hurt, wantLogs, wantTraces, wantLine)
	}
	verifyRepairIdempotentAndBounds(t, dir, good, huge)
}

func verifyRepairIdempotentAndBounds(t *testing.T, dir string, good map[string][]byte, huge []byte) {
	t.Helper()
	idxPath := filepath.Join(dir, dayBase(KindLogs, day0)+extIndex)
	before := must(os.Stat(idxPath))(t)
	time.Sleep(20 * time.Millisecond)
	noErr(t, RepairDay(dir, KindLogs, day0))
	expect(t, must(os.Stat(idxPath))(t).ModTime().Equal(before.ModTime()), "repair rewrote whole index")
	lying := bytes.Clone(good[KindLogs])
	binary.LittleEndian.PutUint32(lying[8+4+12:], 0xffffffff)
	binary.LittleEndian.PutUint32(lying[len(lying)-4:], crc32.ChecksumIEEE(lying[:len(lying)-4]))
	for name, content := range map[string][]byte{"a huge count": huge, "a huge block": lying} {
		mustWriteFile(t, idxPath, content)
		var m0, m1 runtime.MemStats
		runtime.ReadMemStats(&m0)
		_, _, _, err := readSealedSnapshot(t, dir)
		runtime.ReadMemStats(&m1)
		expect(t, err != nil && m1.TotalAlloc-m0.TotalAlloc <= 256<<20, "%s: err=%v alloc=%d MiB", name, err, (m1.TotalAlloc-m0.TotalAlloc)>>20)
	}
	mustWriteFile(t, idxPath, good[KindLogs])
	root := must(os.OpenRoot(dir))(t)
	defer root.Close()
	name := dayBase(KindTraces, day0) + extIndex
	b := must(os.ReadFile(filepath.Join(dir, name)))(t)
	b[len(b)/2] ^= 0x40
	mustWriteFile(t, filepath.Join(dir, name), b)
	assert(t, !checkIndex(root, name), "flipped bit passed checksum")
	assert(t, RepairDay(dir, KindTraces, day0) == nil && checkIndex(root, name), "repair after flipped bit failed")
}

func TestWriterSealsFinishedDays(t *testing.T) {
	dir, ck := t.TempDir(), &clock{t: day0.Add(12 * time.Hour)}
	w := mustWriter(t, Config{Dir: dir, Retention: 36 * time.Hour}, ck.now, true)
	pad := strings.Repeat("y", 400)
	for i := range 3000 {
		at := ck.now().Add(time.Duration(i) * time.Millisecond)
		noErr(t, w.WriteLog([]byte(fmt.Sprintf(`{"time":%q,"level":"INFO","msg":"day one %04d","pad":%q}`, at.Format(time.RFC3339Nano), i, pad))))
	}
	noErr(t, w.WriteTrace(Trace{Time: ck.now(), TraceID: strings.Repeat("ab", 16), Route: "GET /one"}))
	plainSize := must(os.Stat(filepath.Join(dir, "logs-20261110.jsonl")))(t).Size()
	ck.set(day0.Add(24*time.Hour + time.Minute))
	noErr(t, w.WriteLog(logLine(ck.now(), "day two")))
	noErr(t, w.WriteTrace(Trace{Time: ck.now(), TraceID: strings.Repeat("cd", 16), Route: "GET /two"}))
	w.bg.Wait()
	want := []string{"logs-20261110.idx", "logs-20261110.jsonl.gz", "logs-20261111.jsonl",
		"traces-20261110.heads.gz", "traces-20261110.idx", "traces-20261110.jsonl.gz", "traces-20261111.jsonl"}
	assert(t, slices.Equal(names(t, dir), want) && w.Stats().DaysSealed == 2, "files=%v DaysSealed=%d", names(t, dir), w.Stats().DaysSealed)
	expect(t, must(os.Stat(filepath.Join(dir, "logs-20261110.jsonl.gz")))(t).Size() <= plainSize/3, "sealed log barely packed")
	verifySealedRetentionReadback(t, dir, ck, w)
}

func verifySealedRetentionReadback(t *testing.T, dir string, ck *clock, w *Writer) {
	t.Helper()
	s := mustOpen(t, dir)
	tail := must(s.TailLogs(2, slog.LevelDebug))(t)
	assert(t, len(tail) == 2 && strings.Contains(string(tail[0].Line), "day one 2999") && strings.Contains(string(tail[1].Line), "day two"), "tail=%v", tail)
	for _, id := range []string{strings.Repeat("ab", 16), strings.Repeat("cd", 16)} {
		_, ok, err := s.TraceByID(id)
		assert(t, ok && err == nil, "trace %s: ok=%v err=%v", id, ok, err)
	}
	ck.set(day0.Add(3*24*time.Hour + time.Hour))
	noErr(t, w.WriteLog(logLine(ck.now(), "day four")))
	w.bg.Wait()
	got := names(t, dir)
	for _, name := range got {
		expect(t, !strings.Contains(name, "20261110"), "%s past retention still present", name)
	}
	assert(t, slices.Contains(got, "logs-20261111.jsonl.gz") && slices.Contains(got, "logs-20261113.jsonl"), "files after retention: %v", got)
}

func TestCloseStopsASealingPass(t *testing.T) {
	dir := t.TempDir()
	dayOfLines(t, dir, day0, 60000)
	w := must(newWriter(Config{Dir: dir}, (&clock{t: day0.Add(30 * time.Hour)}).now, true))(t)
	for deadline := time.Now().Add(10 * time.Second); !slices.ContainsFunc(names(t, dir), func(n string) bool { return strings.HasSuffix(n, extTmp) }); {
		assert(t, !time.Now().After(deadline), "sealing pass never started")
		time.Sleep(time.Millisecond)
	}
	start := time.Now()
	noErr(t, w.Close())
	assert(t, time.Since(start) <= 3*time.Second, "Close waited %s", time.Since(start))
	time.Sleep(400 * time.Millisecond)
	got := names(t, dir)
	expect(t, !slices.ContainsFunc(got, func(n string) bool { return strings.HasSuffix(n, extTmp) || strings.HasSuffix(n, extIndex) }) &&
		slices.Contains(got, "logs-20261110.jsonl") && slices.Contains(got, "traces-20261110.jsonl"), "unexpected files: %v", got)
	assert(t, len(must(mustOpen(t, dir).Logs(LogQuery{}, 1<<30))(t)) == 60000, "logs count != 60000")
}

func TestWriterRebuildsALostIndexWhenItOpens(t *testing.T) {
	dir := t.TempDir()
	dayOfLines(t, dir, day0, 500)
	mustSeal(t, dir, KindLogs, day0)
	idx := filepath.Join(dir, dayBase(KindLogs, day0)+extIndex)
	noErr(t, os.Remove(idx))
	w := mustWriter(t, Config{Dir: dir}, func() time.Time { return day0.Add(30 * time.Hour) }, true)
	w.bg.Wait()
	noErr(t, w.Close())
	root := must(os.OpenRoot(dir))(t)
	defer root.Close()
	assert(t, checkIndex(root, filepath.Base(idx)), "writer did not rebuild lost index")
}

func TestAPassThatRepairsPrunes(t *testing.T) {
	dir, day1 := t.TempDir(), day0.Add(24*time.Hour)
	for _, day := range []time.Time{day0, day1} {
		writeLogDay(t, dir, day, 500)
		mustSeal(t, dir, KindLogs, day)
	}
	idx := filepath.Join(dir, dayBase(KindLogs, day1)+extIndex)
	info := must(os.Stat(idx))(t)
	noErr(t, os.Remove(idx))
	var total int64
	for _, name := range names(t, dir) {
		total += must(os.Stat(filepath.Join(dir, name)))(t).Size()
	}
	w := mustWriter(t, Config{Dir: dir, MaxDiskBytes: total + info.Size()/2}, func() time.Time { return day1.Add(30 * time.Hour) }, true)
	w.bg.Wait()
	noErr(t, w.Close())
	got, want := names(t, dir), []string{dayBase(KindLogs, day1) + extIndex, dayBase(KindLogs, day1) + extData}
	slices.Sort(got)
	slices.Sort(want)
	assert(t, slices.Equal(got, want), "after repair-prune: %q, want %q", got, want)
}

func bucketEdges(d time.Duration) (lo, hi time.Duration) {
	edges := []time.Duration{0, time.Millisecond, 2 * time.Millisecond, 5 * time.Millisecond, 10 * time.Millisecond,
		20 * time.Millisecond, 50 * time.Millisecond, 100 * time.Millisecond, 200 * time.Millisecond,
		500 * time.Millisecond, time.Second, 2 * time.Second, 5 * time.Second, 10 * time.Second}
	for i := 1; i < len(edges); i++ {
		if d <= edges[i] {
			return edges[i-1], edges[i]
		}
	}
	return 10 * time.Second, 10 * time.Second
}

type obs struct {
	at           time.Time
	route        string
	dur          time.Duration
	failed, slow bool
}

func refCount(t *testing.T, got StatsCount, in []obs, what string) {
	t.Helper()
	var n, failed, slow int64
	var sum time.Duration
	durs := make([]time.Duration, 0, len(in))
	for _, o := range in {
		n++
		if o.failed {
			failed++
		}
		if o.slow {
			slow++
		}
		sum += o.dur
		durs = append(durs, o.dur)
	}
	assert(t, got.N == n && got.Failed == failed && got.Slow == slow, "%s: n=%d failed=%d slow=%d want %d %d %d", what, got.N, got.Failed, got.Slow, n, failed, slow)
	if n == 0 {
		assert(t, got.P50 == 0 && got.P95 == 0 && got.Mean == 0, "%s: non-zero empty %+v", what, got)
		return
	}
	d := got.Mean - sum/time.Duration(n)
	assert(t, d >= -time.Microsecond && d <= time.Microsecond, "%s: mean %v want %v", what, got.Mean, sum/time.Duration(n))
	slices.Sort(durs)
	for _, p := range []struct {
		pct int64
		got time.Duration
	}{{50, got.P50}, {95, got.P95}} {
		lo, hi := bucketEdges(durs[(n*p.pct+99)/100-1])
		assert(t, p.got >= lo && p.got <= hi, "%s: p%d=%v outside [%v, %v]", what, p.pct, p.got, lo, hi)
	}
}

func filterObs(in []obs, keep func(obs) bool) []obs {
	var out []obs
	for _, o := range in {
		if keep(o) {
			out = append(out, o)
		}
	}
	return out
}

func verifyStatsAgainstHandCount(t *testing.T, dir string, all []obs, routes []string) {
	t.Helper()
	s, from, to, step := mustOpen(t, dir), day0.Add(30*time.Minute), day0.Add(150*time.Minute), 15*time.Minute
	got := must(s.Stats(StatsQuery{From: from, To: to, Step: step}))(t)
	window := filterObs(all, func(o obs) bool { return !o.at.Before(from) && o.at.Before(to) })
	refCount(t, got.Total, window, "window")
	assert(t, len(got.Points) == 8 && len(got.Routes) == len(routes), "points=%d routes=%d", len(got.Points), len(got.Routes))
	for i, p := range got.Points {
		start := from.Add(time.Duration(i) * step)
		assert(t, p.Time.Equal(start), "point %d at %v want %v", i, p.Time, start)
		refCount(t, p.StatsCount, filterObs(window, func(o obs) bool { return !o.at.Before(start) && o.at.Before(start.Add(step)) }), fmt.Sprintf("point %d", i))
	}
	for i, rs := range got.Routes {
		assert(t, i == 0 || rs.N <= got.Routes[i-1].N, "routes not busiest first")
		refCount(t, rs.StatsCount, filterObs(window, func(o obs) bool { return o.route == rs.Route }), rs.Route)
	}
	one := must(s.Stats(StatsQuery{From: from, To: to, Step: step, Route: "POST /checkout"}))(t)
	assert(t, len(one.Routes) == 1 && one.Routes[0].Route == "POST /checkout", "one route: %+v", one.Routes)
	refCount(t, one.Total, filterObs(window, func(o obs) bool { return o.route == "POST /checkout" }), "one route")
}

func TestStatsMatchCountingByHand(t *testing.T) {
	dir, rng, r := t.TempDir(), rand.New(rand.NewPCG(7, 11)), NewRollup()
	routes := []string{"GET /orders/{id}", "POST /checkout", `GET /quote"d\path`, "GET /"}
	var all []obs
	var file []byte
	for minute := range 180 {
		for range rng.IntN(40) {
			dur := time.Duration(rng.ExpFloat64() * float64(40*time.Millisecond))
			if rng.IntN(50) == 0 {
				dur = 12 * time.Second
			}
			o := obs{at: day0.Add(time.Duration(minute)*time.Minute + time.Duration(rng.IntN(60))*time.Second),
				route: routes[rng.IntN(len(routes))], dur: dur, failed: rng.IntN(20) == 0, slow: dur >= 500*time.Millisecond}
			all = append(all, o)
			r.Observe(o.at, o.route, o.dur, o.failed, o.slow)
		}
		file = append(file, r.Take(day0.Add(time.Duration(minute)*time.Minute+15*time.Second), false)...)
	}
	mustWriteFile(t, filepath.Join(dir, FileName(KindStats, day0)), append(file, r.Take(day0.Add(180*time.Minute), true)...))
	t.Run("plain", func(t *testing.T) { verifyStatsAgainstHandCount(t, dir, all, routes) })
	mustSeal(t, dir, KindStats, day0)
	_, err := os.Stat(filepath.Join(dir, FileName(KindStats, day0)))
	assert(t, os.IsNotExist(err), "plain stats remained after seal: %v", err)
	t.Run("sealed", func(t *testing.T) { verifyStatsAgainstHandCount(t, dir, all, routes) })
}

func TestTakeLeavesTheMinuteInProgress(t *testing.T) {
	r := NewRollup()
	r.Observe(day0.Add(5*time.Minute+10*time.Second), "GET /a", time.Millisecond, false, false)
	r.Observe(day0.Add(6*time.Minute+1*time.Second), "GET /a", time.Millisecond, false, false)
	lines := string(r.Take(day0.Add(6*time.Minute+2*time.Second), false))
	assert(t, strings.Count(lines, "\n") == 1 && strings.Contains(lines, `"time":"2026-11-10T00:05:00Z"`), "flush = %q", lines)
	assert(t, len(r.Take(day0.Add(6*time.Minute+30*time.Second), false)) == 0, "in-progress minute written")
	rest := string(r.Take(day0.Add(6*time.Minute+40*time.Second), true))
	assert(t, strings.Count(rest, "\n") == 1 && strings.Contains(rest, `"time":"2026-11-10T00:06:00Z"`), "stopping = %q", rest)
	assert(t, len(r.Take(day0.Add(time.Hour), true)) == 0, "taken minute written twice")
}

func TestTakeKeepsALineInsideItsDay(t *testing.T) {
	r := NewRollup()
	r.Observe(day0.Add(-10*time.Second), "GET /a", time.Millisecond, false, false)
	assert(t, strings.Contains(string(r.Take(day0.Add(5*time.Second), false)), `"time":"2026-11-10T00:00:00Z"`), "wrong day stamp")
}

func TestRollupBoundsRoutesInAMinute(t *testing.T) {
	r := NewRollup()
	const extra = 37
	for i := range maxStatRoutes + extra {
		r.Observe(day0, fmt.Sprintf("GET /r%04d", i), time.Millisecond, false, false)
	}
	r.Observe(day0, "GET /r0000", time.Millisecond, false, false)
	lines := string(r.Take(day0.Add(time.Hour), false))
	assert(t, strings.Count(lines, "\n") == maxStatRoutes+1 && strings.Contains(lines, fmt.Sprintf(`"route":"(other)","n":%d,`, extra)) &&
		strings.Contains(lines, `"route":"GET /r0000","n":2,`), "bounded lines wrong")
	r.Observe(day0.Add(time.Minute), "GET /fresh", time.Millisecond, false, false)
	assert(t, strings.Contains(string(r.Take(day0.Add(time.Hour), false)), `"route":"GET /fresh"`), "next minute missing")
}

func TestCollectorCountsWhatItDoesNotKeep(t *testing.T) {
	c, r := mustCollector(t, Config{KeepNoOrdinary: true, SlowThreshold: 100 * time.Millisecond}, nil), NewRollup()
	c.WatchStats(r)
	end := func(id string, e SpanEnd) {
		e.TraceID, e.Root, e.Start, e.Span.SpanID = fmt.Sprintf("%032s", id), true, day0, "01"
		c.SpanEnded(e)
	}
	end("1", SpanEnd{Route: "GET /a", Span: Span{Dur: 5 * time.Millisecond}})
	end("2", SpanEnd{Route: "GET /a", Span: Span{Dur: 300 * time.Millisecond}})
	end("3", SpanEnd{Route: "GET /a", Error: true, Span: Span{Dur: 5 * time.Millisecond}})
	end("4", SpanEnd{Route: "GET /core-ui/x.js", Quiet: true, Span: Span{Dur: 5 * time.Millisecond}})
	end("5", SpanEnd{Route: "SELECT", Stray: true, Span: Span{Dur: 900 * time.Millisecond}})
	assert(t, c.Stats().SampledOut == 2, "SampledOut=%d want 2", c.Stats().SampledOut)
	lines := string(r.Take(day0.Add(time.Hour), true))
	want := `"route":"GET /a","n":3,"failed":1,"slow":1,"sum_us":310000,"h":[0,0,2,0,0,0,0,0,1]}` + "\n"
	assert(t, strings.HasSuffix(lines, want) && strings.Count(lines, "\n") == 1, "counted %q", lines)
}

func TestStatsPassOverLinesTheyCannotRead(t *testing.T) {
	dir, at := t.TempDir(), day0.Add(time.Minute).Format(time.RFC3339)
	writeKindDay(t, dir, KindStats, day0, [][]byte{
		[]byte(`{"time":"` + at + `","route":"GET /ok","n":4,"failed":1,"slow":0,"sum_us":4000,"h":[4]}`),
		[]byte(`{"time":"` + at + `","route":"GET /neg","n":-3,"failed":0,"slow":0,"sum_us":1,"h":[1]}`),
		[]byte(`{"time":"` + at + `","n":9}`),
		[]byte(`{"time":"` + at + `","route":"GET /nocount"}`),
		[]byte(`{"time":"` + at + `","route":"GET /badh","n":1,"failed":0,"slow":0,"sum_us":1,"h":[x`),
		[]byte(`not json at all`),
		[]byte(`{"time":"` + at + `","route":"GET /long","n":2,"failed":0,"slow":0,"sum_us":2,"h":[0,0,0,0,0,0,0,0,0,0,0,0,0,2,7,7,7]}`),
	})
	got := must(mustOpen(t, dir).Stats(StatsQuery{From: day0, To: day0.Add(time.Hour), Step: time.Hour}))(t)
	var gotNames []string
	for _, r := range got.Routes {
		gotNames = append(gotNames, fmt.Sprintf("%s=%d", r.Route, r.N))
		assert(t, r.Route != "GET /long" || r.P95 == 10*time.Second, "GET /long p95=%v", r.P95)
	}
	slices.Sort(gotNames)
	assert(t, strings.Join(gotNames, " ") == "GET /badh=1 GET /long=2 GET /ok=4" && got.Total.N == 7 && got.Total.Failed == 1, "routes=%v total=%+v", gotNames, got.Total)
}

func TestStatsRefuseAWindowTheyCannotAnswer(t *testing.T) {
	s := mustOpen(t, t.TempDir())
	for name, q := range map[string]StatsQuery{
		"no from": {To: day0, Step: time.Minute}, "no to": {From: day0, Step: time.Minute},
		"to before from": {From: day0, To: day0.Add(-time.Minute), Step: time.Minute},
		"empty":          {From: day0, To: day0, Step: time.Minute}, "no step": {From: day0, To: day0.Add(time.Hour)},
		"step of seconds": {From: day0, To: day0.Add(time.Hour), Step: 90 * time.Second},
		"too many steps":  {From: day0, To: day0.Add((maxStatsPoints + 1) * time.Minute), Step: time.Minute},
	} {
		_, err := s.Stats(q)
		expect(t, err != nil, "%s: accepted", name)
	}
	assert(t, len(must(s.Stats(StatsQuery{From: day0, To: day0.Add(maxStatsPoints * time.Minute), Step: time.Minute}))(t).Points) == maxStatsPoints, "max points")
	got := must(s.Stats(StatsQuery{From: day0.Add(7 * time.Minute), To: day0.Add(22 * time.Minute), Step: 5 * time.Minute}))(t)
	assert(t, len(got.Points) == 4 && got.Points[0].Time.Equal(day0.Add(5*time.Minute)), "unaligned: %v", got.Points)
}

func TestWriterFlushesStatsIntoTheDayFile(t *testing.T) {
	dir, now := t.TempDir(), day0.Add(10*time.Minute)
	w, r := mustWriter(t, Config{Dir: dir, Retention: 48 * time.Hour}, func() time.Time { return now }, false), NewRollup()
	r.Observe(day0.Add(9*time.Minute), "GET /a", time.Millisecond, false, false)
	r.Observe(day0.Add(10*time.Minute), "GET /a", time.Millisecond, true, false)
	noErr(t, w.FlushStats(r, false))
	s, q := mustOpen(t, dir), StatsQuery{From: day0, To: day0.Add(time.Hour), Step: time.Hour}
	assert(t, must(s.Stats(q))(t).Total.N == 1, "after minute-10 flush")
	noErr(t, w.FlushStats(r, true))
	tot := must(s.Stats(q))(t).Total
	assert(t, tot.N == 2 && tot.Failed == 1, "after stopping: %+v", tot)
	now = day0.Add(72 * time.Hour)
	noErr(t, w.prune())
	_, err := os.Stat(filepath.Join(dir, FileName(KindStats, day0)))
	assert(t, os.IsNotExist(err), "stats file outlived day: %v", err)
}

func TestQuantileIsTheRequestAtThatPlace(t *testing.T) {
	var h [statBuckets]int64
	assert(t, quantile(&h, 95) == 0, "empty quantile")
	h[0], h[3], h[8] = 1, 1, 1
	assert(t, quantile(&h, 50) == 7500*time.Microsecond && quantile(&h, 95) == 350*time.Millisecond, "3-request quantiles")
	h = [statBuckets]int64{6: 100}
	assert(t, quantile(&h, 50) == 74750*time.Microsecond && StatsCeiling == statBounds[len(statBounds)-1], "mid-bucket/ceiling")
	h = [statBuckets]int64{statBuckets - 1: 5}
	assert(t, quantile(&h, 50) == 10*time.Second, "past last edge")
}

func BenchmarkRollupObserve(b *testing.B) {
	r, routes := NewRollup(), []string{"GET /orders/{id}", "POST /checkout", "GET /", "GET /search"}
	b.ReportAllocs()
	for i := 0; b.Loop(); i++ {
		r.Observe(day0.Add(time.Duration(i%60)*time.Second), routes[i%len(routes)], time.Duration(i%900)*time.Millisecond, i%50 == 0, false)
	}
}

func TestJobsAreCountedApartFromRequests(t *testing.T) {
	dir, r, at, sneaky := t.TempDir(), NewRollup(), day0.Add(time.Minute), `GET /x","job":true,"n":999`
	for i := range 10 {
		r.Observe(at, "GET /orders/{id}", 5*time.Millisecond, i == 0, false)
	}
	r.Observe(at, sneaky, time.Millisecond, false, false)
	for i := range 6 {
		r.ObserveJob(at, "process welcome-email", 40*time.Millisecond, i < 2)
	}
	r.ObserveJob(at, "cron nightly", 3*time.Second, false)
	r.ObserveJob(at, "GET /orders/{id}", time.Millisecond, true)
	lines := string(r.Take(day0.Add(time.Hour), false))
	assert(t, strings.Count(lines, "\n") == 5 && strings.Count(lines, `","job":true,"n":`) == 3 &&
		strings.Contains(lines, `"route":"cron nightly","job":true,"n":1,"failed":0,"slow":0,`), "lines:\n%s", lines)
	mustWriteFile(t, filepath.Join(dir, FileName(KindStats, day0)), []byte(lines))
	verifyJobsQueryAndCollector(t, dir, sneaky)
}

func verifyJobsQueryAndCollector(t *testing.T, dir, sneaky string) {
	t.Helper()
	s := mustOpen(t, dir)
	got := must(s.Stats(StatsQuery{From: day0, To: day0.Add(time.Hour), Step: time.Hour}))(t)
	assert(t, got.Total.N == 11 && got.Total.Failed == 1 && got.Points[0].N == 11 && len(got.Routes) == 2 &&
		got.Routes[0].Route == "GET /orders/{id}" && got.Routes[0].N == 10 && got.Routes[1].Route == sneaky && got.Routes[1].N == 1, "requests=%+v routes=%+v", got.Total, got.Routes)
	assert(t, got.JobsTotal.N == 8 && got.JobsTotal.Failed == 3 && got.JobsTotal.Slow == 0 && len(got.Jobs) == 3 &&
		got.Jobs[0].Route == "process welcome-email" && got.Jobs[0].N == 6 && got.Jobs[0].Failed == 2, "jobs=%+v", got.Jobs)
	one := must(s.Stats(StatsQuery{From: day0, To: day0.Add(time.Hour), Step: time.Hour, Route: "GET /orders/{id}"}))(t)
	assert(t, one.Total.N == 10 && one.JobsTotal.N == 1 && len(one.Routes) == 1 && len(one.Jobs) == 1, "one=%+v", one)
	c, r := mustCollector(t, Config{KeepNoOrdinary: true, SlowThreshold: 100 * time.Millisecond}, nil), NewRollup()
	c.WatchStats(r)
	c.SpanEnded(SpanEnd{TraceID: fmt.Sprintf("%032x", 1), Root: true, Start: day0, Route: "GET /a", Span: Span{SpanID: "01", Dur: 300 * time.Millisecond}})
	c.SpanEnded(SpanEnd{TraceID: fmt.Sprintf("%032x", 2), Root: true, Start: day0, Route: "cron nightly", Job: true, Span: Span{SpanID: "01", Dur: 300 * time.Millisecond}})
	lines := string(r.Take(day0.Add(time.Hour), true))
	assert(t, strings.Contains(lines, `"route":"GET /a","n":1,"failed":0,"slow":1,`) && strings.Contains(lines, `"route":"cron nightly","job":true,"n":1,"failed":0,"slow":0,`), "collector:\n%s", lines)
}

func seedBenchStatsDay(b *testing.B, dir string, day time.Time, routes int, seal bool) {
	b.Helper()
	r := NewRollup()
	var file []byte
	for m := range 24 * 60 {
		at := day.Add(time.Duration(m) * time.Minute)
		for rt := range routes {
			for k := range 1 + (m+rt)%3 {
				r.Observe(at, fmt.Sprintf("GET /api/resource%02d/{id}", rt), time.Duration(5+k*40+rt)*time.Millisecond, k == 2 && rt == 0, false)
			}
		}
		file = append(file, r.Take(at.Add(time.Minute), true)...)
	}
	mustWriteFile(b, filepath.Join(dir, FileName(KindStats, day)), file)
	if seal {
		mustSeal(b, dir, KindStats, day)
	}
}

func dirBytes(dir string) int64 {
	var size int64
	for _, e := range mustOrNilDir(dir) {
		if info, err := e.Info(); err == nil {
			size += info.Size()
		}
	}
	return size
}

func mustOrNilDir(dir string) []os.DirEntry {
	entries, _ := os.ReadDir(dir)
	return entries
}

func BenchmarkStatsSevenDays(b *testing.B) {
	dir := b.TempDir()
	const days, routes = 7, 30
	for d := range days {
		seedBenchStatsDay(b, dir, day0.Add(time.Duration(d)*24*time.Hour), routes, d < days-1)
	}
	s := mustOpen(b, dir)
	q := StatsQuery{From: day0, To: day0.Add(days * 24 * time.Hour), Step: 2 * time.Hour}
	b.ReportMetric(float64(dirBytes(dir))/1e6, "MB-on-disk")
	for b.Loop() {
		assert(b, len(must(s.Stats(q))(b).Routes) == routes, "routes count")
	}
}

func mustAlerts(t *testing.T, rules ...AlertRule) *Alerts {
	t.Helper()
	return must(NewAlerts(rules))(t)
}

func TestAlertFiresOnceAndResolvesWhenTheFailuresAgeOut(t *testing.T) {
	a, at := mustAlerts(t, AlertRule{Name: "failures", Kind: AlertFailed, AtLeast: 10, Within: 5 * time.Minute}), day0
	fail := func(n int) {
		for range n {
			a.Observe(at, "GET /x", true, false)
		}
	}
	fail(9)
	assert(t, len(a.Check(at)) == 0 && len(a.Firing()) == 0, "9 failures fired")
	at = at.Add(2 * time.Minute)
	fail(1)
	ev := a.Check(at)
	assert(t, len(ev) == 1 && ev[0].Firing && ev[0].Count == 10 && ev[0].Rule.Name == "failures" && ev[0].Since.Equal(at), "tenth: %+v", ev)
	fired := at
	at = at.Add(time.Minute)
	fail(3)
	assert(t, len(a.Check(at)) == 0, "spoke again")
	f := a.Firing()
	assert(t, len(f) == 1 && f[0].Count == 13 && f[0].Since.Equal(fired), "Firing: %+v", f)
	at = day0.Add(5*time.Minute + alertBucket)
	ev = a.Check(at)
	assert(t, len(ev) == 1 && !ev[0].Firing && ev[0].Count == 4 && ev[0].Since.Equal(fired) && len(a.Firing()) == 0, "age-out: %+v", ev)
	at = at.Add(3 * time.Hour)
	fail(10)
	ev = a.Check(at)
	assert(t, len(ev) == 1 && ev[0].Firing && ev[0].Count == 10, "burst: %+v", ev)
}

func TestAlertDoesNotFlapNearItsThreshold(t *testing.T) {
	a, at := mustAlerts(t, AlertRule{Name: "f", Kind: AlertFailed, AtLeast: 10, Within: time.Minute}), day0
	for range 10 {
		a.Observe(at, "", true, false)
	}
	assert(t, len(a.Check(at)) == 1, "did not fire")
	changes := 0
	for range 20 {
		at = at.Add(time.Minute)
		for range 7 {
			a.Observe(at, "", true, false)
		}
		changes += len(a.Check(at))
	}
	assert(t, changes == 0 && len(a.Firing()) == 1, "%d changes while hovering", changes)
}

func TestAlertRulesCountOnlyWhatTheyName(t *testing.T) {
	a := mustAlerts(t,
		AlertRule{Name: "failed", Kind: AlertFailed, AtLeast: 2},
		AlertRule{Name: "slow", Kind: AlertSlow, AtLeast: 2},
		AlertRule{Name: "checkout", Kind: AlertFailed, AtLeast: 2, Route: "POST /checkout"})
	at := day0
	a.Observe(at, "GET /a", false, false)
	a.Observe(at, "GET /a", true, false)
	a.Observe(at, "GET /a", false, true)
	a.Observe(at, "POST /checkout", true, true)
	got := map[string]int{}
	for _, e := range a.Check(at) {
		got[e.Rule.Name] = e.Count
	}
	assert(t, len(got) == 2 && got["failed"] == 2 && got["slow"] == 2, "fired = %v", got)
	a.Observe(at, "POST /checkout", true, false)
	ev := a.Check(at)
	assert(t, len(ev) == 1 && ev[0].Rule.Name == "checkout" && ev[0].Count == 2, "route rule: %+v", ev)
	b := mustAlerts(t, AlertRule{Name: "f", Kind: AlertFailed, AtLeast: 1, Within: time.Minute})
	b.Check(at)
	b.Observe(at.Add(-2*time.Minute), "", true, false)
	assert(t, len(b.Check(at)) == 0, "stale failure fired")
}

func TestAlertRulesAreChecked(t *testing.T) {
	ok := AlertRule{Name: "a", Kind: AlertFailed, AtLeast: 1}
	mustAlerts(t, ok)
	for name, rules := range map[string][]AlertRule{
		"no name": {{Kind: AlertFailed, AtLeast: 1}}, "name twice": {ok, ok},
		"unknown kind": {{Name: "a", Kind: "loud", AtLeast: 1}}, "zero threshold": {{Name: "a", Kind: AlertFailed}},
		"negative":  {{Name: "a", Kind: AlertFailed, AtLeast: 1, Within: -time.Minute}},
		"too short": {{Name: "a", Kind: AlertFailed, AtLeast: 1, Within: time.Second}},
		"too long":  {{Name: "a", Kind: AlertFailed, AtLeast: 1, Within: 2 * time.Hour}},
	} {
		_, err := NewAlerts(rules)
		expect(t, err != nil, "%s: accepted", name)
	}
}

func TestDiskRuleFollowsTheDisk(t *testing.T) {
	a, now := mustAlerts(t, AlertRule{Name: "disk", Kind: AlertDisk, AtLeast: 90}), day0.Add(12*time.Hour)
	assert(t, len(a.Check(now)) == 0, "fired before any reading")
	for range 100 {
		a.Observe(now, "GET /a", true, true)
	}
	for _, tc := range []struct {
		what                  string
		pct                   int
		wantEvent, wantFiring bool
	}{
		{"unknown", -1, false, false}, {"under", 89, false, false}, {"at line", 90, true, true},
		{"still full", 97, false, true}, {"unreadable firing", -1, false, true}, {"point under", 89, false, true},
		{"just short", 86, false, true}, {"five under", 85, true, false}, {"unknown keeps last", -1, false, false},
		{"past full", 250, true, true},
	} {
		a.SetDisk(tc.pct)
		events := a.Check(now)
		now = now.Add(15 * time.Second)
		assert(t, (len(events) == 1) == tc.wantEvent && (len(a.Firing()) == 1) == tc.wantFiring &&
			(!tc.wantEvent || (events[0].Count == min(tc.pct, 100) && events[0].Firing == tc.wantFiring)), "%s (%d%%): %+v", tc.what, tc.pct, events)
	}
	assert(t, a.Firing()[0].Count == 100, "clamped disk = %d%%", a.Firing()[0].Count)
	for name, r := range map[string]AlertRule{
		"no line": {Name: "d", Kind: AlertDisk}, "over 100": {Name: "d", Kind: AlertDisk, AtLeast: 101},
		"window": {Name: "d", Kind: AlertDisk, AtLeast: 90, Within: time.Minute},
		"route":  {Name: "d", Kind: AlertDisk, AtLeast: 90, Route: "GET /a"},
	} {
		_, err := NewAlerts([]AlertRule{r})
		expect(t, err != nil, "%s: accepted", name)
	}
	mustAlerts(t, AlertRule{Name: "d", Kind: AlertDisk, AtLeast: 100}, AlertRule{Name: "e", Kind: AlertDisk, AtLeast: 1})
}

func TestStableErrSetsAsideWhatChanges(t *testing.T) {
	for _, p := range [][2]string{
		{"upstream timed out after 3012ms", "upstream timed out after 3899ms"},
		{"dial tcp 10.0.0.7:5432: connect: connection refused", "dial tcp 10.0.0.201:5432: connect: connection refused"},
		{"order 4f9a2c1e-77b0-4d1e-9c3a-0a1b2c3d4e5f not found", "order 00000000-0000-4000-8000-000000000001 not found"},
		{"session 9f86d081884c7d65 expired", "session 2c26b46b68ffc68f expired"},
		{"row 7 of 12 failed", "row 9431 of 2 failed"},
	} {
		expect(t, stableErr(p[0]) == stableErr(p[1]), "%q vs %q grouped apart", p[0], p[1])
	}
	for _, p := range [][2]string{
		{"pq: deadlock detected", "pq: duplicate key"}, {"decode failed", "facade failed"},
		{"bad feed", "bad deed"}, {"timeout", "timeout after 5s"},
	} {
		expect(t, stableErr(p[0]) != stableErr(p[1]), "%q and %q grouped together", p[0], p[1])
	}
	for in, want := range map[string]string{
		"": "", "plain words": "plain words", "deadbeef": "deadbeef", "a-b-c": "a-b-c",
		"id=deadbeef1 x": "id=ID x", "-12": "-N", "émoji 5 ok": "émoji N ok",
	} {
		expect(t, stableErr(in) == want, "stableErr(%q) = %q, want %q", in, stableErr(in), want)
	}
}

func TestIssueIDTellsIssuesApart(t *testing.T) {
	seen := map[string]string{IssueID(TraceSummary{Route: "GET /a", Status: 500, Err: "boom"}): "base"}
	for name, sum := range map[string]TraceSummary{
		"another route": {Route: "GET /b", Status: 500, Err: "boom"}, "another status": {Route: "GET /a", Status: 502, Err: "boom"},
		"another error": {Route: "GET /a", Status: 500, Err: "bang"}, "shifted parts": {Route: "GET /aboom", Status: 500},
		"shifted back": {Route: "GET /", Status: 500, Err: "aboom"},
	} {
		id := IssueID(sum)
		_, dup := seen[id]
		expect(t, !dup, "%s collides with %s", name, seen[id])
		seen[id] = name
	}
	expect(t, IssueID(TraceSummary{Route: "GET /a", Status: 500, Err: "boom 12"}) == IssueID(TraceSummary{Route: "GET /a", Status: 500, Err: "boom 99"}), "numbers changed IssueID")
}

func TestIssuesAreBounded(t *testing.T) {
	dir := t.TempDir()
	var traces []byte
	for i := range MaxIssues + 50 {
		traces = AppendTrace(traces, Trace{Time: day0.Add(time.Duration(i) * time.Second), TraceID: fmt.Sprintf("%032x", i+1),
			Route: fmt.Sprintf("GET /r/%c%c%c", 'a'+i%26, 'a'+i/26%26, 'a'+i/676%26), Status: 500, Error: true, Err: "boom"})
	}
	for j := range 3 {
		traces = AppendTrace(traces, Trace{Time: day0.Add(23*time.Hour + time.Duration(j)*time.Second), TraceID: fmt.Sprintf("%032x", 90000+j),
			Route: "GET /newest", Status: 500, Error: true, Err: "boom"})
	}
	mustWriteFile(t, filepath.Join(dir, FileName(KindTraces, day0)), traces)
	issues, leftOut, err := mustOpen(t, dir).Issues(time.Time{}, time.Time{}, 1<<30)
	assert(t, err == nil && len(issues) == MaxIssues && leftOut == 51 && issues[0].Route == "GET /newest" && issues[0].Count == 3, "issues=%d leftOut=%d err=%v", len(issues), leftOut, err)
}

func collectErrTrace(t *testing.T, rootErr, logged string, steps ...string) Trace {
	t.Helper()
	var got Trace
	c, id := mustCollector(t, Config{SampleRate: 1}, func(tr Trace) error { got = tr; return nil }), strings.Repeat("a", 32)
	if logged != "" {
		c.NoteError(id, logged, "")
		c.NoteError(id, "a second logged error", "")
	}
	for _, e := range steps {
		c.SpanEnded(SpanEnd{TraceID: id, Start: day0, Error: e != "", Err: e, Span: Span{Name: "step"}})
	}
	c.NoteError(strings.Repeat("b", 32), "another request's error", "")
	c.SpanEnded(SpanEnd{TraceID: id, Start: day0, Root: true, Error: rootErr != "", Err: rootErr, Span: Span{Name: "root"}})
	return got
}

func TestTraceErrComesFromWhoeverSaysItBest(t *testing.T) {
	for name, tc := range map[string]struct {
		got  Trace
		want string
	}{
		"only steps failed":            {collectErrTrace(t, "", "", "", "first step broke", "second step broke"), "first step broke"},
		"step and whole failed":        {collectErrTrace(t, "Internal Server Error", "logged", "first step broke"), "first step broke"},
		"whole failed and app logged":  {collectErrTrace(t, "Internal Server Error", "card declined", ""), "card declined"},
		"whole failed, no reason":      {collectErrTrace(t, "Internal Server Error", "", ""), "Internal Server Error"},
		"logged on non-failed request": {collectErrTrace(t, "", "a warning in error's clothes", ""), ""},
		"nothing failed":               {collectErrTrace(t, "", "", ""), ""},
	} {
		expect(t, tc.got.Err == tc.want, "%s: Err = %q, want %q", name, tc.got.Err, tc.want)
	}
	c := mustCollector(t, Config{MaxMemoryBytes: 32 << 10}, nil)
	for i := range 5000 {
		c.NoteError(fmt.Sprintf("%032x", i), "an error for a request that never ends", "")
		assert(t, c.Stats().BufferedBytes <= 32<<10, "buffer over 32 KiB")
	}
	assert(t, c.Stats().Dropped > 0 && c.Stats().OpenTraces <= 200, "stats = %+v", c.Stats())
	sum, ok := summary(AppendTrace(nil, Trace{Time: day0, TraceID: strings.Repeat("a", 32), Error: true, Err: strings.Repeat("x", 5000)}))
	assert(t, ok && len(sum.Err) == maxErrLen, "err len = %d", len(sum.Err))
}

func TestLoggedErrorReadsOnlyErrorsInsideATrace(t *testing.T) {
	id := strings.Repeat("a", 32)
	line := func(level, rest string) []byte {
		return []byte(`{"time":"2026-11-13T00:00:00Z","level":"` + level + `","msg":"payment failed","trace_id":"` + id + `"` + rest + `}`)
	}
	for name, tc := range map[string]struct {
		entry []byte
		text  string
	}{
		"error_code":         {line("ERROR", `,"error_code":"card_declined","err":"card 4411 declined"`), "card_declined"},
		"error.code":         {line("ERROR", `,"error.code":"gateway_timeout"`), "gateway_timeout"},
		"panic_type":         {line("ERROR", `,"panic_type":"runtime.boundsError","panic":"secret payload"`), "runtime.boundsError"},
		"error_type":         {line("ERROR", `,"error_type":"*url.Error","err":"secret dsn"`), "*url.Error"},
		"above ERROR":        {line("ERROR+4", `,"error_code":"fatal_code"`), "fatal_code"},
		"panic without type": {line("ERROR", `,"err":"wrapped","panic":"secret boom"`), "panic"},
		"arbitrary err":      {line("ERROR", `,"err":"postgres://secret"`), ""},
		"arbitrary error":    {line("ERROR", `,"error":"gateway down"`), ""},
		"message only":       {line("ERROR", ``), ""}, "empty error_code": {line("ERROR", `,"error_code":""`), ""},
		"debug": {line("DEBUG", `,"error_code":"x"`), ""}, "warn": {line("WARN", `,"error_code":"slow"`), ""},
		"info":     {line("INFO", `,"error_code":"x"`), ""},
		"no trace": {[]byte(`{"time":"2026-11-13T00:00:00Z","level":"ERROR","msg":"boot failed","error_code":"x"}`), ""},
		"short id": {[]byte(`{"time":"x","level":"ERROR","msg":"m","trace_id":"abc","error_code":"x"}`), ""},
		"not json": {[]byte(`ERROR something`), ""},
	} {
		gotID, text, _, ok := LoggedError(tc.entry)
		expect(t, text == tc.text && ok == (tc.text != "") && (!ok || gotID == id), "%s: %q %q %v", name, gotID, text, ok)
	}
}

func TestIssuesSeenTogetherListTheCommonOneFirst(t *testing.T) {
	for _, pair := range [][2]string{{"alpha failed", "omega failed"}, {"omega failed", "alpha failed"}} {
		common, rare, dir, id := pair[0], pair[1], t.TempDir(), 0
		var traces []byte
		add := func(at time.Time, e string) {
			id++
			traces = AppendTrace(traces, Trace{Time: at, TraceID: fmt.Sprintf("%032x", id), Route: "POST /pay", Status: 500, Error: true, Err: e})
		}
		for j := range 3 {
			add(day0.Add(time.Duration(j)*time.Second), common)
		}
		add(day0.Add(time.Minute), common)
		add(day0.Add(time.Minute), rare)
		mustWriteFile(t, filepath.Join(dir, FileName(KindTraces, day0)), traces)
		issues, _, err := mustOpen(t, dir).Issues(time.Time{}, time.Time{}, 10)
		assert(t, err == nil && len(issues) == 2 && issues[0].Err == common && issues[0].Count == 4, "common=%q: %+v %v", common, issues, err)
	}
}

func TestTraceCarriesWhereItFailed(t *testing.T) {
	var got Trace
	c, id := mustCollector(t, Config{SampleRate: 1}, func(tr Trace) error { got = tr; return nil }), fmt.Sprintf("%032x", 1)
	long := "app.handler(...)\n\t/app/h.go:12 +0x2\n" + strings.Repeat("x", 3*maxStackLen)
	c.SpanEnded(SpanEnd{TraceID: id, Start: day0, Error: true, Err: "boom", Stack: long, Span: Span{SpanID: "02", ParentID: "01", Name: "step"}})
	assert(t, c.Stats().BufferedBytes >= maxStackLen, "held stack=%d", c.Stats().BufferedBytes)
	c.SpanEnded(SpanEnd{TraceID: id, Start: day0, Error: true, Stack: "second", Span: Span{SpanID: "03", ParentID: "01", Name: "step"}})
	c.SpanEnded(SpanEnd{TraceID: id, Start: day0, Root: true, Error: true, Err: "Internal Server Error", Route: "GET /a", Status: 500, Span: Span{SpanID: "01", Name: "root"}})
	assert(t, len(got.Stack) == maxStackLen && strings.HasPrefix(got.Stack, "app.handler(...)\n\t/app/h.go:12") && c.Stats().BufferedBytes == 0, "stack/buffer")
	line := AppendTrace(nil, got)
	back := must(ParseTrace(line))(t)
	assert(t, back.Stack == got.Stack && back.Err == "boom" && len(back.Spans) == 3, "read back mismatch")
	assert(t, strings.HasSuffix(string(line), "\"}\n") && !strings.Contains(string(head(line)), `"stack"`), "stack position")
	sum, ok := summary(line)
	assert(t, ok && sum.Err == "boom" && sum.TraceID == id, "summary %+v", sum)
	c.SpanEnded(SpanEnd{TraceID: fmt.Sprintf("%032x", 2), Start: day0, Root: true, Stack: "not a failure", Route: "GET /a", Status: 200, Span: Span{SpanID: "01", Name: "root"}})
	assert(t, got.Stack == "" && !strings.Contains(string(AppendTrace(nil, got)), `"stack"`), "non-failed stack leaked")
}

func assertLoggedPanicTrace(t *testing.T, name, id, text, gotStack string, failed bool) {
	t.Helper()
	var got Trace
	c := mustCollector(t, Config{SampleRate: 1}, func(tr Trace) error { got = tr; return nil })
	c.NoteError(id, text, gotStack)
	c.NoteError(id, "a later error", "a later stack")
	status, wantStack, wantErr := 200, "", ""
	if failed {
		status, wantStack, wantErr = 500, gotStack, text
	}
	c.SpanEnded(SpanEnd{TraceID: id, Start: day0, Root: true, Error: failed, Err: "Internal Server Error", Route: "GET /a", Status: status, Span: Span{SpanID: "01", Name: "root"}})
	expect(t, got.Stack == wantStack && got.Err == wantErr, "%s: err=%q stack=%q", name, got.Err, got.Stack)
}

func TestLoggedPanicNamesTheFailureAndBringsItsStack(t *testing.T) {
	id := strings.Repeat("a", 32)
	stack := `goroutine 9 [running]:\nruntime/debug.Stack()\n\t/go/debug/stack.go:26 +0x5e\nlog.recoveryMiddleware.func1()\n\t/log/middleware.go:106 +0x1\npanic({0x1, 0x2})\n\t/go/runtime/panic.go:860 +0x13a\napp.lookUp(...)\n\t/app/orders.go:41 +0x2\n`
	gotID, text, gotStack, ok := LoggedError([]byte(`{"time":"2026-11-10T00:00:00Z","level":"ERROR","msg":"http.panic","trace_id":"` + id + `","panic":"runtime error: index out of range [3] with length 0","method":"GET","stack":"` + stack + `"}`))
	assert(t, ok && gotID == id && text == "panic" && gotStack == "app.lookUp(...)\n\t/app/orders.go:41 +0x2\n", "read %q %q %q %v", gotID, text, gotStack, ok)
	_, cText, cSt, cOk := LoggedError([]byte(`{"time":"x","level":"ERROR","msg":"payment failed","trace_id":"` + id + `","error_code":"card_declined","err":"card 4411 declined"}`))
	assert(t, cOk && cText == "card_declined" && cSt == "", "error_code: %q %q %v", cText, cSt, cOk)
	_, eText, eSt, eOk := LoggedError([]byte(`{"time":"x","level":"ERROR","msg":"payment failed","trace_id":"` + id + `","err":"card 4411 declined"}`))
	assert(t, !eOk && eText == "" && eSt == "", "arbitrary err leaked")
	assertLoggedPanicTrace(t, "request fails", id, text, gotStack, true)
	assertLoggedPanicTrace(t, "request succeeds", id, text, gotStack, false)
}

func TestLoggedStackIsBoundedAndCounted(t *testing.T) {
	var got Trace
	c, id := mustCollector(t, Config{SampleRate: 1}, func(tr Trace) error { got = tr; return nil }), strings.Repeat("c", 32)
	c.NoteError(id, "boom", "app.f()\n"+strings.Repeat("z", 5*maxStackLen))
	held := c.Stats().BufferedBytes
	assert(t, held >= maxStackLen && held <= 2*maxStackLen, "held = %d", held)
	c.SpanEnded(SpanEnd{TraceID: id, Start: day0, Root: true, Error: true, Route: "GET /a", Status: 500, Span: Span{SpanID: "01", Name: "root"}})
	assert(t, len(got.Stack) == maxStackLen && strings.HasPrefix(got.Stack, "app.f()\n") && c.Stats().BufferedBytes == 0, "stack/buffer")
}

func TestStackOnlyLoggedErrorsRespectBufferCap(t *testing.T) {
	c := mustCollector(t, Config{MaxMemoryBytes: 32 << 10}, nil)
	for i := range 5000 {
		c.NoteError(fmt.Sprintf("%032x", i), "", "x")
		assert(t, c.Stats().BufferedBytes <= 32<<10, "buffer over 32 KiB")
	}
	assert(t, c.Stats().Dropped > 0 && c.Stats().OpenTraces <= 250, "stats = %+v", c.Stats())
}

func fakeSampler(cpu func() (uint64, uint64, bool)) *HostSampler {
	return &HostSampler{dir: ".", cpu: cpu,
		mem: func() (int64, int64) { return 600 << 20, 1 << 30 }, disk: func(string) (int64, int64) { return 20 << 30, 25 << 30 },
		rss: func() int64 { return 80 << 20 }, goroutines: func() int { return 42 }, heap: func() int64 { return 30 << 20 }}
}

func TestSamplerMeasuresCPUBetweenReadings(t *testing.T) {
	steps := []struct {
		busy, total uint64
		ok          bool
		want        float64
	}{
		{1000, 10000, true, -1}, {1250, 11000, true, 0.25}, {1250, 12000, true, 0}, {2250, 13000, true, 1},
		{2250, 13000, true, -1}, {100, 500, true, -1}, {400, 1500, true, 0.3}, {0, 0, false, -1},
		{900, 2500, true, 0.5}, {5000, 2600, true, -1}, {5100, 2700, true, 1}, {4000, 2800, true, -1},
	}
	i := 0
	h := fakeSampler(func() (uint64, uint64, bool) { return steps[i].busy, steps[i].total, steps[i].ok })
	for i = range steps {
		d := h.Read(day0).CPU - steps[i].want
		assert(t, d >= -1e-9 && d <= 1e-9, "reading %d: diff %v", i, d)
	}
	r := h.Read(day0)
	assert(t, r.MemPercent() == 58 && r.DiskPercent() == 80 && r.Goroutines == 42 && r.RSSBytes == 80<<20 && r.HeapBytes == 30<<20, "reading: %+v", r)
	assert(t, (HostReading{}).DiskPercent() == -1 && (HostReading{MemUsed: 5}).MemPercent() == -1 && (HostReading{DiskUsed: 9, DiskTotal: 3}).DiskPercent() == 100, "pct")
}

func TestDiskFromBlocks(t *testing.T) {
	used, total := diskFromBlocks(1000, 250, 4096)
	assert(t, used == 750*4096 && total == 1000*4096, "used %d of %d", used, total)
	for name, c := range map[string][3]uint64{
		"no blocks": {0, 0, 4096}, "no block size": {10, 1, 0}, "more free": {10, 11, 4096},
		"huge block size": {10, 1, 1 << 40}, "too big": {1 << 60, 1, 4096},
	} {
		u, tot := diskFromBlocks(c[0], c[1], c[2])
		expect(t, u == 0 && tot == 0, "%s: %d of %d", name, u, tot)
	}
}

func checkHostSeries(t *testing.T, dir string) {
	t.Helper()
	gb := int64(1 << 30)
	got := must(mustOpen(t, dir).Host(day0, day0.Add(30*time.Minute), 10*time.Minute))(t)
	assert(t, len(got.Points) == 3, "%d points", len(got.Points))
	p0, p1, p2 := got.Points[0], got.Points[1], got.Points[2]
	assert(t, p0.Samples == 3 && p0.CPU >= 0.399 && p0.CPU <= 0.401 && p0.CPUMax == 0.6 && p0.MemUsed == 3*gb && p0.MemTotal == 4*gb && p0.DiskUsed == 12*gb, "step 0: %+v", p0)
	assert(t, p1.Samples == 1 && p1.CPU == 0.9 && p1.DiskUsed == 13*gb, "step 1: %+v", p1)
	assert(t, p2.Samples == 0 && p2.CPU == -1 && p2.CPUMax == -1 && p2.MemUsed == 0 && p2.Time.Equal(day0.Add(20*time.Minute)), "step 2: %+v", p2)
	assert(t, got.Latest.Time.Equal(day0.Add(12*time.Minute)) && got.Latest.DiskUsed == 13*gb, "latest: %+v", got.Latest)
}

func TestHostReadingsRoundTripAndSeries(t *testing.T) {
	gb := int64(1 << 30)
	full := HostReading{Time: day0.Add(90 * time.Second), CPU: 0.3712, MemUsed: 600 << 20, MemTotal: gb, DiskUsed: 20 * gb, DiskTotal: 25 * gb, Goroutines: 42, HeapBytes: 30 << 20, RSSBytes: 80 << 20}
	line := appendHost(nil, full)
	got, ok := parseHost(line[:len(line)-1])
	assert(t, ok && got == full, "round-trip %+v", got)
	assert(t, string(appendHost(nil, HostReading{Time: day0, CPU: -1, Goroutines: 7, HeapBytes: 1 << 20})) == `{"time":"2026-11-10T00:00:00Z","goroutines":7,"heap":1048576}`+"\n", "bare")
	bad, ok := parseHost([]byte(`{"time":"2026-11-10T00:00:00Z","cpu":7.5,"mem_used":-4,"goroutines":3}`))
	assert(t, ok && bad.CPU == -1 && bad.MemUsed == 0 && bad.Goroutines == 3, "invalid: %+v", bad)
	_, ok = parseHost([]byte(`not a line`))
	assert(t, !ok, "parsed invalid line")
	dir := t.TempDir()
	w := mustWriter(t, Config{Dir: dir}, func() time.Time { return day0.Add(time.Hour) }, false)
	for _, r := range []HostReading{
		{Time: day0.Add(1 * time.Minute), CPU: -1, MemUsed: 1 * gb, MemTotal: 4 * gb, DiskUsed: 10 * gb, DiskTotal: 25 * gb},
		{Time: day0.Add(2 * time.Minute), CPU: 0.6, MemUsed: 3 * gb, MemTotal: 4 * gb, DiskUsed: 11 * gb, DiskTotal: 25 * gb},
		{Time: day0.Add(3 * time.Minute), CPU: 0.2, MemUsed: 2 * gb, MemTotal: 4 * gb, DiskUsed: 12 * gb, DiskTotal: 25 * gb},
		{Time: day0.Add(12 * time.Minute), CPU: 0.9, MemUsed: 1 * gb, MemTotal: 4 * gb, DiskUsed: 13 * gb, DiskTotal: 25 * gb},
		{Time: day0.Add(40 * time.Minute), CPU: 0.1, MemUsed: 1 * gb, MemTotal: 4 * gb, DiskUsed: 14 * gb, DiskTotal: 25 * gb},
	} {
		noErr(t, w.WriteHost(r))
	}
	noErr(t, w.Close())
	t.Run("plain", func(t *testing.T) { checkHostSeries(t, dir) })
	mustSeal(t, dir, KindHost, day0)
	_, err := os.Stat(filepath.Join(dir, FileName(KindHost, day0)))
	assert(t, os.IsNotExist(err), "plain host file remained")
	t.Run("sealed", func(t *testing.T) { checkHostSeries(t, dir) })
	s := mustOpen(t, dir)
	for name, c := range map[string][3]any{
		"no from": {time.Time{}, day0, time.Minute}, "backwards": {day0, day0.Add(-time.Hour), time.Minute},
		"seconds": {day0, day0.Add(time.Hour), 90 * time.Second}, "too many": {day0, day0.Add((maxStatsPoints + 1) * time.Minute), time.Minute},
	} {
		_, err := s.Host(c[0].(time.Time), c[1].(time.Time), c[2].(time.Duration))
		expect(t, err != nil, "%s: accepted", name)
	}
}

func mustTracker(t *testing.T, dir string) *VisitorTracker {
	t.Helper()
	vt := must(NewVisitorTracker(dir))(t)
	t.Cleanup(func() { _ = vt.Close() })
	return vt
}

func mustTriage(t *testing.T, dir string) *TriageStore {
	t.Helper()
	ts := must(OpenTriage(dir))(t)
	t.Cleanup(func() { _ = ts.Close() })
	return ts
}

func TestHLLSparseDenseMergeAndEncode(t *testing.T) {
	a, b, key := &HLL{}, &HLL{}, []byte("01234567890123456789012345678901")
	for i := range 50 {
		h1, _ := hmacPair(key, "acct", fmt.Sprintf("user-%d", i))
		a.Add(h1)
	}
	for i := 25; i < 300; i++ {
		h1, _ := hmacPair(key, "acct", fmt.Sprintf("user-%d", i))
		b.Add(h1)
	}
	assert(t, math.Abs(float64(a.Count()-50)) <= 5, "sparse count = %d", a.Count())
	decA, decB := DecodeHLL(a.Encode()), DecodeHLL(b.Encode())
	assert(t, decA.Count() == a.Count() && decB.Count() == b.Count(), "round-trip mismatch")
	decA.Merge(decB)
	assert(t, math.Abs(float64(decA.Count()-300)) <= 25, "merged count = %d", decA.Count())
}

func TestSeenBloomDetectsNewWithoutStoringIDs(t *testing.T) {
	var b SeenBloom
	key, newCount := []byte("01234567890123456789012345678901"), 0
	for i := range 200 {
		h1, h2 := hmacPair(key, "acct", fmt.Sprintf("u:%d", i))
		if b.TestAndAdd(h1, h2) {
			newCount++
		}
		assert(t, !b.TestAndAdd(h1, h2), "second insert of u:%d reported new", i)
	}
	assert(t, newCount >= 195, "newCount = %d", newCount)
}

func TestVisitorTrackerRoundTripAndNoRawIDOnDisk(t *testing.T) {
	dir, now := t.TempDir(), time.Now().UTC().Truncate(time.Minute)
	vt := mustTracker(t, dir)
	h1, h2 := vt.HashAccount("alice@secret.example")
	assert(t, vt.Observe(VisitorEvent{At: now.Add(-2 * time.Minute), Kind: VisitorAccount, Hash1: h1, Hash2: h2, Failed: true, IssueID: "deadbeef12345678"}), "first should be new")
	assert(t, !vt.Observe(VisitorEvent{At: now.Add(-2 * time.Minute), Kind: VisitorAccount, Hash1: h1, Hash2: h2}), "second should not be new")
	assert(t, vt.IssueAffected("deadbeef12345678") == 1, "IssueAffected != 1")
	lines := string(vt.Take(now, true))
	assert(t, lines != "" && !strings.Contains(lines, "alice") && !strings.Contains(lines, "secret.example"), "lines=%q", lines)
	noErr(t, vt.Close())
	vt2 := mustTracker(t, dir)
	h1b, h2b := vt2.HashAccount("alice@secret.example")
	assert(t, !vt2.Observe(VisitorEvent{At: now, Kind: VisitorAccount, Hash1: h1b, Hash2: h2b}), "persisted filter lost user")
}

func TestTriageStoreErrorsAndBounds(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, triageFile)
	for name, body := range map[string]string{
		"corrupt": `{not-json`, "invalid id": `{"not-hex":{"status":"resolved"}}`, "null": `null`,
	} {
		mustWriteFile(t, path, []byte(body))
		_, err := OpenTriage(dir)
		assert(t, err != nil, "OpenTriage accepted %s", name)
	}
	_ = os.Remove(path)
	assert(t, mustTriage(t, dir).Set("bad-id", IssueResolved, "v1", 0, time.Now()) != nil, "Set accepted non-hex ID")
}

func TestVisitorFilesHonorConfiguredRetention(t *testing.T) {
	dir, now := t.TempDir(), time.Date(2026, 6, 20, 12, 0, 0, 0, time.UTC)
	oldName := dayBase(KindVisitors, now.Add(-10*24*time.Hour)) + extPlain
	mustWriteFile(t, filepath.Join(dir, oldName), []byte(`{"time":"2026-06-10T00:00:00Z","arrivals":1}`+"\n"))
	noErr(t, mustWriter(t, Config{Dir: dir, Retention: 3 * 24 * time.Hour}, func() time.Time { return now }, false).prune())
	_, err := os.Stat(filepath.Join(dir, oldName))
	assert(t, os.IsNotExist(err), "old visitor file survived prune: %v", err)
}

func TestVisitorSnapshotConcurrentObserveNoRace(t *testing.T) {
	dir, now, issueA := t.TempDir(), time.Now().UTC().Truncate(time.Minute), "deadbeef00000001"
	vt, store := mustTracker(t, dir), mustOpen(t, dir)
	var wg sync.WaitGroup
	stop := make(chan struct{})
	t.Cleanup(func() { close(stop); wg.Wait() })
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			h1, h2 := vt.HashAccount(fmt.Sprintf("user-%d", i%250))
			vt.Observe(VisitorEvent{At: now, Kind: VisitorAccount, Hash1: h1, Hash2: h2, Failed: true, IssueID: issueA})
		}
	}()
	for range 40 {
		_, _, err := store.Visitors(now.Add(-time.Minute), now.Add(2*time.Minute), time.Minute, vt)
		noErr(t, err)
		_, err = store.IssuesAffected(now.Add(-time.Minute), now.Add(2*time.Minute), []string{issueA}, vt)
		noErr(t, err)
	}
}

func TestSameMinuteRestartAndHistoricalIssueAffected(t *testing.T) {
	dir, t1 := t.TempDir(), time.Date(2026, 6, 20, 12, 0, 10, 0, time.UTC)
	t2, tLater, issueA, issueB := t1.Add(30*time.Second), t1.Add(5*time.Minute), "aaaa000000000001", "bbbb000000000002"
	w, vt1 := mustWriter(t, Config{Dir: dir}, func() time.Time { return t1 }, false), mustTracker(t, dir)
	vt1.Observe(VisitorEvent{At: t1, Kind: VisitorAccount, Hash1: uint64(1)<<54 | 1, Hash2: 101, Failed: true, IssueID: issueA})
	noErr(t, w.FlushVisitors(vt1, true))
	_ = vt1.Close()
	vt2 := mustTracker(t, dir)
	vt2.Observe(VisitorEvent{At: t2, Kind: VisitorAccount, Hash1: uint64(2)<<54 | 1, Hash2: 202, Failed: true, IssueID: issueA})
	vt2.Observe(VisitorEvent{At: tLater, Kind: VisitorAccount, Hash1: uint64(3)<<54 | 1, Hash2: 303, Failed: true, IssueID: issueB})
	store := mustOpen(t, dir)
	counts := must(store.IssuesAffected(time.Time{}, t2.Add(time.Minute), []string{issueA, issueB}, vt2))(t)
	assert(t, counts[issueA] == 2 && counts[issueB] == 0, "same-minute counts = %v", counts)
	persisted := must(store.IssuesAffected(time.Time{}, time.Time{}, []string{issueA}, nil))(t)
	assert(t, persisted[issueA] == 1, "persisted = %v", persisted)
	r1, r2 := NewRollup(), NewRollup()
	r1.ObserveStatus(t1, "GET /x", 200, 10*time.Millisecond, false, false)
	noErr(t, w.FlushStats(r1, true))
	r2.ObserveStatus(t2, "GET /x", 200, 10*time.Millisecond, false, false)
	st := must(store.StatsWithLive(StatsQuery{From: t1.Truncate(time.Minute), To: t1.Add(2 * time.Minute), Step: time.Minute}, r2))(t)
	assert(t, st.Total.N == 2, "StatsWithLive = %+v", st.Total)
}

func TestTriageEmptyFileAndByteLimitEviction(t *testing.T) {
	emptyDir := t.TempDir()
	mustWriteFile(t, filepath.Join(emptyDir, triageFile), nil)
	_, err := OpenTriage(emptyDir)
	assert(t, err != nil, "OpenTriage accepted empty file")
	dir, base := t.TempDir(), time.Date(2026, 6, 20, 12, 0, 0, 0, time.UTC)
	ts := mustTriage(t, dir)
	for i := range 1850 {
		noErr(t, ts.Set(fmt.Sprintf("%016x", i+1), IssueResolved, "release-2026-06-20", 0, base.Add(time.Duration(i)*time.Second)))
	}
	assert(t, must(os.Stat(filepath.Join(dir, triageFile)))(t).Size() <= maxTriageBytes, "triage.json > maxTriageBytes")
	assert(t, ts.EffectiveStatus(fmt.Sprintf("%016x", 1850), time.Time{}, base) == IssueResolved, "newest not resolved")
	noErr(t, ts.Set(fmt.Sprintf("%016x", 9999), IssueResolved, strings.Repeat("r", 500), 0, base.Add(time.Hour)))
}

func TestIssuesAffectedPropagatesScanErrorAndFIFOTraceBindings(t *testing.T) {
	dir, day := t.TempDir(), time.Date(2026, 6, 20, 0, 0, 0, 0, time.UTC)
	mustWriteFile(t, filepath.Join(dir, dayBase(KindVisitors, day)+extIndex), []byte("corrupt-index"))
	_, err := mustOpen(t, dir).IssuesAffected(day, day.Add(24*time.Hour), []string{"deadbeef00000001"}, nil)
	assert(t, err != nil, "IssuesAffected ignored corrupt index")
	vt := mustTracker(t, t.TempDir())
	for i := range maxTraceBindings + 2 {
		vt.BindTrace(fmt.Sprintf("%032x", i+1), fmt.Sprintf("%016x", i+1), VisitorAccount, uint64(i+1)<<54|1)
	}
	now, issueID := time.Now().UTC(), "feedface00000001"
	for _, tc := range []struct {
		idx  int
		want int64
	}{{1, 0}, {3, 1}, {maxTraceBindings + 2, 2}} {
		vt.ObserveTraceIssue(now, fmt.Sprintf("%032x", tc.idx), fmt.Sprintf("%016x", tc.idx), issueID)
		assert(t, vt.IssueAffected(issueID) == tc.want, "after idx %d: affected=%d want=%d", tc.idx, vt.IssueAffected(issueID), tc.want)
	}
	sharedTrace, isoIssue := strings.Repeat("a", 32), "dead000000000099"
	vt.BindTrace(sharedTrace, "1111111111111111", VisitorAccount, uint64(99)<<54|1)
	vt.ObserveTraceIssue(now, sharedTrace, "2222222222222222", isoIssue)
	assert(t, vt.IssueAffected(isoIssue) == 0, "sibling span inherited visitor")
	vt.ObserveTraceIssue(now, sharedTrace, "1111111111111111", "")
	vt.ObserveTraceIssue(now, sharedTrace, "1111111111111111", isoIssue)
	assert(t, vt.IssueAffected(isoIssue) == 0, "completed span binding not cleared")
}

func TestMidnightFlushPreservesOriginalMinuteAndOverlapBounds(t *testing.T) {
	dir, midnight, issueID := t.TempDir(), time.Date(2026, 6, 21, 0, 0, 0, 0, time.UTC), "cafe000000000001"
	w, vt := mustWriter(t, Config{Dir: dir}, func() time.Time { return midnight.Add(5 * time.Second) }, false), mustTracker(t, dir)
	vt.Observe(VisitorEvent{At: midnight.Add(-50 * time.Second), Kind: VisitorAccount, Hash1: uint64(1)<<54 | 1, Hash2: 11, Failed: true, IssueID: issueID})
	vt.Observe(VisitorEvent{At: midnight.Add(-10 * time.Second), Kind: VisitorAccount, Hash1: uint64(2)<<54 | 1, Hash2: 22, Failed: true, IssueID: issueID})
	noErr(t, w.FlushVisitors(vt, false))
	store := mustOpen(t, dir)
	for _, tc := range []struct {
		name     string
		from, to time.Time
		want     int64
	}{
		{"before midnight", midnight.Add(-24 * time.Hour), midnight, 2},
		{"following minute", midnight, midnight.Add(time.Minute), 0},
		{"partial lower", midnight.Add(-30 * time.Second), midnight, 2},
		{"partial upper", time.Time{}, midnight.Add(-30 * time.Second), 2},
	} {
		assert(t, must(store.IssueAffected(tc.from, tc.to, issueID, vt))(t) == tc.want, "%s", tc.name)
	}
}

func TestActiveNowIncludesOverlappingFirstMinute(t *testing.T) {
	dir := t.TempDir()
	at, queryTo := time.Date(2026, 6, 20, 12, 0, 50, 0, time.UTC), time.Date(2026, 6, 20, 12, 5, 30, 0, time.UTC)
	vt := mustTracker(t, dir)
	vt.Observe(VisitorEvent{At: at, Kind: VisitorAccount, Hash1: uint64(7)<<54 | 1, Hash2: 77})
	sum, _, err := mustOpen(t, dir).Visitors(queryTo.Add(-time.Hour), queryTo, time.Minute, vt)
	assert(t, err == nil && sum.ActiveNow == 1, "ActiveNow=(%d, %v)", sum.ActiveNow, err)
}

func TestVisitorFlushFailureRetainsMinutesAndRollupBounds(t *testing.T) {
	dir, t0 := t.TempDir(), time.Date(2026, 6, 20, 12, 0, 10, 0, time.UTC)
	vt := mustTracker(t, dir)
	vt.Observe(VisitorEvent{At: t0, Kind: VisitorAccount, Hash1: uint64(5)<<54 | 1, Hash2: 55})
	boom := errors.New("disk unavailable")
	assert(t, errors.Is(vt.Flush(t0.Add(2*time.Minute), false, func([]byte) error { return boom }), boom), "want boom")
	store := mustOpen(t, dir)
	sum, _, err := store.Visitors(t0.Add(-time.Minute), t0.Add(2*time.Minute), time.Minute, vt)
	assert(t, err == nil && sum.Accounts == 1 && sum.NewAccounts == 1, "after failed flush: %+v %v", sum, err)
	var written []byte
	noErr(t, vt.Flush(t0.Add(2*time.Minute), false, func(b []byte) error { written = append(written, b...); return nil }))
	assert(t, len(written) > 0, "retry Flush wrote nothing")
	r := NewRollup()
	r.ObserveStatus(t0, "GET /a", 599, time.Millisecond, true, false)
	r.ObserveStatus(t0, "GET /a", 600, time.Millisecond, true, false)
	st := must(store.StatsWithLive(StatsQuery{From: t0.Truncate(time.Minute), To: t0.Add(2 * time.Minute), Step: time.Minute}, r))(t)
	assert(t, st.Total.S5xx == 1, "S5xx = %d", st.Total.S5xx)
}

func TestVisitorBloomOnlyPersistsAfterWrite(t *testing.T) {
	dir, t0 := t.TempDir(), time.Date(2026, 6, 20, 23, 59, 10, 0, time.UTC)
	vt := mustTracker(t, dir)
	h1, h2 := vt.HashAccount("unflushed-user")
	assert(t, vt.Observe(VisitorEvent{At: t0, Kind: VisitorAccount, Hash1: h1, Hash2: h2}), "first should be new")
	noErr(t, vt.Flush(t0.Add(20*time.Second), false, func([]byte) error { return nil }))
	boom := errors.New("write failed")
	assert(t, errors.Is(vt.Flush(t0.Add(2*time.Minute), true, func([]byte) error { return boom }), boom), "want boom")
	noErr(t, vt.Close())
	vt2 := mustTracker(t, dir)
	h1b, h2b := vt2.HashAccount("unflushed-user")
	assert(t, vt2.Observe(VisitorEvent{At: t0.Add(5 * time.Minute), Kind: VisitorAccount, Hash1: h1b, Hash2: h2b}), "unflushed account marked returning")
}

func TestVisitorDelayedMidnightRetry(t *testing.T) {
	dir, t0 := t.TempDir(), time.Date(2026, 6, 20, 23, 59, 10, 0, time.UTC)
	now, issueID := t0, "1234567890abcdef"
	w, vt := mustWriter(t, Config{Dir: dir}, func() time.Time { return now }, false), mustTracker(t, dir)
	vt.Observe(VisitorEvent{At: t0, Kind: VisitorAccount, Hash1: uint64(3)<<54 | 1, Hash2: 31, Failed: true, IssueID: issueID})
	vt.Observe(VisitorEvent{At: t0.Add(30 * time.Second), Kind: VisitorAccount, Hash1: uint64(9)<<54 | 2, Hash2: 92, Failed: true, IssueID: issueID})
	boom := errors.New("write failed")
	assert(t, errors.Is(vt.Flush(t0.Add(2*time.Minute), false, func([]byte) error { return boom }), boom), "want boom")
	now = time.Date(2026, 6, 22, 3, 0, 0, 0, time.UTC)
	noErr(t, w.FlushVisitors(vt, false))
	store := mustOpen(t, dir)
	day1Min, day2Mid := time.Date(2026, 6, 20, 23, 59, 0, 0, time.UTC), time.Date(2026, 6, 21, 0, 0, 0, 0, time.UTC)
	sum, _, err := store.Visitors(day1Min, day2Mid, time.Minute, nil)
	assert(t, err == nil && sum.Accounts == 2 && sum.NewAccounts == 2 && sum.Affected == 2, "retry = %+v %v", sum, err)
	assert(t, must(store.IssueAffected(day1Min, day2Mid, issueID, nil))(t) == 2, "retry IssueAffected != 2")
}

func TestCollectorPreservesFailedStepCountPastOverflowLimit(t *testing.T) {
	var kept []Trace
	c := mustCollector(t, Config{Dir: t.TempDir(), SampleRate: 1}, func(tr Trace) error { kept = append(kept, tr); return nil })
	t0, traceID, rootID := time.Date(2026, 6, 20, 12, 0, 0, 0, time.UTC), strings.Repeat("a", 32), strings.Repeat("1", 16)
	const totalFailed = 577
	for i := range totalFailed {
		c.SpanEnded(SpanEnd{TraceID: traceID, Start: t0, Error: true, Err: "boom",
			Span: Span{SpanID: fmt.Sprintf("%016x", i+2), ParentID: rootID, Name: "db.query", Dur: time.Millisecond, Error: true}})
	}
	c.SpanEnded(SpanEnd{TraceID: traceID, Start: t0, Route: "GET /many-fail", Status: 500, Root: true, Error: true,
		Span: Span{SpanID: rootID, Name: "GET /many-fail", Dur: 10 * time.Millisecond, Error: true}})
	assert(t, len(kept) == 1 && kept[0].FailedSteps == totalFailed, "kept=%d FailedSteps=%d", len(kept), kept[0].FailedSteps)
}

func TestSeenBloomScalesPast100kAccounts(t *testing.T) {
	var b SeenBloom
	key := []byte("01234567890123456789012345678901")
	for i := range 100_000 {
		h1, h2 := hmacPair(key, "acct", fmt.Sprintf("acct-%d", i))
		b.TestAndAdd(h1, h2)
	}
	recounted := 0
	for i := range 100_000 {
		h1, h2 := hmacPair(key, "acct", fmt.Sprintf("acct-%d", i))
		if b.TestAndAdd(h1, h2) {
			recounted++
		}
	}
	assert(t, recounted == 0, "day-2 replay recounted %d", recounted)
	newCount := 0
	for i := 100_000; i < 200_000; i++ {
		h1, h2 := hmacPair(key, "acct", fmt.Sprintf("acct-%d", i))
		if b.TestAndAdd(h1, h2) {
			newCount++
		}
	}
	assert(t, newCount >= 90_000, "newCount = %d < 90000", newCount)
}

func TestSeenBloomPrevGenAndLoadRecount(t *testing.T) {
	var b SeenBloom
	key := []byte("01234567890123456789012345678901")
	sh1, sh2 := hmacPair(key, "acct", "sentinel-user")
	assert(t, b.TestAndAdd(sh1, sh2), "sentinel should start new")
	for i := 0; b.activeBits > 0 && i < 300_000; i++ {
		h1, h2 := hmacPair(key, "acct", fmt.Sprintf("fill-%d", i))
		b.TestAndAdd(h1, h2)
	}
	assert(t, b.activeBits == 0, "filter did not rotate")
	isNew, promoted := b.Touch(sh1, sh2)
	assert(t, !isNew && promoted, "sentinel in prev: %v %v", isNew, promoted)
	var nearlyFull, reloaded SeenBloom
	for i := 0; nearlyFull.activeBits < bloomRotateBits-200; i++ {
		h1, h2 := hmacPair(key, "acct", fmt.Sprintf("nf-%d", i))
		nearlyFull.TestAndAdd(h1, h2)
	}
	beforeBits := nearlyFull.activeBits
	reloaded.Load(nearlyFull.Bytes())
	assert(t, reloaded.activeBits == beforeBits, "reloaded activeBits = %d", reloaded.activeBits)
	rotated := false
	for i := range 5000 {
		h1, h2 := hmacPair(key, "acct", fmt.Sprintf("push-%d", i))
		reloaded.TestAndAdd(h1, h2)
		if reloaded.activeBits < beforeBits {
			rotated = true
			break
		}
	}
	assert(t, rotated, "reloaded SeenBloom did not rotate")
}

func TestSeenBloomPromotesRegularsAcrossRestart(t *testing.T) {
	dir, t0 := t.TempDir(), time.Date(2026, 6, 20, 10, 0, 0, 0, time.UTC)
	vt1 := mustTracker(t, dir)
	rh1, rh2 := vt1.HashAccount("regular-1")
	vt1.Observe(VisitorEvent{At: t0, Kind: VisitorAccount, Hash1: rh1, Hash2: rh2})
	noErr(t, vt1.Flush(t0.Add(time.Minute), true, func([]byte) error { return nil }))
	vt1.mu.Lock()
	vt1.seen.prev, vt1.seen.activeBits = vt1.seen.active, 0
	clear(vt1.seen.active[:])
	vt1.persistedSeen.prev, vt1.persistedSeen.activeBits, vt1.persistedDirty = vt1.persistedSeen.active, 0, true
	clear(vt1.persistedSeen.active[:])
	vt1.mu.Unlock()
	assert(t, !vt1.Observe(VisitorEvent{At: t0.Add(time.Minute), Kind: VisitorAccount, Hash1: rh1, Hash2: rh2}), "regular-1 counted new")
	noErr(t, vt1.Flush(t0.Add(2*time.Minute), true, func([]byte) error { return nil }))
	noErr(t, vt1.Close())
	vt2 := mustTracker(t, dir)
	vt2.mu.Lock()
	clear(vt2.seen.prev[:])
	vt2.mu.Unlock()
	rh1b, rh2b := vt2.HashAccount("regular-1")
	assert(t, !vt2.Observe(VisitorEvent{At: t0.Add(3 * time.Minute), Kind: VisitorAccount, Hash1: rh1b, Hash2: rh2b}), "regular-1 not promoted")
}

func TestVisitorTrackerRecoversBadKeyAndDeduplicatesDailyAnon(t *testing.T) {
	dir1 := t.TempDir()
	mustWriteFile(t, filepath.Join(dir1, visitorKeyFile), []byte("short"))
	vt1, warn1, err := NewVisitorTrackerRecover(dir1)
	assert(t, err == nil && vt1 != nil && warn1 != "", "short key recovery = (%v, %q, %v)", vt1, warn1, err)
	_ = vt1.Close()
	backups := must(filepath.Glob(filepath.Join(dir1, visitorKeyFile+".corrupt.*")))(t)
	assert(t, len(backups) == 1 && string(must(os.ReadFile(backups[0]))(t)) == "short", "backups = %v", backups)
	dir2 := t.TempDir()
	noErr(t, os.Mkdir(filepath.Join(dir2, visitorKeyFile), 0o700))
	vt2, warn2, err := NewVisitorTrackerRecover(dir2)
	assert(t, err == nil && vt2 != nil && strings.Contains(warn2, "unreadable"), "dir key recovery = (%v, %q, %v)", vt2, warn2, err)
	defer vt2.Close()
	now := time.Date(2026, 6, 20, 12, 0, 0, 0, time.UTC)
	h1, h2 := vt2.HashAnonymous(now, "198.51.100.7|Mozilla/5.0")
	for i := range 5 {
		vt2.Observe(VisitorEvent{At: now.Add(time.Duration(i) * time.Second), Kind: VisitorAnonymous, Hash1: h1, Hash2: h2, NewBrowser: true, Arrival: true})
	}
	sum, _, err := mustOpen(t, dir2).Visitors(now.Add(-time.Minute), now.Add(time.Minute), time.Minute, vt2)
	assert(t, err == nil && sum.Unique == 1 && sum.NewUsers == 1 && sum.Arrivals == 5, "anon = %+v %v", sum, err)
}

func TestTriageCapsOnEntriesAndLoadSize(t *testing.T) {
	dir1 := t.TempDir()
	var sb strings.Builder
	sb.WriteByte('{')
	for i := range maxTriageEntries + 1 {
		if i > 0 {
			sb.WriteByte(',')
		}
		fmt.Fprintf(&sb, `"%016x":{"status":"resolved","updated_at":"2026-06-20T00:00:00Z"}`, i+1)
	}
	sb.WriteByte('}')
	mustWriteFile(t, filepath.Join(dir1, triageFile), []byte(sb.String()))
	_, err := OpenTriage(dir1)
	assert(t, err != nil, "OpenTriage accepted > maxTriageEntries")
	dir2, prefix := t.TempDir(), `{"0123456789abcdef":{"status":"resolved","updated_at":"2026-06-20T00:00:00Z"}`
	mustWriteFile(t, filepath.Join(dir2, triageFile), []byte(prefix+strings.Repeat(" ", maxTriageBytes-len(prefix))+"}"))
	_, err = OpenTriage(dir2)
	assert(t, err != nil && strings.Contains(err.Error(), "size limit"), "oversized err = %v", err)
	rec, backup, err := OpenTriageRecover(dir2)
	assert(t, err != nil && rec != nil && backup != "", "recover = (%v, %q, %v)", rec, backup, err)
	_ = rec.Close()
}

func TestTriageSetEvictsOldestAtEntryCap(t *testing.T) {
	ts, now := mustTriage(t, t.TempDir()), time.Date(2026, 6, 20, 0, 0, 0, 0, time.UTC)
	ts.mu.Lock()
	for i := range maxTriageEntries {
		ts.items[fmt.Sprintf("%016x", i+1)] = IssueTriage{Status: IssueResolved, UpdatedAt: now.Add(-time.Duration(maxTriageEntries-i) * time.Second)}
	}
	ts.mu.Unlock()
	extraID := fmt.Sprintf("%016x", maxTriageEntries+1)
	noErr(t, ts.Set(extraID, IssueResolved, "", 0, now))
	ts.mu.RLock()
	gotLen := len(ts.items)
	_, oldestPresent := ts.items[fmt.Sprintf("%016x", 1)]
	_, extraPresent := ts.items[extraID]
	ts.mu.RUnlock()
	assert(t, gotLen == maxTriageEntries && !oldestPresent && extraPresent, "len=%d oldest=%v extra=%v", gotLen, oldestPresent, extraPresent)
}

func TestVisitorPendingFlushCappedOnRepeatedWriteErrors(t *testing.T) {
	var logBuf bytes.Buffer
	prevLog := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logBuf, nil)))
	t.Cleanup(func() { slog.SetDefault(prevLog) })
	vt, t0, boom := mustTracker(t, t.TempDir()), time.Date(2026, 6, 20, 0, 0, 10, 0, time.UTC), errors.New("io error")
	for i := range maxPendingVisitorMinutes + 30 {
		at := t0.Add(time.Duration(i) * time.Minute)
		vt.Observe(VisitorEvent{At: at, Kind: VisitorAccount, Hash1: uint64(i+1)<<54 | 1, Hash2: uint64(i + 1)})
		_ = vt.Flush(at.Add(time.Minute), false, func([]byte) error { return boom })
	}
	vt.mu.Lock()
	got := len(vt.pendingFlush)
	vt.mu.Unlock()
	assert(t, got <= maxPendingVisitorMinutes && strings.Contains(logBuf.String(), "visitor flush backlog cap reached") && strings.Contains(logBuf.String(), "dropped="), "pending=%d log=%q", got, logBuf.String())
}

func TestDecodeHLLRejectsImpossibleRegisterValues(t *testing.T) {
	dense := bytes.Repeat([]byte{255}, 1+hllM)
	dense[0] = 2
	sparse := func(idx uint16, rank byte) []byte {
		b := make([]byte, 4)
		b[0], b[3] = 1, rank
		binary.LittleEndian.PutUint16(b[1:], idx)
		return b
	}
	for name, raw := range map[string][]byte{
		"dense rank 255": dense, "sparse high rank": sparse(0, hllMaxRank+1),
		"sparse zero rank": sparse(0, 0), "sparse bad idx": sparse(hllM, 5),
	} {
		assert(t, DecodeHLL(base64.RawStdEncoding.EncodeToString(raw)) == nil, "%s decoded non-nil", name)
	}
}

func TestTriageRecoverGuardsTransientOpenErrAndPrunesBackups(t *testing.T) {
	dir1 := t.TempDir()
	path1, validJSON := filepath.Join(dir1, triageFile), `{"abcdef0123456789":{"status":"resolved"}}`
	mustWriteFile(t, path1, []byte(validJSON))
	ts1, backup1, err1 := openTriageRecoverWith(dir1, func(*os.Root) (map[string]IssueTriage, error) {
		return nil, fmt.Errorf("open: %w", syscall.EMFILE)
	})
	if ts1 != nil {
		_ = ts1.Close()
	}
	assert(t, errors.Is(err1, syscall.EMFILE) && backup1 == "" && string(must(os.ReadFile(path1))(t)) == validJSON, "EMFILE = %q %v", backup1, err1)
	dir2 := t.TempDir()
	path2 := filepath.Join(dir2, triageFile)
	for i := range maxTriageBackups + 3 {
		mustWriteFile(t, path2, []byte("{corrupt"))
		ts, backup, _ := OpenTriageRecover(dir2)
		if ts != nil {
			_ = ts.Close()
		}
		assert(t, backup != "", "iter %d empty backup", i)
		time.Sleep(time.Millisecond)
	}
	assert(t, len(must(filepath.Glob(filepath.Join(dir2, triageFile+".corrupt.*")))(t)) == maxTriageBackups, "backups count != %d", maxTriageBackups)
}

func TestVisitorTrackerPreservesUnreadableKey(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores chmod 0000")
	}
	dir := t.TempDir()
	vtOrig := mustTracker(t, dir)
	origH1, origH2 := vtOrig.HashAccount("alice")
	_ = vtOrig.Close()
	keyPath := filepath.Join(dir, visitorKeyFile)
	noErr(t, os.Chmod(keyPath, 0o000))
	t.Cleanup(func() { _ = os.Chmod(keyPath, 0o600) })
	vtUnreadable, warn, err := NewVisitorTrackerRecover(dir)
	assert(t, err == nil && vtUnreadable != nil && strings.Contains(warn, "unreadable"), "mode 0000 = (%v, %q, %v)", vtUnreadable, warn, err)
	_ = vtUnreadable.Close()
	noErr(t, os.Chmod(keyPath, 0o600))
	vtRestored, warnRestored, err := NewVisitorTrackerRecover(dir)
	assert(t, err == nil && warnRestored == "", "restored = (%q, %v)", warnRestored, err)
	gotH1, gotH2 := vtRestored.HashAccount("alice")
	_ = vtRestored.Close()
	assert(t, gotH1 == origH1 && gotH2 == origH2, "unreadable key overwritten")
}

func TestVisitorTrackerWritesKeyAtomically(t *testing.T) {
	dir := t.TempDir()
	noErr(t, os.Mkdir(filepath.Join(dir, visitorKeyFile+extTmp), 0o700))
	vt, warn, err := NewVisitorTrackerRecover(dir)
	assert(t, err == nil && vt != nil && warn != "", "blocked .tmp = (%v, %q, %v)", vt, warn, err)
	_ = vt.Close()
	_, err = os.Stat(filepath.Join(dir, visitorKeyFile))
	assert(t, errors.Is(err, os.ErrNotExist), "non-atomic write created key")
}

func TestDiskUsageExcludesAuxiliaryFiles(t *testing.T) {
	dir := t.TempDir()
	mustWriteFile(t, filepath.Join(dir, visitorKeyFile), make([]byte, 32))
	mustWriteFile(t, filepath.Join(dir, visitorBloomFile), make([]byte, 256<<10))
	mustWriteFile(t, filepath.Join(dir, triageFile), []byte(`{}`))
	w := must(NewWriter(Config{Dir: dir, MaxDiskBytes: 64 << 10}))(t)
	line := []byte(`{"time":"2026-06-20T12:00:00Z","level":"INFO","msg":"hi"}`)
	noErr(t, w.WriteLog(line))
	noErr(t, w.prune())
	noErr(t, w.WriteLog(line))
	_ = w.Close()
	used, _, _, _ := mustOpen(t, dir).DiskUsage()
	assert(t, used == int64(2*(len(line)+1)), "DiskUsage = %d", used)
}

func TestVisitorTrackerMidnightOutOfOrderDoesNotResetToday(t *testing.T) {
	vt := mustTracker(t, t.TempDir())
	day1, day2 := time.Date(2026, 6, 20, 23, 59, 55, 0, time.UTC), time.Date(2026, 6, 21, 0, 0, 5, 0, time.UTC)
	hA1, hA2 := vt.HashAnonymous(day1, "198.51.100.1|UA-A")
	hB1, hB2 := vt.HashAnonymous(day2, "198.51.100.2|UA-B")
	assert(t, vt.Observe(VisitorEvent{At: day2, Kind: VisitorAnonymous, Hash1: hB1, Hash2: hB2, NewBrowser: true}), "first day2 visit should be new")
	vt.Observe(VisitorEvent{At: day1, Kind: VisitorAnonymous, Hash1: hA1, Hash2: hA2, NewBrowser: true})
	hB1Again, hB2Again := vt.HashAnonymous(day2.Add(time.Second), "198.51.100.2|UA-B")
	assert(t, hB1Again == hB1 && hB2Again == hB2 && !vt.Observe(VisitorEvent{At: day2.Add(time.Second), Kind: VisitorAnonymous, Hash1: hB1Again, Hash2: hB2Again, NewBrowser: true}), "corrupted day2 state")
}

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) set(t time.Time) {
	c.mu.Lock()
	c.t = t
	c.mu.Unlock()
}

var day0 = time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC)

func noErr(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func must[T any](v T, err error) func(testing.TB) T {
	return func(t testing.TB) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

func assert(t testing.TB, ok bool, format string, args ...any) {
	t.Helper()
	if !ok {
		t.Fatalf(format, args...)
	}
}

func expect(t testing.TB, ok bool, format string, args ...any) {
	t.Helper()
	if !ok {
		t.Errorf(format, args...)
	}
}

func logLine(t time.Time, msg string) []byte {
	return []byte(`{"time":"` + t.UTC().Format(time.RFC3339Nano) + `","level":"INFO","msg":"` + msg + `"}`)
}

func mustWriteFile(t testing.TB, path string, data []byte) {
	t.Helper()
	noErr(t, os.WriteFile(path, data, 0o600))
}

func mustSeal(t testing.TB, dir, kind string, day time.Time) {
	t.Helper()
	noErr(t, SealDay(dir, kind, day))
}

func mustOpen(t testing.TB, dir string) *Store {
	t.Helper()
	s := must(Open(Config{Dir: dir}))(t)
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func mustWriter(t testing.TB, cfg Config, now func() time.Time, seal bool) *Writer {
	t.Helper()
	w := must(newWriter(cfg, now, seal))(t)
	t.Cleanup(func() { _ = w.Close() })
	return w
}

func mustCollector(t testing.TB, cfg Config, sink func(Trace) error) *Collector {
	t.Helper()
	if cfg.Dir == "" {
		cfg.Dir = "unused"
	}
	if sink == nil {
		sink = func(Trace) error { return nil }
	}
	return must(NewCollector(cfg, sink))(t)
}

func dayFiles(t *testing.T, dir string) []string {
	t.Helper()
	paths := must(filepath.Glob(filepath.Join(dir, "*.jsonl")))(t)
	for i := range paths {
		paths[i] = filepath.Base(paths[i])
	}
	slices.Sort(paths)
	return paths
}

func names(t *testing.T, dir string) []string {
	t.Helper()
	entries := must(os.ReadDir(dir))(t)
	out := make([]string, len(entries))
	for i, e := range entries {
		out[i] = e.Name()
	}
	return out
}

func seed(t *testing.T, dir string, day time.Time, size int) {
	t.Helper()
	for _, kind := range []string{KindLogs, KindTraces} {
		mustWriteFile(t, filepath.Join(dir, FileName(kind, day)), make([]byte, size))
	}
}

func writeKindDay(t *testing.T, dir, kind string, day time.Time, lines [][]byte) {
	t.Helper()
	var b []byte
	for _, l := range lines {
		b = append(append(b, l...), '\n')
	}
	mustWriteFile(t, filepath.Join(dir, FileName(kind, day)), b)
}

func writeLogDay(t *testing.T, dir string, day time.Time, n int) {
	t.Helper()
	lines := make([][]byte, n)
	for i := range n {
		lines[i] = logLine(day.Add(time.Duration(i)*time.Second), "line")
	}
	writeKindDay(t, dir, KindLogs, day, lines)
}

func dayOfLines(t *testing.T, dir string, day time.Time, n int) (logs, traces []byte) {
	t.Helper()
	pad := strings.Repeat("x", 180)
	for i := range n {
		at := day.Add(time.Duration(i) * time.Second)
		logs = append(logs, fmt.Sprintf(`{"time":%q,"level":"INFO","msg":"line-%05d","pad":%q}`+"\n", at.Format(time.RFC3339Nano), i, pad)...)
		traces = AppendTrace(traces, Trace{Time: at, TraceID: fmt.Sprintf("%016x%016x", i*7919+1, i), Route: "GET /r", Status: 200,
			Dur: time.Duration(i%900) * time.Millisecond, Spans: []Span{{SpanID: "01", Name: "root", Attrs: []Attr{{Key: "pad", Value: pad}}}}})
	}
	mustWriteFile(t, filepath.Join(dir, FileName(KindLogs, day)), logs)
	mustWriteFile(t, filepath.Join(dir, FileName(KindTraces, day)), traces)
	return logs, traces
}

func gunzipAll(t *testing.T, path string) []byte {
	t.Helper()
	f := must(os.Open(path))(t)
	defer f.Close()
	return must(io.ReadAll(must(gzip.NewReader(f))(t)))(t)
}

func readIndexBytes(t *testing.T, path string) (*sealedIndex, error) {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return readIndex(f)
}

func assertOwnerOnly(t *testing.T, path string) {
	t.Helper()
	info := must(os.Stat(path))(t)
	assert(t, runtime.GOOS == "windows" || info.Mode().Perm()&0o077 == 0, "%s mode %v: want owner-only", filepath.Base(path), info.Mode())
}

func TestWriterWritesDayFilesTheStoreReads(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "telemetry")
	ck := &clock{t: day0.Add(23*time.Hour + 59*time.Minute)}
	w := mustWriter(t, Config{Dir: dir}, ck.now, false)
	id := strings.Repeat("ab", 16)
	noErr(t, w.WriteLog(logLine(ck.now(), "before midnight")))
	ck.set(day0.Add(24*time.Hour + time.Second))
	noErr(t, w.WriteLog(logLine(ck.now(), "after midnight")))
	noErr(t, w.WriteTrace(Trace{Time: ck.now(), TraceID: id, Route: "GET /x", Status: 200, Dur: time.Millisecond,
		Spans: []Span{{SpanID: "0000000000000001", Name: "HTTP GET /x", Dur: time.Millisecond}}}))
	wantFiles := []string{"logs-20261110.jsonl", "logs-20261111.jsonl", "traces-20261111.jsonl"}
	assert(t, slices.Equal(dayFiles(t, dir), wantFiles), "files %v, want %v", dayFiles(t, dir), wantFiles)
	assertOwnerOnly(t, dir)
	assertOwnerOnly(t, filepath.Join(dir, "logs-20261110.jsonl"))
	s := mustOpen(t, dir)
	tail := must(s.TailLogs(10, slog.LevelDebug))(t)
	assert(t, len(tail) == 2 && strings.Contains(string(tail[0].Line), "before midnight") && strings.Contains(string(tail[1].Line), "after midnight"), "tail = %v", tail)
	line, ok, err := s.TraceByID(id)
	assert(t, err == nil && ok && json.Valid(line), "TraceByID: %s, %v, %v", line, ok, err)
	st := w.Stats()
	assert(t, st.LogLines == 2 && st.Traces == 1 && st.Dropped == 0 && st.LogBytes > 0 && st.TraceBytes == int64(len(line))+1, "stats %+v", st)
	noErr(t, w.Close())
	assert(t, errors.Is(w.WriteLog(logLine(ck.now(), "late")), ErrClosed), "write after Close did not return ErrClosed")
}

func TestWriterRemovesFilesPastRetention(t *testing.T) {
	dir := t.TempDir()
	for d := range 5 {
		seed(t, dir, day0.Add(time.Duration(d)*24*time.Hour), 10)
	}
	other := filepath.Join(dir, "notes.txt")
	mustWriteFile(t, other, []byte("x"))
	w := mustWriter(t, Config{Dir: dir, Retention: 48 * time.Hour}, (&clock{t: day0.Add(4*24*time.Hour + 12*time.Hour)}).now, false)
	want := []string{"logs-20261112.jsonl", "logs-20261113.jsonl", "logs-20261114.jsonl",
		"traces-20261112.jsonl", "traces-20261113.jsonl", "traces-20261114.jsonl"}
	assert(t, slices.Equal(dayFiles(t, dir), want), "files %v, want %v", dayFiles(t, dir), want)
	_, err := os.Stat(other)
	noErr(t, err)
	assert(t, w.Stats().FilesRemoved == 4, "FilesRemoved = %d, want 4", w.Stats().FilesRemoved)
}

func TestWriterHoldsTheDiskCap(t *testing.T) {
	dir := t.TempDir()
	for d := range 3 {
		seed(t, dir, day0.Add(time.Duration(d)*24*time.Hour), 1000)
	}
	ck := &clock{t: day0.Add(3*24*time.Hour + time.Hour)}
	w := mustWriter(t, Config{Dir: dir, MaxDiskBytes: 4500}, ck.now, false)
	got := dayFiles(t, dir)
	assert(t, len(got) == 4 && got[0] == "logs-20261111.jsonl", "after open: %v", got)
	big := logLine(ck.now(), strings.Repeat("x", 1<<20))
	var refused int
	for range 40 {
		if err := w.WriteLog(slices.Clone(big)); errors.Is(err, ErrDiskFull) {
			refused++
		} else {
			noErr(t, err)
		}
	}
	assert(t, slices.Equal(dayFiles(t, dir), []string{"logs-20261113.jsonl"}), "files %v", dayFiles(t, dir))
	info := must(os.Stat(filepath.Join(dir, "logs-20261113.jsonl")))(t)
	assert(t, refused > 0 && info.Size() <= 4500+pruneEvery+int64(len(big)), "refused=%d size=%d", refused, info.Size())
	assert(t, w.Stats().Dropped == int64(refused), "Dropped=%d refused=%d", w.Stats().Dropped, refused)
	ck.set(day0.Add(4*24*time.Hour + time.Minute))
	for i := range 2 {
		noErr(t, w.WriteLog(logLine(ck.now(), fmt.Sprint("new day ", i))))
	}
	assert(t, slices.Equal(dayFiles(t, dir), []string{"logs-20261114.jsonl"}), "files %v", dayFiles(t, dir))
}

type collectorCase struct {
	name                             string
	cfg                              Config
	id                               string
	dur                              time.Duration
	fails, keep, rootFails, stray, q bool
}

func checkCollectorCase(t *testing.T, start time.Time, tc collectorCase) {
	t.Helper()
	var got []Trace
	c := mustCollector(t, tc.cfg, func(tr Trace) error { got = append(got, tr); return nil })
	c.SpanEnded(SpanEnd{TraceID: tc.id, Start: start.Add(2 * time.Millisecond), Error: tc.fails,
		Span: Span{SpanID: "000000000000000c", ParentID: "000000000000000a", Name: "db.query", Dur: time.Millisecond}})
	c.SpanEnded(SpanEnd{TraceID: tc.id, Start: start, Root: true, Route: "GET /x", Status: 200,
		Error: tc.rootFails, Stray: tc.stray, Quiet: tc.q,
		Span: Span{SpanID: "000000000000000a", Name: "HTTP GET /x", Dur: tc.dur}})
	st := c.Stats()
	if (len(got) == 1) != tc.keep || st.Kept+st.SampledOut != 1 || (st.Kept == 1) != tc.keep || st.OpenTraces != 0 || st.BufferedBytes != 0 {
		t.Errorf("%s: wrote %d traces, stats %+v", tc.name, len(got), st)
		return
	}
	if !tc.keep {
		return
	}
	tr, wantFailSteps := got[0], 0
	if tc.fails {
		wantFailSteps = 1
	}
	expect(t, tr.TraceID == tc.id && tr.Route == "GET /x" && tr.Status == 200 && tr.Dur == tc.dur && tr.Error == tc.rootFails &&
		tr.FailedSteps == wantFailSteps && tr.Time.Equal(start.Add(tc.dur)) && len(tr.Spans) == 2 &&
		tr.Spans[0].Name == "HTTP GET /x" && tr.Spans[0].Offset == 0 && tr.Spans[1].Offset == 2*time.Millisecond &&
		tr.Spans[0].Error == tc.rootFails && tr.Spans[1].Error == tc.fails, "%s: trace %+v", tc.name, tr)
}

func TestCollectorKeepsErrorsSlowAndTheSampledShare(t *testing.T) {
	start, low, high := day0.Add(time.Hour), "00"+strings.Repeat("1", 30), "ff"+strings.Repeat("1", 30)
	for _, tc := range []collectorCase{
		{name: "ordinary, rate 1", cfg: Config{SampleRate: 1}, id: high, dur: time.Millisecond, keep: true},
		{name: "ordinary, keep none", cfg: Config{KeepNoOrdinary: true}, id: low, dur: time.Millisecond},
		{name: "ordinary, in sampled share", cfg: Config{SampleRate: 0.01}, id: low, dur: time.Millisecond, keep: true},
		{name: "ordinary, outside share", cfg: Config{SampleRate: 0.01}, id: high, dur: time.Millisecond},
		{name: "slow", cfg: Config{KeepNoOrdinary: true, SlowThreshold: time.Second}, id: high, dur: time.Second, keep: true},
		{name: "just under slow", cfg: Config{KeepNoOrdinary: true, SlowThreshold: time.Second}, id: high, dur: time.Second - 1},
		{name: "step failed, whole did not", cfg: Config{KeepNoOrdinary: true}, id: high, dur: time.Millisecond, fails: true},
		{name: "step failed, sampled in", cfg: Config{SampleRate: 1}, id: high, dur: time.Millisecond, fails: true, keep: true},
		{name: "stray call, sampled in", cfg: Config{SampleRate: 1}, id: low, dur: time.Millisecond, stray: true},
		{name: "stray call failed", cfg: Config{SampleRate: 1}, id: low, dur: time.Millisecond, rootFails: true, stray: true},
		{name: "stray call slow", cfg: Config{KeepNoOrdinary: true, SlowThreshold: time.Second}, id: high, dur: time.Second, keep: true, stray: true},
		{name: "quiet request", cfg: Config{SampleRate: 1}, id: low, dur: time.Millisecond, q: true},
		{name: "quiet request failed", cfg: Config{KeepNoOrdinary: true}, id: high, dur: time.Millisecond, keep: true, rootFails: true, q: true},
		{name: "whole failed", cfg: Config{KeepNoOrdinary: true}, id: high, dur: time.Millisecond, keep: true, rootFails: true},
	} {
		checkCollectorCase(t, start, tc)
	}
}

func TestCollectorBufferIsBounded(t *testing.T) {
	ck, written := &clock{t: day0}, 0
	c := mustCollector(t, Config{MaxMemoryBytes: 64 << 10, SampleRate: 1}, func(Trace) error { written++; return nil })
	c.now = ck.now
	span := func(i int, root bool) SpanEnd {
		return SpanEnd{TraceID: fmt.Sprintf("%032x", i), Start: day0, Root: root,
			Span: Span{SpanID: "000000000000000a", Name: "work", Attrs: []Attr{{"k", strings.Repeat("v", 5000)}}}}
	}
	for i := range 2000 {
		c.SpanEnded(span(i, false))
		assert(t, c.Stats().BufferedBytes <= 64<<10, "after %d spans buffer=%d > 64 KiB", i+1, c.Stats().BufferedBytes)
	}
	st := c.Stats()
	assert(t, st.Dropped > 0 && st.OpenTraces > 0 && int64(st.OpenTraces)+st.Dropped == 2000, "stats %+v", st)
	assert(t, st.BufferedBytes/int64(st.OpenTraces) <= maxAttrValue+512, "per trace = %d", st.BufferedBytes/int64(st.OpenTraces))
	c.SpanEnded(span(1999, true))
	assert(t, written == 1, "newest waiting trace not written")
	ck.set(day0.Add(maxOpenAge))
	c.SpanEnded(span(5000, true))
	assert(t, c.Stats().OpenTraces == 0 && c.Stats().BufferedBytes == 0, "stale buffered: %+v", c.Stats())
}

func TestCollectorCapsSpansPerTrace(t *testing.T) {
	var got Trace
	c := mustCollector(t, Config{SampleRate: 1}, func(tr Trace) error { got = tr; return nil })
	id := strings.Repeat("1", 32)
	for range maxSpansPerTrace + 10 {
		c.SpanEnded(SpanEnd{TraceID: id, Start: day0, Span: Span{Name: "child"}})
	}
	c.SpanEnded(SpanEnd{TraceID: id, Start: day0, Root: true, Span: Span{Name: "root"}})
	assert(t, len(got.Spans) == maxSpansPerTrace+1 && got.Spans[0].Name == "root" && c.Stats().SpansDropped == 10, "spans=%d dropped=%d", len(got.Spans), c.Stats().SpansDropped)
	assert(t, len(AppendTrace(nil, got)) <= maxLine, "full trace exceeds maxLine")
}

func verifyTrimmedTrace(t *testing.T, s *Store, id string, wantSpans int, wantAttrs bool) {
	t.Helper()
	line, ok, err := s.TraceByID(id)
	if err != nil || !ok {
		t.Errorf("%s: not found (ok %v, err %v)", id[:4], ok, err)
		return
	}
	expect(t, len(line) <= maxLine, "%s: line %d bytes", id[:4], len(line))
	tr := must(ParseTrace(line))(t)
	expect(t, len(tr.Spans) == wantSpans && (len(tr.Spans[0].Attrs) > 0) == wantAttrs, "%s: spans=%d attrs=%v", id[:4], len(tr.Spans), len(tr.Spans[0].Attrs) > 0)
}

func TestOversizedTraceIsTrimmedToWhatAReaderReturns(t *testing.T) {
	dir, now := t.TempDir(), time.Date(2026, 11, 12, 10, 0, 0, 0, time.UTC)
	w := mustWriter(t, Config{Dir: dir}, func() time.Time { return now }, false)
	big := Trace{Time: now, TraceID: strings.Repeat("a", 32), Route: "GET /report", Status: 500, Error: true, Dur: time.Second}
	for i := range 400 {
		big.Spans = append(big.Spans, Span{SpanID: "s" + strings.Repeat("0", 8), Name: "SELECT", Dur: time.Millisecond, Offset: time.Duration(i) * time.Millisecond,
			Attrs: []Attr{{"db.statement", strings.Repeat("x", 1000)}, {"a", strings.Repeat("y", 1000)}, {"b", strings.Repeat("z", 1000)}}})
	}
	wide := Trace{Time: now, TraceID: strings.Repeat("b", 32), Route: "GET /wide", Status: 200, Dur: time.Second}
	for range 500 {
		wide.Spans = append(wide.Spans, Span{SpanID: strings.Repeat("9", 4000), Name: "step", Dur: time.Millisecond})
	}
	small := Trace{Time: now, TraceID: strings.Repeat("c", 32), Route: "GET /", Status: 200, Dur: time.Millisecond,
		Spans: []Span{{SpanID: "s1", Name: "x", Dur: time.Millisecond, Attrs: []Attr{{"k", "v"}}}}}
	for _, tr := range []Trace{big, wide, small} {
		noErr(t, w.WriteTrace(tr))
	}
	expect(t, len(big.Spans) == 400 && len(big.Spans[0].Attrs) == 3 && len(wide.Spans) == 500, "caller spans mutated")
	expect(t, w.Stats().Trimmed == 2, "Trimmed = %d, want 2", w.Stats().Trimmed)
	s := mustOpen(t, dir)
	verifyTrimmedTrace(t, s, big.TraceID, 400, false)
	verifyTrimmedTrace(t, s, wide.TraceID, 250, false)
	verifyTrimmedTrace(t, s, small.TraceID, 1, true)
	listed := must(s.Traces(TraceQuery{Failed: true}, 10))(t)
	expect(t, len(listed) == 1 && listed[0].TraceID == big.TraceID, "failed list = %v", listed)
}

func TestLateWriteDoesNotReopenAFinishedDay(t *testing.T) {
	dir := t.TempDir()
	ck := &clock{t: time.Date(2026, 11, 13, 23, 59, 0, 0, time.UTC)}
	w := mustWriter(t, Config{Dir: dir}, ck.now, false)
	write := func(at time.Time, msg string) { ck.set(at); noErr(t, w.WriteLog(logLine(at, msg))) }
	write(ck.now(), "before")
	write(time.Date(2026, 11, 14, 0, 0, 1, 0, time.UTC), "after")
	write(time.Date(2026, 11, 13, 23, 59, 59, 999e6, time.UTC), "straggler")
	read := func(day int) string {
		b, _ := os.ReadFile(filepath.Join(dir, FileName(KindLogs, time.Date(2026, 11, day, 0, 0, 0, 0, time.UTC))))
		return string(b)
	}
	expect(t, !strings.Contains(read(13), "straggler") && strings.Contains(read(13), "before"), "day 13: %s", read(13))
	expect(t, strings.Contains(read(14), "straggler") && strings.Contains(read(14), "after"), "day 14: %s", read(14))
}

func checkDayWritersClosed(t *testing.T, w *Writer, msg string) {
	t.Helper()
	for _, d := range []*dayFileWriter{&w.logs, &w.traces, &w.stats, &w.host} {
		d.mu.Lock()
		open := d.f != nil
		d.mu.Unlock()
		assert(t, !open, "%s: %s", d.kind, msg)
	}
}

func runCloseRaceWorker(t *testing.T, w *Writer, ck *clock, start <-chan struct{}, flipDay bool) {
	<-start
	for i := range 50 {
		if i == 10 && flipDay {
			ck.set(time.Date(2026, 11, 14, 0, 0, 1, 0, time.UTC))
		}
		if err := w.WriteLog([]byte(`{"time":"2026-11-13T23:59:59Z","msg":"x"}`)); err != nil && !errors.Is(err, ErrClosed) {
			t.Errorf("write: %v", err)
		}
	}
}

func runCloseRaceOnce(t *testing.T) {
	t.Helper()
	ck := &clock{t: time.Date(2026, 11, 13, 23, 59, 59, 0, time.UTC)}
	w := must(newWriter(Config{Dir: t.TempDir()}, ck.now, true))(t)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for g := range 4 {
		wg.Add(1)
		go func() { defer wg.Done(); runCloseRaceWorker(t, w, ck, start, g == 0) }()
	}
	close(start)
	noErr(t, w.Close())
	checkDayWritersClosed(t, w, "day file still open after Close")
	wg.Wait()
	checkDayWritersClosed(t, w, "write after Close reopened day file")
	assert(t, errors.Is(w.WriteLog([]byte(`{"time":"2026-11-14T00:00:02Z"}`)), ErrClosed), "write after Close not ErrClosed")
}

func TestCloseAgainstWritesInFlight(t *testing.T) {
	for range 300 {
		runCloseRaceOnce(t)
	}
}

func TestRefusedStatsAreKept(t *testing.T) {
	dir := t.TempDir()
	ck := &clock{t: time.Date(2026, 11, 13, 10, 0, 30, 0, time.UTC)}
	logPath := filepath.Join(dir, FileName(KindLogs, ck.now()))
	mustWriteFile(t, logPath, bytes.Repeat([]byte("x"), 4096))
	w := mustWriter(t, Config{Dir: dir, MaxDiskBytes: 1024}, ck.now, false)
	assert(t, w.full.Load(), "directory is not over cap")
	r := NewRollup()
	r.Observe(ck.now().Add(-2*time.Minute), "GET /a", time.Millisecond, false, false)
	assert(t, errors.Is(w.FlushStats(r, false), ErrDiskFull) && len(r.cells) == 1, "FlushStats full: cells=%d", len(r.cells))
	noErr(t, os.Remove(logPath))
	ck.set(ck.now().Add(61 * time.Second))
	noErr(t, w.FlushStats(r, false))
	stats, _ := os.ReadFile(filepath.Join(dir, FileName(KindStats, ck.now())))
	expect(t, len(r.cells) == 0 && bytes.Contains(stats, []byte(`"route":"GET /a"`)), "kept minute not written: %s", stats)
	w.full.Store(true)
	w.lastPrune.Store(ck.now().Unix())
	r.Observe(ck.now().Add(-90*time.Minute), "GET /old", time.Millisecond, false, false)
	r.Observe(ck.now().Add(-5*time.Minute), "GET /recent", time.Millisecond, false, false)
	before := w.Stats().Dropped
	expect(t, errors.Is(w.FlushStats(r, false), ErrDiskFull) && len(r.cells) == 1 && w.Stats().Dropped == before+1, "after hour full: cells=%d dropped=%d", len(r.cells), w.Stats().Dropped-before)
	noErr(t, w.Close())
	expect(t, errors.Is(w.FlushStats(r, true), ErrClosed) && len(r.cells) == 1, "FlushStats closed")
}

func TestFilesBeingPackedDoNotCountTowardTheCap(t *testing.T) {
	dir, now := t.TempDir(), time.Date(2026, 11, 14, 10, 0, 0, 0, time.UTC)
	plain := filepath.Join(dir, FileName(KindLogs, now.Add(-24*time.Hour)))
	mustWriteFile(t, plain, bytes.Repeat([]byte("x"), 3000))
	mustWriteFile(t, strings.TrimSuffix(plain, extPlain)+extData+extTmp, bytes.Repeat([]byte("y"), 3000))
	w := mustWriter(t, Config{Dir: dir, MaxDiskBytes: 4000}, func() time.Time { return now }, false)
	_, err := os.Stat(plain)
	expect(t, err == nil && !w.full.Load(), "stat=%v full=%v", err, w.full.Load())
}

func TestCloseWaitsForAPassThatIsStarting(t *testing.T) {
	w := mustWriter(t, Config{Dir: t.TempDir()}, time.Now, true)
	w.bg.Wait()
	w.bgMu.Lock()
	closed := make(chan error, 1)
	go func() { closed <- w.Close() }()
	select {
	case <-closed:
		t.Fatal("Close returned while pass held bgMu")
	case <-time.After(100 * time.Millisecond):
	}
	w.bgMu.Unlock()
	select {
	case err := <-closed:
		noErr(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("Close never returned")
	}
}

func traceIDsFromQuery(t *testing.T, s *Store, q TraceQuery, limit int) []string {
	t.Helper()
	got := must(s.Traces(q, limit))(t)
	out := make([]string, len(got))
	for i, g := range got {
		out[i] = g.TraceID
	}
	return out
}

func TestWindowEndKeepsTheNewestLongLines(t *testing.T) {
	dir, base := t.TempDir(), time.Date(2026, 11, 12, 1, 0, 0, 0, time.UTC)
	now := base
	w := mustWriter(t, Config{Dir: dir}, func() time.Time { return now }, false)
	id := func(i int) string { return fmt.Sprintf("%032x", i) }
	for i := range 3000 {
		now = base.Add(time.Duration(i) * time.Second)
		noErr(t, w.WriteTrace(Trace{Time: now, TraceID: id(i), Route: "GET /small", Status: 200, Dur: time.Millisecond,
			Spans: []Span{{SpanID: "s", Name: "x", Dur: time.Millisecond}}}))
	}
	longSpans := make([]Span, 500)
	for j := range longSpans {
		longSpans[j] = Span{SpanID: "s", Name: strings.Repeat("n", 200), Dur: time.Millisecond, Attrs: []Attr{{"q", strings.Repeat("v", 200)}}}
	}
	var want []string
	for i := 3000; i < 3006; i++ {
		now = base.Add(time.Duration(i) * time.Second)
		noErr(t, w.WriteTrace(Trace{Time: now, TraceID: id(i), Route: "GET /long", Status: 200, Dur: time.Second, Spans: longSpans}))
		want = append([]string{id(i)}, want...)
	}
	noErr(t, w.Close())
	s := mustOpen(t, dir)
	expect(t, slices.Equal(traceIDsFromQuery(t, s, TraceQuery{To: now.Add(10 * time.Second)}, 6), want), "window ending after newest")
	expect(t, slices.Equal(traceIDsFromQuery(t, s, TraceQuery{From: base.Add(3000 * time.Second), To: now.Add(10 * time.Second), OldestFirst: true}, 6), want), "oldest-first window")
	got := traceIDsFromQuery(t, s, TraceQuery{To: base.Add(2990 * time.Second)}, 6)
	expect(t, len(got) == 6 && got[0] == id(2990), "window ending at 2990 = %v", got)
}

func TestQuerySurvivesADayPackedOrRemovedUnderIt(t *testing.T) {
	dir := t.TempDir()
	writeLogDay(t, dir, day0, 5)
	s := mustOpen(t, dir)
	count := func(d dayRef, sealed bool) (int, error) {
		n := 0
		each := func([]byte) bool { n++; return true }
		if sealed {
			err := s.scanSealed(d, false, time.Time{}, time.Time{}, true, each)
			return n, err
		}
		err := s.scanPlain(d, time.Time{}, time.Time{}, true, each)
		return n, err
	}
	mustSeal(t, dir, KindLogs, day0)
	stale := dayRef{base: dayBase(KindLogs, day0), day: day0}
	_, err := count(stale, false)
	assert(t, errors.Is(err, errDayMoved), "moved plain day = %v", err)
	assert(t, len(must(s.TailLogs(10, -100))(t)) == 5, "packed day line count != 5")
	for _, ext := range []string{extData, extIndex} {
		noErr(t, os.Remove(filepath.Join(dir, stale.base+ext)))
	}
	_, err = count(stale, true)
	assert(t, errors.Is(err, os.ErrNotExist), "removed sealed day = %v", err)
}

func TestScanPassesOverWhatItsListingLost(t *testing.T) {
	dir := t.TempDir()
	writeLogDay(t, dir, day0, 3)
	writeLogDay(t, dir, day0.Add(24*time.Hour), 4)
	s := mustOpen(t, dir)
	scanWithHook := func(hook func()) int {
		n, first := 0, true
		noErr(t, s.scan(KindLogs, time.Time{}, time.Time{}, true, false, func([]byte) bool {
			if first {
				first = false
				hook()
			}
			n++
			return true
		}))
		return n
	}
	expect(t, scanWithHook(func() { mustSeal(t, dir, KindLogs, day0) }) == 7, "scan during seal != 7")
	expect(t, scanWithHook(func() {
		base := dayBase(KindLogs, day0)
		_ = os.Remove(filepath.Join(dir, base+extData))
		_ = os.Remove(filepath.Join(dir, base+extIndex))
	}) == 4, "scan during remove != 4")
}

func TestDayPackedDuringItsListingIsListed(t *testing.T) {
	dir := t.TempDir()
	missed := []time.Time{day0, day0.Add(24 * time.Hour)}
	for _, day := range missed {
		dayOfLines(t, dir, day, 20)
	}
	calls := 0
	list := func() ([]fs.DirEntry, error) {
		day := missed[calls]
		calls++
		if err := SealDay(dir, KindTraces, day); err != nil {
			return nil, err
		}
		entries, err := os.ReadDir(dir)
		return slices.DeleteFunc(entries, func(e fs.DirEntry) bool { return strings.HasPrefix(e.Name(), dayBase(KindTraces, day)) }), err
	}
	assert(t, len(must(listDays(list, KindTraces, time.Time{}, time.Time{}))(t)) == 2, "want 2 days")
}

func TestTraceByIDPassesOverWhatItsListingLost(t *testing.T) {
	dir := t.TempDir()
	dayOfLines(t, dir, day0, 20)
	s := mustOpen(t, dir)
	id := fmt.Sprintf("%016x%016x", 7*7919+1, 7)
	needle := must(traceNeedle(id))(t)
	listed := must(s.days(KindTraces, time.Time{}, time.Time{}))(t)
	assert(t, len(listed) == 1 && !listed[0].sealed, "want 1 plain day: %+v", listed)
	mustSeal(t, dir, KindTraces, day0)
	assert(t, bytes.Contains(must(s.traceInDay(listed[0], id, needle))(t), needle), "packed since listing missed trace")
	listed = must(s.days(KindTraces, time.Time{}, time.Time{}))(t)
	assert(t, len(listed) == 1 && listed[0].sealed, "want 1 sealed day: %+v", listed)
	for _, ext := range []string{extData, extHeads, extIndex} {
		noErr(t, os.Remove(filepath.Join(dir, listed[0].base+ext)))
	}
	assert(t, must(s.traceInDay(listed[0], id, needle))(t) == nil, "removed day returned data")
}

func TestDamagedBlockIsNotServed(t *testing.T) {
	dir := t.TempDir()
	writeLogDay(t, dir, day0, 50)
	mustSeal(t, dir, KindLogs, day0)
	s := mustOpen(t, dir)
	assert(t, len(must(s.TailLogs(100, -100))(t)) == 50, "setup tail != 50")
	name := filepath.Join(dir, dayBase(KindLogs, day0)+extData)
	b := must(os.ReadFile(name))(t)
	b[len(b)-8] ^= 0xff
	mustWriteFile(t, name, b)
	_, err := s.TailLogs(100, -100)
	expect(t, err != nil, "corrupt block served without error")
}

func TestQuantileSurvivesAnyCount(t *testing.T) {
	for _, n := range []int64{1, 9e8, 4e12, 1 << 50} {
		h := [statBuckets]int64{len(statBounds) - 1: n}
		for _, pct := range []int64{50, 95} {
			got := quantile(&h, pct)
			expect(t, got >= statBounds[len(statBounds)-2] && got <= statBounds[len(statBounds)-1], "p%d of %d = %v", pct, n, got)
		}
	}
	huge := [statBuckets]int64{0: 1 << 61, 1: 1 << 50}
	expect(t, quantile(&huge, 95) == 0, "overflow quantile != 0")
	one := [statBuckets]int64{3: 1}
	expect(t, quantile(&one, 50) == (statBounds[2]+statBounds[3])/2, "one request quantile = %v", quantile(&one, 50))
}

func TestDiskRuleResolvesAtAnyLine(t *testing.T) {
	now := time.Unix(1700000000, 0)
	for atLeast, resolveAt := range map[int]int{90: 85, 6: 1, 5: 4, 3: 2, 1: 0} {
		a := mustAlerts(t, AlertRule{Name: "disk", Kind: AlertDisk, AtLeast: atLeast})
		a.SetDisk(atLeast)
		ev := a.Check(now)
		assert(t, len(ev) == 1 && ev[0].Firing, "%d%% did not fire: %v", atLeast, ev)
		a.SetDisk(resolveAt + 1)
		expect(t, len(a.Check(now)) == 0, "%d%% fired/resolved above resolve line %d%%", atLeast, resolveAt)
		a.SetDisk(resolveAt)
		ev = a.Check(now)
		expect(t, len(ev) == 1 && !ev[0].Firing, "%d%% did not resolve at %d%%: %v", atLeast, resolveAt, ev)
	}
}

func checkSeenOnce(t *testing.T, what string, total int, seen []string) {
	t.Helper()
	expect(t, len(seen) == total, "%s: %d rows, want %d", what, len(seen), total)
	count := map[string]int{}
	for _, v := range seen {
		count[v]++
	}
	for i := range total {
		expect(t, count[fmt.Sprintf("%032x", i)] == 1, "%s: row %d listed %d times", what, i, count[fmt.Sprintf("%032x", i)])
	}
}

func walkTracePagesOlder(t *testing.T, s *Store, total, size int) []string {
	var seen []string
	for to := (time.Time{}); len(seen) < total+1; {
		page := must(s.Traces(TraceQuery{To: to}, size))(t)
		if len(page) == 0 {
			break
		}
		for i, tr := range page {
			assert(t, i == 0 || !tr.Time.After(page[i-1].Time), "page not newest first")
			seen = append(seen, tr.TraceID)
		}
		to = page[len(page)-1].Time.Add(-time.Nanosecond)
	}
	return seen
}

func walkTracePagesNewer(t *testing.T, s *Store, base time.Time, total, size int) []string {
	var seen []string
	for from := base.Add(-time.Second); len(seen) < total+1; {
		page := must(s.Traces(TraceQuery{From: from, OldestFirst: true}, size))(t)
		if len(page) == 0 {
			break
		}
		for _, tr := range page {
			seen = append(seen, tr.TraceID)
		}
		from = page[0].Time.Add(time.Nanosecond)
	}
	return seen
}

func walkLogPagesOlder(t *testing.T, s *Store, total, size int) []string {
	var seen []string
	for to := (time.Time{}); len(seen) < total+1; {
		page := must(s.Logs(LogQuery{To: to, MinLevel: -100}, size))(t)
		if len(page) == 0 {
			break
		}
		for _, e := range page {
			msg, _ := stringField(e.Line, `"msg":`)
			seen = append(seen, msg)
		}
		to = page[len(page)-1].Time.Add(-time.Nanosecond)
	}
	return seen
}

func TestPagingListsOutOfOrderRowsOnce(t *testing.T) {
	dir, base := t.TempDir(), time.Date(2026, 11, 12, 10, 0, 0, 0, time.UTC)
	const total = 60
	order := make([]int, total)
	for i := range order {
		order[i] = i
	}
	for n, i := 0, 4; i+2 < total; n, i = n+1, i+6 {
		if n%2 == 0 {
			order[i], order[i+1], order[i+2] = order[i+2], order[i], order[i+1]
		} else {
			order[i], order[i+1], order[i+2] = order[i+1], order[i+2], order[i]
		}
	}
	var traces, logs []byte
	for _, i := range order {
		at, id := base.Add(time.Duration(i)*time.Second), fmt.Sprintf("%032x", i)
		traces = AppendTrace(traces, Trace{Time: at, TraceID: id, Route: "GET /a", Status: 200, Dur: time.Millisecond,
			Spans: []Span{{SpanID: "s", Name: "x", Dur: time.Millisecond}}})
		logs = append(append(logs, logLine(at, id)...), '\n')
	}
	mustWriteFile(t, filepath.Join(dir, FileName(KindTraces, base)), traces)
	mustWriteFile(t, filepath.Join(dir, FileName(KindLogs, base)), logs)
	s := mustOpen(t, dir)
	for _, size := range []int{6, 5, 1} {
		checkSeenOnce(t, "traces, walking older", total, walkTracePagesOlder(t, s, total, size))
		checkSeenOnce(t, "traces, walking newer", total, walkTracePagesNewer(t, s, base, total, size))
		checkSeenOnce(t, "logs, walking older", total, walkLogPagesOlder(t, s, total, size))
	}
}

func TestStrayCallCountsTowardNoAlert(t *testing.T) {
	c := mustCollector(t, Config{SampleRate: 1}, nil)
	a := mustAlerts(t, AlertRule{Name: "fails", Kind: AlertFailed, AtLeast: 1}, AlertRule{Name: "slow", Kind: AlertSlow, AtLeast: 1})
	c.WatchAlerts(a)
	c.SpanEnded(SpanEnd{TraceID: strings.Repeat("e", 32), Start: day0, Root: true, Stray: true, Error: true,
		Span: Span{SpanID: "01", Name: "SELECT version()", Dur: time.Minute}})
	assert(t, len(a.Check(day0.Add(time.Minute))) == 0, "stray call fired alert")
}

func TestLoggedErrorsAreHeldToTheBufferCap(t *testing.T) {
	c := mustCollector(t, Config{MaxMemoryBytes: 64 << 10}, nil)
	for i := range 2000 {
		c.NoteError(fmt.Sprintf("%032x", i), strings.Repeat("e", 150), "")
		assert(t, c.Stats().BufferedBytes <= 64<<10, "buffer over 64 KiB at %d", i+1)
	}
	assert(t, c.Stats().Dropped > 0, "nothing dropped: %+v", c.Stats())
}

func TestSpanIsCutToItsLimits(t *testing.T) {
	var got Trace
	c := mustCollector(t, Config{SampleRate: 1}, func(tr Trace) error { got = tr; return nil })
	attrs := make([]Attr, maxAttrsPerSpan+8)
	for i := range attrs {
		attrs[i] = Attr{Key: fmt.Sprintf("k%d", i), Value: "v"}
	}
	c.SpanEnded(SpanEnd{TraceID: strings.Repeat("f", 32), Start: day0, Root: true,
		Span: Span{SpanID: "01", Name: strings.Repeat("n", 3*maxSpanName), Attrs: attrs}})
	assert(t, len(got.Spans) == 1 && len(got.Spans[0].Attrs) == maxAttrsPerSpan && len(got.Spans[0].Name) == maxSpanName, "span not cut")
}

func TestSinkRunsOutsideTheLock(t *testing.T) {
	var c *Collector
	c = mustCollector(t, Config{SampleRate: 1}, func(Trace) error { _ = c.Stats(); return nil })
	done := make(chan struct{})
	go func() {
		c.SpanEnded(SpanEnd{TraceID: strings.Repeat("d", 32), Start: day0, Root: true, Span: Span{SpanID: "01", Name: "root"}})
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("SpanEnded deadlocked on sink calling Stats")
	}
}

func TestIssueAttributionNormalizesLongMetadataAndBoundsChildErr(t *testing.T) {
	var emitted Trace
	c := mustCollector(t, Config{SampleRate: 1, MaxMemoryBytes: 64 << 10}, func(tr Trace) error { emitted = tr; return nil })
	var gotIssueID string
	c.WatchIssues(func(_ time.Time, _, _, issueID string) { gotIssueID = issueID })
	tid1 := strings.Repeat("a", 32)
	childEnd := SpanEnd{TraceID: tid1, Start: day0, Error: true, Err: strings.Repeat("z", 2048),
		Span: Span{SpanID: "02", ParentID: "01", Name: "child", Dur: time.Millisecond}}
	c.SpanEnded(childEnd)
	assert(t, c.Stats().BufferedBytes == spanCost(trimSpan(childEnd))+int64(maxErrLen), "buffered=%d", c.Stats().BufferedBytes)
	c.SpanEnded(SpanEnd{TraceID: tid1, Start: day0, Root: true, Route: "GET /child", Status: 500, Error: true,
		Span: Span{SpanID: "01", Name: "GET /child", Dur: 2 * time.Millisecond}})
	assert(t, c.Stats().BufferedBytes == 0 && len(emitted.Err) == maxErrLen, "buffered=%d errLen=%d", c.Stats().BufferedBytes, len(emitted.Err))
	for i, tc := range []struct{ name, route, err string }{
		{"long-route", "GET /" + strings.Repeat("r", maxRouteLen+20), "short_err"},
		{"long-err", "GET /short", strings.Repeat("e", maxErrLen+20)},
	} {
		gotIssueID = ""
		c.SpanEnded(SpanEnd{TraceID: fmt.Sprintf("%032x", i+2), Start: day0, Root: true, Route: tc.route, Status: 500, Error: true, Err: tc.err,
			Span: Span{SpanID: "01", Name: tc.route, Dur: time.Millisecond}})
		sum, ok := summary(AppendTrace(nil, emitted))
		assert(t, ok && gotIssueID == IssueID(sum), "%s: ok=%v got=%q want=%q", tc.name, ok, gotIssueID, IssueID(sum))
	}
}

func TestWindowedReadKeepsLinesNearItsEdge(t *testing.T) {
	dir, lines := t.TempDir(), make([][]byte, 2000)
	for i := range lines {
		lines[i] = logLine(day0.Add(time.Duration(i)*10*time.Millisecond), fmt.Sprintf("n%04d", i))
	}
	writeKindDay(t, dir, KindLogs, day0, lines)
	assert(t, len(must(mustOpen(t, dir).Logs(LogQuery{From: day0.Add(960 * 10 * time.Millisecond), MinLevel: slog.LevelDebug}, 1<<20))(t)) == 1040, "want 1040 lines")
}

func TestResumedSearchMovesOn(t *testing.T) {
	dir, lines := t.TempDir(), make([][]byte, 6000)
	for i := range lines {
		lines[i] = logLine(day0.Add(time.Duration(i)*time.Millisecond), "quiet")
	}
	writeKindDay(t, dir, KindLogs, day0, lines)
	s, q := mustOpen(t, dir), LogQuery{Text: "absent"}
	_, first, err := s.LogsWithin(q, 10, time.Nanosecond)
	assert(t, err == nil && !first.IsZero(), "first search did not stop: %v, %v", first, err)
	q.To = first
	_, second, err := s.LogsWithin(q, 10, time.Nanosecond)
	assert(t, err == nil && !second.IsZero() && second.Before(first.Add(-time.Duration(budgetEvery-1)*time.Millisecond)), "resumed at %v stopped at %v (%v)", first, second, err)
}

func TestParseTraceSortsAttributesByKey(t *testing.T) {
	var attrs []Attr
	for _, k := range []string{"m", "c", "x", "a", "q", "e", "z", "b", "k", "h"} {
		attrs = append(attrs, Attr{Key: k, Value: k})
	}
	tr := must(ParseTrace(AppendTrace(nil, Trace{Time: day0, TraceID: strings.Repeat("a", 32), Spans: []Span{{SpanID: "01", Attrs: attrs}}})))(t)
	keys := make([]string, len(tr.Spans[0].Attrs))
	for i, a := range tr.Spans[0].Attrs {
		keys[i] = a.Key
	}
	assert(t, slices.IsSorted(keys) && len(keys) == len(attrs), "attributes = %v", keys)
}

func TestIndexBlockOutOfRangeIsPassedOver(t *testing.T) {
	dir := t.TempDir()
	dayOfLines(t, dir, day0, 50)
	mustSeal(t, dir, KindTraces, day0)
	path := filepath.Join(dir, dayBase(KindTraces, day0)+extIndex)
	b, idx := must(os.ReadFile(path))(t), must(readIndexBytes(t, path))(t)
	for i := range idx.ids {
		binary.LittleEndian.PutUint32(b[idx.idsOff+int64(i)*idRecSize+8:], 9999)
	}
	binary.LittleEndian.PutUint32(b[len(b)-4:], crc32.ChecksumIEEE(b[:len(b)-4]))
	mustWriteFile(t, path, b)
	_, ok, err := mustOpen(t, dir).TraceByID(fmt.Sprintf("%016x%016x", 7*7919+1, 7))
	assert(t, !ok && err == nil, "out-of-range block: ok=%v err=%v", ok, err)
}

func TestSearchFindsAWordSlogLeftUnescaped(t *testing.T) {
	var buf bytes.Buffer
	slog.New(slog.NewJSONHandler(&buf, nil)).Info("café <b> & co")
	assert(t, wordMatcher("café <b>")(buf.Bytes()) && wordMatcher(`"café <b> &"`)(buf.Bytes()), "no match in %s", buf.Bytes())
}

func TestBackwardReadSkipsAnOverlongLine(t *testing.T) {
	dir := t.TempDir()
	long := []byte(`{"time":"` + day0.Add(time.Second).Format(time.RFC3339Nano) + `","level":"INFO","msg":"` + strings.Repeat("x", maxLine+maxLine/2) + `"}`)
	writeKindDay(t, dir, KindLogs, day0, [][]byte{logLine(day0, "before"), long, logLine(day0.Add(2*time.Second), "after")})
	got := must(mustOpen(t, dir).TailLogs(10, slog.LevelDebug))(t)
	assert(t, len(got) == 2 && bytes.Contains(got[0].Line, []byte("before")) && bytes.Contains(got[1].Line, []byte("after")), "tail = %d lines", len(got))
}

func TestIssueExampleIsTheLatestFailure(t *testing.T) {
	dir := t.TempDir()
	newer := Trace{Time: day0.Add(time.Second), TraceID: strings.Repeat("b", 32), Route: "GET /a", Status: 500, Error: true, Err: "timeout after 2s"}
	older := Trace{Time: day0, TraceID: strings.Repeat("a", 32), Route: "GET /a", Status: 500, Error: true, Err: "timeout after 1s"}
	writeKindDay(t, dir, KindTraces, day0, [][]byte{bytes.TrimSuffix(AppendTrace(nil, newer), []byte{'\n'}), bytes.TrimSuffix(AppendTrace(nil, older), []byte{'\n'})})
	issues, _, err := mustOpen(t, dir).Issues(time.Time{}, time.Time{}, 10)
	assert(t, err == nil && len(issues) == 1, "%d issues, %v", len(issues), err)
	is := issues[0]
	assert(t, is.LastTraceID == newer.TraceID && is.Example == newer.Err && is.Last.Equal(newer.Time) && is.First.Equal(older.Time) && is.Count == 2, "issue %+v", is)
}

func TestStatsBoundRoutesInAWindow(t *testing.T) {
	dir, lines := t.TempDir(), make([][]byte, maxStatsRoutes+50)
	for i := range lines {
		at := day0.Add(time.Duration(i/maxStatRoutes) * time.Minute)
		lines[i] = bytes.TrimSuffix(appendStat(nil, at, fmt.Sprintf("GET /r%d", i), false, &statCell{n: 1, h: [statBuckets]int64{1}}), []byte{'\n'})
	}
	writeKindDay(t, dir, KindStats, day0, lines)
	got := must(mustOpen(t, dir).Stats(StatsQuery{From: day0, To: day0.Add(time.Hour), Step: time.Hour}))(t)
	assert(t, len(got.Routes) == maxStatsRoutes+1 && got.Total.N == maxStatsRoutes+50, "routes=%d total=%d", len(got.Routes), got.Total.N)
	for _, r := range got.Routes {
		assert(t, r.Route != OtherRoute || r.N == 50, "%s holds %d, want 50", OtherRoute, r.N)
	}
}

func TestStatsBucketCountStopsGrowing(t *testing.T) {
	dir := t.TempDir()
	writeKindDay(t, dir, KindStats, day0, [][]byte{[]byte(`{"time":"` + day0.Format(time.RFC3339) + `","route":"GET /a","n":1,"failed":0,"slow":0,"sum_us":1,"h":[0,0,0,99999999999999999999]}`)})
	got := must(mustOpen(t, dir).Stats(StatsQuery{From: day0, To: day0.Add(time.Hour), Step: time.Hour}))(t)
	assert(t, got.Total.P50 > statBounds[2] && got.Total.P50 <= statBounds[3], "p50=%v", got.Total.P50)
}

func TestRollupCountsANegativeDurationAsNone(t *testing.T) {
	r, dir := NewRollup(), t.TempDir()
	r.Observe(day0, "GET /a", -5*time.Second, false, false)
	mustWriteFile(t, filepath.Join(dir, FileName(KindStats, day0)), r.Take(day0.Add(time.Hour), true))
	got := must(mustOpen(t, dir).Stats(StatsQuery{From: day0, To: day0.Add(time.Hour), Step: time.Hour}))(t)
	assert(t, got.Total.N == 1 && got.Total.Mean == 0, "total %+v", got.Total)
}

func TestTimeProbeTakesNoFragmentForALine(t *testing.T) {
	first := `{"time":"2026-11-10T00:00:00Z","msg":"a","x":`
	file := first + `{"time":"2026-11-10T09:00:00Z"}}` + "\n" + `{"time":"2026-11-10T01:00:00Z","msg":"b"}` + "\n"
	start, at, ok, err := firstTimedLine(strings.NewReader(file), int64(len(first)), int64(len(file)))
	assert(t, err == nil && ok && start == int64(strings.Index(file, "\n")+1) && at.Hour() == 1, "probe %d %v (%v, %v)", start, at, ok, err)
}

func TestWriterRefusesAPlantedSymlink(t *testing.T) {
	dir, outside := t.TempDir(), filepath.Join(t.TempDir(), "target")
	mustWriteFile(t, outside, nil)
	if err := os.Symlink(outside, filepath.Join(dir, FileName(KindLogs, day0))); err != nil {
		t.Skip(err)
	}
	w := mustWriter(t, Config{Dir: dir}, func() time.Time { return day0 }, false)
	assert(t, w.WriteLog(logLine(day0, "escape")) != nil, "write through symlink succeeded")
	b, _ := os.ReadFile(outside)
	assert(t, len(b) == 0, "outside holds %q", b)
}

func TestSearchFindsWhatTheScreenShows(t *testing.T) {
	line := []byte(`{"time":"2026-11-14T01:00:00Z","level":"INFO","msg":"http.request","method":"GET","path":"/search","status":200,"dur_ms":52,"note":"Mailbox busy, say \"later\""}`)
	for text, want := range map[string]bool{
		"": true, "GET /search → 200": true, "get /SEARCH": true, "dur_ms=52": true, "dur_ms=53": false,
		"GET /orders": false, "busy mailbox": true, `"busy mailbox"`: false, `"mailbox BUSY"`: true,
		`say "later"`: true, `"`: true, "status": true, "   ": true, "ünï": false, "search\x00": false,
	} {
		expect(t, wordMatcher(text)(line) == want, "wordMatcher(%q) != %v", text, want)
	}
	has := wordMatcher("mailbox")
	expect(t, has(line) && !has([]byte(`{"msg":"x"}`)), "scratch buffer leaked match")
}

func TestLogsSkipPathsStopAtAPathSegment(t *testing.T) {
	dir := t.TempDir()
	w := must(NewWriter(Config{Dir: dir}))(t)
	at := time.Now().UTC().Truncate(time.Second)
	for i, path := range []string{"/healthz", "/healthz/db", "/healthz2", "/assets/app.js", "/assets", "/assets2/app.js"} {
		noErr(t, w.WriteLog([]byte(`{"time":"`+at.Add(time.Duration(i)*time.Millisecond).Format(time.RFC3339Nano)+`","level":"INFO","msg":"http.request","path":"`+path+`"}`)))
	}
	noErr(t, w.Close())
	got := must(mustOpen(t, dir).Logs(LogQuery{MinLevel: slog.LevelDebug, SkipPaths: []string{"/healthz", "/assets/"}}, 100))(t)
	paths := make([]string, len(got))
	for i, e := range got {
		var line struct{ Path string }
		noErr(t, json.Unmarshal(e.Line, &line))
		paths[i] = line.Path
	}
	slices.Sort(paths)
	want := []string{"/assets", "/assets2/app.js", "/healthz2"}
	assert(t, slices.Equal(paths, want), "paths = %v, want %v", paths, want)
}

func TestTraceSummaryStaysInsideItsHead(t *testing.T) {
	for name, fill := range map[string]string{
		"control": "\x01", "quote": `"`, "backslash": `\`, "separator": " ", "wide": "日", "del": "\x7f", "bad utf-8": "\xff", "plain": "a",
	} {
		long := strings.Repeat(fill, 400)
		line := AppendTrace(nil, Trace{Time: time.Unix(1700000000, 0), TraceID: strings.Repeat("a", 32),
			Route: "GET /" + long, Path: "/" + long, Err: "boom " + long,
			Status: 500, Dur: 2 * time.Second, Error: true, FailedSteps: 3,
			Spans: []Span{{SpanID: "s", Name: "x", Dur: time.Second, Error: true}}})
		expect(t, utf8.Valid(line) && !bytes.ContainsAny(line[:len(line)-1], "\x00\x01\x7f\n"), "%s: bad UTF-8", name)
		at := bytes.Index(line, []byte(`,"spans":[`))
		expect(t, at >= 0 && at < traceHead, "%s: summary ends at %d >= %d", name, at, traceHead)
		sum, ok := summary(line)
		expect(t, ok && sum.Status == 500 && sum.Error && sum.Dur == 2*time.Second && sum.FailedSteps == 3 && strings.HasPrefix(sum.Err, "boom"), "%s: summary %+v", name, sum)
		full, err := ParseTrace(line)
		expect(t, err == nil && full.Status == 500, "%s: parse err=%v", name, err)
	}
}

func TestSummaryText(t *testing.T) {
	for _, c := range []struct {
		in    string
		limit int
		want  string
	}{
		{"GET /orders/{id}", 256, "GET /orders/{id}"}, {"abcdef", 4, "abcd"}, {"日本語", 7, "日本"},
		{`a"b"c`, 5, `a"b`}, {`\\\`, 4, `\\`}, {"a\x00b\tc\nd\x7fe", 10, "abcde"},
		{"a\xffb", 10, "ab"}, {"x y", 6, "x"}, {"x y", 8, "x y"}, {"", 10, ""}, {"abc", 0, ""},
	} {
		expect(t, summaryText(c.in, c.limit) == c.want, "summaryText(%q, %d) = %q, want %q", c.in, c.limit, summaryText(c.in, c.limit), c.want)
	}
}

func daysLeft(t *testing.T, sizes ...int64) int {
	t.Helper()
	dir, now := t.TempDir(), time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	for i, size := range sizes {
		name := filepath.Join(dir, "logs-"+now.AddDate(0, 0, i-len(sizes)).Format("20060102")+".jsonl")
		mustWriteFile(t, name, nil)
		noErr(t, os.Truncate(name, size))
	}
	mustWriter(t, Config{Dir: dir}, func() time.Time { return now }, false)
	return len(must(filepath.Glob(filepath.Join(dir, "logs-*")))(t))
}

func TestDefaultRetentionIs14Days(t *testing.T) {
	expect(t, daysLeft(t, make([]int64, 20)...) == 14, "want 14 past days kept")
}

func TestDefaultDiskCapIs5GiB(t *testing.T) {
	expect(t, daysLeft(t, 1<<30, 4<<30) == 2, "want 2 days for 5 GiB")
	expect(t, daysLeft(t, 1<<30, 4<<30+1) == 1, "want 1 day for 5 GiB+1")
}

func TestDefaultSampleRateIs5Percent(t *testing.T) {
	c := mustCollector(t, Config{}, nil)
	for i := range uint64(10_000) {
		c.SpanEnded(SpanEnd{TraceID: fmt.Sprintf("%016x%016x", (2*i+1)*(math.MaxUint64/20_000), i), Start: time.Now(), Root: true, Span: Span{SpanID: "01", Name: "GET /", Dur: time.Millisecond}})
	}
	expect(t, c.Stats().Kept == 500, "kept = %d, want 500", c.Stats().Kept)
}

func TestDefaultMemoryCapIs32MiB(t *testing.T) {
	c := mustCollector(t, Config{}, nil)
	var most int64
	for i := 0; c.Stats().Dropped == 0 && i < 1_000_000; i++ {
		c.NoteError(fmt.Sprintf("%032x", i), strings.Repeat("e", 150), "")
		most = max(most, c.Stats().BufferedBytes)
	}
	expect(t, most <= 32<<20 && most >= 32<<20-1024, "peak buffered = %d, want ~32 MiB", most)
}

func TestVisitorFlushRetryMergesMinutesAndDropForgetsThem(t *testing.T) {
	vt := mustTracker(t, t.TempDir())
	at := time.Date(2026, 11, 13, 9, 0, 30, 0, time.UTC)
	later, diskFull := at.Add(2*time.Minute), errors.New("disk full")
	observe := func(from, to int) {
		for i := from; i < to; i++ {
			h1, h2 := hmacPair([]byte("01234567890123456789012345678901"), "acct", fmt.Sprintf("user-%d", i))
			vt.Observe(VisitorEvent{At: at, Kind: VisitorAccount, Hash1: h1, Hash2: h2, Failed: true, IssueID: "issue-1"})
		}
	}
	failing := func([]byte) error { return diskFull }
	observe(0, 10)
	assert(t, errors.Is(vt.Flush(later, false, failing), diskFull), "a failed write must surface its error")
	observe(10, 1100)
	assert(t, errors.Is(vt.Flush(later, false, failing), diskFull), "a second failed write must surface its error")
	observe(1100, 1105)
	var wrote []byte
	noErr(t, vt.Flush(later, false, func(p []byte) error { wrote = append(wrote, p...); return nil }))
	var line struct {
		Time    time.Time `json:"time"`
		Acct    string    `json:"acct"`
		Aff     string    `json:"aff"`
		NewAcct int64     `json:"new_acct"`
	}
	noErr(t, json.Unmarshal(wrote, &line))
	assert(t, bytes.Count(wrote, []byte("\n")) == 1 && line.Time.Equal(at.Truncate(time.Minute)), "three stagings of one minute wrote %q", wrote)
	for name, got := range map[string]int64{"accounts": DecodeHLL(line.Acct).Count(), "affected": DecodeHLL(line.Aff).Count(), "new accounts": line.NewAcct, "issue-1": vt.IssueAffected("issue-1")} {
		assert(t, math.Abs(float64(got-1105)) <= 60, "%s = %d after the merge, want about 1105", name, got)
	}
	noErr(t, vt.Flush(later, true, func(p []byte) error { return fmt.Errorf("wrote %q again", p) }))

	observe(2000, 2003)
	assert(t, errors.Is(vt.Flush(later, false, failing), diskFull), "a failed write must surface its error")
	vt.Observe(VisitorEvent{At: at.Add(time.Minute), Kind: VisitorService, Hash1: 7})
	assert(t, vt.Drop(at.Add(-time.Hour)) == 0, "Drop removed minutes newer than its cutoff")
	assert(t, vt.Drop(later) == 2, "Drop must forget the pending minute and the live one")
	noErr(t, vt.Flush(later, true, func(p []byte) error { return fmt.Errorf("wrote dropped minutes %q", p) }))
	var none *VisitorTracker
	assert(t, none.Drop(later) == 0 && none.Flush(later, true, failing) == nil, "a nil tracker must drop and flush nothing")
}

func TestSeenBloomMergeReportsChangesAndRotates(t *testing.T) {
	var a, b SeenBloom
	b.TestAndAdd(11, 13)
	assert(t, a.Merge(&b) && !a.Merge(&b), "the first merge must report a change and a repeat must not")
	assert(t, !a.TestAndAdd(11, 13), "the merged filter lost the other filter's entry")
	var nilBloom *SeenBloom
	assert(t, !a.Merge(nil) && !nilBloom.Merge(&b), "merging with a nil filter changed something")
	var full, into SeenBloom
	for i := range full.active {
		full.active[i] = 0xff
	}
	assert(t, into.Merge(&full) && into.activeBits == 0 && into.prev == full.active, "a merge past the rotation threshold must move the active generation to prev")
}
