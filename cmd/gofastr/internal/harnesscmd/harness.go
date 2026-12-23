package harnesscmd

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/hex"
	"flag"
	"fmt"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	xharness "github.com/DonaldMurillo/gofastr/framework/experimental/harness"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/client/tui"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control/inproc"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/engine"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/ids"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/logging"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/profile"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/provider"
	xterm "golang.org/x/term"
)

type harnessFlags struct {
	useFramework      bool
	profilePath       string
	web               bool
	noWeb             bool
	listen            string
	allowProjectHooks bool
	strictPerms       bool
	allowRepoSecrets  bool
	logToStderr       bool
	logLevel          string
	prompt            string
}

func parseHarnessFlags(args []string, out io.Writer) (harnessFlags, error) {
	var f harnessFlags
	fs := flag.NewFlagSet("harness", flag.ContinueOnError)
	fs.SetOutput(out)
	fs.BoolVar(&f.useFramework, "framework", false, "use the framework preset profile")
	fs.StringVar(&f.profilePath, "profile", "", "explicit profile TOML path")
	fs.BoolVar(&f.web, "web", false, "force-enable the web sidecar (default: on for interactive sessions)")
	fs.BoolVar(&f.noWeb, "no-web", false, "disable the web sidecar")
	fs.StringVar(&f.listen, "listen", "", "bind control-plane TCP listener on a loopback host:port")
	fs.BoolVar(&f.allowProjectHooks, "allow-project-hooks", false, "reserved: hooks are not run yet")
	fs.BoolVar(&f.strictPerms, "strict-permissions", false, "disable the quiet-mode permission preset")
	fs.BoolVar(&f.allowRepoSecrets, "allow-repo-secrets", false, "use provider keys from this repository's .harness-secrets/env for this run without asking")
	fs.BoolVar(&f.logToStderr, "log-to-stderr", false, "also write logs to stderr")
	fs.StringVar(&f.logLevel, "log-level", "", "per-component level overrides (engine=debug,...)")
	fs.StringVar(&f.prompt, "prompt", "", "send a single prompt and exit (handy for smoke tests)")
	if err := parseNoExtras(fs, args, out); err != nil {
		return harnessFlags{}, err
	}
	return f, nil
}

func parseNoExtras(fs *flag.FlagSet, args []string, out io.Writer) error {
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() == 0 {
		return nil
	}
	err := fmt.Errorf("gofastr %s: unexpected argument %q", fs.Name(), fs.Arg(0))
	cli.Fprintln(out, err)
	return err
}

func RunHarness(args []string) {
	if cli.HasHelpFlag(args) {
		printHarnessUsage()
		return
	}
	if len(args) > 0 && args[0] == "mcp" {
		runHarnessMCP(args[1:])
		return
	}
	if len(args) > 0 && args[0] == "creds" {
		runHarnessCreds(args[1:])
		return
	}
	f, err := parseHarnessFlags(args, os.Stderr)
	if err != nil {
		cli.OsExit(2)
		return
	}
	if !runHarnessBoot(f) {
		cli.OsExit(1)
	}
}

func runHarnessBoot(f harnessFlags) bool {
	xdgConfig, xdgState, err := harnessDirs()
	if err != nil {
		cli.Fprintf(os.Stderr, "gofastr harness: %v\n", err)
		return false
	}

	loadRepoSecrets(xdgConfig, f.allowRepoSecrets, isTTY(os.Stdin) && isTTY(os.Stderr), os.Stdin, os.Stderr)

	prof, err := loadProfile(f.useFramework, f.profilePath)
	if err != nil {
		cli.Fprintln(os.Stderr, err)
		return false
	}

	logger, closeLogger := buildLogger(xdgState, f.logToStderr, f.logLevel)
	defer closeLogger()
	logger.Info("boot", "profile", prof.Name, "model", prof.DefaultModel)

	machineKey, err := machineKeyFromEnv()
	if err != nil {
		cli.Fprintln(os.Stderr, err)
		return false
	}

	cfg := xharness.Config{
		Profile:           prof,
		WorkingDir:        mustGetwd(),
		XDGConfig:         xdgConfig,
		XDGState:          xdgState,
		Logger:            logger,
		AllowProjectHooks: f.allowProjectHooks,
		CredstorePass:     os.Getenv("GOFASTR_HARNESS_PASSPHRASE"),
		MachineKey:        machineKey,
	}
	if cfg.CredstorePass == "" && len(cfg.MachineKey) == 0 {
		fmt.Fprintf(os.Stderr, "gofastr harness: %s\n", noCredstoreKeyHelp)
		return false
	}
	h, err := xharness.New(cfg)
	if err != nil {
		cli.Fprintf(os.Stderr, "gofastr harness: %v\n", err)
		return false
	}
	defer h.Shutdown()

	if f.strictPerms {
		h.Perms.StrictPermissions = true
	}
	return runHarnessSession(h, prof, logger, f)
}

