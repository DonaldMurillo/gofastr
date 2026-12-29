package verifycmd

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"time"

	"github.com/DonaldMurillo/gofastr/core/moduleproto"
)

const previewStderrTail = 4 << 10

func previewOSEnv(dir string) []string {
	return previewEnvFor(runtime.GOOS, dir, os.Getenv)
}

// previewEnvFor returns what the preview's fresh environment needs on goos
// beyond the POSIX names: the scratch dir under the names Windows reads,
// and the host's system paths.
func previewEnvFor(goos, dir string, getenv func(string) string) []string {
	if goos != "windows" {
		return nil
	}
	env := []string{"TEMP=" + dir, "TMP=" + dir, "USERPROFILE=" + dir, "APPDATA=" + dir, "LOCALAPPDATA=" + dir}
	for _, key := range []string{"SYSTEMROOT", "SYSTEMDRIVE", "WINDIR", "COMSPEC", "PATHEXT"} {
		if value := getenv(key); value != "" {
			env = append(env, key+"="+value)
		}
	}
	return env
}

func capturePreviewStderr(child *exec.Cmd) *moduleproto.RingSink {
	stderr := moduleproto.NewRingSink(previewStderrTail)
	child.Stderr = stderr
	child.WaitDelay = 5 * time.Second
	return stderr
}

func previewExit(exitErr error, stderr *moduleproto.RingSink) error {
	tail := bytes.TrimSpace(stderr.Tail())
	if len(tail) == 0 {
		return fmt.Errorf("app exited before registering a listener (%v)", exitErr)
	}
	return fmt.Errorf("app exited before registering a listener (%v)\n%s", exitErr, tail)
}
