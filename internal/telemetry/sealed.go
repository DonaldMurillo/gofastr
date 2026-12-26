package telemetry

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"slices"
	"sort"
	"strconv"
	"time"
)

const (
	extPlain = ".jsonl"
	extData  = ".jsonl.gz"
	extHeads = ".heads.gz"
	extIndex = ".idx"
	extTmp   = ".tmp"

	blockRaw    = 1 << 20
	maxBlockRaw = blockRaw + maxLine + 1
)

var indexMagic = [8]byte{'G', 'F', 'T', 'I', 'D', 'X', '1', '\n'}

type blockRef struct {
	off         uint64
	clen, rlen  uint32
	first, last int64
}

const (
	blockRefSize = 8 + 4 + 4 + 8 + 8
	idRecSize    = 8 + 4
)

type sealedIndex struct {
	data, heads []blockRef
	idsOff      int64
	ids         int
}

func (r blockRef) put(b []byte) {
	binary.LittleEndian.PutUint64(b[0:], r.off)
	binary.LittleEndian.PutUint32(b[8:], r.clen)
	binary.LittleEndian.PutUint32(b[12:], r.rlen)
	binary.LittleEndian.PutUint64(b[16:], uint64(r.first))
	binary.LittleEndian.PutUint64(b[24:], uint64(r.last))
}

func getBlockRef(b []byte) blockRef {
	return blockRef{
		off:   binary.LittleEndian.Uint64(b[0:]),
		clen:  binary.LittleEndian.Uint32(b[8:]),
		rlen:  binary.LittleEndian.Uint32(b[12:]),
		first: int64(binary.LittleEndian.Uint64(b[16:])),
		last:  int64(binary.LittleEndian.Uint64(b[24:])),
	}
}

type idRec struct {
	prefix uint64
	block  uint32
}

func encodeIndex(data, heads []blockRef, ids []idRec) []byte {
	sort.Slice(ids, func(i, j int) bool {
		return (func(a, b idRec) int {
			if a.prefix != b.prefix {
				if a.prefix < b.prefix {
					return -1
				}
				return 1
			}
			return int(a.block) - int(b.block)
		})(ids[i], ids[j]) < 0
	})
	out := make([]byte, 0, 8+2*4+(len(data)+len(heads))*blockRefSize+4+len(ids)*idRecSize+4)
	out = append(out, indexMagic[:]...)
	for _, table := range [][]blockRef{data, heads} {
		out = binary.LittleEndian.AppendUint32(out, uint32(len(table)))
		for _, r := range table {
			var b [blockRefSize]byte
			r.put(b[:])
			out = append(out, b[:]...)
		}
	}
	out = binary.LittleEndian.AppendUint32(out, uint32(len(ids)))
	for _, id := range ids {
		out = binary.LittleEndian.AppendUint64(out, id.prefix)
		out = binary.LittleEndian.AppendUint32(out, id.block)
	}
	return binary.LittleEndian.AppendUint32(out, crc32.ChecksumIEEE(out))
}

var errBadIndex = errors.New("telemetry: index file is damaged")

func readIndex(f *os.File) (*sealedIndex, error) {
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	size := info.Size()
	rd := bufio.NewReaderSize(io.NewSectionReader(f, 0, size), 64<<10)
	var magic [8]byte
	if _, err := io.ReadFull(rd, magic[:]); err != nil || magic != indexMagic {
		return nil, errBadIndex
	}
	pos := int64(8)
	idx := &sealedIndex{}
	for _, table := range []*[]blockRef{&idx.data, &idx.heads} {
		var n [4]byte
		if _, err := io.ReadFull(rd, n[:]); err != nil {
			return nil, errBadIndex
		}
		count := int64(binary.LittleEndian.Uint32(n[:]))
		pos += 4
		if count > (size-pos)/blockRefSize {
			return nil, errBadIndex
		}
		*table = make([]blockRef, count)
		for i := range *table {
			var b [blockRefSize]byte
			if _, err := io.ReadFull(rd, b[:]); err != nil {
				return nil, errBadIndex
			}
			(*table)[i] = getBlockRef(b[:])
		}
		pos += count * blockRefSize
	}
	var n [4]byte
	if _, err := io.ReadFull(rd, n[:]); err != nil {
		return nil, errBadIndex
	}
	idx.ids = int(binary.LittleEndian.Uint32(n[:]))
	idx.idsOff = pos + 4
	if idx.idsOff+int64(idx.ids)*idRecSize+4 != size {
		return nil, errBadIndex
	}
	return idx, nil
}

