package primitives

import (
	"bytes"
	"crypto/sha256"
	"encoding/gob"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/internal/atomicfile"
)

const (
	symIndexCacheVersion = "symindex-v2"
	symIndexCacheDir     = ".gofastr/primitives-hook"
	symIndexCacheFile    = ".gofastr/primitives-hook/symindex.gob"
	maxSymIndexCacheSize = 64 << 20
)

type cachedSymbolIndex struct {
	Version string
	Key     string
	Index   *SymbolIndex
}

// LoadOrBuildSymbolIndex returns a cached SymbolIndex for c.Root when the Git
// tree, dirty files, and language adapters match, otherwise builds and caches
// a fresh index atomically under .gofastr/primitives-hook/symindex.gob.
func (c *Registry) LoadOrBuildSymbolIndex() *SymbolIndex {
	key, ok := symIndexCacheKey(c.Root, c.languages)
	if !ok {
		return BuildSymbolIndexWithLanguages(c.fsys, c.languages)
	}
	if idx := readSymIndexCache(c.Root, key); idx != nil {
		return idx
	}
	idx, complete := buildSymbolIndexWithLanguages(c.fsys, c.languages)
	if complete {
		if afterKey, afterOK := symIndexCacheKey(c.Root, c.languages); afterOK && afterKey == key {
			writeSymIndexCache(c.Root, key, idx)
		}
	}
	return idx
}

func symIndexCacheKey(root string, langs []LanguageAdapter) (string, bool) {
	if root == "" {
		return "", false
	}
	langFP, ok := langFingerprint(langs)
	if !ok {
		return "", false
	}
	tree, prefix, ok := gitSymCacheHead(root)
	if !ok {
		return "", false
	}
	dirty, ok := gitSymCacheDirty(root, prefix)
	if !ok {
		return "", false
	}
	dir, err := os.OpenRoot(root)
	if err != nil {
		return "", false
	}
	defer dir.Close()
	sum := sha256.New()
	fmt.Fprintf(sum, "v=%s\ntree=%s\nlangs=%s\n", symIndexCacheVersion, tree, langFP)
	if !hashWorkspaceTopology(sum, dir) {
		return "", false
	}
	for _, entry := range dirty {
		if !hashDirtyEntry(sum, dir, entry) {
			return "", false
		}
	}
	return hex.EncodeToString(sum.Sum(nil)), true
}

func gitSymCmd(root string, args ...string) *exec.Cmd {
	cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
	cmd.Env = cleanGitEnv(os.Environ())
	return cmd
}

func cleanGitEnv(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		switch k {
		case "GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE",
			"GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES",
			"GIT_COMMON_DIR", "GIT_PREFIX", "GIT_SUPER_PREFIX",
			"GIT_CONFIG_PARAMETERS", "GIT_CONFIG_COUNT":
			continue
		}
		out = append(out, kv)
	}
	return out
}

func gitSymCacheHead(root string) (tree, prefix string, ok bool) {
	pOut, err := gitSymCmd(root, "rev-parse", "--show-prefix").Output()
	if err != nil {
		return "", "", false
	}
	prefix = strings.TrimRight(string(pOut), "\r\n")
	tOut, err := gitSymCmd(root, "rev-parse", "--verify", "--quiet", "HEAD^{tree}").Output()
	if err == nil {
		return strings.TrimSpace(string(tOut)), prefix, true
	}
	if gitSymCmd(root, "symbolic-ref", "-q", "HEAD").Run() == nil {
		return "unborn", prefix, true
	}
	return "", "", false
}

type dirtyStatusEntry struct {
	xy  string
	rel string
}

