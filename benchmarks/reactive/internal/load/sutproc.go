package load

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"time"

	"github.com/DonaldMurillo/gofastr/benchmarks/reactive/internal/procstat"
	"github.com/DonaldMurillo/gofastr/benchmarks/reactive/internal/wire"
)

// Limits are what the SUT runs under.
type Limits struct {
	GOMAXPROCS int    `json:"gomaxprocs"`
	GOMEMLIMIT string `json:"gomemlimit"`
	// MemoryCap is the hard per-process commit cap the harness tries to
	// put on the SUT; MemoryCapEnforced says whether the OS holds it, and
	// MemoryCapNote why not when it does not.
	MemoryCap         uint64 `json:"memory_cap_bytes"`
	MemoryCapEnforced bool   `json:"memory_cap_enforced"`
	MemoryCapNote     string `json:"memory_cap_note,omitempty"`
	// MemoryCapPeakCommit is the most the SUT committed under the cap.
	MemoryCapPeakCommit uint64 `json:"memory_cap_peak_commit,omitempty"`
}

// BuildSUT compiles the SUT into dir.
func BuildSUT(ctx context.Context, dir string) (string, error) {
	bin := filepath.Join(dir, "reactive-sut")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	cmd := exec.CommandContext(ctx, "go", "build", "-o", bin, "github.com/DonaldMurillo/gofastr/benchmarks/reactive/cmd/reactive-sut")
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("build SUT: %w", err)
	}
	return bin, nil
}

type sutProc struct {
	cmd    *exec.Cmd
	addr   string
	pprof  string // the SUT's profiling listener, "" unless profiling
	pid    int
	limit  procstat.Limit
	limits Limits
	exited chan struct{}
	exit   atomic.Value // error
	log    *os.File
}

func startSUT(ctx context.Context, bin, dir, delivery string, limits Limits, extra []string) (*sutProc, error) {
	logf, err := os.OpenFile(filepath.Join(dir, "sut.log"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(bin, append([]string{"-db", filepath.Join(dir, "bench.db"), "-delivery", delivery}, extra...)...)
	cmd.Env = append(os.Environ(), fmt.Sprintf("GOMAXPROCS=%d", limits.GOMAXPROCS), "GOMEMLIMIT="+limits.GOMEMLIMIT)
	cmd.Stderr = logf
	out, err := cmd.StdoutPipe()
	if err != nil {
		logf.Close()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		logf.Close()
		return nil, err
	}
	p := &sutProc{cmd: cmd, pid: cmd.Process.Pid, exited: make(chan struct{}), log: logf, limits: limits}
	// Cap memory before the SUT seeds or serves anything.
	p.capMemory()
	listen, pprofAt := make(chan string, 1), make(chan string, 1)
	go watchStdout(out, logf, listen, pprofAt)
	go func() {
		err := cmd.Wait()
		if err != nil {
			p.exit.Store(err)
		}
		close(p.exited)
	}()
	select {
	case p.addr = <-listen:
		// The SUT prints PPROF before LISTEN.
		select {
		case p.pprof = <-pprofAt:
		default:
		}
	case <-p.exited:
		p.stop()
		return nil, fmt.Errorf("SUT exited during start: %v (see %s)", p.exit.Load(), logf.Name())
	case <-time.After(60 * time.Second):
		p.stop()
		return nil, fmt.Errorf("SUT did not listen within 60s")
	case <-ctx.Done():
		p.stop()
		return nil, ctx.Err()
	}
	return p, nil
}

// capMemory puts the SUT under the hard memory cap where the OS has one,
// and records whether it holds.
func (p *sutProc) capMemory() {
	if p.limits.MemoryCap == 0 {
		return
	}
	lim, err := procstat.LimitMemory(p.pid, p.limits.MemoryCap)
	switch {
	case err == nil:
		p.limit = lim
		p.limits.MemoryCapEnforced = true
	case errors.Is(err, procstat.ErrUnsupported):
		p.limits.MemoryCapNote = "not enforced: no per-process cap on " + runtime.GOOS + "; GOMAXPROCS and GOMEMLIMIT still apply"
	default:
		p.limits.MemoryCapNote = "not enforced: " + err.Error()
	}
}

// watchStdout copies the SUT's output to its log and sends the address
// from its LISTEN line.
func watchStdout(out io.Reader, logf io.Writer, listen, pprofAt chan<- string) {
	sc := bufio.NewScanner(out)
	for sc.Scan() {
		line := sc.Text()
		fmt.Fprintln(logf, "stdout:", line)
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		switch f[0] {
		case "LISTEN":
			select {
			case listen <- f[1]:
			default:
			}
		case "PPROF":
			select {
			case pprofAt <- f[1]:
			default:
			}
		}
	}
	if err := sc.Err(); err != nil {
		fmt.Fprintln(logf, "stdout:", err)
	}
	_, _ = io.Copy(io.Discard, out)
}

func (p *sutProc) root() string { return "http://" + p.addr }

// crashed reports an unexpected exit.
func (p *sutProc) crashed() error {
	select {
	case <-p.exited:
		if err, _ := p.exit.Load().(error); err != nil {
			return fmt.Errorf("SUT exited: %w", err)
		}
		return errors.New("SUT exited")
	default:
		return nil
	}
}

func (p *sutProc) stats(ctx context.Context) (wire.Stats, error) {
	var s wire.Stats
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", p.root()+"/__bench/stats", nil)
	if err != nil {
		return s, err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return s, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return s, fmt.Errorf("stats: status %d", res.StatusCode)
	}
	return s, json.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(&s)
}

// peakCommit is the job's high-water mark, 0 without a cap.
func (p *sutProc) peakCommit() (uint64, error) {
	if p.limit == nil {
		return 0, nil
	}
	return p.limit.Peak()
}

func (p *sutProc) stop() {
	if p.cmd.Process != nil {
		_ = p.cmd.Process.Kill()
	}
	select {
	case <-p.exited:
	case <-time.After(10 * time.Second):
	}
	if p.limit != nil {
		_ = p.limit.Close()
	}
	p.log.Close()
}

// countingTransport counts every byte the load generator's clients send
// and receive on the wire, headers and SSE framing included.
type countingTransport struct {
	*http.Transport
	down, up atomic.Int64
}

func newCountingTransport() *countingTransport {
	t := &countingTransport{}
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	t.Transport = &http.Transport{
		MaxIdleConns: 512, MaxIdleConnsPerHost: 512, IdleConnTimeout: 90 * time.Second,
		DisableCompression: true,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			c, err := dialer.DialContext(ctx, network, addr)
			if err != nil {
				return nil, err
			}
			return &countingConn{Conn: c, t: t}, nil
		},
	}
	return t
}

type countingConn struct {
	net.Conn
	t *countingTransport
}

func (c *countingConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	c.t.down.Add(int64(n))
	return n, err
}

func (c *countingConn) Write(b []byte) (int, error) {
	n, err := c.Conn.Write(b)
	c.t.up.Add(int64(n))
	return n, err
}

// profile saves the SUT's pprof endpoint name (with its query) to path.
func (p *sutProc) profile(ctx context.Context, name, path string) error {
	if p.pprof == "" {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, "GET", "http://"+p.pprof+"/debug/pprof/"+name, nil)
	if err != nil {
		return err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("pprof %s: status %d", name, res.StatusCode)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, res.Body); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}
