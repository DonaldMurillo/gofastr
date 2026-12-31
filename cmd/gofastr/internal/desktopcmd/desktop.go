package desktopcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/desktop"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/devcmd"
	"github.com/DonaldMurillo/gofastr/framework/isolation"
	"github.com/DonaldMurillo/gofastr/internal/appid"
	"github.com/DonaldMurillo/gofastr/internal/appresources"
	"github.com/DonaldMurillo/gofastr/internal/linuxbundle"
)

// RunDesktop runs `gofastr desktop <verb>` and exits non-zero when the
// verb fails or is unknown.
func RunDesktop(args []string) {
	if len(args) == 0 {
		printDesktopUsage()
		cli.OsExit(2)
		return
	}
	switch args[0] {
	case "run":
		runDesktopRun(args[1:])
	case "build":
		runDesktopBuild(args[1:])
	case "install", "uninstall":
		runDesktopInstall(args[1:], args[0] == "uninstall", runtime.GOOS)
	case "types":
		runDesktopTypes(args[1:])
	case "--help", "-h":
		printDesktopUsage()
	default:
		if desktopExtraVerb(args) {
			return
		}
		cli.Fail("Unknown desktop verb: %s (want run, build, install, uninstall, types, keygen, or feed)", args[0])
		printDesktopUsage()
		cli.OsExit(2)
	}
}

type desktopRunFlags struct {
	dir   string
	pkg   string
	watch bool
}

func parseDesktopRunFlags(args []string) (desktopRunFlags, error) {
	f := desktopRunFlags{dir: ".", pkg: "."}
	_, err := cli.ParseFlags(args,
		map[string]*string{"--dir": &f.dir, "--pkg": &f.pkg},
		map[string]*bool{"--watch": &f.watch})
	return f, err
}

func runDesktopRun(args []string) {
	if cli.HasHelpFlag(args) {
		printDesktopUsage()
		return
	}
	f, err := parseDesktopRunFlags(args)
	if err != nil {
		cli.Fail("%v", err)
		printDesktopUsage()
		cli.OsExit(2)
		return
	}

	runtimeIsolation, err := isolation.Resolve(f.dir)
	if err != nil {
		cli.Fail("Resolve isolation: %v", err)
		cli.OsExit(1)
		return
	}
	bin := devcmd.DevServerBinaryPath(runtimeIsolation)
	if bin == "" {
		cli.Fail("Could not create a private temp dir for the app binary")
		cli.OsExit(1)
		return
	}

	childEnv := devcmd.BuildDevChildEnv(runtimeIsolation.Env(os.Environ()), "")

	var mu sync.Mutex
	var child *exec.Cmd

	shutdown := make(chan struct{})
	watchCtx, endWatch := context.WithCancel(context.Background())
	defer endWatch()
	var buildInterrupt <-chan struct{}
	if f.watch {
		signals := make(chan os.Signal, 1)
		signal.Notify(signals, devcmd.ShutdownSignals...)
		go func() {
			<-signals
			close(shutdown)
			endWatch()
		}()
		buildInterrupt = shutdown
	}

	buildEnv := append(os.Environ(), "CGO_ENABLED=0")

	launch := func() bool {
		buildCmd := devcmd.BuildCommand(bin, f.pkg)
		buildCmd.Dir = f.dir
		buildCmd.Env = buildEnv
		buildCmd.Stdout = os.Stdout
		buildCmd.Stderr = os.Stderr
		if err := devcmd.RunBuildWithHeartbeat(buildCmd, f.pkg, buildInterrupt); err != nil {
			if !errors.Is(err, devcmd.ErrBuildInterrupted) {
				cli.Fail("Build failed: %v", err)
			}
			return false
		}
		if err := prepareDesktopRun(bin); err != nil {
			cli.Fail("Prepare desktop runtime: %v", err)
			return false
		}
		run := exec.Command(bin)
		run.Dir = f.dir
		run.Env = childEnv
		devcmd.TieToParent(run)
		run.Stdout = os.Stdout
		run.Stderr = os.Stderr
		mu.Lock()
		child = run
		mu.Unlock()
		if err := run.Start(); err != nil {
			cli.Fail("Failed to start: %v", err)
			return false
		}
		waitErr := make(chan error, 1)
		go func() { waitErr <- run.Wait() }()
		if !f.watch {
			err := <-waitErr
			code := 0
			if err != nil {
				code = exitCodeOf(err)
			}
			if dir := devcmd.DevServerBinDir(); dir != "" {
				_ = os.RemoveAll(dir)
			}
			cli.OsExit(code)
		}
		return true
	}

	var (
		since  time.Time
		before map[string]time.Time
	)
	if f.watch {
		since = time.Now()
		before = devcmd.ScanModTimes(f.dir)
	}

	if !launch() {
		select {
		case <-shutdown:
			if dir := devcmd.DevServerBinDir(); dir != "" {
				_ = os.RemoveAll(dir)
			}
			return
		default:
		}
		if dir := devcmd.DevServerBinDir(); dir != "" {
			_ = os.RemoveAll(dir)
		}
		cli.OsExit(1)
		return
	}
	if !f.watch {
		return
	}

	reload := make(chan struct{}, 1)
	stop := make(chan struct{})
	watch := devcmd.NewWatch(watchCtx, f.dir, f.pkg, buildEnv)
	go watch.Notify(before, since, stop, reload)

	for {
		select {
		case <-shutdown:
			fmt.Println()
			cli.Info("Shutting down...")
			devcmd.KillServer(&mu, &child)
			if dir := devcmd.DevServerBinDir(); dir != "" {
				_ = os.RemoveAll(dir)
			}
			close(stop)
			return
		case <-reload:
			fmt.Println()
			cli.Info("Change detected; rebuilding...")
			devcmd.KillServer(&mu, &child)
			if launch() {
				cli.Success("Reloaded!")
				go watch.Refresh()
			} else {
				select {
				case <-shutdown: // the next turn shuts down
				default:
					cli.Fail("Build failed. Fixing and saving will retry")
				}
			}
		}
	}
}