func gitSymCacheDirty(root, prefix string) ([]dirtyStatusEntry, bool) {
	out, err := gitSymCmd(root, "status", "--porcelain=v1", "-z", "--untracked-files=all", "--ignored=traditional", "--ignore-submodules=none", "--no-renames", "--", ".").Output()
	if err != nil {
		return nil, false
	}
	var entries []dirtyStatusEntry
	for rec := range strings.SplitSeq(string(out), "\x00") {
		if len(rec) < 4 {
			continue
		}
		xy, rawPath := rec[:2], rec[3:]
		rel, ok := normalizeStatusRel(rawPath, prefix)
		if !ok {
			continue
		}
		entries = append(entries, dirtyStatusEntry{xy: xy, rel: rel})
	}
	flagged, ok := gitSymCacheFlagged(root)
	if !ok {
		return nil, false
	}
	entries = append(entries, flagged...)
	slices.SortFunc(entries, func(a, b dirtyStatusEntry) int {
		if c := strings.Compare(a.rel, b.rel); c != 0 {
			return c
		}
		return strings.Compare(a.xy, b.xy)
	})
	return entries, true
}

func gitSymCacheFlagged(root string) ([]dirtyStatusEntry, bool) {
	out, err := gitSymCmd(root, "ls-files", "-v", "-z", "--", ".").Output()
	if err != nil {
		return nil, false
	}
	var entries []dirtyStatusEntry
	for rec := range strings.SplitSeq(string(out), "\x00") {
		if len(rec) < 3 {
			continue
		}
		tag := rec[0]
		if tag != 'h' && tag != 'S' && tag != 's' {
			continue
		}
		rel, ok := normalizeStatusRel(rec[2:], "")
		if !ok {
			continue
		}
		entries = append(entries, dirtyStatusEntry{xy: string(rec[:2]), rel: rel})
	}
	return entries, true
}

var errNestedGitRepo = errors.New("nested git repository or submodule")

func hashWorkspaceTopology(w io.Writer, dir *os.Root) bool {
	err := fs.WalkDir(dir.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		return visitTopologyEntry(w, dir, p, d)
	})
	return err == nil
}

func visitTopologyEntry(w io.Writer, dir *os.Root, p string, d fs.DirEntry) error {
	if p == "." {
		return nil
	}
	if d.Name() == ".git" {
		if p != ".git" {
			return errNestedGitRepo
		}
		if d.IsDir() {
			return fs.SkipDir
		}
		return nil
	}
	if d.IsDir() {
		if skipProseDir(d.Name()) {
			return fs.SkipDir
		}
		fmt.Fprintf(w, "dir %s\n", p)
		return nil
	}
	if d.Type()&fs.ModeSymlink != 0 {
		return hashSymlinkTarget(w, dir, p)
	}
	return nil
}

func hashSymlinkTarget(w io.Writer, dir *os.Root, rel string) error {
	info, err := dir.Stat(rel)
	if err != nil {
		return err
	}
	fmt.Fprintf(w, "link %s %d %d %o\n", rel, info.Size(), info.ModTime().UnixNano(), info.Mode())
	return nil
}

func normalizeStatusRel(rawPath, prefix string) (string, bool) {
	isDir := strings.HasSuffix(rawPath, "/")
	rel := rawPath
	if prefix != "" {
		var found bool
		if rel, found = strings.CutPrefix(rawPath, prefix); !found {
			return "", false
		}
	}
	rel = path.Clean(filepath.ToSlash(rel))
	if hasSkippedDirSegment(rel, isDir) {
		return "", false
	}
	return rel, true
}

func hasSkippedDirSegment(rel string, isDir bool) bool {
	if rel == "." {
		return false
	}
	check := rel
	if !isDir {
		check = path.Dir(rel)
		if check == "." {
			return false
		}
	}
	return slices.ContainsFunc(strings.Split(check, "/"), skipProseDir)
}

