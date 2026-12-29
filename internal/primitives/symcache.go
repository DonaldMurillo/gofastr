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
	symIndexCacheVersion = "symindex-v1"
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
	idx := BuildSymbolIndexWithLanguages(c.fsys, c.languages)
	writeSymIndexCache(c.Root, key, idx)
	return idx
}

func symIndexCacheKey(root string, langs []LanguageAdapter) (string, bool) {
	if root == "" {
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
	fmt.Fprintf(sum, "v=%s\ntree=%s\nlangs=%s\n", symIndexCacheVersion, tree, langFingerprint(langs))
	for _, entry := range dirty {
		if !hashDirtyEntry(sum, dir, entry) {
			return "", false
		}
	}
	return hex.EncodeToString(sum.Sum(nil)), true
}

func gitSymCacheHead(root string) (tree, prefix string, ok bool) {
	pOut, err := exec.Command("git", "-C", root, "rev-parse", "--show-prefix").Output()
	if err != nil {
		return "", "", false
	}
	prefix = strings.TrimRight(string(pOut), "\r\n")
	tOut, err := exec.Command("git", "-C", root, "rev-parse", "--verify", "--quiet", "HEAD^{tree}").Output()
	if err == nil {
		return strings.TrimSpace(string(tOut)), prefix, true
	}
	if exec.Command("git", "-C", root, "symbolic-ref", "-q", "HEAD").Run() == nil {
		return "unborn", prefix, true
	}
	return "", "", false
}

type dirtyStatusEntry struct {
	xy  string
	rel string
}

func gitSymCacheDirty(root, prefix string) ([]dirtyStatusEntry, bool) {
	out, err := exec.Command("git", "-C", root, "status", "--porcelain=v1", "-z", "--untracked-files=all", "--no-renames", "--", ".").Output()
	if err != nil {
		return nil, false
	}
	var entries []dirtyStatusEntry
	for rec := range strings.SplitSeq(string(out), "\x00") {
		if len(rec) < 4 {
			continue
		}
		xy, rawPath := rec[:2], rec[3:]
		rel := rawPath
		if prefix != "" {
			var found bool
			if rel, found = strings.CutPrefix(rawPath, prefix); !found {
				continue
			}
		}
		rel = path.Clean(filepath.ToSlash(rel))
		if rel == ".gofastr" || strings.HasPrefix(rel, ".gofastr/") {
			continue
		}
		entries = append(entries, dirtyStatusEntry{xy: xy, rel: rel})
	}
	slices.SortFunc(entries, func(a, b dirtyStatusEntry) int {
		if c := strings.Compare(a.rel, b.rel); c != 0 {
			return c
		}
		return strings.Compare(a.xy, b.xy)
	})
	return entries, true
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
	fmt.Fprintf(w, "%s %s %d %d %o\n", entry.xy, entry.rel, info.Size(), info.ModTime().UnixNano(), info.Mode())
	return true
}

func langFingerprint(langs []LanguageAdapter) string {
	if len(langs) == 0 {
		langs = DefaultLanguages()
	}
	parts := make([]string, 0, len(langs))
	for _, ad := range langs {
		exts := slices.Clone(ad.Extensions())
		slices.Sort(exts)
		parts = append(parts, ad.Name()+":"+strings.Join(exts, ","))
	}
	return strings.Join(parts, ";")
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
