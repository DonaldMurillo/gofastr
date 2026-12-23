//go:build windows

package desktopcmd

import (
	"fmt"
	"os"
	"path/filepath"
)

func prepareDesktopRun(binary string) error {
	loader, err := fetchWebView2Loader()
	if err != nil {
		return err
	}
	dir := filepath.Dir(binary)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create private desktop run folder: %w", err)
	}
	staged, err := writeArtifactTemp(dir, ".WebView2Loader-*.dll", loader, 0o600)
	if err != nil {
		return fmt.Errorf("stage WebView2 loader: %w", err)
	}
	defer os.Remove(staged)
	if err := replaceArtifact(staged, filepath.Join(dir, "WebView2Loader.dll")); err != nil {
		return fmt.Errorf("install WebView2Loader.dll: %w", err)
	}
	return nil
}

func writeArtifactTemp(dir, pattern string, data []byte, mode os.FileMode) (string, error) {
	f, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return "", err
	}
	path := f.Name()
	if _, err := f.Write(data); err != nil {
		f.Close()
		os.Remove(path)
		return "", err
	}
	if err := f.Close(); err != nil {
		os.Remove(path)
		return "", err
	}
	if err := os.Chmod(path, mode); err != nil {
		os.Remove(path)
		return "", err
	}
	return path, nil
}
