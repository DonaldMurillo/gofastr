package primitives

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
)

const CheckUsage = "check [--strict] [--staged | --base <ref> | --range <a...b>] [--json]"

var ErrCheckUsage = errors.New("usage: primitives " + CheckUsage)

type CheckOptions struct {
	Staged   bool
	Strict   bool
	Base     string
	DiffSpec string
	AsJSON   bool
}

func IsAgentCommand(args []string) bool {
	return len(args) > 0 && (args[0] == "hook" || args[0] == "stop")
}

func HasRevision(args []string, i int) bool {
	return i+1 < len(args) && args[i+1] != "" && !strings.HasPrefix(args[i+1], "-")
}

func ParseCheckArgs(args []string) (CheckOptions, bool) {
	var opts CheckOptions
	modes := 0
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--strict" && !opts.Strict:
			opts.Strict = true
		case arg == "--staged":
			opts.Staged = true
			modes++
		case arg == "--json" && !opts.AsJSON:
			opts.AsJSON = true
		case parseCheckRevFlag(args, &i, "--base", &opts.Base):
			modes++
		case parseCheckRevFlag(args, &i, "--range", &opts.DiffSpec):
			modes++
		default:
			return CheckOptions{}, false
		}
	}
	if modes > 1 {
		return CheckOptions{}, false
	}
	return opts, true
}

func parseCheckRevFlag(args []string, i *int, flag string, dst *string) bool {
	arg := args[*i]
	if arg == flag && HasRevision(args, *i) {
		*i++
		*dst = args[*i]
		return true
	}
	if val, ok := strings.CutPrefix(arg, flag+"="); ok && val != "" && !strings.HasPrefix(val, "-") {
		*dst = val
		return true
	}
	return false
}

func IndexTree(root string) (string, error) {
	out, err := exec.Command("git", "--no-replace-objects", "-C", root, "write-tree").Output()
	if err != nil {
		return "", fmt.Errorf("resolve commit index: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}

func NotifySignals() (<-chan os.Signal, func()) {
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT)
	return sigs, func() { signal.Stop(sigs) }
}

// WaitForwarding relays cancellation and waits for the child to restore sources.
func WaitForwarding(cmd *exec.Cmd, sigs <-chan os.Signal) (os.Signal, error) {
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var got os.Signal
	for {
		select {
		case err := <-done:
			select {
			case got = <-sigs:
			default:
			}
			return got, err
		case s := <-sigs:
			got = s
			_ = cmd.Process.Signal(s)
		}
	}
}

var ErrProveInterrupted = errors.New("interrupted")

func RunProofCommand(cmd *exec.Cmd, sigs <-chan os.Signal) error {
	select {
	case <-sigs:
		return ErrProveInterrupted
	default:
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	got, err := WaitForwarding(cmd, sigs)
	if got != nil || cmd.ProcessState.ExitCode() == 130 {
		return ErrProveInterrupted
	}
	return err
}
