package devtoolscmd

import (
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/project"
	"github.com/DonaldMurillo/gofastr/internal/atomicfile"
)

//go:embed extension/*.js
var scripts embed.FS

const extensionName = "GoFastr DevTools"

type manifest struct {
	ManifestVersion int    `json:"manifest_version"`
	Name            string `json:"name"`
	Description     string `json:"description"`
	Version         string `json:"version"`
	VersionName     string `json:"version_name"`
	DevtoolsPage    string `json:"devtools_page"`

	Icons map[string]string `json:"icons"`
}

// RunDevtools implements `gofastr devtools [dir]` and `gofastr devtools --zip=<file>`.
func RunDevtools(args []string) {
	if cli.HasHelpFlag(args) {
		printHelp()
		return
	}
	if slices.ContainsFunc(args, cli.IsFlagToken) {
		runPack(args)
		return
	}
	if len(args) > 1 {
		usageFail("it takes one directory")
		return
	}
	if len(args) == 1 && args[0] == "" {
		usageFail("the directory's name is empty")
		return
	}
	dir, err := outputDir(args)
	if err == nil {
		err = write(dir)
	}
	if err != nil {
		cli.Fail("%v", err)
		cli.OsExit(1)
		return
	}
	cli.Success("Wrote the GoFastr DevTools extension to %s", dir)
	fmt.Println(`
Load it once in Chrome, Edge or another Chromium browser:
  1. Open chrome://extensions and turn on Developer mode.
  2. Choose "Load unpacked" and pick the directory above.
  3. Open DevTools on a page of a GoFastr app and pick the GoFastr tab.

After an upgrade, run this again and press the extension's reload button.`)
}

func usageFail(why string) {
	cli.UsageFail("devtools: %s\nUsage: gofastr devtools [dir]\n       gofastr devtools --zip=<file.zip> [--version=<version>]", why)
}

func printHelp() {
	fmt.Println(`gofastr devtools: write the browser extension that inspects GoFastr apps

Usage:
  gofastr devtools [dir]
  gofastr devtools --zip=<file.zip> [--version=<version>]

Writes an unpacked extension for Chrome, Edge and other Chromium browsers
to [dir] (default $XDG_DATA_HOME/gofastr/devtools or
~/.local/share/gofastr/devtools). It adds a GoFastr tab to DevTools with
the page's islands, signals, requests and events, and, for an app under
gofastr dev, the server's log and its routes. See "gofastr docs devtools".

With --zip it packs the same extension into one file, to hand out or to
upload to a browser's extension store. --version is the version it carries
(default: this gofastr's own).`)
}

func outputDir(args []string) (string, error) {
	if len(args) == 1 {
		return filepath.Abs(args[0])
	}
	if data := os.Getenv("XDG_DATA_HOME"); filepath.IsAbs(data) {
		return filepath.Join(data, "gofastr", "devtools"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("cannot find your home directory; name one: gofastr devtools <dir>")
	}
	return filepath.Join(home, ".local", "share", "gofastr", "devtools"), nil
}

func write(dir string) error {
	if err := checkOurs(dir); err != nil {
		return err
	}
	files, err := extensionFiles(project.CliVersion())
	if err != nil {
		return err
	}
	//gofastr:allow(worldreadable) the extension is public code, and a browser under another account may load it
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	for _, f := range files {
		if err := atomicfile.WriteFileAt(root, f.name, f.body, 0o644, atomicfile.Mode(0o644)); err != nil {
			return err
		}
	}
	return nil
}

func checkOurs(dir string) error {
	entries, err := os.ReadDir(dir)
	entries = slices.DeleteFunc(entries, func(e fs.DirEntry) bool {
		return e.Name() == ".DS_Store" || strings.HasPrefix(e.Name(), ".manifest.json.tmp-")
	})
	if errors.Is(err, fs.ErrNotExist) || err == nil && len(entries) == 0 {
		return nil
	}
	if err != nil {
		return err
	}
	var m manifest
	body, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil || json.Unmarshal(body, &m) != nil || m.Name != extensionName {
		return fmt.Errorf("%s is not empty and does not hold this extension; name an empty directory", dir)
	}
	return nil
}

type file struct {
	name string
	body []byte
}

// extensionFiles starts with the manifest, by which checkOurs knows a half-written directory.
func extensionFiles(version string) ([]file, error) {
	icons, iconNames, err := iconFiles()
	if err != nil {
		return nil, err
	}
	m, err := json.MarshalIndent(manifest{
		ManifestVersion: 3,
		Name:            extensionName,
		Description:     "Shows a GoFastr app's islands, signals, requests, events, routes and logs in DevTools.",
		Version:         numericVersion(version),
		VersionName:     version,
		DevtoolsPage:    "devtools.html",
		Icons:           iconNames,
	}, "", "  ")
	if err != nil {
		return nil, err
	}
	files := append([]file{{"manifest.json", append(m, '\n')}}, icons...)
	files = append(files,
		file{"devtools.html", []byte(devtoolsPage())},
		file{"panel.html", []byte(panelPage())},
	)
	for _, name := range []string{"devtools.js", "page.js", "panel.js"} {
		body, err := scripts.ReadFile("extension/" + name)
		if err != nil {
			return nil, err
		}
		files = append(files, file{name, body})
	}
	return files, nil
}

// noVersion loads as an unpacked extension only.
const noVersion = "0.0.0"

func numericVersion(version string) string {
	core, _, _ := strings.Cut(strings.TrimPrefix(version, "v"), "-")
	var major, minor, patch uint16
	if n, err := fmt.Sscanf(core, "%d.%d.%d", &major, &minor, &patch); err != nil || n != 3 {
		return noVersion
	}
	return fmt.Sprintf("%d.%d.%d", major, minor, patch)
}
