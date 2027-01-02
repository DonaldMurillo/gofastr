// Package axecov is the manifest of pages the axe harness has scanned.
package axecov

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"github.com/DonaldMurillo/gofastr/internal/coverageroot"
)

// Version 2 keys pages by escaped URL path, preserving encoded separators.
const Version = 2

// FileName is the manifest's path under the coverage root.
const FileName = ".gofastr/axe-coverage.json"

// Manifest maps every scanned URL path to the color schemes it was
// scanned under.
type Manifest struct {
	Version int                 `json:"version"`
	Pages   map[string][]string `json:"pages"`
}

var mu sync.Mutex

const lockName = ".gofastr/axe-coverage.lock"

// Record merges one scanned page, a URL or a path, into dir's manifest.
func Record(dir, path, scheme string) error {
	return RecordBatch(dir, map[string][]string{path: {scheme}})
}

// RecordBatch merges every (path, schemes) pair into dir's manifest under one
// lock and write, preserving existing entries.
func RecordBatch(dir string, entries map[string][]string) error {
	if len(entries) == 0 {
		return nil
	}

	mu.Lock()
	defer mu.Unlock()

	lock, err := coverageroot.LockManifest(filepath.Join(dir, lockName), "axecov")
	if err != nil {
		return err
	}
	defer lock.Close()

	m, err := readLocked(dir)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if m == nil || m.Version == 1 {
		m = &Manifest{Version: Version, Pages: map[string][]string{}}
	}
	if m.Version != Version {
		return fmt.Errorf("unsupported axe coverage version %d", m.Version)
	}
	for rawPath, schemes := range entries {
		p := NormalizePath(rawPath)
		for _, scheme := range schemes {
			if !slices.Contains(m.Pages[p], scheme) {
				m.Pages[p] = append(m.Pages[p], scheme)
			}
		}
		slices.Sort(m.Pages[p])
	}

	return coverageroot.WriteManifest(filepath.Join(dir, FileName), "axecov", m, nil)
}

// Replace publishes only the scans collected by the completed verification run.
func Replace(dir, source string) error {
	m, err := Read(source)
	if os.IsNotExist(err) {
		m = &Manifest{Version: Version, Pages: map[string][]string{}}
	} else if err != nil {
		return err
	}
	mu.Lock()
	defer mu.Unlock()
	lock, err := coverageroot.LockManifest(filepath.Join(dir, lockName), "axecov")
	if err != nil {
		return err
	}
	defer lock.Close()
	return coverageroot.WriteManifest(filepath.Join(dir, FileName), "axecov", m, nil)
}

// DirFor resolves an explicit project root with the coverage directory override.
func DirFor(root string) string {
	if d := coverageroot.Override(coverageroot.AxeDirEnv); d != "" {
		return d
	}
	return root
}

// Read loads dir's manifest; a missing one is fs.ErrNotExist.
func Read(dir string) (*Manifest, error) {
	mu.Lock()
	defer mu.Unlock()
	m, err := readLocked(dir)
	if err == nil && m.Version != Version {
		return nil, fmt.Errorf("unsupported axe coverage version %d, rerun gofastr verify", m.Version)
	}
	return m, err
}

func readLocked(dir string) (*Manifest, error) {
	data, err := os.ReadFile(filepath.Join(dir, FileName))
	if err != nil {
		return nil, err
	}
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("axecov: parse %s: %w", FileName, err)
	}
	if m.Pages == nil {
		m.Pages = map[string][]string{}
	}
	return &m, nil
}

// NormalizePath returns the escaped path used to identify a scan.
func NormalizePath(raw string) string {
	if u, err := url.Parse(raw); err == nil {
		if u.Path != "" {
			return u.EscapedPath()
		}
		if u.Host != "" {
			return "/"
		}
	}
	if raw == "" || raw[0] == '?' || raw[0] == '#' {
		return "/"
	}
	return raw
}

// DefaultDir is GOFASTR_AXE_COVERAGE_DIR, else the nearest go.work or
// go.mod directory above the working directory, else the working directory.
func DefaultDir() string {
	return coverageroot.Resolve(coverageroot.AxeDirEnv)
}
