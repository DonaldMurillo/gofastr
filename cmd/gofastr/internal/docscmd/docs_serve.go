package docscmd

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/project"
	"github.com/DonaldMurillo/gofastr/core/static"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/isolation"
	relsemver "github.com/DonaldMurillo/gofastr/internal/semver"
	"golang.org/x/mod/semver"
)

var docsSiteReleaseURL = "https://github.com/DonaldMurillo/gofastr/releases/download"

var docsSiteCacheRoot = func() (string, error) {
	base, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "gofastr", "docs-site"), nil
}

var goInstallSite = func(ctx context.Context, tag, gobin string) error {
	cmd := exec.CommandContext(ctx, "go", "install",
		"-ldflags=-X=main.siteVersion="+strings.TrimPrefix(tag, "v"),
		project.GofastrModule+"/examples/site@"+tag)
	cmd.Env = append(os.Environ(), "GOBIN="+gobin)
	cmd.Stdout = os.Stderr
	cmd.Stderr = os.Stderr
	cmd.WaitDelay = 5 * time.Second
	return cmd.Run()
}

const (
	docsSiteMaxArchive  = 128 << 20
	docsSiteMaxExtract  = 512 << 20
	docsSiteMaxEntries  = 50_000
	docsSiteHTTPTimeout = 5 * time.Minute
)

type docsServeOptions struct {
	port    int
	version string
	dir     string
	full    bool
	refresh bool
	open    bool
}

func runDocsServe(args []string) {
	flags := flag.NewFlagSet("docs serve", flag.ContinueOnError)
	var opts docsServeOptions
	flags.IntVar(&opts.port, "port", 8083, "port to listen on (127.0.0.1)")
	flags.StringVar(&opts.version, "release", "", "release tag to serve (default: this binary's version)")
	flags.StringVar(&opts.dir, "dir", "", "serve an existing static export instead of downloading one")
	flags.BoolVar(&opts.full, "full", false, "build and run the live site with `go install` (every demo works)")
	flags.BoolVar(&opts.refresh, "refresh", false, "discard the cached copy and download it again")
	flags.BoolVar(&opts.open, "open", false, "open the site in the default browser")
	flags.SetOutput(io.Discard)
	flags.Usage = func() {}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printDocsServeHelp(os.Stdout)
			return
		}
		cli.Fprintf(os.Stderr, "%v\n", err)
		printDocsServeHelp(os.Stderr)
		cli.OsExit(2)
		return
	}
	if flags.NArg() > 0 {
		cli.Fprintf(os.Stderr, "unexpected argument %q\n\n", flags.Arg(0))
		printDocsServeHelp(os.Stderr)
		cli.OsExit(2)
		return
	}
	if err := docsServe(context.Background(), opts); err != nil {
		cli.Fail("%v", err)
		cli.OsExit(1)
	}
}

func printDocsServeHelp(out io.Writer) {
	fmt.Fprint(out, `gofastr docs serve: browse the docs site offline

Usage:
  gofastr docs serve [flags]

Downloads the static export of the docs site for this binary's release
once, caches it, and serves it on 127.0.0.1. Later runs need no network.

Flags:
  --port N           port to listen on (default 8083)
  --open             open the site in the default browser
  --release vX.Y.Z   serve another release's docs
  --refresh          download (or with --full, rebuild) the cached copy
  --dir PATH         serve an existing export (site --export PATH)
  --full             build the live site with go install and run it, so
                     the server-backed demos work too (needs network and
                     a Go toolchain on first run)
`)
}

func docsServe(ctx context.Context, opts docsServeOptions) error {
	if opts.port < 0 || opts.port > 65535 {
		return fmt.Errorf("--port %d is out of range", opts.port)
	}
	if opts.dir != "" {
		if opts.full || opts.version != "" || opts.refresh {
			return errors.New("--dir serves a local export; it does not combine with --full, --release or --refresh")
		}
		return serveDocsDir(opts.dir, opts)
	}
	tag, err := docsSiteTag(opts.version)
	if err != nil {
		return err
	}
	cacheRoot, err := docsSiteCacheRoot()
	if err != nil {
		return fmt.Errorf("locate cache directory: %w", err)
	}
	if opts.full {
		if opts.port == 0 {
			return errors.New("--full needs a fixed --port: the CLI waits on it to know the site is up")
		}
		if semver.Compare(tag, docsFullMinRelease) < 0 {
			return fmt.Errorf("--full needs %s or later: the site in %s cannot bind 127.0.0.1", docsFullMinRelease, tag)
		}
		return runFullDocsSite(ctx, cacheRoot, tag, opts)
	}
	dir, err := ensureDocsSite(ctx, cacheRoot, tag, opts.refresh)
	if err != nil {
		return err
	}
	return serveDocsDir(dir, opts)
}

