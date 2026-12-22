package devcmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/gates"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/project"
	"github.com/DonaldMurillo/gofastr/framework/dev"
	"github.com/DonaldMurillo/gofastr/framework/isolation"
)

// BuildDevChildEnv returns parent with GOFASTR_DEV=1 first and every other GOFASTR_DEV
// dropped, and, when addr is set, PORT=addr in place of any PORT parent had.
func BuildDevChildEnv(parent []string, addr string) []string {
	out := make([]string, 0, len(parent)+2)
	out = append(out, "GOFASTR_DEV=1")
	for _, kv := range parent {
		if strings.HasPrefix(kv, "GOFASTR_DEV=") {
			continue
		}
		if addr != "" && strings.HasPrefix(kv, "PORT=") {
			continue
		}
		out = append(out, kv)
	}
	if addr != "" {
		out = append(out, "PORT="+addr)
	}
	return out
}

func RunDev(args []string) {
	if IsMCP(args) {
		runDevMCP(args[1:])
		return
	}
	var sharing devShareOptions
	if cli.HasHelpFlag(args) {
		printDevUsage()
		return
	}
	addr, dir, pkg, noA11y, err := parseDevFlags(args, &sharing)
	if err != nil {
		failDev("%v", err)
		printDevUsage()
		cli.OsExit(2)
		return
	}

	if sharing.noMCP {
		_ = os.Setenv(dev.MCPOptOutEnv, "0")
	}

	if err := checkDevDir(dir); err != nil {
		failDev("%v", err)
		cli.OsExit(1)
		return
	}

	runtimeIsolation, resolvedAddr, err := resolveDevIsolation(dir, addr)
	if err != nil {
		failDev("Isolation failed: %v", err)
		cli.OsExit(1)
		return
	}
	if err := sharing.validateBind(resolvedAddr); err != nil {
		failDev("%v", err)
		cli.OsExit(2)
		return
	}
	if !runDevLoop(dir, pkg, addr, resolvedAddr, runtimeIsolation, noA11y, sharing) {
		cli.OsExit(1)
	}
}

func runDevLoop(dir, pkg, addr, resolvedAddr string, runtimeIsolation *isolation.Runtime, noA11y bool, sharing devShareOptions) bool {
	tieChildrenToLoop()
	printDevBanner(dir, pkg, addr, resolvedAddr, runtimeIsolation, sharing.mode)

	hold, err := holdDevAddr(resolvedAddr, sharing.mode != "")
	if err != nil {
		failDev("%v", err)
		return false
	}
	defer hold.release()
	defer recordDevLoop(hold, dir, resolvedAddr, sharing.mode)()

	var (
		mu     sync.Mutex
		server *exec.Cmd
		stop   = make(chan struct{})
		reload = make(chan struct{}, 1)
	)

	watchCtx, shutdown, endWatch := devShutdown()
	defer endWatch()

	defer func() {
		fmt.Println()
		cli.Info("Shutting down...")
		KillServer(&mu, &server)
		if dir := DevServerBinDir(); dir != "" {
			_ = os.RemoveAll(dir)
		}
	}()

	share, err := newDevShare(watchCtx, sharing, resolvedAddr)
	if err != nil {
		failDev("%v", err)
		return false
	}
	defer share.close()

	since := time.Now()
	before := ScanModTimes(dir)

	if !buildAndServe(dir, pkg, resolvedAddr, runtimeIsolation, &mu, &server, noA11y, hold, shutdown, share) && !closed(shutdown) {
		cli.Fail("Initial build failed. Fixing and saving will retry")
	}
	if closed(shutdown) {
		return true
	}

	watch := NewWatch(watchCtx, dir, pkg, nil)
	go watch.Notify(before, since, stop, reload)

	contractWatch := NewDevContractWatch(dir)
	restarts := hold.restarts(watchCtx)

	for {
		why := "Change detected; rebuilding..."
		select {
		case <-shutdown:
			close(stop)
			return true
		case err := <-share.failure():
			failDev("%v", err)
			close(stop)
			return false
		case <-reload:
		case id := <-restarts:
			hold.recorder().Restarting(id)
			why = "Restart asked for; rebuilding..."
		}
		fmt.Println()
		cli.Info("%s", why)
		share.pause()
		KillServer(&mu, &server)
		hold.awaitOutput()
		hold.show(holdBuilding, "")
		if buildAndServe(dir, pkg, resolvedAddr, runtimeIsolation, &mu, &server, noA11y, hold, shutdown, share) {
			cli.Success("Reloaded!")
			go watch.Refresh()
			contractWatch.Run()
		} else if !closed(shutdown) {
			cli.Fail("Build failed. Fixing and saving will retry")
		}
	}
}

