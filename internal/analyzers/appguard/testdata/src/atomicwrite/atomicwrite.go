package atomicwrite

import (
	"os"
	"path/filepath"
	"testing"
)

func badStateWrite(dir string, data []byte) error {
	return os.WriteFile(filepath.Join(dir, "state.json"), data, 0o600) // want "non-atomic os.WriteFile"
}

func badConfigWrite(configPath string, data []byte) error {
	return os.WriteFile(configPath, data, 0o600) // want "non-atomic os.WriteFile"
}

func goodTempWrite(dir string, data []byte) error {
	tmp := filepath.Join(dir, "state.json.tmp")
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, "state.json"))
}

func goodPlainText(dir string, body []byte) error {
	return os.WriteFile(filepath.Join(dir, "README.md"), body, 0o644)
}

func goodTestingHelper(t *testing.T, data []byte) error {
	return os.WriteFile(filepath.Join(t.TempDir(), "state.json"), data, 0o600)
}

func goodMkdirTemp(data []byte) error {
	tmpDir, err := os.MkdirTemp("", "test-*")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(tmpDir, "config.json"), data, 0o600)
}
