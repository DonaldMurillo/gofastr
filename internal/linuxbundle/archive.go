package linuxbundle

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"slices"
	"sort"
	"strings"
	"time"
)

// Entry is one release archive member: Data, or the regular file at
// Source (the built executable, never a directory walk).
type Entry struct {
	Name   string
	Mode   int64
	Data   []byte
	Source string
}

// CopyTo writes the entry's bytes to dst.
func (e Entry) CopyTo(dst io.Writer) (int64, error) {
	if e.Source == "" {
		n, err := dst.Write(e.Data)
		return int64(n), err
	}
	st, err := os.Lstat(e.Source)
	if err != nil {
		return 0, err
	}
	if !st.Mode().IsRegular() {
		return 0, fmt.Errorf("archive source must be a regular file, not a symlink: %s", e.Source)
	}
	f, err := os.Open(e.Source)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	return io.Copy(dst, f)
}

// WithManifest inventories the payload entries into m.Files and returns
// them sorted, with manifest.json appended last.
func WithManifest(m Manifest, entries []Entry) ([]Entry, error) {
	entries = slices.Clone(entries)
	sort.Slice(entries, func(i, j int) bool {
		return (func(a, b Entry) int { return strings.Compare(a.Name, b.Name) })(entries[i], entries[j]) < 0
	})
	m.Files = nil
	for _, entry := range entries {
		h := sha256.New()
		size, err := entry.CopyTo(h)
		if err != nil {
			return nil, err
		}
		m.Files = append(m.Files, File{Path: entry.Name, Mode: fmt.Sprintf("%04o", entry.Mode), Size: size, SHA256: hex.EncodeToString(h.Sum(nil))})
	}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, err
	}
	if len(data) >= MaxManifest {
		return nil, fmt.Errorf("the bundle's %s is larger than %d bytes; package fewer files or shorter names", ManifestName, MaxManifest)
	}
	return append(entries, Entry{Name: ManifestName, Mode: 0o644, Data: append(data, '\n')}), nil
}

// WriteArchive writes entries under root as a deterministic tar.gz,
// checking every name and mode before writing anything.
func WriteArchive(dst io.Writer, root string, entries []Entry) error {
	if root == "." || !fs.ValidPath(root) || strings.ContainsAny(root, "/\\\x00") || path.Clean(root) != root {
		return fmt.Errorf("unsafe archive root %q", root)
	}
	entries, err := checkEntries(entries)
	if err != nil {
		return err
	}
	gz := gzip.NewWriter(dst)
	tw := tar.NewWriter(gz)
	for _, entry := range entries {
		header := tar.Header{Name: path.Join(root, entry.Name), ModTime: time.Unix(0, 0), Format: tar.FormatPAX}
		if err := entry.writeTar(tw, header); err != nil {
			return err
		}
	}
	return errors.Join(tw.Close(), gz.Close())
}

// checkEntries also sorts entries by name.
func checkEntries(entries []Entry) ([]Entry, error) {
	entries = slices.Clone(entries)
	sort.Slice(entries, func(i, j int) bool {
		return (func(a, b Entry) int { return strings.Compare(a.Name, b.Name) })(entries[i], entries[j]) < 0
	})
	previous := ""
	for _, entry := range entries {
		if !fs.ValidPath(entry.Name) || strings.ContainsAny(entry.Name, "\\\x00") || path.Clean(entry.Name) != entry.Name || entry.Name == "." || entry.Name == previous {
			return nil, fmt.Errorf("unsafe or duplicate archive path %q", entry.Name)
		}
		if entry.Mode != 0o644 && entry.Mode != 0o755 {
			return nil, fmt.Errorf("unsupported archive mode %o", entry.Mode)
		}
		previous = entry.Name
	}
	return entries, nil
}

func (e Entry) size() (int64, error) {
	if e.Source == "" {
		return int64(len(e.Data)), nil
	}
	st, err := os.Lstat(e.Source)
	if err != nil {
		return 0, err
	}
	if !st.Mode().IsRegular() {
		return 0, fmt.Errorf("archive source is not a regular file: %s", e.Source)
	}
	return st.Size(), nil
}

func (e Entry) writeTar(tw *tar.Writer, header tar.Header) error {
	size, err := e.size()
	if err != nil {
		return err
	}
	header.Typeflag, header.Mode, header.Size = tar.TypeReg, e.Mode, size
	if err := tw.WriteHeader(&header); err != nil {
		return err
	}
	_, err = e.CopyTo(tw)
	return err
}
