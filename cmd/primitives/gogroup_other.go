//go:build !unix

package main

import "os/exec"

func ownGoGroup(*exec.Cmd) (release func()) { return func() {} }