func docsSiteTag(flagVersion string) (string, error) {
	if flagVersion != "" {
		v := flagVersion
		if !strings.HasPrefix(v, "v") {
			v = "v" + v
		}
		if err := relsemver.Validate(v); err != nil {
			return "", fmt.Errorf("--release: %w", err)
		}
		if !project.IsReleaseTag(v) {
			return "", fmt.Errorf("--release %s: not a release tag", v)
		}
		return v, nil
	}
	if v := docsSiteInstalledVersion(); project.IsReleaseTag(v) {
		return v, nil
	}
	return "", errors.New("this gofastr binary was not installed from a release tag (a local or @main build); " +
		"pass --release vX.Y.Z, or --dir with a local export (go run ./examples/site --export <dir>)")
}

var docsSiteInstalledVersion = project.InstalledFrameworkVersion

func ensureDocsSite(ctx context.Context, cacheRoot, tag string, refresh bool) (string, error) {
	root, err := openCacheRoot(cacheRoot)
	if err != nil {
		return "", err
	}
	defer func() { _ = root.Close() }()
	dest := filepath.Join(cacheRoot, tag)
	index := path.Join(tag, "index.html")
	if !refresh && hasSiteIndex(root.FS(), index) {
		return dest, nil
	}

	asset := docsSiteAsset(tag)
	base := strings.TrimSuffix(docsSiteReleaseURL, "/") + "/" + tag + "/" + asset
	cli.Info("Downloading the %s docs site (one time)…", tag)

	ctx, cancel := context.WithTimeout(ctx, docsSiteHTTPTimeout)
	defer cancel()
	client := &http.Client{Timeout: docsSiteHTTPTimeout}

	sumBody, err := fetchCapped(ctx, client, base+".sha256", 1<<10)
	if err != nil {
		return "", docsSiteFetchError(tag, err)
	}
	want, err := parseSHA256Line(sumBody)
	if err != nil {
		return "", fmt.Errorf("%s.sha256: %w", asset, err)
	}
	archive, err := fetchCapped(ctx, client, base, docsSiteMaxArchive)
	if err != nil {
		return "", docsSiteFetchError(tag, err)
	}
	got := sha256.Sum256(archive)
	if hex.EncodeToString(got[:]) != want {
		return "", fmt.Errorf("%s: checksum mismatch (got %x, release says %s); refusing to extract", asset, got, want)
	}

	tmp, err := cacheTempDir(root, "", tag)
	if err != nil {
		return "", err
	}
	if err := extractDocsSite(archive, root, tmp); err != nil {
		_ = root.RemoveAll(tmp)
		return "", fmt.Errorf("extract %s: %w", asset, err)
	}
	_, statErr := root.Stat(tag)
	if !refresh && hasSiteIndex(root.FS(), index) {
		_ = root.RemoveAll(tmp)
		return dest, nil
	}
	if err := swapIntoPlace(root, tmp, tag, refresh || statErr == nil); err != nil {
		return "", fmt.Errorf("install docs site: %w", err)
	}
	return dest, nil
}

func cacheTempDir(root *os.Root, dir, tag string) (string, error) {
	var nonce [8]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return "", err
	}
	tmp := path.Join(dir, "."+tag+"-"+hex.EncodeToString(nonce[:]))
	if err := root.Mkdir(tmp, 0o700); err != nil {
		return "", fmt.Errorf("create temp directory: %w", err)
	}
	return tmp, nil
}

func swapIntoPlace(root *os.Root, tmp, dest string, replace bool) error {
	if replace {
		if err := root.RemoveAll(dest); err != nil {
			_ = root.RemoveAll(tmp)
			return err
		}
	}
	if err := root.Rename(tmp, dest); err != nil {
		_ = root.RemoveAll(tmp)
		if st, serr := root.Stat(dest); serr == nil && st.IsDir() {
			return nil
		}
		return err
	}
	return nil
}

