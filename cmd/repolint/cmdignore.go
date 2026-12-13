package main

import (
	"os"
	"path/filepath"
	"strings"
)

func lintCommandBinariesIgnored(root string) ([]finding, error) {
	cmdDir := filepath.Join(root, "cmd")
	entries, err := os.ReadDir(cmdDir)
	if err != nil {
		if os.IsNotExist(err) {
			// On Windows, ReadDir on a non-directory file returns ERROR_PATH_NOT_FOUND
			// (which os.IsNotExist reports as true). Only treat a missing cmd/ as empty.
			if _, statErr := os.Stat(cmdDir); statErr == nil {
				return nil, err
			}
			return nil, nil
		}
		return nil, err
	}
	ignored, err := readIgnoredCommands(root)
	if err != nil {
		return nil, err
	}
	var out []finding
	for _, e := range entries {
		if !e.IsDir() || ignored[e.Name()] {
			continue
		}
		name := e.Name()
		if _, statErr := os.Stat(filepath.Join(root, name)); statErr == nil {
			continue
		}
		out = append(out, finding{
			File: ".gitignore",
			Rule: "cmd-binary-not-ignored",
			Message: "cmd/" + name + " builds to /" + name + " but .gitignore has no entry for it: " +
				"a `go build ./cmd/" + name + "` from the root leaves an untracked binary",
		})
	}
	return out, nil
}

func readIgnoredCommands(root string) (map[string]bool, error) {
	body, err := os.ReadFile(filepath.Join(root, ".gitignore"))
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	ignored := map[string]bool{}
	for line := range strings.SplitSeq(string(body), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		ignored[strings.TrimPrefix(line, "/")] = true
	}
	return ignored, nil
}
