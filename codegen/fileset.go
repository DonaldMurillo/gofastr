package codegen

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/DonaldMurillo/gofastr/internal/atomicfile"
)

// ManifestName is the generated-file ownership manifest written under output roots.
const ManifestName = ".codegen-manifest.json"

// FileSet stores pending generated files and rejects silent collisions.
type FileSet struct {
	files map[string]GeneratedFile
}

// NewFileSet creates an empty pending generated-file collection.
func NewFileSet() *FileSet {
	return &FileSet{files: map[string]GeneratedFile{}}
}

// Add inserts one pending generated file and rejects path/content collisions.
func (fs *FileSet) Add(file GeneratedFile) error {
	path, err := SafeRelativePath(file.Path)
	if err != nil {
		return err
	}
	file.Path = path
	if existing, ok := fs.files[path]; ok {
		if existing.Content == file.Content && existing.Owner == file.Owner && existing.Mode == file.Mode {
			return nil
		}
		return fmt.Errorf("generated file collision at %q between %q and %q", path, existing.Owner, file.Owner)
	}
	if fs.files == nil {
		fs.files = make(map[string]GeneratedFile)
	}
	fs.files[path] = file
	return nil
}

// Delete removes a pending generated file by relative path.
func (fs *FileSet) Delete(path string) error {
	path, err := SafeRelativePath(path)
	if err != nil {
		return err
	}
	delete(fs.files, path)
	return nil
}

// DeleteOwned removes a pending generated file only if it is owned by owner.
func (fs *FileSet) DeleteOwned(path, owner string) error {
	path, err := SafeRelativePath(path)
	if err != nil {
		return err
	}
	existing, ok := fs.files[path]
	if !ok {
		return nil
	}
	if existing.Owner != owner {
		return fmt.Errorf("generated file delete collision at %q between %q and %q", path, existing.Owner, owner)
	}
	delete(fs.files, path)
	return nil
}

