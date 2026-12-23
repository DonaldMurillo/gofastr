//go:build windows

package desktopcmd

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/project"
	"github.com/DonaldMurillo/gofastr/internal/appresources"
	"github.com/DonaldMurillo/gofastr/internal/fileperm"
)

const (
	webView2SDKVersion  = "1.0.4258.31"
	webView2NupkgSHA256 = "56f7f4b8bf9aee4b8efefbbdd4f67d5f74ebd1b100ed0806da71bf76af481aa9"
	webView2NupkgURL    = "https://api.nuget.org/v3-flatcontainer/microsoft.web.webview2/" + webView2SDKVersion + "/microsoft.web.webview2." + webView2SDKVersion + ".nupkg"
	webView2LoaderEntry = "runtimes/win-x64/native/WebView2Loader.dll"
)

func buildWindowsDesktop(f desktopBuildFlags, name string) error {
	if !project.ValidWindowsFileName(name) {
		return fmt.Errorf("--name %q cannot be used as a Windows executable name", name)
	}
	if _, err := windowsVersionParts(f.version); err != nil {
		return err
	}
	iconPNG, iconSource := loadIconSource(f.icon)
	icon, err := buildWindowsICO(iconPNG)
	if err != nil {
		return fmt.Errorf("build Windows icon from %s: %w", iconSource, err)
	}
	outDir := f.out
	if outDir == "" {
		outDir = "dist"
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return fmt.Errorf("create output folder %s: %w", outDir, err)
	}
	stage, err := os.MkdirTemp(outDir, ".windows-desktop-*")
	if err != nil {
		return fmt.Errorf("stage the build: %w", err)
	}
	defer os.RemoveAll(stage)
	if err := stageWindowsDesktop(f, name, stage, icon); err != nil {
		return err
	}
	if err := installWindowsDesktop(stage, outDir, name); err != nil {
		return err
	}
	exePath := filepath.Join(outDir, name+".exe")
	cli.Success("Wrote %s with version information and an application icon, plus WebView2Loader.dll", exePath)
	if f.resources != "" {
		cli.Success("Wrote %s; keep it beside %s.exe", appresources.BesideExe(exePath), name)
	}
	cli.Info("Icon source: %s.", iconSource)
	if f.sign != "" {
		cli.Success("Signed %s.exe; WebView2Loader.dll keeps Microsoft's signature.", name)
	} else {
		cli.Info("The executable is unsigned: pass --sign=<certificate thumbprint or subject> to sign it with signtool.")
	}
	if f.zip {
		zipPath := filepath.Join(outDir, name+"-"+f.version+"-windows-amd64.zip")
		if err := zipWindowsBundle(outDir, name, zipPath); err != nil {
			return fmt.Errorf("write update archive: %w", err)
		}
		cli.Success("Wrote %s, the archive gofastr desktop feed signs for windows-amd64.", zipPath)
	}
	return nil
}

func stageWindowsDesktop(f desktopBuildFlags, name, stage string, icon []byte) error {
	loader, err := fetchWebView2Loader()
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(stage, "WebView2Loader.dll"), loader, 0o644); err != nil {
		return fmt.Errorf("stage WebView2 loader: %w", err)
	}
	exe := filepath.Join(stage, name+".exe")
	version := windowsDesktopVersion{Name: name, ID: f.id, Version: f.version}
	if version.Resources, err = stageWindowsResources(f, appresources.BesideExe(exe)); err != nil {
		return err
	}
	extra, err := extraLinkerFlags(f)
	if err != nil {
		return err
	}
	ldflags := windowsDesktopLinkerFlags(f.scheme) + extra
	cli.Info("Building %s (windows/amd64, CGO_ENABLED=0)...", f.pkg)
	cmd := exec.Command("go", "build", "-trimpath", "-ldflags", ldflags, "-o", exe, f.pkg)
	cmd.Env = desktopBuildEnvironment(map[string]string{"CGO_ENABLED": "0", "GOOS": "windows", "GOARCH": "amd64"})
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("go build: %w", err)
	}
	if st, err := os.Stat(exe); err != nil || st.IsDir() {
		return fmt.Errorf("go build did not produce %s", exe)
	}
	if err := writeWindowsVersionResource(exe, version); err != nil {
		return fmt.Errorf("embed Windows version resource: %w", err)
	}
	if err := writeWindowsIconResource(exe, icon); err != nil {
		return fmt.Errorf("embed Windows application icon: %w", err)
	}
	return signWindowsFiles(f, exe)
}

