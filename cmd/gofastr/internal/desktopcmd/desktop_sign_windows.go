//go:build windows

package desktopcmd

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

const defaultTimestampURL = "http://timestamp.digicert.com"

var thumbprintRe = regexp.MustCompile(`^[0-9A-Fa-f]{40}$`)

func signtoolArgs(path, cert, timestampURL string) []string {
	args := []string{"sign", "/fd", "sha256"}
	if thumbprintRe.MatchString(cert) {
		args = append(args, "/sha1", cert)
	} else {
		args = append(args, "/n", cert)
	}
	if timestampURL != "none" {
		args = append(args, "/tr", timestampURL, "/td", "sha256")
	}
	return append(args, path)
}

func signWindowsExecutable(path, cert, timestampURL string) error {
	tool, err := findSigntool()
	if err != nil {
		return err
	}
	out, err := runTool(tool, signtoolArgs(path, cert, timestampURL)...)
	if err != nil {
		return fmt.Errorf("signtool: %w\n%s", err, strings.TrimSpace(out))
	}
	return nil
}

var lookSigntool = func() (string, error) { return exec.LookPath("signtool.exe") }

func findSigntool() (string, error) {
	if p, err := lookSigntool(); err == nil {
		return p, nil
	}
	arch := "x64"
	if strings.EqualFold(os.Getenv("PROCESSOR_ARCHITECTURE"), "ARM64") {
		arch = "arm64"
	}
	root := filepath.Join(os.Getenv("ProgramFiles(x86)"), "Windows Kits", "10", "bin")
	matches, _ := filepath.Glob(filepath.Join(root, "10.*", arch, "signtool.exe"))
	if len(matches) > 0 {
		sort.Slice(matches, func(i, j int) bool { return (compareSDKPaths)(matches[i], matches[j]) < 0 })
		return matches[len(matches)-1], nil
	}
	return "", fmt.Errorf("signtool.exe is not on PATH or in %s; install the Windows SDK signing tools", root)
}

func compareSDKPaths(a, b string) int {
	va := strings.Split(filepath.Base(filepath.Dir(filepath.Dir(a))), ".")
	vb := strings.Split(filepath.Base(filepath.Dir(filepath.Dir(b))), ".")
	for i := 0; i < len(va) && i < len(vb); i++ {
		if c := compareNumeric(va[i], vb[i]); c != 0 {
			return c
		}
	}
	return len(va) - len(vb)
}

func compareNumeric(a, b string) int {
	a, b = strings.TrimLeft(a, "0"), strings.TrimLeft(b, "0")
	if len(a) != len(b) {
		return len(a) - len(b)
	}
	return strings.Compare(a, b)
}