var devJSONMu sync.Mutex

// emitDevJSON writes v as the --json document. The share worker and the
// loop both call it, so it holds the lock the session's state needs.
func emitDevJSON(v any) error {
	devJSONMu.Lock()
	defer devJSONMu.Unlock()
	return cli.EmitJSON(v)
}

// failDev reports a failure as Fail does and, under --json before the
// readiness document, as the one {"error": ...} document on stdout.
func failDev(format string, args ...any) {
	if cli.InJSONSession() {
		_ = emitDevJSON(map[string]string{"error": fmt.Sprintf(format, args...)})
	}
	cli.Fail(format, args...)
}

func printDevBanner(dir, pkg, addr, resolvedAddr string, runtimeIsolation *isolation.Runtime, mode string) {
	label := "Dev server with hot reload"
	if mode != "" {
		label = "Dev server with " + mode + " preview"
	}
	fmt.Printf("\n  %s ", cli.Bold("GoFastr"))
	cli.Printf("%s\n\n", label)
	cli.Info("Watching %s for changes (.go, .js, .css, .html, .md)...", dir)
	if pkg != "." {
		cli.Info("Building %s", pkg)
	}
	if runtimeIsolation.Active() && resolvedAddr != addr && mode == "" {
		cli.Info("Isolation %s remapped http://%s -> http://%s", runtimeIsolation.ID(), addr, resolvedAddr)
	} else if mode == "" {
		cli.Info("Server at http://%s", resolvedAddr)
	}
	fmt.Println()
}

func devShutdown() (context.Context, <-chan struct{}, func()) {
	ctx, cancel := context.WithCancel(context.Background())
	signals := make(chan os.Signal, 1)
	shutdown := make(chan struct{})
	signal.Notify(signals, ShutdownSignals...)
	go func() {
		select {
		case <-signals:
			close(shutdown)
			cancel()
		case <-ctx.Done():
		}
	}()
	return ctx, shutdown, func() {
		signal.Stop(signals)
		cancel()
	}
}

// ShutdownSignals end a dev loop cleanly: the app stopped, the hold released, the binary directory removed.
var ShutdownSignals = []os.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP}

func closed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

func parseDevFlags(args []string, share *devShareOptions) (addr, dir, pkg string, noA11y bool, err error) {
	addr, dir, pkg = "localhost:8080", ".", "."
	var port string
	seen, err := cli.ParseFlags(args,
		map[string]*string{"--addr": &addr, "-p": &port, "--dir": &dir, "--pkg": &pkg,
			"--share": &share.mode, "--share-routes": &share.routes},
		map[string]*bool{"--no-a11y": &noA11y, "--share-qr": &share.qr, "--json": &share.json, "--no-mcp": &share.noMCP})
	if err != nil {
		return addr, dir, pkg, noA11y, err
	}
	if seen["-p"] {
		if seen["--addr"] {
			return addr, dir, pkg, noA11y, fmt.Errorf("pass --addr or -p, not both")
		}
		addr = "localhost:" + port
	}
	if err := checkDevAddr(addr); err != nil {
		return addr, dir, pkg, noA11y, err
	}
	return addr, dir, pkg, noA11y, share.validateFlags(seen)
}

func checkDevAddr(addr string) error {
	hostport := addr
	if !strings.Contains(addr, ":") {
		hostport = ":" + addr
	}
	_, port, err := net.SplitHostPort(hostport)
	if err == nil {
		if n, perr := strconv.Atoi(port); perr != nil || n < 0 || n > 65535 || port != strconv.Itoa(n) {
			err = fmt.Errorf("port %q is not a number from 0 to 65535", port)
		}
	}
	if err != nil {
		return fmt.Errorf("invalid listen address %q: %v (want host:port, :port or -p <port>)", addr, err)
	}
	return nil
}

func checkDevDir(dir string) error {
	fi, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("--dir %s: %w", dir, err)
	}
	if !fi.IsDir() {
		return fmt.Errorf("--dir %s is not a directory", dir)
	}
	return nil
}

func resolveDevIsolation(dir, addr string) (*isolation.Runtime, string, error) {
	runtimeIsolation, err := isolation.Resolve(dir)
	if err != nil {
		return nil, "", err
	}
	resolvedAddr, err := runtimeIsolation.Addr(addr)
	if err != nil {
		return nil, "", err
	}
	return runtimeIsolation, resolvedAddr, nil
}

func holdDevAddr(addr string, noReload ...bool) (*devHold, error) {
	if _, port, err := net.SplitHostPort(addr); err != nil || port == "0" {
		return nil, nil
	}
	hold, err := newDevHold(addr, noReload...)
	if addrInUse(err) {
		return nil, fmt.Errorf("%s is already in use. If another gofastr dev serves it, use that one: it rebuilds on every save. Otherwise stop what holds the port or pass --addr", addr)
	}
	if err != nil {
		cli.Warn("Could not hold %s during builds: %v", addr, err)
		return nil, nil
	}
	return hold, nil
}

