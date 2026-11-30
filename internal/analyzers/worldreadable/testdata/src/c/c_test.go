package c

import "os"

// A test's own fixture file is not app state.
func WriteFixture(dir string, data []byte) error {
	return os.WriteFile(dir+"/state.json", data, 0o644)
}
