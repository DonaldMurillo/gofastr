//go:build !unix

package main

import (
	"os"
	"os/exec"
	"syscall"
)

var stopSignals = []os.Signal{os.Interrupt, syscall.SIGTERM}

func killTreeOnCancel(*exec.Cmd) {}

func sweepGroup(*exec.Cmd) {}
