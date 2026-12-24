package log

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
)

const historyFirstWindow = 1 << 20

func tailFile(ctx context.Context, path string, maxLines int, limit int64, keep func(map[string]any) bool) (entries []map[string]any, cut bool, err error) {
	for window := min(historyFirstWindow, limit); ; window = min(window*4, limit) {
		entries, whole, err := tailFileWithWindow(ctx, path, maxLines, window, keep)
		if err != nil || whole || len(entries) == maxLines {
			return entries, false, err
		}
		if window == limit {
			return entries, true, nil
		}
	}
}

func tailFileWithWindow(ctx context.Context, path string, maxLines int, window int64, keep func(map[string]any) bool) (entries []map[string]any, whole bool, err error) {
	f, offset, err := openTail(path, window)
	if f == nil {
		return nil, true, err
	}
	defer f.Close()

	rd := bufio.NewReaderSize(f, 64*1024)
	if offset > 0 {
		_, err = readLineCapped(rd, 0)
	}
	for err == nil {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		var line []byte
		line, err = readLineCapped(rd, 1<<20)
		if m := decodeLogEntry(line); m != nil && keep(m) {
			if len(entries) == maxLines {
				entries = entries[1:]
			}
			entries = append(entries, m)
		}
	}
	if err != io.EOF {
		return nil, false, fmt.Errorf("log: tail scan %s: %w", path, err)
	}
	return entries, offset == 0, nil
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

func readLineCapped(rd *bufio.Reader, limit int) ([]byte, error) {
	var buf []byte
	over := false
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
		if over {
			return nil, err
		}
		buf = bytes.TrimSuffix(buf, []byte{'\n'})
		if len(buf) > limit {
			return nil, err
		}
		if err == io.EOF && len(buf) == 0 {
			return nil, io.EOF
		}
		return buf, err
	}
}