// All returns pending files in stable path order.
func (fs *FileSet) All() []GeneratedFile {
	out := make([]GeneratedFile, 0, len(fs.files))
	for _, file := range fs.files {
		out = append(out, file)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

// SafeRelativePath validates a generated path.
func SafeRelativePath(path string) (string, error) {
	path = strings.TrimSpace(filepath.ToSlash(path))
	if path == "" {
		return "", fmt.Errorf("generated path must not be empty")
	}
	if filepath.IsAbs(path) || strings.HasPrefix(path, "/") {
		return "", fmt.Errorf("generated path %q must be relative", path)
	}
	clean := filepath.ToSlash(filepath.Clean(path))
	if clean == "." || clean == ".." {
		return "", fmt.Errorf("generated path %q is not a file path", path)
	}
	for _, part := range strings.Split(clean, "/") {
		if part == ".." {
			return "", fmt.Errorf("generated path %q must not contain parent traversal", path)
		}
	}
	return clean, nil
}

// ConflictPolicy controls what WriteFiles does when a target file already
// exists on disk with different content.
type ConflictPolicy int

const (
	// ConflictOverwrite always writes — the legacy behavior, correct for a
	// quarantined output dir that is cleaned-and-rewritten each run.
	ConflictOverwrite ConflictPolicy = iota
	// ConflictSkip never clobbers an existing file: absent → write,
	// identical → no-op, differs → skip and report. This is the owned-scaffold
	// re-run contract — re-running generate adds new files without
	// overwriting code the user has hand-edited.
	ConflictSkip
	// ConflictRefuse fails the write when a target file already exists —
	// whatever its content, whoever created it. This is the one-shot copy
	// contract: the copy verified the target empty, so a file that exists
	// by write time is one this run did not create (a concurrent process
	// racing the same target), and the whole write must fail rather than
	// touch it. The check IS the open (O_EXCL), so nothing can appear
	// between the check and the write.
	ConflictRefuse
)

// WriteOptions controls writing a FileSet to disk.
type WriteOptions struct {
	OutputRoot   string
	Clean        bool
	SkipManifest bool
	// Conflict selects the existing-file policy. Defaults to ConflictOverwrite
	// so existing callers are unchanged.
	Conflict ConflictPolicy
	// OnConflict, if set, is called with the slash-relative path of each
	// existing file that was skipped because it differs from the generated
	// content (ConflictSkip only). Use it to warn the user.
	OnConflict func(relPath string)
}

// writeGeneratedFile writes one file at its declared mode.
//
// For a default-mode file this is one create+write with os.WriteFile's
// semantics. For an explicit mode it is open, chmod the HANDLE, then
// write -- the order matters for a secret-bearing file like .env:
// os.WriteFile would truncate a pre-existing 0644 file, write the secrets
// into it while it is still world-readable, and leave it that way. Chmod
// on the handle rather than the path also cannot be redirected by a
// symlink swapped in between.
func writeGeneratedFile(path string, file GeneratedFile) error {
	return writeGeneratedFileFlags(path, file, os.O_TRUNC)
}

// writeGeneratedFileExcl writes one file only when nothing exists at its
// path, failing with fs.ErrExist otherwise: the create is the existence
// check, so the window a check-then-write leaves between "not there" and
// "written" does not exist. The file is this call's from the create on,
// so a write that fails after it removes the file: a partial one would
// match nothing a caller's rollback recognises, and would block the next
// run's empty-target check.
func writeGeneratedFileExcl(path string, file GeneratedFile) error {
	return writeGeneratedFileFlags(path, file, os.O_EXCL)
}

// writeFileContent writes a generated file's bytes; a test swaps it to
// fail a write after the create.
var writeFileContent = (*os.File).WriteString

func writeGeneratedFileFlags(path string, file GeneratedFile, createFlag int) error {
	mode := fs.FileMode(0o644)
	if file.Mode != 0 {
		mode = file.Mode
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|createFlag, mode)
	if err != nil {
		return err
	}
	fail := func(err error) error {
		_ = f.Close()
		if createFlag == os.O_EXCL {
			_ = os.Remove(path)
		}
		return err
	}
	if file.Mode != 0 {
		if err := f.Chmod(file.Mode); err != nil {
			return fail(err)
		}
	}
	if _, err := writeFileContent(f, file.Content); err != nil {
		return fail(err)
	}
	if err := f.Close(); err != nil {
		if createFlag == os.O_EXCL {
			_ = os.Remove(path)
		}
		return err
	}
	return nil
}

// WriteFiles writes generated files and records a manifest for future cleans.
func WriteFiles(files *FileSet, opts WriteOptions) error {
	// The module root (".") is a legal target only when we are NOT cleaning
	// (clean-wipe of the cwd is what SafeOutputRoot guards against). The
	// owned-scaffold path writes individual known files to root, so it never
	// deletes anything — safe even under ConflictOverwrite (--force).
	allowCWD := !opts.Clean
	root, err := safeWriteRoot(opts.OutputRoot, allowCWD)
	if err != nil {
		return err
	}
	if err := EnsureNoSymlinkPath(root); err != nil {
		return err
	}
	if err := files.checkDirectories(); err != nil {
		return err
	}
	var last manifest
	if opts.Clean || !opts.SkipManifest {
		if last, err = readManifest(root); err != nil {
			return err
		}
	}
	if opts.Clean {
		if err := cleanManifestFiles(root, last); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return err
	}
	if err := EnsureNoSymlinkPath(root); err != nil {
		return err
	}
	if opts.SkipManifest {
		_, _, err := writeAll(root, files.All(), opts)
		return err
	}
	return writeRecorded(root, files.All(), opts, last)
}

func (fs *FileSet) checkDirectories() error {
	for _, file := range fs.All() {
		for dir := path.Dir(file.Path); dir != "."; dir = path.Dir(dir) {
			if _, exists := fs.files[dir]; exists {
				return fmt.Errorf("generated path %q requires directory %q, which is also a generated file", file.Path, dir)
			}
		}
	}
	return nil
}

// writeRecorded writes files and the manifest that lets a later run clean
// them: first with the files it is about to create, so a run that dies owns
// them, then with what it wrote. Both list the files of earlier runs that are
// still there, and neither a file found at a path this run did not reach.
func writeRecorded(root string, files []GeneratedFile, opts WriteOptions, last manifest) error {
	owned, err := last.sumsOnDisk(root)
	if err != nil {
		return err
	}
	var planned []string
	for _, file := range files {
		if _, err := os.Lstat(filepath.Join(root, filepath.FromSlash(file.Path))); os.IsNotExist(err) {
			owned[file.Path] = Sum(file.Content)
			planned = append(planned, file.Path)
		}
	}
	if err := writeManifest(root, owned, planned); err != nil {
		return err
	}
	written, skipped, writeErr := writeAll(root, files, opts)
	maps.DeleteFunc(owned, func(rel, _ string) bool { return !isRegular(root, rel) || slices.Contains(skipped, rel) })
	for _, file := range written {
		owned[file.Path] = Sum(file.Content)
	}
	return errors.Join(writeErr, writeManifest(root, owned, nil))
}

// writeAll writes files in order up to the first failure, and names those it
// left alone because a different file was there (ConflictSkip).
func writeAll(root string, files []GeneratedFile, opts WriteOptions) (written []GeneratedFile, skipped []string, err error) {
	for _, file := range files {
		wrote, err := writeUnder(root, file, opts)
		if err != nil {
			return written, skipped, err
		}
		if !wrote {
			skipped = append(skipped, file.Path)
			continue
		}
		written = append(written, file)
	}
	return written, skipped, nil
}

// writeUnder writes one file and reports whether its path now holds its
// content.
func writeUnder(outputRoot string, file GeneratedFile, opts WriteOptions) (bool, error) {
	path := filepath.Join(outputRoot, filepath.FromSlash(file.Path))
	parent := filepath.Dir(path)
	if err := EnsureNoSymlinkPath(parent); err != nil {
		return false, err
	}
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return false, err
	}
	if err := EnsureNoSymlinkPath(parent); err != nil {
		return false, err
	}
	if err := EnsureNoSymlinkLeaf(path); err != nil {
		return false, err
	}
	switch opts.Conflict {
	case ConflictSkip:
		existing, err := os.ReadFile(path)
		if err != nil {
			break
		}
		same := bytes.Equal(existing, []byte(file.Content))
		if !same && opts.OnConflict != nil {
			opts.OnConflict(file.Path)
		}
		return same, nil
	case ConflictRefuse:
		err := writeGeneratedFileExcl(path, file)
		if errors.Is(err, fs.ErrExist) {
			err = fmt.Errorf("refusing to overwrite existing file %s: %w", file.Path, err)
		}
		return err == nil, err
	}
	err := writeGeneratedFile(path, file)
	return err == nil, err
}

// SafeOutputRoot validates a root that may be cleaned. The working directory
// itself is rejected — clean-wipe of the cwd is never safe.
func SafeOutputRoot(root string) (string, error) {
	return safeWriteRoot(root, false)
}

// safeWriteRoot validates an output root. When allowCWD is true the module
// root (".", or an empty string) is permitted — used by the owned-scaffold
// path, which writes individual known files with ConflictSkip and never
// deletes anything.
func safeWriteRoot(root string, allowCWD bool) (string, error) {
	if strings.TrimSpace(root) == "" {
		if allowCWD {
			return ".", nil
		}
		return "", fmt.Errorf("codegen output must not be empty")
	}
	clean := filepath.Clean(root)
	if filepath.IsAbs(clean) {
		return "", fmt.Errorf("codegen output must be relative to the project (got %q)", root)
	}
	if clean == ".." {
		return "", fmt.Errorf("codegen output %q would target the working directory", root)
	}
	if clean == "." && !allowCWD {
		return "", fmt.Errorf("codegen output %q would target the working directory", root)
	}
	for _, part := range strings.Split(filepath.ToSlash(clean), "/") {
		if part == ".." {
			return "", fmt.Errorf("codegen output %q must not contain parent traversal", root)
		}
	}
	return clean, nil
}

type manifest struct {
	Version int      `json:"version"`
	Files   []string `json:"files"`
	// Sums maps each file to the Sum of the content this run wrote, so the
	// next run can tell a file edited since from an untouched one.
	Sums map[string]string `json:"sums,omitempty"`
	// Planned lists the files a run was about to create; only a run that
	// died leaves any here.
	Planned []string `json:"planned,omitempty"`
}

// wrote reports whether the last run wrote the listed file at rel. One that
// was only planned counts while it is empty or holds the planned content.
func (m manifest) wrote(root, rel, listed string) bool {
	if !slices.Contains(m.Planned, listed) {
		return true
	}
	if !isRegular(root, rel) {
		return false
	}
	dir, err := os.OpenRoot(root)
	if err != nil {
		return false
	}
	defer dir.Close()
	data, err := dir.ReadFile(filepath.FromSlash(rel))
	return err == nil && (len(data) == 0 || Sum(string(data)) == m.Sums[listed])
}

// readManifest loads root's manifest; a missing one is the zero manifest.
func readManifest(root string) (manifest, error) {
	if err := EnsureNoSymlinkPath(root); err != nil {
		return manifest{}, err
	}
	manifestPath := filepath.Join(root, ManifestName)
	if err := EnsureNoSymlinkLeaf(manifestPath); err != nil {
		return manifest{}, err
	}
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		if os.IsNotExist(err) {
			return manifest{}, nil
		}
		return manifest{}, err
	}
	var m manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return manifest{}, fmt.Errorf("read codegen manifest: %w", err)
	}
	if m.Version != ProtocolVersion {
		return manifest{}, fmt.Errorf("codegen manifest version %d is not supported", m.Version)
	}
	return m, nil
}

