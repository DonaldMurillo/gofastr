package desktopcmd

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
)

func buildLinuxDesktop(f desktopBuildFlags, name string) error {
	arch := os.Getenv("GOARCH")
	if arch == "" {
		arch = runtime.GOARCH
	}
	if arch != "amd64" && arch != "arm64" {
		return fmt.Errorf("Linux desktop supports amd64 and arm64, not %q", arch)
	}
	if name == "." || name == ".." {
		return fmt.Errorf("--name must name an executable, not a directory")
	}
	if f.sign != "" || f.noSign || f.notarize || f.entitlements != "" {
		return fmt.Errorf("signing and notarization flags are macOS-only")
	}
	switch f.format {
	case "tar.gz":
		return buildLinuxDesktopArchive(f, name, arch)
	case "deb":
		return buildLinuxDeb(f, name, arch)
	}
	return buildLinuxPlainExecutable(f, name, arch)
}

func buildLinuxPlainExecutable(f desktopBuildFlags, name, arch string) error {
	ldflags, err := linuxLinkerFlags(f)
	if err != nil {
		return err
	}
	if f.icon != "" {
		return fmt.Errorf("Linux desktop icon packaging is not implemented; the output is a plain executable")
	}
	//gofastr:allow(worldreadable) dist contains public release binaries, no application state or secrets
	if err := os.MkdirAll(f.out, 0755); err != nil {
		return err
	}
	exe := filepath.Join(f.out, name)
	if err := buildLinuxExecutable(f, arch, ldflags, exe); err != nil {
		return err
	}
	cli.Success("Wrote %s", exe)
	cli.Info("Runtime requires GTK 3 and WebKitGTK 4.1 in a graphical Linux session")
	if f.scheme != "" {
		cli.Info("URL activation requires an existing local Unix session bus; no OS protocol association is installed")
	}
	return nil
}

func linuxDesktopLinkerFlags(scheme string) (string, error) {
	if scheme != "" && !desktopSchemeRe.MatchString(scheme) {
		return "", fmt.Errorf("--scheme %q must match %s", scheme, desktopSchemeRe.String())
	}
	flags := "-s -w"
	if scheme != "" {
		flags += " -X github.com/DonaldMurillo/gofastr/battery/desktop.builtDeepLinkScheme=" + scheme
	}
	return flags, nil
}
