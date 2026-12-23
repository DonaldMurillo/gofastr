package desktopcmd

import (
	"debug/macho"
	"debug/pe"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/DonaldMurillo/gofastr/internal/ancestor"
	"github.com/DonaldMurillo/gofastr/internal/appresources"
	"github.com/DonaldMurillo/gofastr/internal/linuxbundle"
)

const builtResourcesVar = "github.com/DonaldMurillo/gofastr/battery/desktop.builtResources"

// listDesktopResources answers nil without a --resources folder.
func listDesktopResources(f desktopBuildFlags, targetOS string) ([]appresources.File, error) {
	if f.resources == "" {
		return nil, nil
	}
	if targetOS == "linux" && (f.format == "" || f.format == "executable") {
		return nil, fmt.Errorf("--resources needs --format=deb or --format=tar.gz on Linux: a plain executable carries no folder")
	}
	root, err := os.OpenRoot(f.resources)
	if err != nil {
		return nil, fmt.Errorf("--resources: %w", err)
	}
	defer root.Close()
	for _, pair := range [][2]string{{f.out, f.resources}, {f.resources, f.out}} {
		if inside, err := insideFolder(pair[0], pair[1]); err != nil {
			return nil, fmt.Errorf("--resources: %w", err)
		} else if inside {
			return nil, fmt.Errorf("--resources %s and the output folder %s must not hold each other: a build replaces what it wrote there", f.resources, f.out)
		}
	}
	files, err := appresources.List(root)
	if err != nil {
		return nil, fmt.Errorf("--resources %s: %w", f.resources, err)
	}
	if targetOS == "darwin" {
		if err := refuseNestedBundles(files); err != nil {
			return nil, err
		}
	}
	return files, nil
}

// insideFolder reports whether name is folder or sits in it. Either may not exist yet.
func insideFolder(name, folder string) (bool, error) {
	want, err := os.Stat(folder)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	start, err := filepath.Abs(name)
	if err != nil {
		return false, err
	}
	if real, err := filepath.EvalSymlinks(start); err == nil {
		start = real
	}
	_, inside, err := ancestor.Find(start, func(dir string) (bool, error) {
		st, err := os.Stat(dir)
		return err == nil && os.SameFile(st, want), nil
	})
	return inside, err
}

func copyDesktopResources(f desktopBuildFlags, dest string) error {
	//gofastr:allow(worldreadable) a packaged app is a public artifact: it holds no state or secret
	if err := os.Mkdir(dest, 0o755); err != nil {
		return err
	}
	src, err := os.OpenRoot(f.resources)
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := os.OpenRoot(dest)
	if err != nil {
		return err
	}
	defer dst.Close()
	return appresources.Copy(src, dst, f.resourceFiles)
}

func linuxResourceEntries(f desktopBuildFlags) []linuxArchiveEntry {
	var entries []linuxArchiveEntry
	for _, file := range f.resourceFiles {
		mode := int64(0o644)
		if file.Exec {
			mode = 0o755
		}
		entries = append(entries, linuxbundle.Entry{
			Name:   appresources.Dir + "/" + file.Path,
			Mode:   mode,
			Source: filepath.Join(f.resources, filepath.FromSlash(file.Path)),
		})
	}
	return entries
}

// codesign seals a nested bundle as a whole; signing its files one by one would break it.
func refuseNestedBundles(files []appresources.File) error {
	for _, f := range files {
		for part := range strings.SplitSeq(f.Path, "/") {
			switch ext := strings.ToLower(filepath.Ext(part)); ext {
			case ".app", ".framework", ".xpc", ".bundle":
				return fmt.Errorf("--resources holds %q, inside a macOS %s bundle, which this build cannot sign; package plain executables and libraries", f.Path, ext)
			}
		}
	}
	return nil
}

func machOCode(dir string, files []appresources.File) []string {
	var code []string
	for _, f := range files {
		if name := filepath.Join(dir, filepath.FromSlash(f.Path)); isMachOCode(name) {
			code = append(code, name)
		}
	}
	return code
}

func isMachOCode(name string) bool {
	kind := macho.Type(0)
	if fat, err := macho.OpenFat(name); err == nil {
		kind = fat.Arches[0].Type
		_ = fat.Close()
	} else if thin, err := macho.Open(name); err == nil {
		kind = thin.Type
		_ = thin.Close()
	}
	return kind == macho.TypeExec || kind == macho.TypeDylib || kind == macho.TypeBundle
}

func unsignedPE(dir string, files []appresources.File) ([]string, error) {
	var unsigned []string
	for _, f := range files {
		if ext := strings.ToLower(filepath.Ext(f.Path)); ext != ".exe" && ext != ".dll" {
			continue
		}
		name := filepath.Join(dir, filepath.FromSlash(f.Path))
		signed, err := hasPESignature(name)
		if err != nil {
			return nil, fmt.Errorf("--resources: %s is not a Windows program or library: %w", f.Path, err)
		}
		if !signed {
			unsigned = append(unsigned, name)
		}
	}
	return unsigned, nil
}

func hasPESignature(name string) (bool, error) {
	file, err := pe.Open(name)
	if err != nil {
		return false, err
	}
	defer file.Close()
	switch header := file.OptionalHeader.(type) {
	case *pe.OptionalHeader64:
		return header.DataDirectory[pe.IMAGE_DIRECTORY_ENTRY_SECURITY].Size != 0, nil
	case *pe.OptionalHeader32:
		return header.DataDirectory[pe.IMAGE_DIRECTORY_ENTRY_SECURITY].Size != 0, nil
	}
	return false, errors.New("no optional header")
}
