package desktopcmd

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/internal/appresources"
)

func buildMacDesktop(f desktopBuildFlags, name string) error {
	if err := checkUpdateVersion(f.version); err != nil {
		return err
	}
	archs, err := macDesktopArchs(os.Getenv("GOARCH"))
	if err != nil {
		return err
	}
	if len(archs) > 1 {
		if _, err := lookTool("lipo"); err != nil {
			return fmt.Errorf("A universal macOS build merges its two executables with lipo, which is not on PATH (it ships with the Xcode command line tools: xcode-select --install). Set GOARCH=arm64 or GOARCH=amd64 to build one architecture.")
		}
	}
	appDir := filepath.Join(f.out, name+".app")
	iconSource, err := writeMacBundle(f, name, appDir, archs)
	if err != nil {
		return err
	}
	cli.Success("Wrote %s", appDir)
	if f.notarize {
		warnMissingMediaEntitlements(f)
		if err := notarizeDesktopBundle(f, name, appDir); err != nil {
			return fmt.Errorf("Notarization failed: %w", err)
		}
		cli.Info("Icon source: %s.", iconSource)
		return nil
	}
	signDesktopBundle(f, appDir)
	if f.zip {
		zipPath := filepath.Join(f.out, name+".zip")
		if err := zipAppBundle(appDir, zipPath); err != nil {
			return fmt.Errorf("Write %s: %w", zipPath, err)
		}
		cli.Success("Wrote %s. Another Mac blocks the app inside until the person allows it in Privacy & Security; --notarize avoids that.", zipPath)
	}
	cli.Info("Icon source: %s. Notarize before distributing a signed bundle.", iconSource)
	return nil
}

// warnMissingMediaEntitlements names the entitlements a notarized app needs to be allowed to ask for a device.
func warnMissingMediaEntitlements(f desktopBuildFlags) {
	if f.entitlements != "" {
		return
	}
	for _, device := range []struct{ usage, flag, entitlement string }{
		{f.micUsage, "--mic-usage", "com.apple.security.device.audio-input"},
		{f.cameraUsage, "--camera-usage", "com.apple.security.device.camera"},
	} {
		if device.usage != "" {
			cli.Warn("%s with --notarize also needs --entitlements=<plist> with %s set to true; without it macOS refuses the device.", device.flag, device.entitlement)
		}
	}
}

// writeMacBundle replaces appDir with the unsigned bundle and answers where its icon came from.
func writeMacBundle(f desktopBuildFlags, name, appDir string, archs []string) (iconSource string, err error) {
	if err := os.RemoveAll(appDir); err != nil {
		return "", fmt.Errorf("Remove previous bundle %s: %w", appDir, err)
	}
	contents := filepath.Join(appDir, "Contents")
	macOS, resources := filepath.Join(contents, "MacOS"), filepath.Join(contents, "Resources")
	for _, d := range []string{macOS, resources} {
		//gofastr:allow(worldreadable) an .app bundle is a public artifact: Finder and LaunchServices traverse Contents/ as any user, and it holds no state or secret
		if err := os.MkdirAll(d, 0o755); err != nil {
			return "", fmt.Errorf("Create %s: %w", d, err)
		}
	}
	if f.resources != "" {
		if err := copyDesktopResources(f, macResourceDir(appDir)); err != nil {
			return "", fmt.Errorf("Package --resources: %w", err)
		}
	}
	extra, err := extraLinkerFlags(f)
	if err != nil {
		return "", err
	}
	executable := filepath.Join(macOS, name)
	if err := buildMacExecutable(f.pkg, "-s -w"+extra, executable, archs); err != nil {
		return "", fmt.Errorf("Build failed: %w", err)
	}
	// The builder's umask must not decide the mode people install.
	//gofastr:allow(worldreadable) an .app's executable is public, like the bundle around it
	if err := os.Chmod(executable, 0o755); err != nil {
		return "", fmt.Errorf("Build failed: %w", err)
	}
	iconBytes, iconSource := loadIconSource(f.icon)
	icns, err := buildICNS(iconBytes)
	if err != nil {
		return "", fmt.Errorf("Build icon.icns: %w", err)
	}
	plist := renderInfoPlist(infoPlistValues{
		Scheme:       f.scheme,
		Name:         name,
		DisplayName:  name,
		Identifier:   f.id,
		Executable:   name,
		ShortVersion: f.version,
		Version:      f.version,
		MicUsage:     f.micUsage,
		CameraUsage:  f.cameraUsage,
	})
	for _, file := range []struct {
		path string
		data []byte
	}{
		{filepath.Join(contents, "Info.plist"), plist},
		{filepath.Join(contents, "PkgInfo"), []byte("APPL????")},
		{filepath.Join(resources, "icon.icns"), icns},
	} {
		//gofastr:allow(worldreadable) bundle metadata is a public artifact: LaunchServices, Finder and the Dock read it as any user, and it holds no state or secret
		if err := os.WriteFile(file.path, file.data, 0o644); err != nil {
			return "", fmt.Errorf("Write %s: %w", filepath.Base(file.path), err)
		}
	}
	return iconSource, nil
}

