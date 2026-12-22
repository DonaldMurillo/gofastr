package devbrowser

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/DonaldMurillo/gofastr/internal/filelock"
	"github.com/DonaldMurillo/gofastr/internal/procalive"
)

const (
	profilePrefix = "gofastr-dev-browser-"
	profileRecord = "gofastr.lock"
	asideSuffix   = "-old"
	recordBytes   = 64
	removeWait    = 5 * time.Second
	unnamedAge    = time.Hour
)

type profile struct {
	dir    string
	record *os.File
}

func newProfile() (*profile, error) {
	dir, err := os.MkdirTemp("", profilePrefix)
	if err != nil {
		return nil, err
	}
	p := &profile{dir: dir}
	p.record, err = os.OpenFile(filepath.Join(dir, profileRecord), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err == nil {
		err = filelock.Lock(p.record)
	}
	if err != nil {
		p.remove()
		return nil, err
	}
	return p, nil
}

func (p *profile) usedBy(browser *os.Process) error {
	id := procalive.Identify(browser.Pid)
	_, err := fmt.Fprintf(p.record, "%d %d\n", id.PID, id.Start)
	return err
}

func (p *profile) remove() {
	p.record.Close()
	_ = chromedptest.RemoveProfile(setAside(p.dir), removeWait, func(dir string) error {
		root, err := os.OpenRoot(dir)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		return empty(root)
	})
}

func SweepProfiles() {
	temp := os.TempDir()
	entries, _ := os.ReadDir(temp)
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), profilePrefix) {
			continue
		}
		listed, err := e.Info()
		if err != nil || !listed.IsDir() || !ownedByUser(listed) {
			continue
		}
		dir := filepath.Join(temp, e.Name())
		root, err := openListed(dir, listed)
		if err != nil {
			continue
		}
		left := abandoned(root)
		root.Close()
		if !left {
			continue
		}
		if root, err = openListed(setAside(dir), listed); err == nil {
			_ = empty(root)
		}
	}
}

// setAside renames dir, since a process of the browser that is still ending writes by the old name.
// Windows refuses while anything holds dir open.
func setAside(dir string) string {
	if aside := dir + asideSuffix; !strings.HasSuffix(dir, asideSuffix) && os.Rename(dir, aside) == nil {
		return aside
	}
	return dir
}

func openListed(dir string, listed fs.FileInfo) (*os.Root, error) {
	// The dot makes a pipe an error at once: opening one by its own name waits for a writer.
	root, err := os.OpenRoot(dir + string(filepath.Separator) + ".")
	if err != nil {
		return nil, err
	}
	if now, err := root.Stat("."); err != nil || !os.SameFile(listed, now) {
		root.Close()
		return nil, fs.ErrNotExist
	}
	return root, nil
}

func abandoned(root *os.Root) bool {
	info, err := root.Lstat(profileRecord)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	f, err := root.OpenFile(profileRecord, os.O_RDWR, 0)
	if err != nil {
		return false
	}
	defer f.Close()
	if free, _ := filelock.TryLock(f); !free {
		return false
	}
	var id procalive.Identity
	if _, err := fmt.Fscanf(io.LimitReader(f, recordBytes), "%d %d\n", &id.PID, &id.Start); err != nil {
		return time.Since(info.ModTime()) > unnamedAge
	}
	return !id.Alive()
}

func empty(root *os.Root) error {
	defer root.Close()
	entries, err := fs.ReadDir(root.FS(), ".")
	for _, e := range entries {
		if e.Name() != profileRecord {
			err = cmp.Or(err, root.RemoveAll(e.Name()))
		}
	}
	if err != nil {
		return err
	}
	if err := root.Remove(profileRecord); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	root.Close()
	return os.Remove(filepath.Clean(root.Name()))
}
