// Package testscope reads which tests a run is for, as cmd/affected and the scripts tell it.
package testscope

import (
	"iter"
	"os"
	"strings"
)

const (
	// AllEnv set to 1 widens a run to every test.
	AllEnv = "GOFASTR_TEST_ALL"
	// ChangedEnv lists the changed files, one repo-relative path a line.
	ChangedEnv = "GOFASTR_AFFECTED_FILES"
)

// All reports whether the run is for every test.
func All() bool { return os.Getenv(AllEnv) == "1" }

// Changed yields the changed files the run is for.
func Changed() iter.Seq[string] {
	return func(yield func(string) bool) {
		for file := range strings.SplitSeq(os.Getenv(ChangedEnv), "\n") {
			if file != "" && !yield(file) {
				return
			}
		}
	}
}