func openCacheRoot(cacheRoot string) (*os.Root, error) {
	if err := os.MkdirAll(cacheRoot, 0o700); err != nil {
		return nil, fmt.Errorf("create cache directory: %w", err)
	}
	root, err := os.OpenRoot(cacheRoot)
	if err != nil {
		return nil, fmt.Errorf("open cache directory: %w", err)
	}
	return root, nil
}

func docsSiteAsset(tag string) string { return "gofastr-site-" + tag + ".tar.gz" }

var errNotFound = errors.New("not found")

func docsSiteFetchError(tag string, err error) error {
	if errors.Is(err, errNotFound) {
		hint := "try --full, or `gofastr docs` for the markdown"
		if semver.Compare(tag, docsFullMinRelease) < 0 {
			hint = "use `gofastr docs` for the markdown"
		}
		return fmt.Errorf("release %s has no docs-site archive (releases before docs serve shipped carry none); %s", tag, hint)
	}
	return fmt.Errorf("download docs site: %w", err)
}

func fetchCapped(ctx context.Context, client *http.Client, url string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("%s: %w", url, errNotFound)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: HTTP %d", url, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > limit {
		return nil, fmt.Errorf("%s: larger than %d bytes", url, limit)
	}
	return body, nil
}

func parseSHA256Line(body []byte) (string, error) {
	fields := strings.Fields(string(body))
	if len(fields) == 0 {
		return "", errors.New("empty checksum file")
	}
	sum := strings.ToLower(fields[0])
	if len(sum) != sha256.Size*2 {
		return "", fmt.Errorf("malformed checksum %q", fields[0])
	}
	if _, err := hex.DecodeString(sum); err != nil {
		return "", fmt.Errorf("malformed checksum %q", fields[0])
	}
	return sum, nil
}

func extractDocsSite(archive []byte, cache *os.Root, dir string) error {
	root, err := cache.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()

	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return err
	}
	tr := tar.NewReader(gz)
	var total int64
	entries := 0
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		entries++
		if entries > docsSiteMaxEntries {
			return fmt.Errorf("more than %d entries", docsSiteMaxEntries)
		}
		name, err := docsSiteEntryName(hdr.Name)
		if err != nil {
			return err
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if name == "." {
				continue
			}
			if err := root.MkdirAll(name, 0o700); err != nil {
				return err
			}
		case tar.TypeReg:
			if name == "." {
				return fmt.Errorf("entry %q: a file cannot be the archive root", hdr.Name)
			}
			total += hdr.Size
			if hdr.Size < 0 || total > docsSiteMaxExtract {
				return fmt.Errorf("extracted size exceeds %d bytes", docsSiteMaxExtract)
			}
			if d := path.Dir(name); d != "." {
				if err := root.MkdirAll(d, 0o700); err != nil {
					return err
				}
			}
			f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
			if err != nil {
				return err
			}
			n, cerr := io.Copy(f, io.LimitReader(tr, hdr.Size))
			if err := f.Close(); err != nil && cerr == nil {
				cerr = err
			}
			if cerr != nil {
				return cerr
			}
			if n != hdr.Size {
				return fmt.Errorf("entry %q: truncated", hdr.Name)
			}
		default:
			return fmt.Errorf("entry %q: type %q is not a regular file or directory", hdr.Name, hdr.Typeflag)
		}
	}
	if !hasSiteIndex(root.FS(), "index.html") {
		return errors.New("archive has no index.html at its root")
	}
	return nil
}

func hasSiteIndex(site fs.FS, name string) bool {
	info, err := fs.Stat(site, name)
	return err == nil && info.Mode().IsRegular()
}

func docsSiteEntryName(raw string) (string, error) {
	if strings.Contains(raw, "\\") || strings.HasPrefix(raw, "/") {
		return "", fmt.Errorf("entry %q: not a relative slash path", raw)
	}
	for _, seg := range strings.Split(raw, "/") {
		if seg == ".." {
			return "", fmt.Errorf("entry %q: parent segment", raw)
		}
	}
	name := path.Clean(raw)
	if !fs.ValidPath(name) {
		return "", fmt.Errorf("entry %q: invalid path", raw)
	}
	return name, nil
}

func serveDocsDir(dir string, opts docsServeOptions) error {
	app, err := newDocsSiteApp(dir)
	if err != nil {
		return err
	}
	return startDocsSite(app, opts)
}