func exitCodeOf(err error) int {
	var ee *exec.ExitError
	if ok := asExitError(err, &ee); ok {
		return ee.ExitCode()
	}
	return 1
}

func asExitError(err error, target **exec.ExitError) bool {
	ee, ok := err.(*exec.ExitError)
	if ok {
		*target = ee
	}
	return ok
}

type desktopBuildFlags struct {
	format        string // Linux: "" and executable are the plain ELF; tar.gz and deb package it.
	formatSet     bool
	id            string
	name          string
	icon          string
	pkg           string
	version       string
	out           string
	sign          string
	noSign        bool
	timestampURL  string
	zip           bool
	scheme        string
	notarize      bool
	notaryProfile string
	launchArgs    string
	ldflags       string
	entitlements  string
	micUsage      string
	cameraUsage   string
	maintainer    string // Linux deb: "Name <email>"
	resources     string
	// resourceFiles is what resources holds, listed before anything is built.
	resourceFiles []appresources.File
}

func parseDesktopBuildFlags(args []string) (desktopBuildFlags, error) {
	f := desktopBuildFlags{pkg: ".", version: "0.1.0", out: "dist", notaryProfile: "gofastr"}
	values := map[string]*string{
		"--format": &f.format, "--id": &f.id, "--name": &f.name, "--icon": &f.icon,
		"--sign": &f.sign, "--scheme": &f.scheme, "--notary-profile": &f.notaryProfile,
		"--entitlements": &f.entitlements, "--pkg": &f.pkg, "--version": &f.version,
		"-o": &f.out, "--output": &f.out, "--launch-args": &f.launchArgs, "--ldflags": &f.ldflags,
		"--timestamp-url": &f.timestampURL, "--resources": &f.resources, "--maintainer": &f.maintainer,
	}
	values["--mic-usage"], values["--camera-usage"] = &f.micUsage, &f.cameraUsage
	seen, err := cli.ParseFlags(args, values, map[string]*bool{"--no-sign": &f.noSign, "--notarize": &f.notarize, "--zip": &f.zip})
	f.formatSet = seen["--format"]
	return f, err
}