func runHarnessSession(h *xharness.Harness, prof *profile.Profile, logger *logging.Logger, f harnessFlags) bool {
	prov, modelID := resolveDefaultModel(h, prof)
	if prov == nil {
		cli.Fprintf(os.Stderr, "harness: no provider matches %q\n", prof.DefaultModel)
		return false
	}

	sess, err := h.CreateSession(prov, modelID)
	if err != nil {
		cli.Fprintln(os.Stderr, err)
		return false
	}

	c := inproc.New(ids.NewClientID(), control.IdentityHuman, h.Mux.EngineFor(sess).Bus, h.Mux)
	if err := h.Mux.Attach(sess, c); err != nil {
		cli.Fprintln(os.Stderr, err)
		return false
	}
	defer c.Close()

	webURL, webToken, shutdown := maybeStartWebSidecar(h, sess, logger, f)
	if shutdown != nil {
		defer shutdown()
	}

	if f.prompt != "" {
		return runSingle(c, sess, f.prompt)
	}
	if isTTY(os.Stdin) {
		t := tui.New(c, sess)
		t.Profile = prof.Name
		t.Model = prof.DefaultModel
		t.WebURL = webURL
		t.WebToken = webToken
		if err := t.Run(context.Background()); err != nil {
			cli.Fprintln(os.Stderr, err)
			return false
		}
		return true
	}
	return runREPL(c, sess)
}

func maybeStartWebSidecar(h *xharness.Harness, sess ids.SessionID, logger *logging.Logger, f harnessFlags) (string, string, func()) {
	if !wantWebSidecar(f.listen, f.web, f.noWeb, f.prompt, isTTY(os.Stdin)) {
		return "", "", nil
	}
	bind := f.listen
	if bind == "" {
		bind = "127.0.0.1:0"
	}
	url, token, shutdown, err := startHTTPListener(h, sess, bind)
	if err != nil {
		cli.Fprintln(os.Stderr, "harness: http listener:", err)
		cli.OsExit(1)
	}
	logger.Info("http-listener", "url", url)
	return url, token, shutdown
}

// wantWebSidecar reports whether the harness binds its HTTP control plane.
func wantWebSidecar(listen string, web, noWeb bool, prompt string, tty bool) bool {
	return listen != "" || web || (!noWeb && prompt == "" && tty)
}

func isTTY(f *os.File) bool {
	if f == nil {
		return false
	}
	return xterm.IsTerminal(int(f.Fd()))
}

func loadProfile(useFramework bool, explicit string) (*profile.Profile, error) {
	if explicit != "" {
		if _, err := os.Stat(explicit); err != nil {
			return nil, fmt.Errorf("profile path %q: %w", explicit, err)
		}
		return profile.Load(explicit)
	}
	name := "default"
	if useFramework {
		name = "framework"
	}
	return profile.Embedded(name)
}

func buildLogger(xdgState string, toStderr bool, levelSpec string) (*logging.Logger, func()) {
	logDir := filepath.Join(xdgState, "log")
	_ = os.MkdirAll(logDir, 0o700)
	dailyWriter, err := logging.NewDailyFileWriter(logDir)
	if err != nil {
		dailyWriter = nil
	}
	var writers []io.Writer
	if dailyWriter != nil {
		writers = append(writers, dailyWriter)
	}
	if toStderr {
		writers = append(writers, os.Stderr)
	}
	out := io.MultiWriter(writers...)
	if len(writers) == 0 {
		out = io.Discard
	}
	l := logging.New(out, logging.LevelInfo)
	if levelSpec != "" {
		_ = l.ApplyOverrides(levelSpec)
	}
	closeLog := func() {
		if dailyWriter != nil {
			_ = dailyWriter.Close()
		}
	}
	return l, closeLog
}

