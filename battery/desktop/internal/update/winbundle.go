package update

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/DonaldMurillo/gofastr/internal/appresources"
	"github.com/DonaldMurillo/gofastr/internal/winversion"
)

// WebView2LoaderName is the loader DLL a Windows desktop build ships beside its executable.
const WebView2LoaderName = "WebView2Loader.dll"

// WindowsBundleFiles names the files every Windows update archive's root directory holds, in swap order: the executable first.
func WindowsBundleFiles(name string) []string {
	return []string{name + ".exe", WebView2LoaderName}
}

// CheckWindowsBundle refuses an extracted Windows bundle root that holds
// anything other than WindowsBundleFiles(name) as regular files and, when
// the build packaged one, the <name>.resources folder.
func CheckWindowsBundle(dir, name string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("%w: bundle root unreadable", ErrBadArchive)
	}
	want, folder := WindowsBundleFiles(name), appresources.BesideExe(name+".exe")
	files := 0
	for _, e := range entries {
		switch {
		case slices.Contains(want, e.Name()) && e.Type().IsRegular():
			files++
		case e.Name() != folder || !e.IsDir():
			return fmt.Errorf("%w: a Windows bundle holds %s, %s and at most a %s folder beside them", ErrBadArchive, want[0], want[1], folder)
		}
	}
	if files != len(want) {
		return fmt.Errorf("%w: a Windows bundle holds both %s and %s", ErrBadArchive, want[0], want[1])
	}
	return nil
}

// ReadWindowsBundleInfo reads the identity the bundle's executable
// declares in its version resource, GoFastrAppID and ProductVersion, and
// refuses a resources folder other than the one its GoFastrResources
// names. `gofastr desktop build` writes all three, before signing.
func ReadWindowsBundleInfo(dir, name string) (BundleInfo, error) {
	exe := filepath.Join(dir, name+".exe")
	info, err := ReadExeInfo(exe)
	if err != nil {
		return BundleInfo{}, err
	}
	if got, err := folderDigest(appresources.BesideExe(exe)); err != nil || got != info.Resources {
		return BundleInfo{}, fmt.Errorf("%w: its resources folder is not the one %s.exe was built with", ErrBadArchive, name)
	}
	return info, nil
}

// folderDigest is the digest of the resources folder dir, "" when there is none.
func folderDigest(dir string) (string, error) {
	root, err := os.OpenRoot(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer root.Close()
	return appresources.Digest(root)
}

// ReadExeInfo reads the identity a desktop build's executable declares.
func ReadExeInfo(exe string) (BundleInfo, error) {
	strs, err := winversion.ReadFile(exe)
	if err != nil {
		return BundleInfo{}, fmt.Errorf("%w: no version resource", ErrBadBundleInfo)
	}
	info := BundleInfo{Identifier: strs[winversion.KeyAppID], ShortVersion: strs[winversion.KeyProductVersion], Resources: strs[winversion.KeyResources]}
	if info.Identifier == "" || info.ShortVersion == "" {
		return BundleInfo{}, fmt.Errorf("%w: the version resource has no %s or %s; rebuild with gofastr desktop build", ErrBadBundleInfo, winversion.KeyAppID, winversion.KeyProductVersion)
	}
	return info, nil
}
