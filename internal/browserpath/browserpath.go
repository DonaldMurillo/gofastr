// Package browserpath resolves the Chrome, Chromium or Edge executable
// chromedp launches.
package browserpath

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
)

var pathNames = []string{"chrome", "chromium", "chromium-browser", "google-chrome", "google-chrome-stable", "msedge"}

// Find returns the browser executable to launch and whether one was found.
func Find() (string, bool) {
	if p := os.Getenv("GOFASTR_BROWSER_PATH"); p != "" {
		if executable(p) {
			return p, true
		}
	}
	for _, name := range pathNames {
		if path, err := exec.LookPath(name); err == nil {
			return path, true
		}
	}
	for _, path := range candidates() {
		if path == "" {
			continue
		}
		if executable(path) {
			return path, true
		}
	}
	return "", false
}

func executable(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && (runtime.GOOS == "windows" || info.Mode().Perm()&0o111 != 0)
}

var candidates = installLocations

func installLocations() []string {
	switch runtime.GOOS {
	case "windows":
		var out []string
		for _, root := range []string{os.Getenv("ProgramFiles"), os.Getenv("ProgramFiles(x86)"), os.Getenv("LOCALAPPDATA")} {
			if root == "" {
				continue
			}
			for _, rel := range []string{
				`Google\Chrome\Application\chrome.exe`,
				`Microsoft\Edge\Application\msedge.exe`,
				`Chromium\Application\chrome.exe`,
			} {
				out = append(out, filepath.Join(root, rel))
			}
		}
		return out
	case "darwin":
		rels := []string{
			"Google Chrome.app/Contents/MacOS/Google Chrome",
			"Chromium.app/Contents/MacOS/Chromium",
			"Microsoft Edge.app/Contents/MacOS/Microsoft Edge",
		}
		roots := []string{"/Applications"}
		if home, err := os.UserHomeDir(); err == nil {
			roots = append(roots, filepath.Join(home, "Applications"))
		}
		var out []string
		for _, root := range roots {
			for _, rel := range rels {
				out = append(out, filepath.Join(root, rel))
			}
		}
		return out
	default:
		return []string{
			"/usr/bin/google-chrome",
			"/usr/bin/chromium",
			"/usr/bin/chromium-browser",
			"/usr/bin/microsoft-edge",
			"/snap/bin/chromium",
			"/opt/google/chrome/chrome",
		}
	}
}
