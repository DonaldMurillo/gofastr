package verifycmd

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io/fs"
	"net"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/project"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/seoaudit"
	"github.com/DonaldMurillo/gofastr/framework/axecov"
	"github.com/DonaldMurillo/gofastr/framework/contracts"
	"github.com/DonaldMurillo/gofastr/framework/contracts/analyzers"
	"github.com/DonaldMurillo/gofastr/framework/localrun"
	"github.com/DonaldMurillo/gofastr/framework/semcov"
	"github.com/DonaldMurillo/gofastr/internal/atomicfile"
)

// An application check is intentionally scoped to one runnable directory.
// A module containing multiple commands has no single app to launch.
func (o verifyOptions) fullApp(p *contracts.Pass) bool {
	if !o.canRunApp() {
		return false
	}
	name, err := project.PackageName(context.Background(), p.Root, ".", 5*time.Second)
	return err == nil && name == "main"
}

func (o verifyOptions) canRunApp() bool {
	return !o.noVet && !o.changed && !o.fix && !o.baselineWrite && !o.suppress && len(o.rules)+len(o.capabilities)+len(o.analyzers) == 0 && os.Getenv("GOFASTR_VERIFY_CHILD") != "1"
}

func (v *verifyRun) selectPackage(pkg string) error {
	if !v.opts.canRunApp() || pkg == "" || strings.HasPrefix(pkg, "-") || strings.Contains(pkg, "...") {
		return fmt.Errorf("--pkg requires full verification and one main package")
	}
	dir, err := project.BuildTargetDirIn(context.Background(), v.pass.Root, pkg)
	if err != nil {
		return fmt.Errorf("--pkg: %w", err)
	}
	rel, err := filepath.Rel(v.pass.Root, dir)
	if err != nil || !filepath.IsLocal(rel) {
		return fmt.Errorf("--pkg must be inside the project root")
	}
	v.pass.SEOPackage = filepath.ToSlash(rel)
	project.SelectBrowserFiles(v.pass)
	return nil
}

func verifyApp(p *contracts.Pass, quiet bool) error {
	info := func(format string, args ...any) {
		if !quiet {
			cli.Info(format, args...)
		}
	}
	if p.SEOPackage == "" {
		p.SEOPackage = "."
		project.SelectBrowserFiles(p)
	}
	info("Running go test ./...")
	return runAppTests(p.Root, func(dir string) error { return verifyPages(p, dir, info) })
}

func verifyPages(p *contracts.Pass, dir string, info func(string, ...any)) error {
	base := seoaudit.Origin()
	p.AllowLocalSEO = base == ""
	if base == "" && !analyzers.HasScreens(p) {
		return nil
	}
	p.RequireSEO = true
	if base == "" {
		info("Starting a temporary copy of the app for Chrome...")
		var stop func()
		var err error
		base, stop, err = startPreview(p.Root, p.SEOPackage)
		if err != nil {
			return fmt.Errorf("start browser checks: %w. Set GOFASTR_SEO_URL to use an existing server", err)
		}
		defer stop()
	}
	info("Checking accessibility, SEO and Core Web Vitals at %s", base)
	result, err := seoaudit.AuditInto(p, base, nil, dir)
	if err != nil {
		return err
	}
	info("Checked %d public pages", len(result.Pages))
	return nil
}

const appTestTimeout = "60m"

func appTestCommand(root, scratch string) *exec.Cmd {
	cmd := exec.Command("go", "test", "-count=1", "-timeout="+appTestTimeout, "./...")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GOFASTR_VERIFY_CHILD=1", "GOFASTR_SEMANTIC_COVERAGE=1",
		"GOFASTR_SEMANTIC_COVERAGE_DIR="+scratch, "GOFASTR_AXE_COVERAGE_DIR="+scratch)
	return cmd
}

// A previous run must not keep a deleted test green. Go packages merge
// into a fresh manifest, published only when the whole suite succeeds.
func runAppTests(root string, pages func(string) error) error {
	scratch, err := os.MkdirTemp("", "gofastr-test-coverage-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(scratch)
	cmd := appTestCommand(root, scratch)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("go test ./...: %w\n%s", err, out)
	}
	if pages != nil {
		if err := pages(scratch); err != nil {
			return err
		}
	}
	if err := publishSemantic(root, scratch); err != nil {
		return err
	}
	return axecov.Replace(axecov.DirFor(root), scratch)
}

func publishSemantic(root, scratch string) error {
	manifest, err := semcov.Read(scratch)
	if os.IsNotExist(err) {
		manifest = &semcov.Manifest{Version: semcov.Version}
	} else if err != nil {
		return err
	}
	body, err := json.Marshal(manifest)
	if err != nil {
		return err
	}
	target := semcov.VerificationFile(root)
	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	if st, err := os.Lstat(dir); err != nil || !st.IsDir() {
		return fmt.Errorf("invalid coverage directory %s", dir)
	}
	return atomicfile.WriteFile(target, body, atomicfile.Mode(0600))
}