func signDesktopBundle(f desktopBuildFlags, appDir string) {
	if f.noSign {
		cli.Info("The bundle is unsigned (--no-sign); macOS notifications will not work.")
		return
	}
	identity := f.sign
	if identity == "" {
		if _, err := exec.LookPath("codesign"); err != nil {
			cli.Info("The bundle is unsigned: no codesign on this host; macOS notifications will not work.")
			return
		}
		identity = "-" // ad-hoc
	}
	if err := codesignBundle(f, appDir, "--sign", identity); err != nil {
		cli.Fail("Signing failed; the bundle stays unsigned: %v", err)
		return
	}
	if f.sign == "" {
		cli.Success("Signed %s ad-hoc (codesign --sign -); notifications work after the first-run Allow.", appDir)
	} else {
		cli.Success("Signed %s with identity %q.", appDir, f.sign)
	}
}

func macResourceDir(appDir string) string {
	return filepath.Join(appDir, "Contents", "Resources", appresources.Dir)
}

// codesign --deep does not reach code under Contents/Resources, so it is signed first.
func codesignBundle(f desktopBuildFlags, appDir string, identity ...string) error {
	args := append([]string{"--force"}, identity...)
	for _, code := range machOCode(macResourceDir(appDir), f.resourceFiles) {
		if out, err := runTool("codesign", append(slices.Clone(args), code)...); err != nil {
			return fmt.Errorf("%s: %w", filepath.Base(code), toolDetail(out, err))
		}
	}
	args = append(slices.Insert(args, 1, "--deep"), appDir)
	if out, err := runTool("codesign", args...); err != nil {
		return toolDetail(out, err)
	}
	return nil
}

var lookTool = exec.LookPath

func macDesktopArchs(envArch string) ([]string, error) {
	switch envArch {
	case "":
		return []string{"arm64", "amd64"}, nil
	case "arm64", "amd64":
		return []string{envArch}, nil
	}
	return nil, fmt.Errorf("macOS desktop builds target arm64 (Apple silicon), amd64 (Intel), or both when GOARCH is unset, not GOARCH=%s", envArch)
}

func buildMacExecutable(pkg, ldflags, exe string, archs []string) error {
	build := func(arch, out string) error {
		cli.Info("Building %s (darwin/%s, CGO_ENABLED=0)...", pkg, arch)
		cmd := exec.Command("go", "build", "-trimpath", "-ldflags", ldflags, "-o", out, pkg)
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=darwin", "GOARCH="+arch)
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		return cmd.Run()
	}
	if len(archs) == 1 {
		return build(archs[0], exe)
	}
	tmp, err := os.MkdirTemp("", "gofastr-desktop-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	args := []string{"-create", "-output", exe}
	for _, arch := range archs {
		slice := filepath.Join(tmp, arch)
		if err := build(arch, slice); err != nil {
			return err
		}
		args = append(args, slice)
	}
	cli.Info("Merging %s into a universal executable (lipo)...", strings.Join(archs, " and "))
	if out, err := runTool("lipo", args...); err != nil {
		return fmt.Errorf("lipo: %w", toolDetail(out, err))
	}
	return nil
}
