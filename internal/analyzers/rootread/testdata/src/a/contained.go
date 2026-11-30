package a

import (
	"embed"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// loadContained reads the resolved path after checking it is under the
// resolved root: the fix posture, quiet.
func (w *warehouse) loadContained(ref string) ([]byte, error) {
	root, err := filepath.EvalSymlinks(w.shelfRoot)
	if err != nil {
		return nil, err
	}
	real, err := filepath.EvalSymlinks(filepath.Join(w.shelfRoot, ref))
	if err != nil {
		return nil, err
	}
	if !strings.HasPrefix(real, root+string(os.PathSeparator)) {
		return nil, errors.New("escapes")
	}
	return os.ReadFile(real)
}

//go:embed contained.go
var bundled embed.FS

type site struct{ files embed.FS }

// An embed.FS cannot hold a symlink, request name or not.
func (s *site) serveEmbedded(w http.ResponseWriter, r *http.Request) {
	f, err := s.files.Open(r.URL.Path)
	if err == nil {
		_ = f.Close()
	}
	_ = bundled
}
