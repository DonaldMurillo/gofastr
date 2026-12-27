package telemetry

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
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