var desktopVersionRe = regexp.MustCompile(linuxbundle.VersionGrammar)

var desktopSchemeRe = regexp.MustCompile(linuxbundle.SchemeGrammar)

func validateDesktopID(id string) error {
	if err := appid.Check(id); err != nil {
		return fmt.Errorf("--id %w", err)
	}
	return nil
}

func validateDesktopName(name string) error {
	if err := appid.CheckName(name); err != nil {
		return fmt.Errorf("--name %w", err)
	}
	return nil
}

func runDesktopBuild(args []string) {
	runDesktopBuildForOS(args, runtime.GOOS)
}

func runDesktopBuildForOS(args []string, targetOS string) {
	if cli.HasHelpFlag(args) {
		printDesktopUsage()
		return
	}
	f, err := parseDesktopBuildFlags(args)
	if err != nil {
		cli.Fail("%v", err)
		printDesktopUsage()
		cli.OsExit(2)
		return
	}
	if err := buildDesktop(f, targetOS); err != nil {
		cli.Fail("%v", err)
		cli.OsExit(1)
	}
}

func buildDesktop(f desktopBuildFlags, targetOS string) error {
	name := desktopAppName(f)
	if err := checkDesktopBuildFlags(f, name, targetOS); err != nil {
		return err
	}
	var err error
	if f.resourceFiles, err = listDesktopResources(f, targetOS); err != nil {
		return err
	}
	switch targetOS {
	case "windows":
		if err := checkWindowsBuildFlags(f); err != nil {
			return err
		}
		if err := buildWindowsDesktop(f, name); err != nil {
			return fmt.Errorf("Windows desktop build failed: %w", err)
		}
		return nil
	case "linux":
		if err := buildLinuxDesktop(f, name); err != nil {
			return fmt.Errorf("Linux desktop build failed: %w", err)
		}
		return nil
	case "darwin":
		return buildMacDesktop(f, name)
	}
	return fmt.Errorf("Desktop build is not supported on %s", targetOS)
}

func desktopAppName(f desktopBuildFlags) string {
	if f.name != "" {
		return f.name
	}
	if i := strings.LastIndexByte(f.id, '.'); i >= 0 && i < len(f.id)-1 {
		return f.id[i+1:]
	}
	return f.id
}

func checkDesktopBuildFlags(f desktopBuildFlags, name, targetOS string) error {
	if err := checkLinuxFormat(f, targetOS); err != nil {
		return err
	}
	if err := validateDesktopID(f.id); err != nil {
		return err
	}
	if err := validateDesktopName(name); err != nil {
		return err
	}
	if f.scheme != "" && !desktopSchemeRe.MatchString(f.scheme) {
		return fmt.Errorf("--scheme %q must match %s", f.scheme, desktopSchemeRe.String())
	}
	if _, err := extraLinkerFlags(f); err != nil {
		return err
	}
	if f.noSign && f.sign != "" {
		return fmt.Errorf("--no-sign and --sign are mutually exclusive")
	}
	if err := validateNotarizeFlags(f); err != nil {
		return err
	}
	return checkOtherPlatformFlags(f, targetOS)
}

func checkOtherPlatformFlags(f desktopBuildFlags, targetOS string) error {
	if targetOS != "windows" && f.timestampURL != "" {
		return fmt.Errorf("--timestamp-url is a Windows build flag")
	}
	if targetOS != "darwin" && (f.micUsage != "" || f.cameraUsage != "") {
		return fmt.Errorf("--mic-usage and --camera-usage are macOS build flags")
	}
	if targetOS == "linux" && f.zip {
		return fmt.Errorf("--zip is a macOS and Windows build flag; a Linux build takes --format=deb or --format=tar.gz")
	}
	return nil
}