func machineKeyFromEnv() ([]byte, error) {
	raw := os.Getenv("GOFASTR_HARNESS_MACHINE_KEY")
	if raw == "" {
		return nil, nil
	}
	if len(raw) == 32 {
		return []byte(raw), nil
	}
	if len(raw) == 64 {
		if b, err := hex.DecodeString(raw); err == nil && len(b) == 32 {
			return b, nil
		}
	}
	for _, enc := range []*base64.Encoding{
		base64.StdEncoding, base64.RawStdEncoding,
		base64.URLEncoding, base64.RawURLEncoding,
	} {
		if b, err := enc.DecodeString(raw); err == nil && len(b) == 32 {
			return b, nil
		}
	}
	return nil, fmt.Errorf("GOFASTR_HARNESS_MACHINE_KEY: not a 32-byte key (raw, hex, or base64)")
}

func resolveDefaultModel(h *xharness.Harness, prof *profile.Profile) (provider.Provider, string) {
	parts := strings.SplitN(prof.DefaultModel, ":", 2)
	if len(parts) != 2 {
		return nil, ""
	}
	want := parts[0]
	for _, p := range h.Providers {
		if p.Name() == want {
			return p, parts[1]
		}
	}
	return nil, ""
}

func runSingle(c *inproc.Client, sess ids.SessionID, prompt string) bool {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sub := c.Subscribe(ctx)
	if err := c.Send(ctx, control.SendInput{
		SessionID: sess,
		Content:   engine.SimpleInput(prompt),
	}); err != nil {
		cli.Fprintln(os.Stderr, err)
		return false
	}
	return streamToTurnEnd(sub)
}

func runREPL(c *inproc.Client, sess ids.SessionID) bool {
	fmt.Fprintln(os.Stderr, "gofastr harness: interactive REPL. Ctrl-D to exit.")
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 64*1024), 1<<20)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sub := c.Subscribe(ctx)
	for {
		fmt.Fprint(os.Stderr, "> ")
		if !scanner.Scan() {
			err := scanner.Err()
			if err != nil {
				cli.Fprintf(os.Stderr, "\nread input: %v\n", err)
			}
			return err == nil
		}
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		if err := c.Send(ctx, control.SendInput{
			SessionID: sess,
			Content:   engine.SimpleInput(line),
		}); err != nil {
			cli.Fprintln(os.Stderr, err)
			continue
		}
		if !streamToTurnEnd(sub) {
			fmt.Println()
		}
	}
}

func streamToTurnEnd(sub <-chan control.EventEnvelope) (ok bool) {
	for ended := false; !ended; {
		ended, ok = streamOneTurn(sub)
	}
	return ok
}

func streamOneTurn(sub <-chan control.EventEnvelope) (ended, ok bool) {
	for env := range sub {
		switch env.Kind {
		case "TextDelta":
			td, _ := control.DecodeEvent(env)
			if t, ok := td.(control.TextDelta); ok {
				fmt.Print(textsafe.ScrubTerminal(t.Text))
			}
		case "TurnEnded":
			e, _ := control.DecodeEvent(env)
			end, _ := e.(control.TurnEnded)
			if slices.Contains([]string{"error", "cancelled", "empty", "iteration_limit"}, end.Reason) {
				cli.Fprintf(os.Stderr, "\n[error] turn ended: %s\n", end.Reason)
				return true, false
			}
			fmt.Println()
			return true, true
		case "Error":
			e, _ := control.DecodeEvent(env)
			cli.Fprintf(os.Stderr, "\n[error] %v\n", e)
			return false, false
		}
	}
	return true, false
}

func mustGetwd() string {
	wd, _ := os.Getwd()
	return wd
}
