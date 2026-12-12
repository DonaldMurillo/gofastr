package service

import (
	"fmt"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"io"
	"os"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/fileperm"
)

const maxLogSize = 10 << 20

func trimLog(path string) error {
	fi, err := os.Stat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if fi.Size() <= maxLogSize {
		return nil
	}
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	data := make([]byte, maxLogSize)
	if _, err := io.ReadFull(io.NewSectionReader(file, fi.Size()-maxLogSize, maxLogSize), data); err != nil {
		return err
	}
	if err := fileperm.WriteOwnerOnly(path+".1", data); err != nil {
		return err
	}
	return os.Truncate(path, 0)
}

const tailBytes = 1 << 20

func tailFile(w io.Writer, path string, n int, follow bool) error {
	fi, err := printTail(w, path, n)
	if err != nil || fi == nil || !follow {
		return err
	}
	return followLog(w, path, fi, openLog)
}

// logFile is the part of *os.File a follow reads through.
type logFile interface {
	io.ReaderAt
	io.Closer
	Stat() (os.FileInfo, error)
}

func openLog(path string) (logFile, error) { return os.Open(path) }

// printTail prints the last n lines of path and returns its info, or nil
// when there is no log yet.
func printTail(w io.Writer, path string, n int) (os.FileInfo, error) {
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		_, err := fmt.Fprintf(w, "no log yet at %s\n", path)
		return nil, err
	}
	if err != nil {
		return nil, fmt.Errorf("service: open log: %w", err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if n == 0 {
		return fi, nil
	}
	start := max(fi.Size()-tailBytes, 0)
	buf := make([]byte, fi.Size()-start)
	nr, err := f.ReadAt(buf, start)
	if err != nil && err != io.EOF {
		return nil, err
	}
	return fi, printLastLines(w, buf[:nr], start > 0, n)
}

func printLastLines(w io.Writer, buf []byte, cut bool, n int) error {
	if len(buf) == 0 {
		return nil
	}
	lines := strings.Split(strings.TrimSuffix(string(buf), "\n"), "\n")
	if cut {
		lines = lines[1:] // first line is cut mid-way
	}
	if n > 0 && len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	if len(lines) == 0 {
		return nil
	}
	_, err := fmt.Fprintln(w, textsafe.ScrubTerminal(strings.Join(lines, "\n")))
	return err
}

// followLog prints what is appended to path after cur, holding the file
// open only while it reads (service/logs-follow-holds-no-handle).
func followLog(w io.Writer, path string, cur os.FileInfo, open func(string) (logFile, error)) error {
	off := cur.Size()
	for {
		time.Sleep(500 * time.Millisecond)
		fi, err := os.Stat(path)
		if err != nil {
			continue
		}
		if !os.SameFile(cur, fi) || fi.Size() < off {
			cur, off = fi, 0
		}
		if fi.Size() == off {
			continue
		}
		chunk, err := readFrom(open, path, cur, off, fi.Size())
		if err != nil {
			return err
		}
		off += int64(len(chunk))
		if _, err := io.WriteString(w, textsafe.ScrubTerminal(string(chunk))); err != nil {
			return err
		}
	}
}

// readFrom reads path from off to size, or nothing when path no longer
// names the file cur describes.
func readFrom(open func(string) (logFile, error), path string, cur os.FileInfo, off, size int64) ([]byte, error) {
	f, err := open(path)
	if err != nil {
		return nil, nil
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !os.SameFile(fi, cur) {
		return nil, nil
	}
	chunk := make([]byte, size-off)
	nr, err := f.ReadAt(chunk, off)
	if err != nil && err != io.EOF {
		return nil, err
	}
	return chunk[:nr], nil
}