func checkLinuxFormat(f desktopBuildFlags, targetOS string) error {
	if f.formatSet && (targetOS != "linux" || !slices.Contains([]string{"executable", "tar.gz", "deb"}, f.format)) {
		return fmt.Errorf("--format supports executable, tar.gz or deb on Linux only")
	}
	if deb := f.format == "deb"; deb != (f.maintainer != "") {
		return fmt.Errorf(`--format=deb and --maintainer="Name <email>" go together: a Debian package names who to contact about it`)
	}
	return nil
}

func checkWindowsBuildFlags(f desktopBuildFlags) error {
	if f.notarize || f.entitlements != "" {
		return fmt.Errorf("Notarization is macOS-only. Windows desktop builds sign with --sign=<certificate thumbprint or subject> and --timestamp-url.")
	}
	if f.timestampURL != "" && f.sign == "" {
		return fmt.Errorf("--timestamp-url needs --sign")
	}
	if !f.zip {
		return nil
	}
	if err := checkUpdateVersion(f.version); err != nil {
		return fmt.Errorf("%w, to build an update archive with --zip", err)
	}
	return nil
}

// checkUpdateVersion holds --version to what the updater compares.
func checkUpdateVersion(version string) error {
	if err := desktop.ValidateAppVersion(version); err != nil || len(version) > 64 {
		return fmt.Errorf("--version %q must be major.minor.patch with an optional -pre-release (no build metadata, no leading zeros), at most 64 characters", version)
	}
	return nil
}

type desktopTypesFlags struct {
	pkg string
	out string
}

func parseDesktopTypesFlags(args []string) (desktopTypesFlags, error) {
	f := desktopTypesFlags{pkg: ".", out: "desktop.d.ts"}
	_, err := cli.ParseFlags(args, map[string]*string{"--pkg": &f.pkg, "--out": &f.out}, nil)
	return f, err
}

func runDesktopTypes(args []string) {
	if cli.HasHelpFlag(args) {
		printDesktopUsage()
		return
	}
	f, err := parseDesktopTypesFlags(args)
	if err != nil {
		cli.Fail("%v", err)
		printDesktopUsage()
		cli.OsExit(2)
		return
	}

	if err := writeDesktopTypes(f); err != nil {
		cli.Fail("%v", err)
		cli.OsExit(1)
	}
}

func writeDesktopTypes(f desktopTypesFlags) error {
	dir, err := os.MkdirTemp("", "gofastr-desktop-types-*")
	if err != nil {
		return fmt.Errorf("temp dir: %w", err)
	}
	defer os.RemoveAll(dir)
	bin := filepath.Join(dir, "app")
	if goos := runtime.GOOS; goos == "windows" {
		bin += ".exe"
	}

	cli.Info("Building %s...", f.pkg)
	buildCmd := exec.Command("go", "build", "-o", bin, f.pkg)
	buildCmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	buildCmd.Stdout = os.Stdout
	buildCmd.Stderr = os.Stderr
	if err := buildCmd.Run(); err != nil {
		return fmt.Errorf("Build failed: %w", err)
	}

	cli.Info("Running the app for its manifest...")
	run := exec.Command(bin)
	run.Env = append(os.Environ(), desktop.ManifestEnv+"=1")
	var stdout bytes.Buffer
	run.Stdout = &stdout
	run.Stderr = os.Stderr
	if err := run.Run(); err != nil {
		return fmt.Errorf("App run failed: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(stdout.Bytes()))
	dec.UseNumber()
	var manifest desktop.Manifest
	if err := dec.Decode(&manifest); err != nil {
		return fmt.Errorf("Manifest output is not JSON: %w", err)
	}

	dts := desktop.DTS(manifest)
	//gofastr:allow(worldreadable) generated source the developer commits (a .d.ts), same posture as generate sdk output
	if err := os.WriteFile(f.out, []byte(dts), 0o644); err != nil {
		return fmt.Errorf("Write %s: %w", f.out, err)
	}
	cli.Success("Wrote %s (%d capabilities)", f.out, len(manifest.Capabilities))
	return nil
}
