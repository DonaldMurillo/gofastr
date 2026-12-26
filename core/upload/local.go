package upload

import (
	"cmp"
	"context"
	crand "crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"

	"github.com/DonaldMurillo/gofastr/core/deploy"
	"github.com/DonaldMurillo/gofastr/internal/fileperm"
	"github.com/DonaldMurillo/gofastr/internal/localseam"
)

// LocalOption configures a LocalStorage.
type LocalOption func(*LocalStorage)

// WithPermissions sets the mode of saved files; the default is 0o600.
func WithPermissions(mode os.FileMode) LocalOption {
	return func(s *LocalStorage) { s.fileMode = mode }
}

// WithTempDir stages saves in dir instead of beside the target; a dir
// outside BaseDir stages through absolute paths.
func WithTempDir(dir string) LocalOption {
	return func(s *LocalStorage) { s.tempDir = dir }
}

// LocalStorage implements Storage on the local filesystem under BaseDir.
type LocalStorage struct {
	// BaseDir is the directory every key resolves under.
	BaseDir  string
	fileMode os.FileMode
	tempDir  string

	rootMu       sync.Mutex
	root         *os.Root
	rootBase     string
	retiredRoots []*os.Root
}

// NewLocalStorage creates a LocalStorage that saves files under baseDir.
func NewLocalStorage(baseDir string, opts ...LocalOption) *LocalStorage {
	s := &LocalStorage{BaseDir: baseDir}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// Close releases the pinned storage root. Call it after in-flight storage
// operations finish and after closing readers returned by Get or GetRange.
func (s *LocalStorage) Close() error {
	s.rootMu.Lock()
	defer s.rootMu.Unlock()
	roots := s.retiredRoots
	if s.root != nil {
		roots = append(roots, s.root)
	}
	var err error
	for _, root := range roots {
		err = errors.Join(err, root.Close())
	}
	s.root, s.rootBase, s.retiredRoots = nil, "", nil
	return err
}

func sanitizeKey(key string) (string, error) {
	if key == "" || key == "." {
		return "", fmt.Errorf("%w: empty key", ErrInvalidKey)
	}
	if strings.Contains(key, "..") {
		return "", fmt.Errorf("%w: key %q contains a path traversal sequence", ErrInvalidKey, key)
	}
	if strings.ContainsRune(key, 0) {
		return "", fmt.Errorf("%w: key %q contains a NUL byte", ErrInvalidKey, key)
	}
	if strings.HasPrefix(key, "/") || filepath.IsAbs(key) || filepath.VolumeName(key) != "" {
		return "", fmt.Errorf("%w: key %q escapes the base directory", ErrInvalidKey, key)
	}
	cleaned := filepath.Clean(key)
	if filepath.ToSlash(cleaned) != key {
		return "", fmt.Errorf("%w: key %q is not in its clean form", ErrInvalidKey, key)
	}
	return cleaned, nil
}

func checkWritableKey(key string) error {
	if strings.IndexFunc(key, func(r rune) bool { return r < 0x20 || r == 0x7F }) >= 0 {
		return fmt.Errorf("%w: key %q contains a control byte", ErrInvalidKey, key)
	}
	if strings.HasPrefix(key, `\`) {
		return fmt.Errorf("%w: key %q escapes the base directory", ErrInvalidKey, key)
	}
	for _, part := range strings.FieldsFunc(key, func(r rune) bool { return r == '/' || r == '\\' }) {
		if err := checkComponent(part); err != nil {
			return fmt.Errorf("%w: key %q %s", ErrInvalidKey, key, err)
		}
	}
	return nil
}

// CheckKeySegment reports, with an error wrapping ErrInvalidKey, whether
// segment cannot be one path component of a key LocalStorage.Save accepts.
func CheckKeySegment(segment string) error {
	if segment == "" || strings.ContainsAny(segment, `/\`) {
		return fmt.Errorf("%w: key segment %q is empty or holds a path separator", ErrInvalidKey, segment)
	}
	if strings.IndexFunc(segment, func(r rune) bool { return r < 0x20 || r == 0x7F }) >= 0 {
		return fmt.Errorf("%w: key segment %q contains a control byte", ErrInvalidKey, segment)
	}
	if err := checkComponent(segment); err != nil {
		return fmt.Errorf("%w: key segment %q %s", ErrInvalidKey, segment, err)
	}
	return nil
}

func checkComponent(part string) error {
	if strings.ContainsRune(part, ':') {
		return errors.New("contains a Windows alternate-data-stream separator")
	}
	if trimmed := strings.TrimRight(part, " ."); trimmed == "" || trimmed != part {
		return errors.New("contains a Windows-invalid path component")
	}
	if reservedDeviceName(part) {
		return fmt.Errorf("contains reserved Windows device name %q", part)
	}
	return nil
}

// reservedDeviceName reports whether Windows reads the path component part,
// up to its first dot, as a device such as CON or LPT1.
func reservedDeviceName(part string) bool {
	base, _, _ := strings.Cut(part, ".")
	switch strings.ToUpper(base) {
	case "CON", "PRN", "AUX", "NUL",
		"COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
		"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9":
		return true
	}
	return false
}

func (s *LocalStorage) resolve(key string) (path, root string, err error) {
	safeKey, err := sanitizeKey(key)
	if err != nil {
		return "", "", err
	}
	absBase, err := filepath.Abs(s.BaseDir)
	if err != nil {
		return "", "", fmt.Errorf("storage: resolving base dir: %w", err)
	}
	absPath := filepath.Join(absBase, safeKey)
	if !underRoot(absPath, absBase) {
		return "", "", fmt.Errorf("%w: key %q escapes the base directory", ErrInvalidKey, key)
	}
	path, root, err = ResolveUnderRoot(absBase, absPath)
	if err != nil {
		return "", "", err
	}
	if localseam.AfterResolve != nil {
		localseam.AfterResolve(path)
	}
	return path, root, nil
}

func (s *LocalStorage) rootFor(base string) *os.Root {
	s.rootMu.Lock()
	defer s.rootMu.Unlock()
	if s.root != nil && s.rootBase == base {
		return s.repinReplacedBase()
	}
	root, err := os.OpenRoot(base)
	if err != nil {
		return nil
	}
	s.pin(root, base)
	return root
}

func (s *LocalStorage) pin(root *os.Root, base string) {
	if s.root != nil {
		s.retiredRoots = append(s.retiredRoots, s.root)
	}
	s.root, s.rootBase = root, base
}

func (s *LocalStorage) repinReplacedBase() *os.Root {
	onDisk, replaced := replacedBase(s.root, s.rootBase)
	if !replaced {
		return s.root
	}
	if onDisk == nil {
		return nil
	}
	if localseam.BeforeReopen != nil {
		localseam.BeforeReopen()
	}
	root, err := os.OpenRoot(s.rootBase)
	if err != nil {
		return s.root
	}
	if !rootIs(root, onDisk) {
		root.Close()
		return s.root
	}
	s.pin(root, s.rootBase)
	return root
}

func replacedBase(root *os.Root, base string) (onDisk os.FileInfo, replaced bool) {
	onDisk, err := os.Lstat(base)
	if err != nil {
		return nil, errors.Is(err, os.ErrNotExist)
	}
	return onDisk, onDisk.IsDir() && !rootIs(root, onDisk)
}

func rootIs(root *os.Root, dir os.FileInfo) bool {
	fi, err := root.Stat(".")
	return err == nil && os.SameFile(fi, dir)
}

func rootRel(path, root string) string {
	if path == root {
		return "."
	}
	return strings.TrimPrefix(path, root+string(os.PathSeparator))
}

// CreateTempInRoot creates a new 0o600 file in relDir under root, named by
// pattern with its last "*" replaced by random hex, and returns it with
// its root-relative name.
func CreateTempInRoot(root *os.Root, relDir, pattern string) (*os.File, string, error) {
	prefix, suffix := pattern, ""
	if i := strings.LastIndexByte(pattern, '*'); i >= 0 {
		prefix, suffix = pattern[:i], pattern[i+1:]
	}
	for attempt := 0; attempt < 5; attempt++ {
		var rnd [8]byte
		if _, err := crand.Read(rnd[:]); err != nil {
			return nil, "", err
		}
		name := filepath.Join(relDir, prefix+hex.EncodeToString(rnd[:])+suffix)
		f, err := root.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
		if err == nil {
			return f, name, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return nil, "", err
		}
	}
	return nil, "", fmt.Errorf("temp file in %s: too many attempts", relDir)
}

// Save writes r to BaseDir/key through a temp file renamed into place, so
// a reader sees the old object or the whole new one. It refuses a key
// [RefuseFoldedKey] refuses and, for new writes only, a key that is not
// portable to Windows or holds a control byte.
func (s *LocalStorage) Save(ctx context.Context, key string, r io.Reader) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, err := sanitizeKey(key); err != nil {
		return err
	}
	if err := checkWritableKey(key); err != nil {
		return err
	}
	dstPath, root, err := s.resolve(key)
	if err != nil {
		return err
	}
	if err := RefuseFoldedKey(key, dstPath, root, s.rootFor(root)); err != nil {
		return err
	}

	dir := filepath.Dir(dstPath)
	rt, err := s.makeDir(key, dir, root)
	if err != nil {
		return err
	}
	relTempDir, err := s.tempDirInRoot(dir, root)
	if err != nil {
		return err
	}
	if rt == nil || relTempDir == "" {
		return s.saveResolveThenOpen(ctx, key, dstPath, cmp.Or(s.tempDir, dir), root, r)
	}
	if err := s.saveInRoot(ctx, key, dstPath, relTempDir, root, rt, r); err != nil {
		return err
	}
	if _, replaced := replacedBase(rt, root); !replaced {
		return nil
	}
	saved, err := rt.Open(rootRel(dstPath, root))
	if err != nil {
		return fmt.Errorf("storage: base folder replaced while saving %q: %w", key, scrubPathError(err, "<file>"))
	}
	defer saved.Close()
	return s.Save(ctx, key, saved)
}

func (s *LocalStorage) makeDir(key, dir, root string) (*os.Root, error) {
	rt := s.rootFor(root)
	if rt == nil {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, fmt.Errorf("storage: create directory for %q: %w", key, scrubPathError(err, "<file>"))
		}
		rt = s.rootFor(root)
	}
	if rt != nil {
		if err := rt.MkdirAll(rootRel(dir, root), 0o700); err != nil {
			return nil, fmt.Errorf("storage: create directory for %q: %w", key, scrubPathError(err, "<file>"))
		}
	}
	if err := fileperm.RestrictDirectoryTree(dir, root); err != nil {
		return nil, fmt.Errorf("storage: restrict directory for %q: %w", key, scrubPathError(err, "<file>"))
	}
	return rt, nil
}

func (s *LocalStorage) tempDirInRoot(dir, root string) (string, error) {
	if s.tempDir == "" || s.tempDir == dir {
		return rootRel(dir, root), nil
	}
	absTemp, err := filepath.Abs(s.tempDir)
	if err != nil {
		return "", fmt.Errorf("storage: resolve temp dir: %w", err)
	}
	resolvedTemp, err := filepath.EvalSymlinks(absTemp)
	if err != nil || !underRoot(resolvedTemp, root) {
		return "", nil
	}
	return rootRel(resolvedTemp, root), nil
}

func (s *LocalStorage) saveInRoot(ctx context.Context, key, dstPath, relTempDir, root string, rt *os.Root, r io.Reader) error {
	tmpFile, tmpRel, err := CreateTempInRoot(rt, relTempDir, ".gofastr-tmp-*")
	if err != nil {
		return fmt.Errorf("storage: create temp file: %w", scrubPathError(err, "<file>"))
	}
	success := false
	defer func() {
		if !success {
			tmpFile.Close()
			rt.Remove(tmpRel)
		}
	}()
	if err := s.fill(tmpFile, r); err != nil {
		return err
	}
	if err := rt.Chmod(tmpRel, s.mode()); err != nil {
		return fmt.Errorf("storage: chmod temp file: %w", scrubPathError(err, "<file>"))
	}
	if err := s.commit(ctx, key, root, dstPath, rt, func() error {
		return rt.Rename(tmpRel, rootRel(dstPath, root))
	}); err != nil {
		return err
	}
	success = true
	return nil
}

func (s *LocalStorage) mode() os.FileMode {
	if s.fileMode == 0 {
		return 0o600
	}
	return s.fileMode
}

func (s *LocalStorage) fill(tmp *os.File, r io.Reader) error {
	if err := fileperm.RestrictOpenFile(tmp); err != nil {
		return fmt.Errorf("storage: restrict temp file: %w", scrubPathError(err, "<file>"))
	}
	if _, err := io.Copy(tmp, r); err != nil {
		return fmt.Errorf("storage: write temp file: %w", scrubPathError(err, "<file>"))
	}
	if err := tmp.Sync(); err != nil {
		return fmt.Errorf("storage: sync temp file: %w", scrubPathError(err, "<file>"))
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("storage: close temp file: %w", scrubPathError(err, "<file>"))
	}
	return nil
}

func (s *LocalStorage) commit(ctx context.Context, key, root, dstPath string, rt *os.Root, rename func() error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := CommitUnfolded(key, root, rt, func() error {
		if err := rename(); err != nil {
			return fmt.Errorf("storage: rename temp to final: %s", ScrubPath(scrubPathError(err, "<file>").Error(), root, dstPath))
		}
		return nil
	}); err != nil {
		return err
	}
	if err := fileperm.Restrict(dstPath, false); err != nil {
		return fmt.Errorf("storage: restrict file for %q: %w", key, scrubPathError(err, "<file>"))
	}
	return nil
}

func (s *LocalStorage) saveResolveThenOpen(ctx context.Context, key, dstPath, tempDir, root string, r io.Reader) error {
	tmpFile, err := os.CreateTemp(tempDir, ".gofastr-tmp-*")
	if err != nil {
		return fmt.Errorf("storage: create temp file: %w", scrubPathError(err, "<file>"))
	}
	tmpPath := tmpFile.Name()
	success := false
	defer func() {
		if !success {
			tmpFile.Close()
			os.Remove(tmpPath)
		}
	}()
	if err := s.fill(tmpFile, r); err != nil {
		return err
	}
	if err := os.Chmod(tmpPath, s.mode()); err != nil {
		return fmt.Errorf("storage: chmod temp file: %w", scrubPathError(err, "<file>"))
	}
	if err := s.commit(ctx, key, root, dstPath, nil, func() error {
		return os.Rename(tmpPath, dstPath)
	}); err != nil {
		return err
	}
	success = true
	return nil
}

// Delete removes the object at key. A missing key and a key naming a
// directory return nil, and the directory stays.
func (s *LocalStorage) Delete(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	path, root, err := s.resolve(key)
	if err != nil {
		return err
	}
	rt := s.rootFor(root)
	return CommitUnfolded(key, root, rt, func() error {
		var fi os.FileInfo
		var err error
		if rt != nil {
			fi, err = rt.Lstat(rootRel(path, root))
		} else {
			fi, err = os.Lstat(path)
		}
		if err == nil && fi.IsDir() {
			return nil
		}
		if rt != nil {
			err = rt.Remove(rootRel(path, root))
		} else {
			err = os.Remove(path)
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("storage: delete %q: %w", key, scrubPathError(err, "<file>"))
		}
		return nil
	})
}

// Get opens the object at key, or returns an error wrapping [ErrNotFound]
// for a missing key, a directory or a key under a file. No error names an absolute path.
func (s *LocalStorage) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	return s.open(ctx, key)
}

// GetRange implements [RangeGetter] through the same open as Get.
func (s *LocalStorage) GetRange(ctx context.Context, key string) (io.ReadSeekCloser, error) {
	return s.open(ctx, key)
}

func (s *LocalStorage) open(ctx context.Context, key string) (*os.File, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	path, root, err := s.resolve(key)
	if errors.Is(err, syscall.ENOTDIR) {
		return nil, fmt.Errorf("%w: %q", ErrNotFound, key)
	}
	if err != nil {
		return nil, err
	}
	rt := s.rootFor(root)
	if err := RefuseFoldedKey(key, path, root, rt); err != nil {
		return nil, err
	}
	var f *os.File
	if rt != nil {
		f, err = rt.Open(rootRel(path, root))
	} else {
		f, err = os.Open(path)
	}
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%w: %q", ErrNotFound, key)
		}
		return nil, fmt.Errorf("storage: open %q: %w", key, scrubPathError(err, "<file>"))
	}
	if fi, err := f.Stat(); err != nil || fi.IsDir() {
		f.Close()
		if err != nil {
			return nil, fmt.Errorf("storage: open %q: %w", key, scrubPathError(err, "<file>"))
		}
		return nil, fmt.Errorf("%w: %q", ErrNotFound, key)
	}
	return f, nil
}

// ErrNotFound is wrapped when a key names no object; it wraps os.ErrNotExist.
var ErrNotFound = errNotFound{}

type errNotFound struct{}

func (errNotFound) Error() string { return "upload: not found" }
func (errNotFound) Unwrap() error { return os.ErrNotExist }

// ErrInvalidKey is wrapped when a key is refused: traversal, empty,
// absolute, unclean, escaping the base, or folding onto another key.
var ErrInvalidKey = errors.New("upload: invalid key")

func underRoot(path, root string) bool {
	return path == root || strings.HasPrefix(path, root+string(os.PathSeparator))
}

// ResolveUnderRoot resolves the symlinks of absPath, which sits lexically
// under absBase, through its deepest existing ancestor, and returns it
// with the resolved base; a chain that leaves the base is refused with
// [ErrInvalidKey]. Errors carry no absolute path.
func ResolveUnderRoot(absBase, absPath string) (resolved, realBase string, err error) {
	realBase, err = filepath.EvalSymlinks(absBase)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return absPath, absBase, nil
		}
		return "", "", fmt.Errorf("resolving storage root: %s", ScrubPath(err.Error(), absBase, absBase))
	}
	escape := fmt.Errorf("%w: path escapes base directory through a symlink", ErrInvalidKey)

	for dir := absPath; ; {
		resolved, done, err := resolveAncestorStep(absPath, dir, realBase, escape)
		if done || err != nil {
			return resolved, realBase, err
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return resolveAtVolumeRoot(absPath, realBase, escape)
		}
		dir = parent
	}
}

func resolveAncestorStep(absPath, dir, realBase string, escape error) (string, bool, error) {
	realDir, err := filepath.EvalSymlinks(dir)
	if err == nil {
		if !underRoot(realDir, realBase) {
			return "", true, escape
		}
		return filepath.Join(realDir, strings.TrimPrefix(absPath, dir)), true, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", true, fmt.Errorf("resolving storage path: %w", scrubPathError(err, "<file>"))
	}
	return "", false, nil
}

func resolveAtVolumeRoot(absPath, realBase string, escape error) (string, string, error) {
	if !underRoot(absPath, realBase) {
		return "", "", escape
	}
	return absPath, realBase, nil
}

// ScrubPath replaces full with <file> and base with <base> in msg.
func ScrubPath(msg, base, full string) string {
	if full != "" {
		msg = strings.ReplaceAll(msg, full, "<file>")
	}
	if base != "" {
		msg = strings.ReplaceAll(msg, base, "<base>")
	}
	return msg
}

// Exists reports whether an object, not a directory, is stored at key.
func (s *LocalStorage) Exists(ctx context.Context, key string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	path, root, err := s.resolve(key)
	if err != nil {
		return false, err
	}
	rt := s.rootFor(root)
	if err := RefuseFoldedKey(key, path, root, rt); err != nil {
		return false, err
	}
	var fi os.FileInfo
	if rt != nil {
		fi, err = rt.Stat(rootRel(path, root))
	} else {
		fi, err = os.Stat(path)
	}
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("storage: stat %q: %w", key, scrubPathError(err, "<file>"))
	}
	return !fi.IsDir(), nil
}

// CheckDeployShape refuses a shape where a saved file can be missing when
// it is read: a disk wiped on redeploy, or replicas that do not share one.
func (s *LocalStorage) CheckDeployShape(shape deploy.Shape) []deploy.Finding {
	var out []deploy.Finding
	if shape.SplitsFiles() {
		out = append(out, deploy.Finding{
			Refuse:  true,
			Problem: fmt.Sprintf("Uploads saved under %s on one of the %d replicas are missing on the others.", s.BaseDir, shape.Replicas),
			Fix:     "Use object storage (battery/storage.NewS3Storage), or mount one volume on every replica and declare GOFASTR_DISK=shared.",
		})
	}
	if shape.Disk == deploy.Ephemeral {
		out = append(out, deploy.Finding{
			Refuse:  true,
			Problem: "Uploads saved under " + s.BaseDir + " are lost on every redeploy of an ephemeral disk.",
			Fix:     "Use object storage (battery/storage.NewS3Storage), or put the directory on a persistent volume and declare the disk persistent.",
		})
	}
	return out
}
