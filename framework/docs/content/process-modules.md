# Process modules (sandboxed sidecars)

Process modules run untrusted or polyglot extensions as isolated OS child processes communicating with GoFastr over a typed protocol instead of sharing the Go server's address space.

## When to use a process module

Use an ordinary Go `Plugin`, `Battery`, or `Module` for trusted first-party code. Reach for a process module when:
- You want hard memory/crash isolation (a panic or OOM in the module cannot kill the Go host).
- You are running a non-Go binary or third-party extension that should not see the host's database credentials, environment secrets, or full filesystem.

## Lifecycle and isolation

When registered on `framework.App`, the host manages the child process lifecycle:
- Starts the binary with an allowlisted environment (no ambient `GOFASTR_SECRET`, `DATABASE_URL`, or cloud credentials).
- On Unix, places each child in its own OS process group and sweeps remaining group members when the child exits. On Windows, termination reaches only the direct child; grandchildren are not contained by a Job Object.
- Enforces per-call deadlines, message size caps, and restart backoff on crash. A request whose `module.http` frame would pass `max_frame_bytes` is answered `413` before it is sent; the proxy and the codec both measure with `moduleproto.EncodeFrame`, which returns `*moduleproto.OvercapError` past the cap.
- Forwards only allowlisted request headers to the child. Joins `Accept`, `Accept-Language`, and `Accept-Encoding` field lines in request order, skipping empty lines and lines containing only spaces or tabs. If no lines remain for a header, the proxy omits it.
- Exposes module routes/tools behind the same module enable/disable gate as in-process modules (see [Modules](modules.md)).

## Linux sandbox

Untrusted modules run under `bwrap` (package `bubblewrap`) and `prlimit` (`util-linux`). `bwrap` needs user namespaces, and GoFastr runs seven checks before it accepts any untrusted module.

Ubuntu 23.10 and later keep user namespaces from programs that have no AppArmor profile, so registration fails there with `this host does not let bwrap start`. Give your server one. Save this as `/etc/apparmor.d/my-app`, with the full path of its executable:

```
abi <abi/4.0>,
include <tunables/global>

profile my-app /opt/my-app/my-app flags=(unconfined) {
  userns,
}
```

Load it with `sudo apparmor_parser -r /etc/apparmor.d/my-app` and restart the app. The profile limits nothing else: it only lets this program, and the `bwrap` it starts, make user namespaces. Keep the executable where only the administrator can write. Setting `kernel.apparmor_restrict_unprivileged_userns=0` also works, but lifts the rule for every program on the machine.

A server that runs as root needs the profile too, because GoFastr starts `bwrap` as an account with no rights.

## macOS sandbox posture

The built-in macOS `sandbox-exec` backend does not conform: it lacks distinct-principal and resource-limit guarantees. `TrustUntrusted` registration therefore **refuses to proceed** on the built-in backend; it never silently falls back to an unsandboxed child (a conforming caller-supplied backend passed via `WithSandboxBackend` is accepted). Windows and other non-Linux targets also have no conforming built-in backend. Linux untrusted execution requires an available, conforming backend.

Understand the explicit boundaries of the macOS profile (`framework/processmodule_sandbox_darwin.go`):
- Denies writes outside the module's granted paths and denies network egress unless explicitly permitted.
- **Known read gaps:** to let macOS binaries and runtimes execute, the profile allows reads under standard system and temp paths (`/usr`, `/bin`, `/sbin`, `/System`, `/Library`, `/dev`, `/etc`, `/private/etc`, `/tmp`, `/private/tmp`, `/var/folders`, `/private/var/folders`, `/var/tmp`, `/private/var/tmp`). As a result, it does **not** block **P2 (host secrets in temporary directories)** or **P5 (host files such as `/etc/passwd`)** — do not rely on the macOS profile to hide secrets placed in `/tmp` or readable files under `/etc`.
- Treat OS sandboxing as defense-in-depth alongside narrow protocol permissions, strict input validation, and minimal environment variables — for hostile multi-tenant code execution, combine with container/VM isolation (Linux namespaces/seccomp or microVMs).

## Executable verification

Both runners verify the descriptor's artifact SHA-256 before starting a child. On Linux, execution uses the verified open file descriptor, so replacing the artifact path after verification cannot substitute another inode. Off Linux, the runner re-hashes the path immediately before execution and rejects a detected change; a small race remains between the final hash and `execve`. Keep artifacts and their parent directories protected from concurrent writers. Re-hashing does not provide atomic verified execution on those platforms, and does not relax the conforming-sandbox requirement for untrusted modules.

## Common mistakes

- **Inheriting `os.Environ()` into a child process:** leaks `DATABASE_URL`, `GOFASTR_SECRET`, and API keys to the module. Pass only explicit allowlisted config values.
- **Skipping process-group teardown:** killing only the direct child PID leaves grandchild shells running after shutdown or crash.
- **Giving a process module unrestricted host filesystem mounts:** grant only a dedicated scratch/data directory.
- **Assuming `sandbox-exec` alone replaces container isolation for untrusted multi-tenant workloads:** use Linux containers/microVMs for hostile multi-tenant execution.