// stageWindowsResources answers the folder's digest, "" without one.
func stageWindowsResources(f desktopBuildFlags, dest string) (string, error) {
	if f.resources == "" {
		return "", nil
	}
	if err := copyDesktopResources(f, dest); err != nil {
		return "", fmt.Errorf("package --resources: %w", err)
	}
	if f.sign != "" {
		code, err := unsignedPE(dest, f.resourceFiles)
		if err != nil {
			return "", err
		}
		if err := signWindowsFiles(f, code...); err != nil {
			return "", err
		}
	}
	root, err := os.OpenRoot(dest)
	if err != nil {
		return "", err
	}
	defer root.Close()
	return appresources.Digest(root)
}

func signWindowsFiles(f desktopBuildFlags, files ...string) error {
	if f.sign == "" {
		return nil
	}
	timestamp := f.timestampURL
	if timestamp == "" {
		timestamp = defaultTimestampURL
	}
	for _, file := range files {
		cli.Info("Signing %s with signtool (certificate %q)...", filepath.Base(file), f.sign)
		if err := signWindowsExecutable(file, f.sign, timestamp); err != nil {
			return err
		}
	}
	return nil
}

func windowsDesktopLinkerFlags(scheme string) string {
	flags := "-s -w -H windowsgui"
	if scheme != "" {
		flags += " -X github.com/DonaldMurillo/gofastr/battery/desktop.builtDeepLinkScheme=" + scheme
	}
	return flags
}

func fetchWebView2Loader() ([]byte, error) {
	cacheBase, err := os.UserCacheDir()
	if err != nil {
		cacheBase = os.TempDir()
	}
	cacheDir := filepath.Join(cacheBase, "gofastr", "webview2", webView2SDKVersion)
	if err := os.MkdirAll(cacheDir, 0o700); err != nil {
		return nil, fmt.Errorf("create WebView2 cache: %w", err)
	}
	packagePath := filepath.Join(cacheDir, "microsoft.web.webview2.nupkg")
	data, err := os.ReadFile(packagePath)
	if err != nil || fmt.Sprintf("%x", sha256.Sum256(data)) != webView2NupkgSHA256 {
		if err := os.Remove(packagePath); err != nil && !os.IsNotExist(err) {
			return nil, err
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, webView2NupkgURL, nil)
		if err != nil {
			return nil, err
		}
		resp, err := (&http.Client{Timeout: 2 * time.Minute}).Do(req)
		if err != nil {
			return nil, fmt.Errorf("download Microsoft.Web.WebView2 %s: %w", webView2SDKVersion, err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("download Microsoft.Web.WebView2: HTTP %s", resp.Status)
		}
		data, err = io.ReadAll(io.LimitReader(resp.Body, 20<<20))
		if err != nil {
			return nil, fmt.Errorf("read WebView2 SDK package: %w", err)
		}
		if got := fmt.Sprintf("%x", sha256.Sum256(data)); got != webView2NupkgSHA256 {
			return nil, fmt.Errorf("Microsoft.Web.WebView2 package checksum mismatch: got %s", got)
		}
		if err := fileperm.WriteOwnerOnly(packagePath, data); err != nil {
			return nil, fmt.Errorf("cache WebView2 SDK package: %w", err)
		}
	}

	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, fmt.Errorf("open WebView2 SDK package: %w", err)
	}
	for _, entry := range archive.File {
		if entry.Name != webView2LoaderEntry {
			continue
		}
		if entry.UncompressedSize64 == 0 || entry.UncompressedSize64 > 8<<20 {
			return nil, fmt.Errorf("WebView2 loader has an unexpected size")
		}
		r, err := entry.Open()
		if err != nil {
			return nil, fmt.Errorf("open WebView2 loader in package: %w", err)
		}
		loader, readErr := io.ReadAll(io.LimitReader(r, 8<<20))
		closeErr := r.Close()
		if readErr != nil {
			return nil, readErr
		}
		if closeErr != nil {
			return nil, closeErr
		}
		if len(loader) == 0 {
			return nil, fmt.Errorf("WebView2 loader is empty")
		}
		return loader, nil
	}
	return nil, fmt.Errorf("Microsoft.Web.WebView2 %s package has no x64 loader at %s", webView2SDKVersion, webView2LoaderEntry)
}

func desktopBuildEnvironment(values map[string]string) []string {
	env := os.Environ()
	for key, value := range values {
		prefix := key + "="
		found := false
		for i, item := range env {
			if strings.HasPrefix(strings.ToUpper(item), strings.ToUpper(prefix)) {
				env[i] = prefix + value
				found = true
			}
		}
		if !found {
			env = append(env, prefix+value)
		}
	}
	return env
}
