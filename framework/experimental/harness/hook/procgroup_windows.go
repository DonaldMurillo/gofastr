//go:build !unix

package hook

import "os/exec"

type hookGroup struct{}

func startProcGroup(_ *exec.Cmd) (*hookGroup, error) { return &hookGroup{}, nil }

func (*hookGroup) release(_ bool) {}
