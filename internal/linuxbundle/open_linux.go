package linuxbundle

import (
	"crypto/sha256"
	"debug/elf"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/internal/fileperm"
)

// Bundle is an opened, verified bundle directory.
type Bundle struct {
	Root        *os.Root
	Manifest    Manifest
	RawManifest []byte
}

// Close releases the bundle's directory handle.
func (b *Bundle) Close() error { return b.Root.Close() }

// Open verifies the bundle directory dir. installed also admits the
// receipt and requires the installed modes; requireHost refuses another
// architecture. Checksums detect changes, not who published the bundle.
func Open(dir string, installed, requireHost bool) (*Bundle, error) {
	absolute, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	st, err := os.Lstat(absolute)
	if err != nil {
		return nil, err
	}
	if !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("bundle must be the extracted folder, not the archive or a symlink")
	}
	root, err := os.OpenRoot(absolute)
	if err != nil {
		return nil, err
	}
	b, err := verify(root, installed, requireHost)
	if err != nil {
		root.Close()
		return nil, err
	}
	return b, nil
}

func verify(root *os.Root, installed, requireHost bool) (*Bundle, error) {
	raw, err := ReadFile(root, ManifestName, MaxManifest)
	if err != nil {
		return nil, err
	}
	manifest, err := ParseManifest(raw)
	if err != nil {
		return nil, err
	}
	arch := strings.TrimPrefix(manifest.Platform, "linux-")
	if requireHost && arch != runtime.GOARCH {
		return nil, fmt.Errorf("bundle architecture %s does not match this host's %s", arch, runtime.GOARCH)
	}
	allowed, err := verifyInventory(root, manifest, installed)
	if err != nil {
		return nil, err
	}
	if err := refuseUnlisted(root, manifest, allowed); err != nil {
		return nil, err
	}
	if err := checkExecutable(root, "bin/"+manifest.ID, arch); err != nil {
		return nil, fmt.Errorf("invalid bundle executable: %w", err)
	}
	icon, err := ReadFile(root, "icon.png", maxPayloadFile)
	if err != nil {
		return nil, err
	}
	if err := ValidateIcon(icon); err != nil {
		return nil, err
	}
	return &Bundle{Root: root, Manifest: manifest, RawManifest: raw}, nil
}

// verifyInventory answers the file names the bundle may hold.
func verifyInventory(root *os.Root, manifest Manifest, installed bool) (map[string]bool, error) {
	seen := map[string]bool{}
	for _, entry := range manifest.Files {
		if seen[entry.Path] {
			return nil, fmt.Errorf("duplicate bundle inventory entry %q", entry.Path)
		}
		seen[entry.Path] = true
		if err := checkEntry(entry, manifest.ID); err != nil {
			return nil, fmt.Errorf("invalid bundle inventory entry %q: %w", entry.Path, err)
		}
		if err := VerifyFile(root, entry); err != nil {
			return nil, err
		}
		if installed {
			if err := VerifyInstalledMode(root, entry.Path, InstalledMode(entry.Mode)); err != nil {
				return nil, err
			}
		}
	}
	for name := range ExpectedFiles(manifest.ID) {
		if !seen[name] {
			return nil, fmt.Errorf("bundle inventory has no %q", name)
		}
	}
	seen[ManifestName] = true
	seen[ReceiptName] = installed
	return seen, nil
}

func checkEntry(entry File, id string) error {
	limit, err := entry.maxSize(id)
	if err != nil {
		return err
	}
	if entry.Size < 0 || entry.Size > limit {
		return errors.New("size out of range")
	}
	if sum, err := hex.DecodeString(entry.SHA256); err != nil || len(sum) != sha256.Size || entry.SHA256 != strings.ToLower(entry.SHA256) {
		return errors.New("not a lowercase sha256")
	}
	return nil
}

func refuseUnlisted(root *os.Root, manifest Manifest, files map[string]bool) error {
	dirs := map[string]bool{".": true}
	for _, dir := range manifest.Dirs() {
		dirs[dir] = true
	}
	return fs.WalkDir(root.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && dirs[name] || d.Type().IsRegular() && files[name] {
			return nil
		}
		return fmt.Errorf("unexpected bundle entry %q; no unlisted files, links, or directories are installed or removed", name)
	})
}

