// Package deploycmd implements `gofastr deploy`: putting an app on one
// Linux server over SSH, as a systemd service.
package deploycmd

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/internal/asciicase"
	"github.com/DonaldMurillo/gofastr/internal/sdlisten"
)

const usage = `
  gofastr deploy <user@host> [flags]     build, copy, start, check
  gofastr deploy rollback <user@host>    go back to the release before
  gofastr deploy status <user@host>      what is running

  Flags:
      --name <name>       service name, user and directory (default: the
                          lowercased name of this directory)
      --pkg <path>        main package to build (default ".")
      --bin <file>        deploy this Linux binary instead of building one
      --env-file <file>   settings and secrets, as KEY=value lines; kept
                          with the release, readable by root and the app only
      --domain <host>     serve HTTPS on 443 with Let's Encrypt (repeatable,
                          accepts the CA terms, requires DNS and server curl)
      --email <address>   optional Let's Encrypt contact for --domain
      --staging           use untrusted Let's Encrypt staging certificates
      --port <n>          port the app listens on, for the health check
                          (default 8080, --domain requires 443)
      --health <path>     path that answers 2xx when the app is up
                          (default /healthz)
      --wait <seconds>    how long a new release has to pass its check
                          (default 30, or 120 with --domain)
      --keep <n>          earlier releases kept for rollback (default 5)
      --ssh-port <n>      the server's SSH port
      -i <file>           SSH identity file

  The server needs sshd, systemd and bash. The SSH user needs to be root or
  to have passwordless sudo. See "gofastr docs deploy".

  Use --name if the default is invalid. Names start with a lower-case letter
  and have up to 31 characters (lower-case letters, digits and hyphens).

`

var errUsage = errors.New("usage")

// RunDeploy runs the command and exits non-zero when it fails.
func RunDeploy(args []string) {
	err := Run(os.Stdout, args, time.Now(), execRunner{})
	if err == nil {
		return
	}
	if errors.Is(err, flag.ErrHelp) {
		fmt.Print(usage)
		cli.OsExit(0)
		return
	}
	cli.Fail("%s", err.Error())
	if errors.Is(err, errUsage) {
		fmt.Fprint(os.Stderr, usage)
		cli.OsExit(2)
		return
	}
	cli.OsExit(1)
}

type options struct {
	domainOptions
	target   string
	name     string
	pkg      string
	bin      string
	envFile  string
	port     int
	health   string
	wait     int
	keep     int
	sshPort  int
	identity string
}

