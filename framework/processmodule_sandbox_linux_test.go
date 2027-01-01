//go:build linux

package framework

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// The bwrap backend's command line, checked flag by flag. The conformance
// probes (TestSandboxConformance, the processmodule-demo host tests) are
// the proof that the confinement holds on a host with bwrap; this pins
// the shape on every Linux host, bwrap or not, so a dropped flag fails
// here before it fails a probe.

func wrappedBwrap(t *testing.T, opts SandboxOpts) *exec.Cmd {
	t.Helper()
	b := &bwrapBackend{bwrapPath: "/usr/bin/bwrap", prlimitPath: "/usr/bin/prlimit", available: true}
	cmd := exec.Command("/opt/mods/demo", "--flag")
	cmd.Path = "/dev/fd/3"
	if err := b.Wrap(cmd, opts); err != nil {
		t.Fatalf("Wrap: %v", err)
	}
	return cmd
}

// hasSeq reports whether want appears in args as a contiguous run.
func hasSeq(args []string, want ...string) bool {
	for i := 0; i+len(want) <= len(args); i++ {
		if slices.Equal(args[i:i+len(want)], want) {
			return true
		}
	}
	return false
}

// A host that forbids bwrap's namespaces must say so and say what to do, not
// only list seven dead probes.
func TestBwrapHostRefusalNamesTheCause(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("bwrap starts as another account on a root host")
	}
	script := func(body string) string {
		path := filepath.Join(t.TempDir(), "bwrap")
		wantNoErr(t, os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o700))
		return path
	}
	refused := &bwrapBackend{bwrapPath: script("echo 'bwrap: setting up uid map: Permission denied' >&2; exit 1"), prlimitPath: "/usr/bin/prlimit", available: true}
	if why := hostRefusal(refused); !strings.Contains(why, "setting up uid map: Permission denied") {
		t.Errorf("refusal = %q, want bwrap's own words", why)
	}
	if why := hostRefusal(&bwrapBackend{bwrapPath: script("exit 0"), prlimitPath: "/usr/bin/prlimit", available: true}); why != "" {
		t.Errorf("refusal = %q on a host where bwrap starts", why)
	}
	if why := bwrapRefusal("x", true); !strings.Contains(why, "AppArmor") || !strings.Contains(why, "process-modules") {
		t.Errorf("AppArmor refusal = %q, want the setting and the docs page", why)
	}
	if why := bwrapRefusal("x", false); strings.Contains(why, "AppArmor") {
		t.Errorf("refusal = %q blames AppArmor on a host without the restriction", why)
	}
}

func TestBwrapWrapCommandLine(t *testing.T) {
	scratch := t.TempDir()
	cmd := wrappedBwrap(t, SandboxOpts{ScratchDir: scratch, PackageDir: "/opt/mods", PidLimit: 64, FdLimit: 32, MemoryLimitBytes: 256 << 20})
	args := cmd.Args
	if cmd.Path != "/usr/bin/bwrap" || args[0] != "/usr/bin/bwrap" {
		t.Fatalf("command = %s %v, want bwrap first", cmd.Path, args)
	}
	for _, seq := range [][]string{
		{"--unshare-user", "--uid", "65534", "--gid", "65534"}, // P1
		{"--unshare-pid"},
		{"--unshare-net"}, // P4
		{"--ro-bind", "/opt/mods", "/opt/mods"},
		{"--bind", scratch, scratch, "--chdir", scratch},
		{"--remount-ro", "/"}, // P5
		{"--cap-drop", "ALL"}, // P7
		{"/usr/bin/prlimit", "--nofile=32:32", "--nproc=64:64", "--data=268435456:268435456", "--", "/dev/fd/3", "--flag"}, // P6, then the child
	} {
		if !hasSeq(args, seq...) {
			t.Errorf("bwrap args missing %q:\n%s", seq, strings.Join(args, " "))
		}
	}
	// P5: /etc and /tmp stay out; only the two files the loader needs.
	for i, a := range args {
		if (a == "--ro-bind" || a == "--ro-bind-try" || a == "--bind" || a == "--tmpfs") && i+1 < len(args) {
			src := args[i+1]
			if src == "/etc" || src == "/tmp" || src == "/" {
				t.Errorf("bwrap mounts %s %s: the probe reads /etc/passwd and writes to /tmp", a, src)
			}
		}
	}
	// The root remount comes after every mount point it covers exists.
	if slices.Index(args, "--remount-ro") < slices.Index(args, "--chdir") {
		t.Error("--remount-ro / runs before the scratch bind")
	}
}

