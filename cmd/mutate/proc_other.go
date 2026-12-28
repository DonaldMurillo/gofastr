//go:build !unix

package main

import (
	"os"
	"os/exec"
	"syscall"
)

var stopSignals = []os.Signal{os.Interrupt, syscall.SIGTERM}

type processGroup struct{}

func newProcessGroup() (*processGroup, error) { return &processGroup{}, nil }

func (*processGroup) adopt(*exec.Cmd) {}

func (*processGroup) release(bool) {}
