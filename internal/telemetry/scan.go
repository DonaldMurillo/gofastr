package telemetry

import (
	"bufio"
	"bytes"
	"io"
	"time"
)

const (
	maxLine     = 1 << 20
	seekGranule = 64 << 10
	timeSlop    = 2 * time.Second
	boundEvery  = 512
)

var timePrefix = []byte(`{"time":"`)

func lineTime(line []byte) (time.Time, bool) {
	if !bytes.HasPrefix(line, timePrefix) {
		return time.Time{}, false
	}
	rest := line[len(timePrefix):]
	end := bytes.IndexByte(rest, '"')
	if end < 0 {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339Nano, string(rest[:end]))
	return t, err == nil
}

type lineReader struct {
	rd  *bufio.Reader
	buf []byte
}

const (
	scanBuf  = 256 << 10
	probeBuf = 4 << 10
)

func newLineReader(r io.Reader, size int) *lineReader {
	return &lineReader{rd: bufio.NewReaderSize(r, size)}
}

func (r *lineReader) next() (line []byte, n int, err error) {
	chunk, err := r.rd.ReadSlice('\n')
	n = len(chunk)
	if err == nil {
		return chunk[:len(chunk)-1], n, nil
	}
	if err != bufio.ErrBufferFull {
		return nil, n, err
	}
	r.buf = append(r.buf[:0], chunk...)
	over := false
	for {
		chunk, err = r.rd.ReadSlice('\n')
		n += len(chunk)
		if !over {
			if len(r.buf)+len(chunk) > maxLine+1 {
				over = true
			} else {
				r.buf = append(r.buf, chunk...)
			}
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		if over || err != nil {
			return nil, n, err
		}
		return r.buf[:len(r.buf)-1], n, nil
	}
}

func scanForward(f io.ReaderAt, from, to int64, fn func(line []byte) bool) error {
	if to <= from {
		return nil
	}
	lr := newLineReader(io.NewSectionReader(f, from, to-from), scanBuf)
	for {
		line, _, err := lr.next()
		if line != nil && !fn(line) {
			return nil
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func scanBackward(f io.ReaderAt, end int64, fn func(line []byte) bool) error {
	const chunk = 1 << 20
	buf := make([]byte, chunk)
	var tail []byte
	var joined []byte
	skip := true
	for pos := end; pos > 0; {
		n := min(int64(chunk), pos)
		pos -= n
		b := buf[:n]
		if _, err := f.ReadAt(b, pos); err != nil && err != io.EOF {
			return err
		}
		data := b
		if skip {
			i := bytes.LastIndexByte(b, '\n')
			if i < 0 {
				continue
			}
			data, skip = b[:i+1], false
		} else if len(tail) > 0 {
			joined = append(append(joined[:0], b...), tail...)
			data = joined
		}
		tail = tail[:0]
		for stop := len(data) - 1; ; {
			i := bytes.LastIndexByte(data[:stop], '\n')
			if i < 0 && pos > 0 {
				if stop+1 > maxLine {
					skip = true
				} else {
					tail = append(tail, data[:stop+1]...)
				}
				break
			}
			if line := data[i+1 : stop]; len(line) <= maxLine && !fn(line) {
				return nil
			}
			if i < 0 {
				break
			}
			stop = i
		}
	}
	return nil
}

func seekTime(f io.ReaderAt, size int64, t time.Time) (int64, error) {
	lo, hi := int64(0), size
	for hi-lo > seekGranule {
		mid := lo + (hi-lo)/2
		start, lt, ok, err := firstTimedLine(f, mid, hi)
		if err != nil {
			return 0, err
		}
		if ok && lt.Before(t) {
			lo = start
		} else {
			hi = mid
		}
	}
	return lo, nil
}

func firstLineAfter(f io.ReaderAt, size, at int64, t time.Time) (int64, error) {
	lr := newLineReader(io.NewSectionReader(f, at, size-at), probeBuf)
	for off := at; ; {
		line, n, err := lr.next()
		if line != nil {
			if lt, ok := lineTime(line); ok && lt.After(t) {
				return off, nil
			}
		}
		off += int64(n)
		if err == io.EOF {
			return size, nil
		}
		if err != nil {
			return 0, err
		}
	}
}

func firstTimedLine(f io.ReaderAt, from, to int64) (start int64, t time.Time, ok bool, err error) {
	lr := newLineReader(io.NewSectionReader(f, from, to-from), probeBuf)
	off := from
	for first := true; ; first = false {
		line, n, err := lr.next()
		lineStart := off
		off += int64(n)
		if !first && line != nil {
			if lt, ok := lineTime(line); ok {
				return lineStart, lt, true, nil
			}
		}
		if err == io.EOF {
			return 0, time.Time{}, false, nil
		}
		if err != nil {
			return 0, time.Time{}, false, err
		}
	}
}