// Zero limits take the backend defaults, never "unlimited".
func TestBwrapWrapDefaultLimits(t *testing.T) {
	args := wrappedBwrap(t, SandboxOpts{ScratchDir: t.TempDir()}).Args
	for _, want := range []string{"--nofile=1024:1024", "--nproc=256:256", "--data=1073741824:1073741824"} {
		if !slices.Contains(args, want) {
			t.Errorf("default limits: missing %s in %v", want, args)
		}
	}
}

// A root host starts bwrap as uid 65534 and hands it the scratch dir; a
// non-root host leaves the credentials alone.
func TestBwrapWrapRootRunsAsSandboxAccount(t *testing.T) {
	scratch := t.TempDir()
	cmd := wrappedBwrap(t, SandboxOpts{ScratchDir: scratch})
	cred := cmd.SysProcAttr
	if os.Geteuid() != 0 {
		if cred != nil && cred.Credential != nil {
			t.Fatalf("non-root host: Wrap set credentials %+v", cred.Credential)
		}
		return
	}
	if cred == nil || cred.Credential == nil || cred.Credential.Uid != bwrapSandboxUID || cred.Credential.Gid != bwrapSandboxUID {
		t.Fatalf("root host: bwrap credentials = %+v, want uid/gid %d", cred, bwrapSandboxUID)
	}
	st, err := os.Stat(scratch)
	if err != nil {
		t.Fatal(err)
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok || sys.Uid != bwrapSandboxUID || sys.Gid != bwrapSandboxUID {
		t.Fatalf("root host: scratch owner = %+v, want %d:%d", st.Sys(), bwrapSandboxUID, bwrapSandboxUID)
	}
}

func TestResourceLimitProbeReservesItsThreads(t *testing.T) {
	for name, env := range map[string][]string{
		"allocating child": {probeMemHogEnv + "=" + strconv.Itoa(64<<20)},
		"probe body":       {"GOFASTR_PROBE_FD_LIMIT=20000", "GOFASTR_PROBE_PID_LIMIT=1", "GOFASTR_PROBE_MEM_LIMIT=1"},
	} {
		t.Run(name, func(t *testing.T) {
			env = append(env, "GOMAXPROCS=1", probeEnvName+"="+strconv.Itoa(int(ProbeResourceLimits)))
			if most, want := mostThreadsOfChild(t, env), 2+probeSpareThreads; most < want {
				t.Errorf("ran on %d threads, want at least %d: at a full limit Go cannot start the ones it lacks, and aborts", most, want)
			}
		})
	}
}

func mostThreadsOfChild(t *testing.T, env []string) int {
	t.Helper()
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), env...)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	most := 0
	for {
		tasks, _ := os.ReadDir(fmt.Sprintf("/proc/%d/task", cmd.Process.Pid))
		most = max(most, len(tasks))
		select {
		case err := <-exited:
			if err != nil {
				t.Fatal(err)
			}
			return most
		default:
		}
	}
}

func TestSpareThreadsAreEnoughAtAFullLimit(t *testing.T) {
	if raceEnabled {
		t.Skip("-race build: ThreadSanitizer needs data mappings of its own")
	}
	const child = "GOFASTR_TEST_FULL_LIMIT"
	if os.Getenv(child) == "" {
		cmd := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$", "-test.count=1")
		cmd.Env = append(os.Environ(), child+"=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("with no thread left to create: %v\n%s", err, out)
		}
		return
	}
	// The probe has one goroutine in a system call at a time.
	var pipes [3][2]int
	for i := range pipes {
		if err := syscall.Pipe(pipes[i][:]); err != nil {
			t.Fatal(err)
		}
	}
	keepSpareThreads()
	time.Sleep(100 * time.Millisecond)
	if tasks, err := os.ReadDir("/proc/self/task"); err != nil || len(tasks) < 2+probeSpareThreads {
		t.Fatalf("%d threads once the reserving goroutines ended (%v), want at least %d kept", len(tasks), err, 2+probeSpareThreads)
	}
	var before syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_DATA, &before); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Setrlimit(syscall.RLIMIT_DATA, &syscall.Rlimit{Max: before.Max}); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for _, p := range pipes {
		wg.Go(func() { _, _ = syscall.Read(p[0], make([]byte, 1)) })
	}
	time.Sleep(100 * time.Millisecond)
	for _, p := range pipes {
		_ = syscall.Close(p[1])
	}
	wg.Wait()
	// A -cover run allocates its report after the test returns.
	if err := syscall.Setrlimit(syscall.RLIMIT_DATA, &before); err != nil {
		t.Fatal(err)
	}
}
