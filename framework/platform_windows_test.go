//go:build windows

package framework

import (
	"path/filepath"
	"testing"
)

func testExecutablePath(path string) string {
	if filepath.Ext(path) == "" {
		return path + ".exe"
	}
	return path
}

func requireSIGTERMForTest(t *testing.T) {
	t.Helper()
	t.Skip("self-signalling SIGTERM is not portable on Windows")
}

func sendSIGTERMForTest(t *testing.T) { t.Helper() }
