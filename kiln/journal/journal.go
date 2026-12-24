package journal

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"

	"github.com/DonaldMurillo/gofastr/internal/filelock"
	"github.com/DonaldMurillo/gofastr/internal/fileperm"
)

// Journal is an append-only session event log.
type Journal interface {
	Append(Entry) (offset int, err error)
	Read() ([]Entry, error)
	TruncateAfter(n int) error
	Len() (int, error)
	Close() error
}

// Memory is a concurrency-safe in-memory Journal.
type Memory struct {
	mu      sync.RWMutex
	entries []Entry
}

// NewMemory returns a fresh in-memory Journal.
func NewMemory() *Memory {
	return &Memory{}
}

func (m *Memory) Append(e Entry) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e.Payload = bytes.Clone(e.Payload)
	m.entries = append(m.entries, e)
	return len(m.entries), nil
}

func (m *Memory) Read() ([]Entry, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]Entry, len(m.entries))
	for i, e := range m.entries {
		e.Payload = bytes.Clone(e.Payload)
		out[i] = e
	}
	return out, nil
}

func (m *Memory) TruncateAfter(n int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if n < 0 {
		return fmt.Errorf("journal: truncate offset must be >= 0, got %d", n)
	}
	if n > len(m.entries) {
		return fmt.Errorf("journal: truncate offset %d exceeds length %d", n, len(m.entries))
	}
	clear(m.entries[n:])
	m.entries = m.entries[:n]
	return nil
}

func (m *Memory) Len() (int, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return len(m.entries), nil
}

func (*Memory) Close() error { return nil }

// JSONL is a Journal backed by an fsynced JSON-lines file on disk.
type JSONL struct {
	path string
	lock *os.File

	mu     sync.Mutex
	file   *os.File
	count  int
	broken error
}

// OpenJSONL opens or creates an owner-only JSONL journal at path, locks it until Close and heals any torn tail.
func OpenJSONL(path string) (*JSONL, error) {
	if path == "" {
		return nil, errors.New("journal: empty path")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("journal: ensure dir: %w", err)
	}
	lock, err := lockJournal(path)
	if err != nil {
		return nil, err
	}
	f, count, err := openHealed(path)
	if err != nil {
		lock.Close()
		return nil, err
	}
	return &JSONL{path: path, lock: lock, file: f, count: count}, nil
}

func lockJournal(path string) (*os.File, error) {
	f, err := fileperm.OpenOwnerOnly(path+".lock", os.O_RDWR|os.O_CREATE)
	if err != nil {
		return nil, fmt.Errorf("journal: open lock: %w", err)
	}
	held, err := filelock.TryLock(f)
	if err == nil && !held {
		err = errors.New("in use by another Kiln; stop that one, or give this one its own file with --journal")
	}
	if err != nil {
		f.Close()
		return nil, fmt.Errorf("journal: %s: %w", path, err)
	}
	return f, nil
}

func openHealed(path string) (*os.File, int, error) {
	f, err := fileperm.OpenOwnerOnly(path, os.O_RDWR|os.O_CREATE)
	if err != nil {
		return nil, 0, fmt.Errorf("journal: open %s: %w", path, err)
	}
	count, err := healTail(f)
	if err != nil {
		f.Close()
		return nil, 0, fmt.Errorf("journal: %s: %w", path, err)
	}
	return f, count, nil
}

func healTail(f *os.File) (int, error) {
	count, end, err := countLines(f)
	if err != nil {
		return 0, fmt.Errorf("count entries: %w", err)
	}
	if fi, err := f.Stat(); err == nil && fi.Size() > end {
		if err := f.Truncate(end); err != nil {
			return 0, fmt.Errorf("heal torn tail: %w", err)
		}
		if err := f.Sync(); err != nil {
			return 0, fmt.Errorf("fsync healed: %w", err)
		}
	}
	if _, err := f.Seek(0, io.SeekEnd); err != nil {
		return 0, fmt.Errorf("seek end: %w", err)
	}
	return count, nil
}

// ReadFile reads complete entries from path without modifying the file.
func ReadFile(path string) ([]Entry, error) {
	if fi, err := os.Lstat(path); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("journal: %s is a symlink; refusing to read the journal through it", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("journal: open %s: %w", path, err)
	}
	defer f.Close()
	r := bufio.NewReader(f)
	var entries []Entry
	for n := 1; ; n++ {
		line, err := r.ReadBytes('\n')
		if err == io.EOF {
			return entries, nil
		}
		if err != nil {
			return nil, fmt.Errorf("journal: read %s: %w", path, err)
		}
		if len(line) > maxLineBytes {
			return nil, fmt.Errorf("journal: line %d is %d bytes, over the %d-byte scan limit", n, len(line), maxLineBytes)
		}
		line = bytes.TrimRight(line, "\r\n")
		if len(line) == 0 {
			continue
		}
		var e Entry
		if err := json.Unmarshal(line, &e); err != nil {
			return nil, fmt.Errorf("journal: parse entry %d in %s: %w", len(entries)+1, path, err)
		}
		entries = append(entries, e)
	}
}

func countLines(f *os.File) (int, int64, error) {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return 0, 0, err
	}
	r := bufio.NewReader(f)
	n := 0
	var end int64
	for {
		line, err := r.ReadBytes('\n')
		if err == io.EOF {
			break
		}
		if err != nil {
			return 0, 0, err
		}
		if len(line) > maxLineBytes {
			return 0, 0, fmt.Errorf("journal: line %d is %d bytes, over the %d-byte scan limit", n+1, len(line), maxLineBytes)
		}
		end += int64(len(line))
		if len(bytes.TrimRight(line, "\r\n")) > 0 {
			n++
		}
	}
	return n, end, nil
}

