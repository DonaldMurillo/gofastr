package b

import (
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
)

func refuseLink(name string) error {
	fi, err := os.Lstat(name)
	if err != nil {
		return err
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return errors.New("symlink")
	}
	return nil
}

// A verified guard on the request name quiets the fs.FS read.
func serveGuarded(w http.ResponseWriter, r *http.Request, sheets fs.FS, name string) {
	if err := refuseLink(name); err != nil {
		http.NotFound(w, r)
		return
	}
	data, err := fs.ReadFile(sheets, name)
	if err == nil {
		_, _ = w.Write(data)
	}
}

// A read-only OpenFile is a read.
func openReadOnly(baseDir, name string) (*os.File, error) {
	return os.OpenFile(filepath.Join(baseDir, name), os.O_RDONLY, 0) // want `read under a root with lexical containment only`
}