func (idx *sealedIndex) blocksFor(f *os.File, prefix uint64) ([]uint32, error) {
	rec := func(i int) (idRec, error) {
		var b [idRecSize]byte
		if _, err := f.ReadAt(b[:], idx.idsOff+int64(i)*idRecSize); err != nil {
			return idRec{}, err
		}
		return idRec{binary.LittleEndian.Uint64(b[0:]), binary.LittleEndian.Uint32(b[8:])}, nil
	}
	lo, hi := 0, idx.ids
	for lo < hi {
		mid := lo + (hi-lo)/2
		r, err := rec(mid)
		if err != nil {
			return nil, err
		}
		if r.prefix < prefix {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	var blocks []uint32
	for i := lo; i < idx.ids; i++ {
		r, err := rec(i)
		if err != nil {
			return nil, err
		}
		if r.prefix != prefix {
			break
		}
		if int(r.block) < len(idx.data) && !slices.Contains(blocks, r.block) {
			blocks = append(blocks, r.block)
		}
	}
	return blocks, nil
}

type blockReader struct {
	src *bufio.Reader
	zr  *gzip.Reader
	buf []byte
}

func (b *blockReader) read(f io.ReaderAt, r blockRef) ([]byte, error) {
	if r.rlen > maxBlockRaw {
		return nil, errBadIndex
	}
	section := io.NewSectionReader(f, int64(r.off), int64(r.clen))
	if b.src == nil {
		b.src = bufio.NewReaderSize(section, 64<<10)
	} else {
		b.src.Reset(section)
	}
	var err error
	if b.zr == nil {
		b.zr, err = gzip.NewReader(b.src)
	} else {
		err = b.zr.Reset(b.src)
	}
	if err != nil {
		return nil, fmt.Errorf("telemetry: block: %w", err)
	}
	b.zr.Multistream(false)
	if cap(b.buf) < int(r.rlen) {
		b.buf = make([]byte, r.rlen)
	}
	b.buf = b.buf[:r.rlen]
	if _, err := io.ReadFull(b.zr, b.buf); err != nil {
		return nil, fmt.Errorf("telemetry: block: %w", err)
	}
	var past [1]byte
	if n, err := b.zr.Read(past[:]); n != 0 || err != io.EOF {
		if err == nil || err == io.EOF {
			err = errors.New("longer than its index says")
		}
		return nil, fmt.Errorf("telemetry: block: %w", err)
	}
	return b.buf, nil
}

type blockWriter struct {
	f      *os.File
	zw     *gzip.Writer
	raw    bytes.Buffer
	packed bytes.Buffer
	table  []blockRef
	off    uint64
	first  int64
	last   int64
	took   time.Duration
}

func newBlockWriter(f *os.File) *blockWriter {
	return &blockWriter{f: f, zw: gzip.NewWriter(io.Discard)}
}

func (w *blockWriter) add(line []byte, t time.Time) error {
	w.took = 0
	if !t.IsZero() {
		widen(&w.first, &w.last, t)
	}
	w.raw.Write(line)
	w.raw.WriteByte('\n')
	if w.raw.Len() >= blockRaw {
		return w.flush()
	}
	return nil
}

func (w *blockWriter) flush() error {
	if w.raw.Len() == 0 {
		return nil
	}
	start := time.Now()
	w.packed.Reset()
	w.zw.Reset(&w.packed)
	if _, err := w.zw.Write(w.raw.Bytes()); err != nil {
		return err
	}
	if err := w.zw.Close(); err != nil {
		return err
	}
	if _, err := w.f.Write(w.packed.Bytes()); err != nil {
		return err
	}
	w.table = append(w.table, blockRef{off: w.off, clen: uint32(w.packed.Len()), rlen: uint32(w.raw.Len()), first: w.first, last: w.last})
	w.off += uint64(w.packed.Len())
	w.raw.Reset()
	w.first, w.last = 0, 0
	w.took = time.Since(start)
	return nil
}

func widen(first, last *int64, t time.Time) {
	ns := t.UnixNano()
	if *first == 0 {
		*first = ns
	}
	*first, *last = min(*first, ns), max(*last, ns)
}

type traceHeads struct {
	w    *blockWriter
	ids  []idRec
	line []byte
}

func newTraceHeads(f *os.File) *traceHeads { return &traceHeads{w: newBlockWriter(f)} }

func (h *traceHeads) add(line []byte, t time.Time, block int) error {
	if prefix, ok := tracePrefix(line); ok {
		h.ids = append(h.ids, idRec{prefix, uint32(block)})
	}
	h.line = append(append(h.line[:0], head(line)...), '}')
	return h.w.add(h.line, t)
}

func (h *traceHeads) finish() (table []blockRef, ids []idRec, err error) {
	if h == nil {
		return nil, nil, nil
	}
	if err := errors.Join(h.w.flush(), h.w.f.Sync()); err != nil {
		return nil, nil, err
	}
	return h.w.table, h.ids, nil
}

func tracePrefix(line []byte) (uint64, bool) {
	id, ok := stringField(head(line), `"trace_id":`)
	if !ok || len(id) < 16 {
		return 0, false
	}
	v, err := strconv.ParseUint(id[:16], 16, 64)
	return v, err == nil
}

func idPrefix(traceID string) uint64 {
	v, _ := strconv.ParseUint(traceID[:16], 16, 64)
	return v
}

func dayBase(kind string, day time.Time) string { return kind + "-" + day.UTC().Format(dayLayout) }

func sealDay(root *os.Root, kind string, day time.Time, after func(time.Duration) error) (err error) {
	base := dayBase(kind, day)
	if _, err := root.Stat(base + extIndex); err == nil {
		if rmErr := root.Remove(base + extPlain); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			return rmErr
		}
		return nil
	}
	src, err := root.Open(base + extPlain)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer src.Close()

	create := func(name string) (*os.File, error) {
		return root.OpenFile(name+extTmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	}
	tmp := []string{base + extData, base + extIndex}
	dataF, err := create(base + extData)
	if err != nil {
		return err
	}
	defer dataF.Close()
	data := newBlockWriter(dataF)
	var heads *traceHeads
	if kind == KindTraces {
		tmp = append(tmp, base+extHeads)
		headsF, err := create(base + extHeads)
		if err != nil {
			return err
		}
		defer headsF.Close()
		heads = newTraceHeads(headsF)
	}
	defer func() {
		if err != nil {
			for _, name := range tmp {
				_ = root.Remove(name + extTmp)
			}
		}
	}()

	lr := newLineReader(src, scanBuf)
	for {
		line, _, rerr := lr.next()
		if line != nil && len(line) > 0 {
			t, _ := lineTime(line)
			if heads != nil {
				if err := heads.add(line, t, len(data.table)); err != nil {
					return err
				}
			}
			if err := data.add(line, t); err != nil {
				return err
			}
			if took := data.took; took > 0 && after != nil {
				if err := after(took); err != nil {
					return err
				}
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return rerr
		}
	}
	if err := errors.Join(data.flush(), data.f.Sync()); err != nil {
		return err
	}
	headTable, ids, err := heads.finish()
	if err != nil {
		return err
	}
	idxF, err := create(base + extIndex)
	if err != nil {
		return err
	}
	_, werr := idxF.Write(encodeIndex(data.table, headTable, ids))
	if err := errors.Join(werr, idxF.Sync(), idxF.Close()); err != nil {
		return err
	}
	for _, ext := range []string{extData, extHeads, extIndex} {
		if ext == extHeads && heads == nil {
			continue
		}
		if err := root.Rename(base+ext+extTmp, base+ext); err != nil {
			return err
		}
	}
	return root.Remove(base + extPlain)
}

// SealDay seals one day of one kind in dir, for a tool working on a
// directory with no writer open.
func SealDay(dir, kind string, day time.Time) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	return sealDay(root, kind, day, nil)
}

func checkIndex(root *os.Root, name string) bool {
	b, err := root.ReadFile(name)
	if err != nil || len(b) < len(indexMagic)+4 || !bytes.Equal(b[:len(indexMagic)], indexMagic[:]) {
		return false
	}
	body, sum := b[:len(b)-4], binary.LittleEndian.Uint32(b[len(b)-4:])
	if crc32.ChecksumIEEE(body) != sum {
		return false
	}
	f, err := root.Open(name)
	if err != nil {
		return false
	}
	defer f.Close()
	_, err = readIndex(f)
	return err == nil
}

type countingReader struct {
	rd *bufio.Reader
	n  uint64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.rd.Read(p)
	c.n += uint64(n)
	return n, err
}

func (c *countingReader) ReadByte() (byte, error) {
	b, err := c.rd.ReadByte()
	if err == nil {
		c.n++
	}
	return b, err
}

func rebuildIndex(root *os.Root, kind string, day time.Time) (err error) {
	base := dayBase(kind, day)
	f, err := root.Open(base + extData)
	if err != nil {
		return err
	}
	defer f.Close()
	var heads *traceHeads
	tmp := []string{base + extIndex}
	if kind == KindTraces {
		hf, err := root.OpenFile(base+extHeads+extTmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			return err
		}
		defer hf.Close()
		heads = newTraceHeads(hf)
		tmp = append(tmp, base+extHeads)
	}
	defer func() {
		if err != nil {
			for _, name := range tmp {
				_ = root.Remove(name + extTmp)
			}
		}
	}()

	cr := &countingReader{rd: bufio.NewReaderSize(f, 64<<10)}
	var table []blockRef
	raw := make([]byte, 0, blockRaw)
	for {
		start := cr.n
		if _, err := cr.rd.Peek(1); err == io.EOF {
			break
		}
		zr, err := gzip.NewReader(cr)
		if err != nil {
			return fmt.Errorf("telemetry: %s block %d: %w", base, len(table), err)
		}
		zr.Multistream(false)
		buf := bytes.NewBuffer(raw[:0])
		if _, err := io.Copy(buf, io.LimitReader(zr, maxBlockRaw+1)); err != nil {
			return fmt.Errorf("telemetry: %s block %d: %w", base, len(table), err)
		}
		if buf.Len() > maxBlockRaw {
			return fmt.Errorf("telemetry: %s block %d is larger than a block can be", base, len(table))
		}
		raw = buf.Bytes()
		ref := blockRef{off: start, clen: uint32(cr.n - start), rlen: uint32(len(raw))}
		for block := raw; len(block) > 0; {
			i := bytes.IndexByte(block, '\n')
			if i < 0 {
				i = len(block)
			}
			line := block[:i]
			block = block[min(i+1, len(block)):]
			t, timed := lineTime(line)
			if timed {
				widen(&ref.first, &ref.last, t)
			}
			if heads != nil && len(line) > 0 {
				if err := heads.add(line, t, len(table)); err != nil {
					return err
				}
			}
		}
		table = append(table, ref)
	}
	headTable, ids, err := heads.finish()
	if err != nil {
		return err
	}
	idxF, err := root.OpenFile(base+extIndex+extTmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, werr := idxF.Write(encodeIndex(table, headTable, ids))
	if err := errors.Join(werr, idxF.Sync(), idxF.Close()); err != nil {
		return err
	}
	if heads != nil {
		if err := root.Rename(base+extHeads+extTmp, base+extHeads); err != nil {
			return err
		}
	}
	return root.Rename(base+extIndex+extTmp, base+extIndex)
}

// RepairDay rebuilds the index of a sealed day whose index is missing or
// damaged and whose plain file is gone; it does nothing for any other day.
func RepairDay(dir, kind string, day time.Time) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	_, err = repairDay(root, kind, day)
	return err
}

func repairDay(root *os.Root, kind string, day time.Time) (rebuilt bool, err error) {
	base := dayBase(kind, day)
	if _, err := root.Stat(base + extPlain); err == nil {
		return false, nil
	}
	if _, err := root.Stat(base + extData); err != nil {
		return false, nil
	}
	if checkIndex(root, base+extIndex) {
		return false, nil
	}
	return true, rebuildIndex(root, kind, day)
}
