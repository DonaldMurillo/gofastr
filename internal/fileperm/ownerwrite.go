package fileperm

import (
	"os"
	"path/filepath"

	"github.com/DonaldMurillo/gofastr/internal/atomicfile"
)

// WriteOwnerOnly writes data to path as an owner-only file, on create and
// on overwrite alike.
func WriteOwnerOnly(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	return fillOwnerOnly(f, data)
}

// WriteNewOwnerOnly is WriteOwnerOnly for a file that must not exist yet:
// an existing file or symlink, dangling or not, is refused with an
// fs.ErrExist error, and a failed write removes the file it created.
func WriteNewOwnerOnly(path string, data []byte) error {
	return createExclusive(path, data, fillOwnerOnly)
}

// PublishNewOwnerOnly is WriteNewOwnerOnly for a file another process may
// read the moment it exists: data is written, synced and closed in a
// temporary file and hard-linked to path, so a reader finds no file or
// the whole of it.
func PublishNewOwnerOnly(path string, data []byte) error {
	return publishExclusive(path, data, fillSynced)
}

func publishExclusive(path string, data []byte, fill func(*os.File, []byte) error) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if err := fill(tmp, data); err != nil {
		return err
	}
	return os.Link(tmp.Name(), path)
}

func fillSynced(f *os.File, data []byte) error {
	err := RestrictOpenFile(f)
	if err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

func createExclusive(path string, data []byte, fill func(*os.File, []byte) error) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if err := fill(f, data); err != nil {
		_ = os.Remove(path)
		return err
	}
	return nil
}

// ReplaceOwnerOnly is WriteOwnerOnly through atomicfile.WriteFile, for a
// file a crash must not leave empty or half-written.
func ReplaceOwnerOnly(path string, data []byte) error {
	return atomicfile.WriteFile(path, data, RestrictOpenFile)
}

func fillOwnerOnly(f *os.File, data []byte) error {
	if err := RestrictOpenFile(f); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// CreateOwnerOnly opens path for writing as an owner-only file, truncating
// one that exists, for a write too large to hold in memory. The caller
// closes it.
func CreateOwnerOnly(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return nil, err
	}
	return restrictedHandle(f)
}

func restrictedHandle(f *os.File) (*os.File, error) {
	if err := RestrictOpenFile(f); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// SeedOwnerOnly creates path as an empty owner-only file, or tightens the
// one there, for a file another library opens next.
func SeedOwnerOnly(path string) error {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	return tightenAndClose(f)
}

func tightenAndClose(f *os.File) error {
	if err := RestrictOpenFile(f); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}
