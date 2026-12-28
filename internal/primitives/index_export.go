package primitives

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
)

type IndexEntry struct{ Mode, OID, Name string }

func indexEntries(root, tree string, paths []string) ([]IndexEntry, error) {
	args := append([]string{"--no-replace-objects", "--literal-pathspecs", "ls-tree", "-r", "-z", tree, "--"}, paths...)
	cmd := exec.Command("git", args...)
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("read staged entries: %w", err)
	}
	return ParseIndexEntries(out)
}

func ParseIndexEntries(out []byte) ([]IndexEntry, error) {
	var entries []IndexEntry
	for record := range strings.SplitSeq(string(out), "\x00") {
		if record == "" {
			continue
		}
		header, name, _ := strings.Cut(record, "\t")
		fields := strings.Fields(header)
		if len(fields) != 3 || !filepath.IsLocal(name) {
			return nil, fmt.Errorf("invalid commit-tree entry %q", record)
		}
		if fields[0] != "160000" {
			entries = append(entries, IndexEntry{fields[0], fields[2], name})
		}
	}
	return entries, nil
}

// ExportIndex copies raw Git blobs from a tree into an empty directory.
func ExportIndex(root, tree, dst string, paths ...string) error {
	entries, err := indexEntries(root, tree, paths)
	if err != nil {
		return err
	}
	dir, err := os.OpenRoot(dst)
	if err != nil {
		return err
	}
	defer dir.Close()
	var input strings.Builder
	for _, entry := range entries {
		fmt.Fprintln(&input, entry.OID)
	}
	cmd := exec.Command("git", "--no-replace-objects", "cat-file", "--batch")
	cmd.Dir = root
	cmd.Stdin = strings.NewReader(input.String())
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	defer func() { _ = cmd.Process.Kill() }()
	err = ExportIndexBlobs(dir, bufio.NewReader(out), entries)
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return err
	}
	return cmd.Wait()
}

// Windows chooses the symlink type when the link is created, even when
// its target directory sorts later in the commit tree.
func prepareIndexDirs(dir *os.Root, entries []IndexEntry) error {
	for _, entry := range entries {
		if err := dir.MkdirAll(path.Dir(entry.Name), 0o700); err != nil {
			return err
		}
	}
	return nil
}

func ExportIndexBlobs(dir *os.Root, r *bufio.Reader, entries []IndexEntry) error {
	if err := prepareIndexDirs(dir, entries); err != nil {
		return err
	}
	for _, entry := range entries {
		header, err := r.ReadString('\n')
		if err != nil {
			return err
		}
		fields := strings.Fields(header)
		if len(fields) != 3 || fields[0] != entry.OID || fields[1] != "blob" {
			return fmt.Errorf("invalid staged blob header %q", header)
		}
		size, err := strconv.ParseInt(fields[2], 10, 64)
		if err != nil || size < 0 {
			return fmt.Errorf("invalid staged blob size %q", fields[2])
		}
		if err := exportIndexBlob(dir, r, entry, size); err != nil {
			return fmt.Errorf("staged %s: %w", entry.Name, err)
		}
		if b, err := r.ReadByte(); err != nil || b != '\n' {
			return fmt.Errorf("invalid staged blob terminator for %s", entry.Name)
		}
	}
	return nil
}

func exportIndexBlob(dir *os.Root, r io.Reader, entry IndexEntry, size int64) error {
	if entry.Mode == "120000" {
		target, err := io.ReadAll(io.LimitReader(r, size))
		if err != nil {
			return err
		}
		return ExportIndexLink(dir, entry.Name, string(target), runtime.GOOS, dir.Symlink)
	}
	return writeIndexFile(dir, entry.Name, r, size)
}

func ExportIndexLink(dir *os.Root, name, target, platform string, link func(string, string) error) error {
	const windowsPrivilegeNotHeld = syscall.Errno(1314)
	err := link(target, name)
	if platform == "windows" && errors.Is(err, windowsPrivilegeNotHeld) {
		if name == ConfigFile || name == NeutralConfigFile {
			return dir.Mkdir(name, 0o700)
		}
		return writeIndexFile(dir, name, strings.NewReader(target), int64(len(target)))
	}
	return err
}

func writeIndexFile(dir *os.Root, name string, r io.Reader, size int64) error {
	f, err := dir.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = io.CopyN(f, r, size)
	closeErr := f.Close()
	if err != nil {
		return err
	}
	return closeErr
}
