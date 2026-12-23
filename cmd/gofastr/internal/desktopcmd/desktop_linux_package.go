package desktopcmd

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/internal/linuxbundle"
)

func buildLinuxDeb(f desktopBuildFlags, name, arch string) error {
	if _, err := linuxBundleRoot(f, name, arch); err != nil {
		return err
	}
	deb := linuxbundle.Deb{
		Manifest:   linuxBundleManifest{ID: f.id, Name: name, Version: f.version, Platform: "linux-" + arch, EmbeddedScheme: f.scheme},
		Maintainer: f.maintainer,
	}
	if err := deb.Check(); err != nil {
		return err
	}
	err := buildLinuxPackage(f, arch, deb.FileName(), func(dst io.WriteSeeker, executable string, icon []byte) error {
		payload := append(linuxResourceEntries(f), linuxArchiveEntry{Name: "bin/" + f.id, Mode: 0o755, Source: executable})
		return deb.Write(dst, icon, payload)
	})
	if err != nil {
		return err
	}
	cli.Info("Opens in the software installer of Debian 12, Ubuntu 22.04 and later systems built on them, which adds GTK 3 and WebKitGTK 4.1. The app does not update itself: publish a new package.")
	return nil
}

// buildLinuxPackage moves the file that write makes to destination in the output folder.
func buildLinuxPackage(f desktopBuildFlags, arch, destination string, write func(dst io.WriteSeeker, executable string, icon []byte) error) error {
	ldflags, err := linuxLinkerFlags(f)
	if err != nil {
		return err
	}
	icon, err := linuxBundleIcon(f.icon)
	if err != nil {
		return err
	}
	output, err := openLinuxOutput(f.out, destination)
	if err != nil {
		return err
	}
	defer output.Close()
	stage, err := os.MkdirTemp(f.out, ".linux-desktop-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	executable := filepath.Join(stage, "app")
	if err := buildLinuxExecutable(f, arch, ldflags, executable); err != nil {
		return err
	}
	if err := writeLinuxPackage(filepath.Join(stage, "package"), func(dst io.WriteSeeker) error { return write(dst, executable, icon) }); err != nil {
		return err
	}
	if err := output.Rename(filepath.Join(filepath.Base(stage), "package"), destination); err != nil {
		return err
	}
	cli.Success("Wrote %s", filepath.Join(f.out, destination))
	return nil
}

// openLinuxOutput refuses to replace anything but a regular file.
func openLinuxOutput(dir, destination string) (*os.Root, error) {
	if strings.ContainsRune(dir, 0) {
		return nil, fmt.Errorf("invalid output directory")
	}
	//gofastr:allow(worldreadable) dist holds public release artifacts, not state or secrets
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	output, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	st, err := output.Lstat(destination)
	if err == nil && !st.Mode().IsRegular() {
		err = fmt.Errorf("refusing non-regular archive destination %s", destination)
	}
	if err != nil && !os.IsNotExist(err) {
		output.Close()
		return nil, err
	}
	return output, nil
}

func writeLinuxPackage(name string, write func(io.WriteSeeker) error) error {
	//gofastr:allow(worldreadable) the release artifact is intentionally public
	file, err := os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	err = write(file)
	if err == nil {
		//gofastr:allow(worldreadable) the release artifact is intentionally public
		err = file.Chmod(0o644)
	}
	if closed := file.Close(); err == nil {
		err = closed
	}
	return err
}

func linuxLinkerFlags(f desktopBuildFlags) (string, error) {
	ldflags, err := linuxDesktopLinkerFlags(f.scheme)
	if err != nil {
		return "", err
	}
	extra, err := extraLinkerFlags(f)
	return ldflags + extra, err
}

func buildLinuxExecutable(f desktopBuildFlags, arch, ldflags, out string) error {
	cli.Info("Building %s (linux/%s, CGO_ENABLED=0)...", f.pkg, arch)
	cmd := exec.Command("go", "build", "-trimpath", "-ldflags", ldflags, "-o", out, f.pkg)
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+arch)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("build: %w", err)
	}
	return nil
}