func startDocsSite(app *framework.App, opts docsServeOptions) error {
	app.OnReady(func(addr string) {
		url := "http://" + displayAddr(addr)
		cli.Success("Docs at %s (Ctrl-C to stop)", url)
		if opts.open {
			cli.OpenBrowser(url)
		}
	})
	_ = os.Setenv(isolation.EnvIsolation, "off")
	return app.Start(loopbackAddr(opts.port))
}

func newDocsSiteApp(dir string) (*framework.App, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	site := os.DirFS(abs)
	if !hasSiteIndex(site, "index.html") {
		return nil, fmt.Errorf("%s has no index.html; is it a static export?", abs)
	}
	app := framework.NewApp(framework.WithConfig(framework.AppConfig{Name: "gofastr-docs"}))
	static.Mount(app.Router(), static.Config{FS: site, NotFoundFile: "404.html"})
	return app, nil
}

func loopbackAddr(port int) string { return net.JoinHostPort("127.0.0.1", strconv.Itoa(port)) }

func displayAddr(addr string) string {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return addr
	}
	if host == "" || host == "::" || host == "0.0.0.0" || host == "127.0.0.1" {
		host = "localhost"
	}
	return net.JoinHostPort(host, port)
}

const docsFullMinRelease = "v0.82.0"

func portFree(addr string, port int) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("port %d is in use (pick another with --port): %w", port, err)
	}
	return ln.Close()
}

func runFullDocsSite(ctx context.Context, cacheRoot, tag string, opts docsServeOptions) error {
	root, err := openCacheRoot(cacheRoot)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	name := "site"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	rel := path.Join("full", tag)
	bin := filepath.Join(cacheRoot, "full", tag, name)
	addr := loopbackAddr(opts.port)
	url := "http://" + displayAddr(addr)
	if err := portFree(addr, opts.port); err != nil {
		return err
	}
	if _, err := root.Stat(path.Join(rel, name)); opts.refresh || err != nil {
		if err := installFullDocsSite(ctx, root, cacheRoot, tag, name, opts.refresh); err != nil {
			return err
		}
		if err := portFree(addr, opts.port); err != nil {
			return err
		}
	}
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	cmd := exec.CommandContext(ctx, bin)
	cmd.Env = append(os.Environ(), "PORT="+addr, "GOFASTR_ISOLATION=off")
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = 10 * time.Second
	if err := cmd.Start(); err != nil {
		return err
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	if waitForListener(ctx, addr, exited) {
		cli.Success("Docs at %s (Ctrl-C to stop)", url)
		if opts.open {
			cli.OpenBrowser(url)
		}
	}
	err = <-exited
	if ctx.Err() != nil {
		return nil
	}
	return err
}

func installFullDocsSite(ctx context.Context, root *os.Root, cacheRoot, tag, name string, replace bool) error {
	if _, err := exec.LookPath("go"); err != nil {
		return errors.New("--full needs a Go toolchain on PATH")
	}
	if err := root.MkdirAll("full", 0o700); err != nil {
		return fmt.Errorf("create cache directory: %w", err)
	}
	tmp, err := cacheTempDir(root, "full", tag)
	if err != nil {
		return err
	}
	cli.Info("Building the %s docs site with go install (one time)…", tag)
	if err := goInstallSite(ctx, tag, filepath.Join(cacheRoot, filepath.FromSlash(tmp))); err != nil {
		_ = root.RemoveAll(tmp)
		return fmt.Errorf("go install examples/site@%s: %w", tag, err)
	}
	if _, err := root.Stat(path.Join(tmp, name)); err != nil {
		_ = root.RemoveAll(tmp)
		return fmt.Errorf("go install examples/site@%s produced no %s", tag, name)
	}
	if err := swapIntoPlace(root, tmp, path.Join("full", tag), replace); err != nil {
		return fmt.Errorf("install docs site: %w", err)
	}
	return nil
}

func waitForListener(ctx context.Context, addr string, exited chan error) bool {
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case err := <-exited:
			exited <- err
			return false
		case <-ctx.Done():
			return false
		default:
		}
		if conn, err := net.DialTimeout("tcp", addr, time.Second); err == nil {
			_ = conn.Close()
			return true
		}
		select {
		case err := <-exited:
			exited <- err
			return false
		case <-ctx.Done():
			return false
		case <-tick.C:
		}
	}
}