func checkExecutable(root *os.Root, name, arch string) error {
	exe, err := OpenRegular(root, name)
	if err != nil {
		return err
	}
	defer exe.Close()
	object, err := elf.NewFile(exe)
	if err != nil {
		return err
	}
	defer object.Close()
	expectedMachine := elf.EM_X86_64
	if arch == "arm64" {
		expectedMachine = elf.EM_AARCH64
	}
	entryInCode := false
	for _, program := range object.Progs {
		if program.Type == elf.PT_LOAD && program.Flags&elf.PF_X != 0 && object.Entry >= program.Vaddr && object.Entry-program.Vaddr < program.Memsz {
			entryInCode = true
		}
	}
	if object.Class != elf.ELFCLASS64 || object.Data != elf.ELFDATA2LSB || object.Machine != expectedMachine || (object.OSABI != elf.ELFOSABI_NONE && object.OSABI != elf.ELFOSABI_LINUX) || (object.Type != elf.ET_EXEC && object.Type != elf.ET_DYN) || object.Entry == 0 || !entryInCode {
		return fmt.Errorf("ELF executable does not match bundle platform or has no executable entry point")
	}
	return nil
}

// OpenInstalled opens the installed bundle directory dir for app id. The
// launcher and desktop entry digests are the caller's to check.
func OpenInstalled(dir, id string) (*Bundle, Receipt, error) {
	b, err := Open(dir, true, false)
	if err != nil {
		return nil, Receipt{}, err
	}
	fail := func(e error) (*Bundle, Receipt, error) { b.Close(); return nil, Receipt{}, e }
	for _, dir := range append(b.Manifest.Dirs(), ".") {
		if err = VerifyInstalledMode(b.Root, dir, 0o700); err != nil {
			return fail(err)
		}
	}
	for _, name := range []string{ManifestName, ReceiptName} {
		if err = VerifyInstalledMode(b.Root, name, 0o600); err != nil {
			return fail(err)
		}
	}
	receipt, err := readReceipt(b.Root, b.Manifest, b.RawManifest, id)
	if err != nil {
		return fail(err)
	}
	return b, receipt, nil
}

func readReceipt(root *os.Root, m Manifest, rawManifest []byte, id string) (Receipt, error) {
	raw, err := ReadFile(root, ReceiptName, MaxReceipt)
	if err != nil {
		return Receipt{}, err
	}
	var receipt Receipt
	if err = handler.UnmarshalStrict(raw, &receipt); err != nil {
		return Receipt{}, fmt.Errorf("invalid installation receipt: %w", err)
	}
	if receipt.SchemaVersion != receiptVersion || receipt.ID != id || m.ID != id || receipt.ManifestSHA256 != Digest(rawManifest) {
		return Receipt{}, fmt.Errorf("installation receipt does not match the bundle")
	}
	return receipt, nil
}

// ReadInstalled reads which app and version the installation directory
// dir holds, without hashing its payload.
func ReadInstalled(dir, id string) (Manifest, Receipt, error) {
	st, err := os.Lstat(dir)
	if err != nil {
		return Manifest{}, Receipt{}, err
	}
	if !st.IsDir() {
		return Manifest{}, Receipt{}, fmt.Errorf("the installation is not a directory")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return Manifest{}, Receipt{}, err
	}
	defer root.Close()
	raw, err := ReadFile(root, ManifestName, MaxManifest)
	if err != nil {
		return Manifest{}, Receipt{}, err
	}
	m, err := ParseManifest(raw)
	if err != nil {
		return Manifest{}, Receipt{}, err
	}
	receipt, err := readReceipt(root, m, raw, id)
	if err != nil {
		return Manifest{}, Receipt{}, err
	}
	exe, err := OpenRegular(root, "bin/"+id)
	if err != nil {
		return Manifest{}, Receipt{}, err
	}
	_ = exe.Close()
	return m, receipt, nil
}

// Populate copies src's payload and manifest into the empty directory
// dest at their installed modes and returns the names it created, in
// order; on its own failure it has removed the file it failed on.
func Populate(src *Bundle, dest *os.Root) ([]string, error) {
	var created []string
	for _, dir := range src.Manifest.Dirs() {
		if err := dest.Mkdir(dir, 0o700); err != nil {
			return created, err
		}
		created = append(created, dir)
	}
	for _, entry := range src.Manifest.Files {
		if err := CopyFile(src.Root, dest, entry); err != nil {
			return created, err
		}
		created = append(created, entry.Path)
	}
	if err := WriteFile(dest, ManifestName, src.RawManifest, 0o600); err != nil {
		return created, err
	}
	return append(created, ManifestName), nil
}

// OpenRegular opens name under root without following a final symlink or blocking on a FIFO, and refuses anything but a regular file.
func OpenRegular(root *os.Root, name string) (*os.File, error) {
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		f.Close()
		return nil, fmt.Errorf("bundle/installation entry %q must be a regular file", name)
	}
	return f, nil
}

// ReadFile reads the regular file name under root, refusing one past limit bytes; limit is held to MaxExecutable.
func ReadFile(root *os.Root, name string, limit int64) ([]byte, error) {
	limit = min(max(limit, 0), MaxExecutable)
	f, err := OpenRegular(root, name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("entry %q exceeds its size limit", name)
	}
	return b, nil
}

