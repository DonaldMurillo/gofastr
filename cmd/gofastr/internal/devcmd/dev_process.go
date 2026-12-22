package devcmd

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/framework/isolation"
)

// DevServerBinDir is this process's private temp directory for the rebuilt binary, or "" if it could not be made.
var DevServerBinDir = sync.OnceValue(func() string {
	dir, err := os.MkdirTemp("", "gofastr-dev-server-")
	if err != nil {
		return ""
	}
	return dir
})

// DevServerBinaryPath is the rebuilt binary's path in DevServerBinDir, or "" without one.
func DevServerBinaryPath(runtimeIsolation *isolation.Runtime) string {
	dir := DevServerBinDir()
	if dir == "" {
		return ""
	}
	name := "server"
	if runtimeIsolation.Active() {
		name += "-" + runtimeIsolation.ID()
	}
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return filepath.Join(dir, name)
}

// DevTag builds the contract analyzers into the app, for contracts_verify and contracts_fix.
const DevTag = "gofastr_dev"

// BuildCommand is the dev loops' go build of pkg into bin, with DevTag set.
func BuildCommand(bin, pkg string) *exec.Cmd {
	return exec.Command("go", "build", "-buildvcs=false", devTagsFlag(), "-o", bin, pkg)
}

// goflagsField is one flag of GOFLAGS: quoted whole, or running to the next space.
var goflagsField = regexp.MustCompile(`"([^"]*)"|'([^']*)'|([^\s"']\S*)`)

// devTagsFlag keeps the tags GOFLAGS sets, which a -tags argument replaces.
func devTagsFlag() string {
	var tags []string
	for _, field := range goflagsField.FindAllStringSubmatch(goflags(), -1) {
		flag, value, _ := strings.Cut(field[1]+field[2]+field[3], "=")
		if flag == "-tags" || flag == "--tags" {
			// go takes a list with spaces or quotes too, but not mixed with commas.
			tags = strings.FieldsFunc(value, func(r rune) bool { return strings.ContainsRune(", \t'\"", r) })
		}
	}
	return "-tags=" + strings.Join(append(tags, DevTag), ",")
}

// goflags asks go, which also reads the flags go env -w saved, and tells it not
// to fetch the toolchain go.mod names: the build does that, under its heartbeat.
func goflags() string {
	env := exec.Command("go", "env", "GOFLAGS")
	env.Env = append(os.Environ(), "GOTOOLCHAIN=local")
	out, err := env.Output()
	if err != nil {
		return os.Getenv("GOFLAGS") // the build reports a go that cannot run
	}
	return string(out)
}

// RunBuildWithHeartbeat runs the build, printing a line every 10s; when interrupt
// closes it kills the build with its children and returns ErrBuildInterrupted.
func RunBuildWithHeartbeat(buildCmd *exec.Cmd, what string, interrupt <-chan struct{}) error {
	w := os.Stdout
	start := time.Now()
	if closed(interrupt) {
		return ErrBuildInterrupted
	}
	var stopBuild func()
	if interrupt != nil {
		var err error
		var releaseGroup func()
		stopBuild, releaseGroup, err = ownBuildGroup(buildCmd)
		if err != nil {
			return err
		}
		defer releaseGroup()
	}
	if err := buildCmd.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- buildCmd.Wait() }()
	ticker := time.NewTicker(heartbeatEvery)
	defer ticker.Stop()
	for {
		select {
		case err := <-done:
			return err
		case <-interrupt:
			stopBuild()
			<-done
			return ErrBuildInterrupted
		case <-ticker.C:
			fmt.Fprintf(w, "%s\n", cli.InfoString("Building %s (%ds)...", what, int(time.Since(start).Seconds())))
		}
	}
}

var killGrace = 5 * time.Second

var heartbeatEvery = 10 * time.Second

const exitPoll = 10 * time.Millisecond

// ErrBuildInterrupted is RunBuildWithHeartbeat's error for a build ended by its interrupt.
var ErrBuildInterrupted = errors.New("build interrupted by shutdown")

// KillServer stops the app in *cmd, SIGTERM then SIGKILL after killGrace, and clears
// *cmd; the caller must be waiting on the process.
func KillServer(mu *sync.Mutex, cmd **exec.Cmd) {
	mu.Lock()
	defer mu.Unlock()

	if *cmd != nil && (*cmd).Process != nil {
		stopProcess((*cmd).Process, killGrace)
		*cmd = nil
	}
}

var noSIGTERM = runtime.GOOS == "windows"

func stopProcess(p *os.Process, grace time.Duration) {
	if noSIGTERM || p.Signal(syscall.SIGTERM) != nil {
		_ = p.Kill()
		waitExit(p, grace)
		return
	}
	if !waitExit(p, grace) {
		_ = p.Kill()
	}
}

func waitExit(p *os.Process, grace time.Duration) bool {
	deadline := time.Now().Add(grace)
	for time.Now().Before(deadline) {
		if processExited(p) {
			return true
		}
		time.Sleep(exitPoll)
	}
	return false
}
