package childexit

import (
	"errors"
	"os"
	"os/exec"
)

// Err returns err, or nil for exec.ErrWaitDelay: the child exited 0 and left a program holding its output.
func Err(err error) error {
	if errors.Is(err, exec.ErrWaitDelay) {
		return nil
	}
	return err
}

// Watch, called before Start, returns a func that reports after Wait whether cmd exited before its context stopped it.
func Watch(cmd *exec.Cmd) (exited func() bool) {
	stopped := false
	if cancel := cmd.Cancel; cancel != nil {
		cmd.Cancel = func() error {
			err := cancel()
			stopped = !errors.Is(err, os.ErrProcessDone)
			return err
		}
	}
	return func() bool { return cmd.ProcessState != nil && !stopped }
}
