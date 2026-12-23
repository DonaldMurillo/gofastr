package desktop

import (
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"

	"github.com/DonaldMurillo/gofastr/battery/desktop/internal/datadir"
	"github.com/DonaldMurillo/gofastr/internal/fileperm"
)

// DataDirEnv names the absolute base-directory override for DataDir.
const DataDirEnv = datadir.Env

// DataDir returns the per-app data directory under os.UserConfigDir, creating it 0700.
func DataDir(id string) (string, error) {
	dir, err := dataDirPath(id)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("desktop: create data dir %s: %w", dir, err)
	}
	if err := fileperm.Restrict(dir, true); err != nil {
		return "", fmt.Errorf("desktop: restrict data dir: %w", err)
	}
	return dir, nil
}

func resolveDataDir(override, id string) (string, error) {
	if override == "" {
		return DataDir(id)
	}
	if err := fileperm.MkdirPrivate(override); err != nil {
		return "", fmt.Errorf("desktop: create data dir %s: %w", override, err)
	}
	return override, nil
}

func dataDirPath(id string) (string, error) {
	if err := validateAppID(id); err != nil {
		return "", err
	}
	base, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("desktop: resolve user config dir: %w", err)
	}
	if v := datadir.Override(); v != "" {
		if !filepath.IsAbs(v) {
			return "", fmt.Errorf("desktop: %s must be absolute, got %q", DataDirEnv, v)
		}
		base = v
	}
	return filepath.Join(base, id), nil
}

func randomToken() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b[:]), nil
}
