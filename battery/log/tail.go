package log

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
)

const (
	historyFirstWindow = 1 << 20
	historyLineLimit   = 1 << 20
)

// unread says what a search of the file left out: entries before its window,
// and lines over historyLineLimit.
type unread struct{ older, overlong bool }

func tailFile(ctx context.Context, path string, maxLines int, limit int64, keep func(map[string]any) bool) (entries []map[string]any, left unread, err error) {
	for window := min(historyFirstWindow, limit); ; window = min(window*4, limit) {
		if err := ctx.Err(); err != nil {
			return nil, unread{}, err
		}
		entries, left, err = tailFileWithWindow(ctx, path, maxLines, window, keep)
		if err != nil || !left.older || len(entries) == maxLines || window == limit {
			return entries, left, err
		}
	}
}

func tailFileWithWindow(ctx context.Context, path string, maxLines int, window int64, keep func(map[string]any) bool) (entries []map[string]any, left unread, err error) {
	f, offset, err := openTail(path, window)
	if f == nil {
		return nil, unread{}, err
	}
	defer f.Close()

	left.older = offset > 0
	rd := bufio.NewReaderSize(f, 64*1024)
	if offset > 0 {
		_, _, err = readLineCapped(rd, 0)
	}
	for err == nil {
		if err := ctx.Err(); err != nil {
			return nil, unread{}, err
		}
		var line []byte
		var over bool
		line, over, err = readLineCapped(rd, historyLineLimit)
		left.overlong = left.overlong || over
		if m := decodeLogEntry(line); m != nil && keep(m) {
			if len(entries) == maxLines {
				entries = entries[1:]
			}
			entries = append(entries, m)
		}
	}
	if err != io.EOF {
		return nil, unread{}, fmt.Errorf("log: tail scan %s: %w", path, err)
	}
	return entries, left, nil
}

func openTail(path string, window int64) (*os.File, int64, error) {
	if li, err := os.Lstat(path); err == nil && li.Mode()&os.ModeSymlink != 0 {
		return nil, 0, fmt.Errorf("log: tail refuses symlink at %s", path)
	}
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, fmt.Errorf("log: tail open %s: %w", path, err)
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, 0, fmt.Errorf("log: tail stat %s: %w", path, err)
	}
	offset := max(info.Size()-window-1, 0)
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		_ = f.Close()
		return nil, 0, fmt.Errorf("log: tail seek %s: %w", path, err)
	}
	return f, offset, nil
}

// readLineCapped reads one line, or reports over in place of a line longer than limit.
func readLineCapped(rd *bufio.Reader, limit int) (buf []byte, over bool, _ error) {
	for {
		chunk, err := rd.ReadSlice('\n')
		if !over {
			if len(buf)+len(chunk) > limit+1 {
				over, buf = true, nil
			} else {
				buf = append(buf, chunk...)
			}
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		buf = bytes.TrimSuffix(buf, []byte{'\n'})
		if over || len(buf) > limit {
			return nil, true, err
		}
		if err == io.EOF && len(buf) == 0 {
			return nil, false, io.EOF
		}
		return buf, false, err
	}
}