const maxLineBytes = 16 * 1024 * 1024

func (j *JSONL) Append(e Entry) (int, error) {
	buf, err := json.Marshal(e)
	if err != nil {
		return 0, fmt.Errorf("journal: marshal entry: %w", err)
	}
	if len(buf)+1 > maxLineBytes {
		return 0, fmt.Errorf("journal: entry is %d bytes, over the %d-byte line limit every reader enforces; nothing was written",
			len(buf)+1, maxLineBytes)
	}
	buf = append(buf, '\n')

	j.mu.Lock()
	defer j.mu.Unlock()
	if j.broken != nil {
		return 0, j.broken
	}
	off, err := j.file.Seek(0, io.SeekEnd)
	if err != nil {
		return 0, fmt.Errorf("journal: seek end: %w", err)
	}
	if _, err := writeJournal(j.file, buf); err != nil {
		return 0, j.undoAppend(off, fmt.Errorf("journal: write: %w", err))
	}
	if err := syncJournal(j.file); err != nil {
		return 0, j.undoAppend(off, fmt.Errorf("journal: fsync: %w", err))
	}
	j.count++
	return j.count, nil
}

func (j *JSONL) undoAppend(off int64, cause error) error {
	err := truncateJournal(j.file, off)
	if err == nil {
		err = j.file.Sync()
	}
	if err != nil {
		j.broken = fmt.Errorf("journal: a failed append could not be cut back off, so appends are refused until the journal is reopened: %w", err)
		return errors.Join(cause, j.broken)
	}
	return cause
}

var (
	writeJournal    = (*os.File).Write
	syncJournal     = (*os.File).Sync
	truncateJournal = (*os.File).Truncate
	renameJournal   = os.Rename
)

func (j *JSONL) Read() ([]Entry, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if _, err := j.file.Seek(0, io.SeekStart); err != nil {
		return nil, fmt.Errorf("journal: seek start: %w", err)
	}
	defer j.file.Seek(0, io.SeekEnd) //nolint:errcheck
	scanner := bufio.NewScanner(j.file)
	scanner.Buffer(make([]byte, 64*1024), maxLineBytes)
	var entries []Entry
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		var e Entry
		if err := json.Unmarshal(line, &e); err != nil {
			return nil, fmt.Errorf("journal: parse entry %d in %s: %w", len(entries)+1, j.path, err)
		}
		entries = append(entries, e)
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("journal: scan: %w", err)
	}
	return entries, nil
}

func (j *JSONL) TruncateAfter(n int) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if n < 0 {
		return fmt.Errorf("journal: truncate offset must be >= 0, got %d", n)
	}
	if n > j.count {
		return fmt.Errorf("journal: truncate offset %d exceeds length %d", n, j.count)
	}
	if n == j.count {
		return nil
	}
	tmpPath := j.path + ".tmp"
	if err := j.writePrefixToTemp(tmpPath, n); err != nil {
		return err
	}
	if err := j.replaceFromTemp(tmpPath); err != nil {
		return err
	}
	j.count = n
	return nil
}

func (j *JSONL) writePrefixToTemp(tmpPath string, n int) error {
	if _, err := j.file.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf("journal: seek start: %w", err)
	}
	tmp, err := fileperm.OpenOwnerOnly(tmpPath, os.O_RDWR|os.O_CREATE|os.O_TRUNC)
	if err != nil {
		return fmt.Errorf("journal: open tmp: %w", err)
	}
	if err := copyFirstNLines(j.file, tmp, n); err != nil {
		tmp.Close()
		os.Remove(tmpPath)
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		os.Remove(tmpPath)
		return fmt.Errorf("journal: tmp fsync: %w", err)
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpPath)
		return fmt.Errorf("journal: tmp close: %w", err)
	}
	return nil
}

func copyFirstNLines(src io.Reader, dst *os.File, n int) error {
	scanner := bufio.NewScanner(src)
	scanner.Buffer(make([]byte, 64*1024), maxLineBytes)
	written := 0
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		if written >= n {
			break
		}
		if _, err := dst.Write(line); err != nil {
			return fmt.Errorf("journal: write tmp: %w", err)
		}
		if _, err := dst.Write([]byte{'\n'}); err != nil {
			return fmt.Errorf("journal: write tmp: %w", err)
		}
		written++
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("journal: scan: %w", err)
	}
	return nil
}

func (j *JSONL) replaceFromTemp(tmpPath string) error {
	if err := j.file.Close(); err != nil {
		return fmt.Errorf("journal: close original: %w", err)
	}
	if err := renameJournal(tmpPath, j.path); err != nil {
		os.Remove(tmpPath)
		renameErr := fmt.Errorf("journal: rename: %w", err)
		f, reopenErr := fileperm.OpenOwnerOnly(j.path, os.O_RDWR|os.O_APPEND)
		if reopenErr != nil {
			j.broken = errors.Join(renameErr, fmt.Errorf("journal: reopen original: %w", reopenErr))
			return j.broken
		}
		j.file = f
		return renameErr
	}
	f, err := fileperm.OpenOwnerOnly(j.path, os.O_RDWR|os.O_APPEND)
	if err != nil {
		return fmt.Errorf("journal: reopen: %w", err)
	}
	j.file = f
	return nil
}

func (j *JSONL) Len() (int, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.count, nil
}

func (j *JSONL) Close() error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.file == nil {
		return nil
	}
	err := errors.Join(j.file.Close(), j.lock.Close())
	j.file = nil
	return err
}
