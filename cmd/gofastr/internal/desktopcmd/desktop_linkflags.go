package desktopcmd

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"
)

const builtLaunchArgsVar = "github.com/DonaldMurillo/gofastr/battery/desktop.builtLaunchArgs"

const builtLaunchSchemeVar = "github.com/DonaldMurillo/gofastr/battery/desktop.builtLaunchScheme"

const (
	maxLaunchArgs     = 16
	maxLaunchArgBytes = 256
)

func parseLaunchArgs(s string) ([]string, error) {
	if s == "" {
		return nil, nil
	}
	if !utf8.ValidString(s) {
		return nil, fmt.Errorf("--launch-args is not valid UTF-8")
	}
	for _, r := range s {
		if r != ' ' && r != '\t' && (r < 0x20 || r == 0x7f) {
			return nil, fmt.Errorf("--launch-args holds a control character")
		}
	}
	args := strings.Fields(s)
	if len(args) == 0 {
		return nil, fmt.Errorf("--launch-args is empty")
	}
	if len(args) > maxLaunchArgs {
		return nil, fmt.Errorf("--launch-args takes at most %d arguments", maxLaunchArgs)
	}
	for _, a := range args {
		if len(a) > maxLaunchArgBytes {
			return nil, fmt.Errorf("--launch-args: an argument is longer than %d bytes", maxLaunchArgBytes)
		}
	}
	return args, nil
}

func extraLinkerFlags(f desktopBuildFlags) (string, error) {
	extra, err := launchLinkerFlags(f)
	if err != nil {
		return "", err
	}
	if f.resources != "" {
		extra += " -X " + builtResourcesVar + "=1"
	}
	if strings.ContainsFunc(f.ldflags, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return "", fmt.Errorf("--ldflags holds a control character")
	}
	if f.ldflags != "" {
		extra += " " + f.ldflags
	}
	return extra, nil
}

func launchLinkerFlags(f desktopBuildFlags) (string, error) {
	args, err := parseLaunchArgs(f.launchArgs)
	if err != nil || len(args) == 0 {
		return "", err
	}
	b, err := json.Marshal(args)
	if err != nil {
		return "", err
	}
	extra := " -X " + builtLaunchArgsVar + "=" + base64.RawURLEncoding.EncodeToString(b)
	if f.scheme == "" {
		return extra, nil
	}
	if !desktopSchemeRe.MatchString(f.scheme) {
		return "", fmt.Errorf("--scheme %q must match %s", f.scheme, desktopSchemeRe.String())
	}
	return extra + " -X " + builtLaunchSchemeVar + "=" + f.scheme, nil
}