var (
	nameRe   = regexp.MustCompile(`^[a-z][a-z0-9-]{0,30}$`)
	targetRe = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]*(@[A-Za-z0-9\[][A-Za-z0-9.:_\]-]*)?$`)
	healthRe = regexp.MustCompile(`^/[A-Za-z0-9/_.~-]*$`)
	uploadRe = regexp.MustCompile(`^/[A-Za-z0-9._/-]+$`)
)

func (o *options) validate() error {
	switch {
	case !targetRe.MatchString(o.target):
		return fmt.Errorf("%w: %q is not a server: give user@host, or a host from your SSH config", errUsage, o.target)
	case !nameRe.MatchString(o.name):
		return fmt.Errorf("%w: the name %q cannot be a service, a user and a directory: use lower-case letters, digits and hyphens, starting with a letter (--name)", errUsage, o.name)
	case o.port < 1 || o.port > 65535:
		return fmt.Errorf("%w: --port %d is not a port", errUsage, o.port)
	case !healthRe.MatchString(o.health):
		return fmt.Errorf("%w: --health %q is not a plain path such as /healthz", errUsage, o.health)
	case o.wait < 1 || o.wait > 600:
		return fmt.Errorf("%w: --wait takes 1 to 600 seconds", errUsage)
	case o.keep < 0 || o.keep > 100:
		return fmt.Errorf("%w: --keep takes 0 to 100", errUsage)
	case o.sshPort < 0 || o.sshPort > 65535:
		return fmt.Errorf("%w: --ssh-port %d is not a port", errUsage, o.sshPort)
	}
	return o.domainOptions.validate(o.port)
}

type runner interface {
	sshHostname(context.Context, *options) (string, error)
	lookup(context.Context, string) ([]netip.Addr, error)
	ssh(ctx context.Context, o *options, command string, stdin io.Reader) (stdout, stderr string, code int, err error)
	build(ctx context.Context, pkg string, target goTarget, out string) error
	root() string
}

// goTarget is the GOARCH a server's CPU needs, with "/v" and the GOARM
// after it for 32-bit ARM: "amd64", "arm/v7".
type goTarget string

func (t goTarget) env() []string {
	arch, arm, _ := strings.Cut(string(t), "/v")
	return []string{"GOARCH=" + arch, "GOARM=" + arm}
}

// linuxTargets maps what `uname -m` prints to the build that runs there.
var linuxTargets = map[string]goTarget{
	"x86_64":  "amd64",
	"aarch64": "arm64",
	"arm64":   "arm64",
	"armv8l":  "arm/v7",
	"armv7l":  "arm/v7",
	"armv6l":  "arm/v6",
}

// Run executes one `gofastr deploy` command line, writing to w. A
// command-line mistake wraps errUsage.
func Run(w io.Writer, args []string, now time.Time, r runner) error {
	if len(args) == 0 {
		return fmt.Errorf("%w: name a server", errUsage)
	}
	sub := "deploy"
	switch args[0] {
	case "--help", "-h", "help":
		return flag.ErrHelp
	case "rollback", "status":
		sub, args = args[0], args[1:]
	}
	o := options{}
	if err := o.parse(sub, args); err != nil {
		return err
	}
	ctx := context.Background()
	p := plan{domainOptions: o.domainOptions, root: r.root(), name: o.name, port: o.port, health: o.health, wait: o.wait, keep: o.keep}
	switch sub {
	case "status":
		out, stderr, code, err := r.ssh(ctx, &o, asRoot, strings.NewReader(p.status()))
		if err != nil {
			return err
		}
		fmt.Fprint(w, textsafe.ScrubTerminal(out), textsafe.ScrubTerminal(stderr))
		if code != 0 {
			return fmt.Errorf("the server could not be asked (exit %d)", code)
		}
		return nil
	case "rollback":
		out, stderr, code, err := r.ssh(ctx, &o, asRoot, strings.NewReader(p.rollback()))
		if err != nil {
			return err
		}
		return report(w, &o, out, stderr, code)
	}
	return deploy(ctx, w, &o, p, now, r)
}

func (o *options) parse(sub string, args []string) error {
	fs := flag.NewFlagSet("deploy", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&o.name, "name", "", "")
	fs.StringVar(&o.pkg, "pkg", ".", "")
	fs.StringVar(&o.bin, "bin", "", "")
	fs.StringVar(&o.envFile, "env-file", "", "")
	fs.IntVar(&o.port, "port", 8080, "")
	fs.StringVar(&o.health, "health", "/healthz", "")
	fs.IntVar(&o.wait, "wait", 30, "")
	fs.IntVar(&o.keep, "keep", 5, "")
	fs.IntVar(&o.sshPort, "ssh-port", 0, "")
	fs.StringVar(&o.identity, "i", "", "")
	if sub == "deploy" {
		o.domainOptions.flags(fs)
	}
	positional, err := cli.ParsePositionals(fs, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return flag.ErrHelp
		}
		return fmt.Errorf("%w: %v", errUsage, err)
	}
	if len(positional) != 1 {
		return fmt.Errorf("%w: name one server", errUsage)
	}
	o.target = positional[0]
	if o.name == "" {
		wd, err := os.Getwd()
		if err != nil {
			return err
		}
		o.name = asciicase.Lower(filepath.Base(wd))
	}
	if err := o.domainDefaults(fs); err != nil {
		return err
	}
	return o.validate()
}

const asRoot = `if [ "$(id -u)" = 0 ]; then bash -s; else sudo -n bash -s; fi`

func deploy(ctx context.Context, w io.Writer, o *options, p plan, now time.Time, r runner) error {
	env, err := openEnvFile(o.envFile)
	if err != nil {
		return err
	}
	if env != nil {
		defer env.Close()
	}
	if err := o.checkDNS(ctx, r); err != nil {
		return err
	}
	machine, upload, err := probeServer(ctx, o, r)
	if err != nil {
		return err
	}
	p.upload = upload
	removeUpload := true
	defer func() {
		if removeUpload {
			removeUploadDir(ctx, o, r, p.upload)
		}
	}()
	target, ok := linuxTargets[machine]
	if !ok {
		return fmt.Errorf("the server is a %s machine; this builds for x86_64, aarch64 and 32-bit ARM (armv6l, armv7l, armv8l)", machine)
	}
	p.release = fmt.Sprintf("%s-%09d-%s", now.UTC().Format("20060102T150405Z"), now.Nanosecond(), rand.Text())
	bin, cleanup, err := binaryFor(ctx, w, o, target, r)
	if err != nil {
		return err
	}
	defer cleanup()
	if err := sendRelease(ctx, w, o, r, &p, bin, env); err != nil {
		return err
	}
	fmt.Fprintf(w, "  starting release %s on %s\n", p.release, o.target)
	out, stderr, code, err := r.ssh(ctx, o, asRoot, strings.NewReader(p.install()))
	if err != nil {
		return err
	}
	removeUpload = code != 0 && code != exitRolledBack && code != exitDown
	return report(w, o, out, stderr, code)
}

// openEnvFile opens --env-file, or returns nil when none was given.
func openEnvFile(path string) (*os.File, error) {
	if path == "" {
		return nil, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err == nil && info.IsDir() {
		err = fmt.Errorf("open %s: is a directory", path)
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// probeServer asks the server for its CPU and a private upload directory.
func probeServer(ctx context.Context, o *options, r runner) (machine, upload string, err error) {
	out, stderr, code, err := r.ssh(ctx, o, `uname -m && umask 077 && mktemp -d`, nil)
	if err != nil {
		return "", "", err
	}
	lines := strings.Fields(out)
	if code != 0 || len(lines) != 2 {
		return "", "", fmt.Errorf("the server did not answer as a Linux machine would (exit %d): %s", code, strings.TrimSpace(out+"\n"+stderr))
	}
	if !uploadRe.MatchString(lines[1]) {
		return "", "", fmt.Errorf("the server named an upload directory this will not use: %q", lines[1])
	}
	return lines[0], lines[1], nil
}

func removeUploadDir(ctx context.Context, o *options, r runner, upload string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	_, _, _, _ = r.ssh(ctx, o, "rm -rf -- "+shellQuote(upload), nil)
}

// binaryFor returns --bin, or builds the app for target into a temporary
// directory that cleanup removes.
func binaryFor(ctx context.Context, w io.Writer, o *options, target goTarget, r runner) (bin string, cleanup func(), err error) {
	if o.bin != "" {
		return o.bin, func() {}, nil
	}
	tmp, err := os.MkdirTemp("", "gofastr-deploy-")
	if err != nil {
		return "", nil, err
	}
	bin = filepath.Join(tmp, o.name)
	fmt.Fprintf(w, "  building %s for linux/%s\n", o.pkg, target)
	if err := r.build(ctx, o.pkg, target, bin); err != nil {
		os.RemoveAll(tmp)
		return "", nil, err
	}
	return bin, func() { os.RemoveAll(tmp) }, nil
}

// sendRelease copies the binary, and the env file when there is one, into
// the upload directory.
func sendRelease(ctx context.Context, w io.Writer, o *options, r runner, p *plan, bin string, env *os.File) error {
	var err error
	if p.socket, err = takesSocket(bin); err != nil {
		return err
	}
	if len(o.domains) > 0 {
		supported, err := binaryContains(bin, "GOFASTR_TLS_DOMAINS")
		if err != nil {
			return err
		}
		if !p.socket || !supported {
			return errors.New("--domain requires a GoFastr binary with systemd socket and TLS environment support: rebuild with the current framework")
		}
	}
	if p.socket {
		fmt.Fprintf(w, "  systemd holds port %d: restarts do not close it\n", o.port)
	}
	f, err := os.Open(bin)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := send(ctx, o, r, f, p.upload+"/bin"); err != nil {
		return err
	}
	if env == nil {
		return nil
	}
	if err := send(ctx, o, r, env, p.upload+"/env"); err != nil {
		return err
	}
	p.hasEnv = true
	return nil
}

func takesSocket(path string) (bool, error) { return binaryContains(path, sdlisten.Marker) }

func binaryContains(path, token string) (bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close()
	marker := []byte(token)
	buf := make([]byte, 1<<20)
	keep := 0
	for {
		n, err := f.Read(buf[keep:])
		if bytes.Contains(buf[:keep+n], marker) {
			return true, nil
		}
		if err == io.EOF {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		keep = copy(buf, buf[max(keep+n-len(marker)+1, 0):keep+n])
	}
}

func send(ctx context.Context, o *options, r runner, f *os.File, path string) error {
	out, stderr, code, err := r.ssh(ctx, o, "umask 077 && cat > "+shellQuote(path), f)
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("copying %s to the server failed (exit %d): %s", filepath.Base(f.Name()), code, strings.TrimSpace(out+"\n"+stderr))
	}
	return nil
}

func report(w io.Writer, o *options, out, stderr string, code int) error {
	if stderr != "" {
		fmt.Fprint(w, textsafe.ScrubTerminal(stderr))
	}
	out = strings.TrimRight(out, "\n")
	body, last := out, ""
	if i := strings.LastIndexByte(out, '\n'); i >= 0 {
		body, last = out[:i], out[i+1:]
	} else {
		body, last = "", out
	}
	word, result, _ := strings.Cut(last, " ")
	release, reason, _ := strings.Cut(result, " ")
	switch {
	case code == 0 && word == "DEPLOYED":
		fmt.Fprintf(w, "  %s is running release %s and answers its health check\n", o.name, textsafe.ScrubTerminal(release))
		return nil
	case code == exitRolledBack && word == "ROLLED-BACK":
		if body != "" {
			fmt.Fprintln(w, textsafe.ScrubTerminal(body))
		}
		return fmt.Errorf("%s; %s is back on release %s", reason, o.name, release)
	case code == exitDown && word == "DOWN":
		if body != "" {
			fmt.Fprintln(w, textsafe.ScrubTerminal(body))
		}
		return fmt.Errorf("%s, and no earlier release came up in its place: %s is not serving (release %s is the one in place)", reason, o.name, release)
	case code == exitNoPrevious:
		return fmt.Errorf("%s has no earlier release kept on %s", o.name, o.target)
	}
	if out != "" {
		fmt.Fprintln(w, textsafe.ScrubTerminal(out))
	}
	return fmt.Errorf("the server stopped part way (exit %d). If it says sudo needs a password, give %s passwordless sudo or deploy as root", code, o.target)
}

type execRunner struct{}

func (o *options) sshArgs() []string {
	args := []string{"-o", "BatchMode=yes", "-o", "ConnectTimeout=15"}
	if o.sshPort != 0 {
		args = append(args, "-p", strconv.Itoa(o.sshPort))
	}
	if o.identity != "" {
		args = append(args, "-i", o.identity)
	}
	return append(args, "--", o.target)
}

func (execRunner) ssh(ctx context.Context, o *options, command string, stdin io.Reader) (string, string, int, error) {
	args := append(o.sshArgs(), command)
	cmd := exec.CommandContext(ctx, "ssh", args...)
	cmd.Stdin = stdin
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	cmd.WaitDelay = 10 * time.Second
	err := cmd.Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return out.String(), stderr.String(), 0, nil
	case errors.As(err, &exit) && exit.ExitCode() == 255:
		return "", "", 255, fmt.Errorf("ssh could not reach %s: %s", o.target, strings.TrimSpace(out.String()+"\n"+stderr.String()))
	case errors.As(err, &exit):
		return out.String(), stderr.String(), exit.ExitCode(), nil
	}
	return "", "", 0, fmt.Errorf("ssh could not be run: %w", err)
}

func (execRunner) root() string { return "" }

func (execRunner) build(ctx context.Context, pkg string, target goTarget, out string) error {
	cmd := exec.CommandContext(ctx, "go", "build", "-trimpath", "-ldflags", "-s -w", "-o", out, pkg)
	cmd.Env = append(append(os.Environ(), "GOOS=linux", "CGO_ENABLED=0"), target.env()...)
	var buf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &buf, &buf
	cmd.WaitDelay = 10 * time.Second
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("the build failed:\n%s", strings.TrimSpace(buf.String()))
	}
	return nil
}