func runningApp(root string, pid int, runs []localrun.Record) string {
	dir, err := os.Stat(root)
	if err != nil {
		return ""
	}
	for _, r := range runs {
		if r.PID != pid {
			continue
		}
		u, err := url.Parse(r.URL)
		if err != nil || !r.Dev || u.User != nil || !net.ParseIP(u.Hostname()).IsLoopback() {
			continue
		}
		if wd, err := os.Stat(r.Dir); err == nil && os.SameFile(dir, wd) {
			// A process awaiting reaping still has a PID and start time,
			// but it has already closed its listener.
			conn, err := net.DialTimeout("tcp", u.Host, time.Second)
			if err != nil {
				continue
			}
			_ = conn.Close()
			return r.URL
		}
	}
	return ""
}

// Use an empty working directory and a fresh environment. In particular,
// never load the project's .env, database credentials or existing SQLite DB.
// Like go test, this executes trusted project code and is not a sandbox.
func startPreview(root, pkg string) (string, func(), error) {
	dir, err := os.MkdirTemp("", "gofastr-verify-")
	if err != nil {
		return "", nil, err
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	var child *exec.Cmd
	var done chan struct{}
	stop := func() {
		cancel()
		if done != nil {
			<-done
		}
		_ = os.RemoveAll(dir)
	}
	ready := false
	defer func() {
		if !ready {
			stop()
		}
	}()
	exe := filepath.Join(dir, "preview.exe")
	if err := buildPreview(ctx, exe, dir, root, pkg); err != nil {
		return "", nil, err
	}
	child = exec.CommandContext(ctx, exe)
	child.Dir = dir
	child.Env = []string{
		"HOME=" + dir,
		"TMPDIR=" + dir,
		"GOFASTR_SERVICE_DATA_DIR=" + dir,
		"GOFASTR_VERIFY_PREVIEW=1",
		"GOFASTR_DOTENV=off",
		"GOFASTR_DEV=1",
		"GOFASTR_DEV_MCP=0",
		"GOFASTR_ISOLATION=off",
		"GOFASTR_VERIFY_CHILD=1",
		"APP_BASE_URL=" + os.Getenv("APP_BASE_URL"),
		"ADMIN_SEED_PASSWORD=" + rand.Text(), // not-a-secret: random for each preview
		"PORT=127.0.0.1:0",
		"GOFASTR_RUNS=on",
	}
	// Look up the bound port by the child PID. Never scan for open ports
	// or race another server between picking a free port and binding it.
	// The registry is the preview's own, so it never shows among the
	// user's running apps.
	registry := filepath.Join(dir, "runs")
	child.Env = append(child.Env, localrun.EnvDir+"="+registry)
	child.Env = append(child.Env, previewOSEnv(dir)...)
	stderr := capturePreviewStderr(child)
	if err := child.Start(); err != nil {
		return "", nil, err
	}
	done = make(chan struct{})
	var exitErr error
	go func() {
		exitErr = child.Wait()
		close(done)
	}()
	base, err := waitPreview(ctx, dir, registry, child.Process.Pid, done, func() error { return previewExit(exitErr, stderr) })
	if err != nil {
		return "", nil, err
	}
	ready = true
	return base, stop, nil
}

func buildPreview(ctx context.Context, exe, dir, root, pkg string) error {
	build := exec.CommandContext(ctx, "go", "build", "-o", exe, "./"+pkg)
	build.Dir = root
	build.WaitDelay = 5 * time.Second
	if out, err := build.CombinedOutput(); err != nil {
		return fmt.Errorf("go build: %w\n%s", err, out)
	}
	return copyPreviewAssets(dir, root)
}

func copyPreviewAssets(dir, root string) error {
	for _, name := range []string{"static", "pages", "public"} {
		src := filepath.Join(root, name)
		st, err := os.Lstat(src)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		if st.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("preview assets: refusing symlink %s", name)
		}
		if !st.IsDir() {
			continue
		}
		// Expose only Open. Without ReadLinkFS, CopyFS rejects nested symlinks.
		assets := struct{ fs.FS }{os.DirFS(src)}
		if err := os.CopyFS(filepath.Join(dir, name), assets); err != nil {
			return fmt.Errorf("copy preview assets %s: %w", name, err)
		}
	}
	return nil
}

func waitPreview(ctx context.Context, dir, registry string, pid int, done <-chan struct{}, exited func() error) (string, error) {
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) && ctx.Err() == nil {
		runs, err := localrun.ListIn(registry)
		if err != nil {
			return "", err
		}
		if base := runningApp(dir, pid, runs); base != "" {
			return base, nil
		}
		select {
		case <-done:
			return "", exited()
		case <-time.After(100 * time.Millisecond):
		}
	}
	return "", fmt.Errorf("no loopback dev listener registered within 30s")
}
