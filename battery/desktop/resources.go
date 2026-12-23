package desktop

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"github.com/DonaldMurillo/gofastr/internal/appresources"
)

// ResourcesEnv names the absolute folder ResourceDir answers in a build
// that packaged none, so an app run from source finds its files.
const ResourcesEnv = "GOFASTR_DESKTOP_RESOURCES"

// builtResources is "1" in an app `gofastr desktop build --resources`
// packaged a folder with.
var builtResources string

// ResourceDir returns the absolute path of the folder `gofastr desktop build
// --resources` packaged with the app. Treat it as read-only: an update
// replaces it. Without a packaged folder it answers the one ResourcesEnv
// names, and errors when that is unset.
func ResourceDir() (string, error) {
	dir := os.Getenv(ResourcesEnv)
	switch {
	case builtResources != "":
		exe, err := os.Executable()
		if err != nil {
			return "", fmt.Errorf("desktop: resolve the app's executable: %w", err)
		}
		if exe, err = filepath.EvalSymlinks(exe); err != nil {
			return "", fmt.Errorf("desktop: resolve the app's executable: %w", err)
		}
		dir = packagedResources(runtime.GOOS, exe)
	case dir == "":
		return "", fmt.Errorf("desktop: this build has no resources folder: build with gofastr desktop build --resources=<dir>, or set %s to the folder while developing", ResourcesEnv)
	case !filepath.IsAbs(dir):
		return "", fmt.Errorf("desktop: %s must be absolute, got %q", ResourcesEnv, dir)
	}
	st, err := os.Stat(dir)
	if err == nil && !st.IsDir() {
		err = errors.New("not a folder")
	}
	if err != nil {
		return "", fmt.Errorf("desktop: open the resources folder: %w", err)
	}
	return dir, nil
}

// packagedResources is where a build for goos puts the folder of the app
// whose executable is exe.
func packagedResources(goos, exe string) string {
	dir := filepath.Dir(exe)
	switch goos {
	case "darwin": // <Name>.app/Contents/MacOS/<Name>
		return filepath.Join(filepath.Dir(dir), "Resources", appresources.Dir)
	case "windows":
		return appresources.BesideExe(exe)
	}
	return filepath.Join(filepath.Dir(dir), appresources.Dir) // bin/<id>
}
