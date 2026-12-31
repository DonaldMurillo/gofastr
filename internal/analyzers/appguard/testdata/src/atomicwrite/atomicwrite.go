package atomicwrite

import (
	"os"
	"path/filepath"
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
