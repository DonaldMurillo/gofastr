package c

import "os"

// The Name() of a file this function opened, not minted, may pre-exist.
func openedNamed(path string, data []byte) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	f.Close()
	return os.WriteFile(f.Name(), data, 0o600) // want `os\.WriteFile mode 0o600 applies only at create`
}