// VerifyFile checks entry's size and sha256 under root.
func VerifyFile(root *os.Root, entry File) error {
	f, err := OpenRegular(root, entry.Path)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	//gofastr:allow(intwrap) entry.Size is refused past maxSize when the manifest is read (Open)
	n, err := io.Copy(h, io.LimitReader(f, entry.Size+1))
	if err != nil {
		return err
	}
	if n != entry.Size || hex.EncodeToString(h.Sum(nil)) != entry.SHA256 {
		return fmt.Errorf("bundle checksum or size mismatch for %q", entry.Path)
	}
	return nil
}

// CopyFile copies entry from source to a new file in dest at its installed mode and refuses bytes that no longer match the entry.
func CopyFile(source, dest *os.Root, entry File) (err error) {
	in, err := OpenRegular(source, entry.Path)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := dest.OpenFile(entry.Path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, InstalledMode(entry.Mode))
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = dest.Remove(entry.Path)
		}
	}()
	h := sha256.New()
	//gofastr:allow(intwrap) entry.Size is refused past maxSize when the manifest is read (Open)
	n, err := io.Copy(io.MultiWriter(out, h), io.LimitReader(in, entry.Size+1))
	err = errors.Join(err, out.Close())
	if err != nil {
		return err
	}
	if n != entry.Size || hex.EncodeToString(h.Sum(nil)) != entry.SHA256 {
		return fmt.Errorf("bundle changed while copying %q", entry.Path)
	}
	return nil
}

// VerifyInstalledMode refuses name under root unless this user owns it with exactly mode and no symlink, setuid, setgid or sticky bit.
func VerifyInstalledMode(root *os.Root, name string, mode fs.FileMode) error {
	st, err := root.Lstat(name)
	if err != nil {
		return err
	}
	stat, ok := st.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != uint32(os.Geteuid()) || st.Mode().Perm() != mode || st.Mode()&(os.ModeSymlink|os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 {
		return fmt.Errorf("owner or permissions changed for %q", name)
	}
	return nil
}

// OpenDirectory opens the absolute directory name from / without following
// a symlink, creating missing parts owner-only when create is set, and
// refuses a directory DirectoryPolicy refuses. Existing modes are kept.
func OpenDirectory(name string, create bool) (*os.Root, error) {
	if !filepath.IsAbs(name) {
		return nil, fmt.Errorf("installation path must be absolute")
	}
	root, err := os.OpenRoot("/")
	if err != nil {
		return nil, err
	}
	parts := strings.Split(strings.TrimPrefix(filepath.Clean(name), "/"), "/")
	walked := "/"
	for _, part := range parts {
		walked = filepath.Join(walked, part)
		next, err := openPart(root, part, name, walked, create)
		root.Close()
		if err != nil {
			return nil, err
		}
		root = next
	}
	if err := checkInstallDirectory(root, name, walked); err != nil {
		root.Close()
		return nil, err
	}
	return root, nil
}

// openPart opens part, the directory at walked on the way to name.
func openPart(root *os.Root, part, name, walked string, create bool) (*os.Root, error) {
	st, err := root.Lstat(part)
	if os.IsNotExist(err) && create {
		if err = root.Mkdir(part, 0o700); err == nil {
			st, err = root.Lstat(part)
		}
	}
	if err != nil {
		return nil, err
	}
	if !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("refusing non-directory or symlink in installation path %q", name)
	}
	stat, ok := st.Sys().(*syscall.Stat_t)
	if !ok || !DirectoryPolicy(stat.Uid, st.Mode(), fileperm.OnlyOwnerWrites(walked, st), false) {
		return nil, fmt.Errorf("refusing foreign-owned or writable ancestor in installation path %q: %s has mode %04o and owner %d; make it yours and run chmod go-w on it", name, walked, st.Mode().Perm(), statUID(stat))
	}
	return root.OpenRoot(part)
}

func checkInstallDirectory(root *os.Root, name, walked string) error {
	st, err := root.Stat(".")
	if err != nil {
		return err
	}
	stat, ok := st.Sys().(*syscall.Stat_t)
	if !ok || !DirectoryPolicy(stat.Uid, st.Mode(), fileperm.OnlyOwnerWrites(walked, st), true) {
		return fmt.Errorf("installation directory %q must be owned by the current user and not writable by others or by a shared group; run chmod go-w on it", name)
	}
	return nil
}

func statUID(st *syscall.Stat_t) int64 {
	if st == nil {
		return -1
	}
	return int64(st.Uid)
}

// DirectoryPolicy reports whether a directory with this owner and mode may
// sit in an installation path. private is [fileperm.OnlyOwnerWrites].
func DirectoryPolicy(owner uint32, mode fs.FileMode, private, leaf bool) bool {
	uid := uint32(os.Geteuid())
	if leaf {
		return owner == uid && private
	}
	return (owner == uid || owner == 0) && (private || mode&os.ModeSticky != 0)
}