// EditedOutputs returns the files under root, slash-relative and sorted,
// that the last run wrote and that changed since: their content no longer
// matches the sum the manifest recorded. A file gone from disk is not
// edited, and a manifest written before sums existed reports nothing.
func EditedOutputs(root string) ([]string, error) {
	if _, err := os.Lstat(root); os.IsNotExist(err) {
		return nil, nil
	}
	m, err := readManifest(root)
	if err != nil || len(m.Sums) == 0 {
		return nil, err
	}
	dir, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	var edited []string
	for _, rel := range slices.Sorted(maps.Keys(m.Sums)) {
		clean, err := SafeRelativePath(rel)
		if err != nil {
			return nil, err
		}
		data, err := dir.ReadFile(filepath.FromSlash(clean))
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return nil, err
		}
		if Sum(string(data)) != m.Sums[rel] {
			edited = append(edited, clean)
		}
	}
	return edited, nil
}

// sumsOnDisk maps each listed file that is still under root to its sum, ""
// when the manifest holds none. A file the user deleted is no longer listed,
// so one written there by hand later is not taken for generated.
func (m manifest) sumsOnDisk(root string) (map[string]string, error) {
	out := map[string]string{}
	for _, listed := range m.Files {
		rel, err := SafeRelativePath(listed)
		if err != nil {
			return nil, err
		}
		if isRegular(root, rel) && m.wrote(root, rel, listed) {
			out[rel] = m.Sums[listed]
		}
	}
	return out, nil
}

