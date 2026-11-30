//go:build !unix

package main

import (
	"errors"
	"os/exec"
)

type runAs struct{}

func lookupRunAs(name, work string) (*runAs, string, error) {
	return nil, "", errors.New("-as-user is supported on Unix only")
}

func (r *runAs) own(dir string) error { return nil }

func (r *runAs) apply(cmd *exec.Cmd) {}
