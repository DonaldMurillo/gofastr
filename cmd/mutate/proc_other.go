//go:build !unix

package main

import "os/exec"

func killTreeOnCancel(*exec.Cmd) {}
