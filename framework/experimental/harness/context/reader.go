package context

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// Section is one chunk of project context read from disk.
type Section struct {
	// canonical name (e.g. "agents-md", "claude-md")
	Source string
	Path   string
	Body   string
	SHA256 string
}

// Reader reads project context from a working directory.
type Reader struct {
	WorkingDir string   // where reading starts; AGENTS.md walks parents up to the repo root
	Sources    []string // files to read, such as "AGENTS.md" or "CLAUDE.md"
}

var (
	sourceNames = map[string]string{
		"CLAUDE.md": "claude-md", ".cursorrules": "cursorrules", "GEMINI.md": "gemini-md",
		".windsurfrules": "windsurfrules", ".github/copilot-instructions.md": "copilot-instructions",
	}
	nlNorm        = strings.NewReplacer("\r\n", "\n", "\r", "\n")
	errNotRegular = errors.New("context: not a regular file")
)

const maxContextFileBytes = 256 << 10

// Read returns the sections found in Sources order, skipping missing and refused files; it errors on an unknown source.
func (r *Reader) Read() ([]Section, error) {
	if r.WorkingDir == "" {
		wd, err := os.Getwd()
		if err != nil {
			return nil, err
		}
		r.WorkingDir = wd
	}
	abs, err := filepath.Abs(r.WorkingDir)
	if err != nil {
		return nil, err
	}
	var sections []Section
	for _, src := range r.Sources {
		if src == "AGENTS.md" {
			sections = append(sections, readAgentsMD(abs)...)
			continue
		}
		canon, ok := sourceNames[src]
		if !ok {
			return nil, fmt.Errorf("context: unknown source %q (allowed: AGENTS.md, CLAUDE.md, .cursorrules, GEMINI.md, .windsurfrules, .github/copilot-instructions.md)", src)
		}
		if s, ok := readSingle(abs, src, canon); ok {
			sections = append(sections, s)
		}
	}
	return sections, nil
}

func readAgentsMD(abs string) []Section {
	var out []Section
	for dir := abs; ; dir = filepath.Dir(dir) {
		if s, ok := readSingle(dir, "AGENTS.md", "agents-md"); ok {
			out = append(out, s)
		}
		if _, err := os.Stat(filepath.Join(dir, ".git")); dir == filepath.Dir(dir) || err == nil {
			return out
		}
	}
}

func readSingle(dir, rel, sourceName string) (Section, bool) {
	data, err := readRooted(dir, rel)
	if err != nil {
		return Section{}, false
	}
	sum := sha256.Sum256(data)
	return Section{Source: sourceName, Path: filepath.Join(dir, rel), Body: nlNorm.Replace(string(data)), SHA256: hex.EncodeToString(sum[:])}, true
}

func readRooted(dir, name string) ([]byte, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if info, err := root.Stat(name); err != nil || !info.Mode().IsRegular() {
		return nil, errNotRegular
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		return nil, errNotRegular
	}
	data, err := io.ReadAll(io.LimitReader(f, maxContextFileBytes+1))
	if err != nil || len(data) > maxContextFileBytes {
		return nil, fmt.Errorf("context: %s unreadable or over %d bytes", name, maxContextFileBytes)
	}
	return data, nil
}

// ErrNoSourcesConfigured names an empty Reader.Sources; Read itself returns no sections and a nil error then.
var ErrNoSourcesConfigured = errors.New("context: no sources configured")