func hashDirtyEntry(w io.Writer, dir *os.Root, entry dirtyStatusEntry) bool {
	info, err := dir.Lstat(entry.rel)
	if errors.Is(err, fs.ErrNotExist) {
		fmt.Fprintf(w, "%s %s deleted\n", entry.xy, entry.rel)
		return true
	}
	if err != nil {
		return false
	}
	if info.IsDir() {
		if hasSkippedDirSegment(entry.rel, true) {
			return true
		}
		return hashDirtyDir(w, dir.FS(), entry.xy, entry.rel)
	}
	fmt.Fprintf(w, "%s %s %d %d %o\n", entry.xy, entry.rel, info.Size(), info.ModTime().UnixNano(), info.Mode())
	return true
}

func hashDirtyDir(w io.Writer, fsys fs.FS, xy, rootRel string) bool {
	err := fs.WalkDir(fsys, rootRel, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if p != "." && skipProseDir(d.Name()) {
				return fs.SkipDir
			}
			fmt.Fprintf(w, "%s dir %s\n", xy, p)
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		fmt.Fprintf(w, "%s %s %d %d %o\n", xy, p, info.Size(), info.ModTime().UnixNano(), info.Mode())
		return nil
	})
	return err == nil
}

type cacheIdentifiableAdapter interface {
	CacheIdentity() string
}

func langFingerprint(langs []LanguageAdapter) (string, bool) {
	if len(langs) == 0 {
		langs = DefaultLanguages()
	}
	parts := make([]string, 0, len(langs))
	for _, ad := range langs {
		id, ok := adapterCacheID(ad)
		if !ok {
			return "", false
		}
		parts = append(parts, id)
	}
	return strings.Join(parts, ";"), true
}

func adapterCacheID(ad LanguageAdapter) (string, bool) {
	exts := slices.Clone(ad.Extensions())
	slices.Sort(exts)
	extStr := strings.Join(exts, ",")
	switch ad.(type) {
	case goAdapter, jsAdapter, pyAdapter, rustAdapter:
		return "builtin:" + ad.Name() + ":" + extStr, true
	}
	if ci, ok := ad.(cacheIdentifiableAdapter); ok && ci.CacheIdentity() != "" {
		return "custom:" + ad.Name() + ":" + extStr + ":" + ci.CacheIdentity(), true
	}
	return "", false
}

func readSymIndexCache(root, key string) *SymbolIndex {
	dir, err := os.OpenRoot(root)
	if err != nil {
		return nil
	}
	defer dir.Close()
	f, err := dir.Open(symIndexCacheFile)
	if err != nil {
		return nil
	}
	defer f.Close()
	var cached cachedSymbolIndex
	if err := gob.NewDecoder(io.LimitReader(f, maxSymIndexCacheSize)).Decode(&cached); err != nil {
		return nil
	}
	if cached.Version != symIndexCacheVersion || cached.Key != key || cached.Index == nil {
		return nil
	}
	ensureSymIndexMaps(cached.Index)
	return cached.Index
}

func ensureSymIndexMaps(idx *SymbolIndex) {
	if idx.Files == nil {
		idx.Files = map[string]bool{}
	}
	if idx.Dirs == nil {
		idx.Dirs = map[string]bool{}
	}
	if idx.ByBase == nil {
		idx.ByBase = map[string][]string{}
	}
	if idx.Symbols == nil {
		idx.Symbols = map[string][]string{}
	}
	if idx.Tests == nil {
		idx.Tests = map[string][]string{}
	}
}

func writeSymIndexCache(root, key string, idx *SymbolIndex) {
	var buf bytes.Buffer
	if err := gob.NewEncoder(&buf).Encode(cachedSymbolIndex{
		Version: symIndexCacheVersion,
		Key:     key,
		Index:   idx,
	}); err != nil {
		return
	}
	dir, err := os.OpenRoot(root)
	if err != nil {
		return
	}
	defer dir.Close()
	if err := dir.MkdirAll(symIndexCacheDir, 0o700); err != nil {
		return
	}
	_ = atomicfile.WriteFileAt(dir, symIndexCacheFile, buf.Bytes(), 0o600, nil)
}