func isRegular(root, rel string) bool {
	info, err := os.Lstat(filepath.Join(root, filepath.FromSlash(rel)))
	return err == nil && info.Mode().IsRegular()
}

func cleanManifestFiles(root string, m manifest) error {
	for _, listed := range m.Files {
		rel, err := SafeRelativePath(listed)
		if err != nil {
			return err
		}
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := EnsureNoSymlinkPath(filepath.Dir(path)); err != nil {
			return err
		}
		if !m.wrote(root, rel, listed) {
			continue
		}
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		pruneEmptyParents(root, filepath.Dir(filepath.Join(root, filepath.FromSlash(rel))))
	}
	return nil
}

// EnsureNoSymlinkPath rejects a path whose existing components include symlinks.
func EnsureNoSymlinkPath(path string) error {
	clean := filepath.Clean(path)
	current := ""
	volume := filepath.VolumeName(clean)
	if volume != "" {
		current = volume
		clean = strings.TrimPrefix(clean, volume)
		if strings.HasPrefix(clean, string(filepath.Separator)) {
			current += string(filepath.Separator)
			clean = strings.TrimLeft(clean, `\/`)
		}
	} else if filepath.IsAbs(clean) {
		current = string(filepath.Separator)
		clean = strings.TrimLeft(clean, `\/`)
	}
	parts := strings.Split(filepath.ToSlash(clean), "/")
	for _, part := range parts {
		if part == "" || part == "." {
			continue
		}
		if current == "" {
			current = part
		} else {
			current = filepath.Join(current, part)
		}
		info, err := os.Lstat(current)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("refusing to write through symlink %s", current)
		}
	}
	return nil
}

// EnsureNoSymlinkLeaf rejects path when the final component is an existing symlink.
func EnsureNoSymlinkLeaf(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing to write through symlink %s", path)
	}
	return nil
}

// pruneEmptyParents removes now-empty directories from dir upward,
// stopping at root. The containment check is on the segment boundary:
// a sibling of root that merely shares its leading letters
// (/work vs /worktree) must not be walked into — a generated relative
// path like "../worktree/x" would otherwise prune a tree the codegen
// run does not own.
func pruneEmptyParents(root, dir string) {
	root = filepath.Clean(root)
	sep := string(filepath.Separator)
	if root == sep {
		// Pruning toward the filesystem root is never wanted, and the
		// boundary suffix below does not exist for the root itself.
		return
	}
	for strings.HasPrefix(filepath.Clean(dir), root+sep) {
		if err := os.Remove(dir); err != nil {
			return
		}
		dir = filepath.Dir(dir)
	}
}

func writeManifest(outputRoot string, sums map[string]string, planned []string) error {
	m := manifest{Version: ProtocolVersion, Files: slices.AppendSeq([]string{}, maps.Keys(sums)), Sums: maps.Clone(sums), Planned: planned}
	slices.Sort(m.Files)
	maps.DeleteFunc(m.Sums, func(_, sum string) bool { return sum == "" })
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	path := filepath.Join(outputRoot, ManifestName)
	if err := EnsureNoSymlinkPath(filepath.Dir(path)); err != nil {
		return err
	}
	if err := EnsureNoSymlinkLeaf(path); err != nil {
		return err
	}
	return atomicfile.Rewrite(path, data, 0o644)
}

func prefixPath(prefix, path string) (string, error) {
	path, err := SafeRelativePath(path)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(prefix) == "" {
		return path, nil
	}
	prefix, err = SafeRelativePath(prefix)
	if err != nil {
		return "", err
	}
	return filepath.ToSlash(filepath.Join(prefix, path)), nil
}