func addrInUse(err error) bool {
	var errno syscall.Errno
	return errors.Is(err, syscall.EADDRINUSE) || (errors.As(err, &errno) && errno == 10048)
}

func devA11yGate(dir string, noA11y bool, out io.Writer) bool {
	if noA11y {
		return true
	}
	if !gates.BuildA11yGateTo(dir, io.MultiWriter(os.Stdout, out), io.MultiWriter(os.Stderr, out)) {
		const msg = "Accessibility lint failed. Fix the findings above (guided), or run with --no-a11y"
		cli.Fail(msg)
		fmt.Fprintln(out, msg)
		return false
	}
	return true
}

func buildAndServe(dir, pkg, addr string, runtimeIsolation *isolation.Runtime, mu *sync.Mutex, cmd **exec.Cmd, noA11y bool, hold *devHold, interrupt <-chan struct{}, sharing ...*devShare) bool {
	out := &holdOutput{}
	if !buildGatesAndBinary(dir, pkg, runtimeIsolation, mu, cmd, noA11y, hold.recorder().Tee(out), interrupt) {
		hold.show(holdBuildFailed, out.String())
		return false
	}
	tmpBin := DevServerBinaryPath(runtimeIsolation)

	childEnv := BuildDevChildEnv(runtimeIsolation.Env(os.Environ()), addr)
	runCmd := exec.Command(tmpBin, "--addr", addr)
	runCmd.Dir = dir
	record := hold.recorder()
	runCmd.Stdout = record.Tee(os.Stdout)
	runCmd.Stderr = record.Tee(os.Stderr)
	runCmd.WaitDelay = 2 * time.Second
	var share *devShare
	if len(sharing) != 0 {
		share = sharing[0]
	}
	runCmd.Env = recordEnv(share.childEnv(childEnv), record)
	TieToParent(runCmd)

	mu.Lock()
	*cmd = runCmd
	mu.Unlock()

	hold.release()
	if err := runCmd.Start(); err != nil {
		msg := fmt.Sprintf("Failed to start the app: %v", err)
		listCtx, cancel := context.WithTimeout(context.Background(), listTimeout)
		name, err := project.PackageName(listCtx, dir, pkg, 5*time.Second)
		cancel()
		if err == nil && name != "" && name != "main" {
			msg = fmt.Sprintf("%s is package %s, not a main package. gofastr dev runs a command: pass --pkg ./cmd/<name> when main lives below the project root", pkg, name)
		}
		cli.Fail("%s", msg)
		hold.show(holdBuildFailed, msg)
		return false
	}

	record.Started(runCmd.Process.Pid)
	drained := hold.appOutput()
	share.appStarted(runCmd.Process.Pid)
	go func(stdout *os.File) {
		err := runCmd.Wait()
		close(drained)
		if errors.Is(err, exec.ErrWaitDelay) {
			err = nil
		}
		if err != nil {
			fmt.Fprintf(stdout, "\n%s\n", cli.InfoString("Server exited"))
		}
		mu.Lock()
		defer mu.Unlock()
		if *cmd == runCmd {
			share.pause()
			status := "the app exited"
			if err != nil {
				status = err.Error()
			}
			hold.show(holdExited, status)
		}
	}(os.Stdout)

	return true
}

func buildGatesAndBinary(dir, pkg string, runtimeIsolation *isolation.Runtime, mu *sync.Mutex, cmd **exec.Cmd, noA11y bool, out io.Writer, interrupt <-chan struct{}) bool {
	if !devA11yGate(dir, noA11y, out) {
		return false
	}
	if !gates.BuildSandboxGateTo(dir, io.MultiWriter(os.Stdout, out), io.MultiWriter(os.Stderr, out)) {
		return false
	}

	tmpBin := DevServerBinaryPath(runtimeIsolation)
	if tmpBin == "" {
		const msg = "Could not create a private temp dir for the dev server binary"
		cli.Fail(msg)
		fmt.Fprintln(out, msg)
		return false
	}
	buildCmd := BuildCommand(tmpBin, pkg)
	buildCmd.Dir = dir
	buildCmd.Stdout = io.MultiWriter(os.Stdout, out)
	buildCmd.Stderr = io.MultiWriter(os.Stderr, out)
	buildCmd.WaitDelay = 5 * time.Second

	mu.Lock()
	*cmd = buildCmd
	mu.Unlock()

	return RunBuildWithHeartbeat(buildCmd, dir, interrupt) == nil
}
