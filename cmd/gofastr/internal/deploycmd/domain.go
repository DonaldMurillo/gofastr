package deploycmd

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/netip"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/asciicase"
	"golang.org/x/net/idna"
)

type domainOptions struct {
	domains []string
	email   string
	staging bool
}

var (
	dnsLabel   = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	emailLocal = regexp.MustCompile(`^[a-zA-Z0-9_+-]+(\.[a-zA-Z0-9_+-]+)*$`)
)

func validDomain(name string) bool {
	if len(name) > 253 || !strings.Contains(name, ".") {
		return false
	}
	for label := range strings.SplitSeq(name, ".") {
		if !dnsLabel.MatchString(label) {
			return false
		}
	}
	if !strings.ContainsAny(name[strings.LastIndexByte(name, '.')+1:], "abcdefghijklmnopqrstuvwxyz") {
		return false
	}
	ascii, err := idna.Lookup.ToASCII(name)
	return err == nil && ascii == name
}

func (d *domainOptions) flags(fs *flag.FlagSet) {
	fs.Func("domain", "", func(value string) error {
		name := asciicase.Lower(value)
		if !slices.Contains(d.domains, name) {
			d.domains = append(d.domains, name)
		}
		return nil
	})
	fs.StringVar(&d.email, "email", "", "")
	fs.BoolVar(&d.staging, "staging", false, "")
}

func (o *options) domainDefaults(fs *flag.FlagSet) error {
	set := make(map[string]bool)
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	if len(o.domains) == 0 {
		if set["email"] || set["staging"] {
			return fmt.Errorf("%w: --email and --staging require --domain", errUsage)
		}
		return nil
	}
	if set["email"] && o.email == "" {
		return fmt.Errorf("%w: --email needs a contact address", errUsage)
	}
	if !set["port"] {
		o.port = 443
	}
	if !set["wait"] {
		o.wait = 120
	}
	return nil
}

func (d domainOptions) validate(port int) error {
	if len(d.domains) > 0 && port != 443 {
		return fmt.Errorf("%w: --domain requires port 443 for Let's Encrypt", errUsage)
	}
	for _, name := range d.domains {
		if !validDomain(name) {
			return fmt.Errorf("%w: --domain %q must be a DNS name such as shop.example.com", errUsage, name)
		}
	}
	if d.email != "" {
		local, host, _ := strings.Cut(d.email, "@")
		if len(d.email) > 254 || len(local) > 64 || !emailLocal.MatchString(local) || !validDomain(asciicase.Lower(host)) {
			return fmt.Errorf("%w: --email needs a contact address such as ops@example.com", errUsage)
		}
	}
	return nil
}

func (execRunner) lookup(ctx context.Context, name string) ([]netip.Addr, error) {
	addrs, err := net.DefaultResolver.LookupNetIP(ctx, "ip", name)
	for i, a := range addrs {
		addrs[i] = a.Unmap()
	}
	return addrs, err
}

func (execRunner) sshHostname(ctx context.Context, o *options) (string, error) {
	args := append([]string{"-G"}, o.sshArgs()...)
	cmd := exec.CommandContext(ctx, "ssh", args...)
	cmd.WaitDelay = 10 * time.Second
	out, err := cmd.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			if msg := strings.TrimSpace(string(exit.Stderr)); msg != "" {
				return "", fmt.Errorf("cannot read SSH settings for %s: %s", o.target, msg)
			}
		}
		return "", fmt.Errorf("cannot read SSH settings for %s: %w", o.target, err)
	}
	for line := range strings.SplitSeq(string(out), "\n") {
		if host, ok := strings.CutPrefix(line, "hostname "); ok {
			return strings.Trim(strings.TrimSpace(host), "[]"), nil
		}
	}
	return "", fmt.Errorf("ssh -G did not give a hostname for %s", o.target)
}

func (o *options) checkDNS(ctx context.Context, r runner) error {
	if len(o.domains) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	host, err := r.sshHostname(ctx, o)
	if err != nil {
		return err
	}
	target, err := r.lookup(ctx, host)
	if err != nil {
		return fmt.Errorf("cannot resolve SSH host %q for --domain: %w", host, err)
	}
	if len(target) == 0 {
		return fmt.Errorf("cannot resolve SSH host %q for --domain: no IP addresses returned", host)
	}
	for _, name := range o.domains {
		addresses, err := r.lookup(ctx, name)
		if err != nil {
			return fmt.Errorf("cannot resolve --domain %q: point its DNS at %s %v before deploying (%w)", name, host, target, err)
		}
		if len(addresses) == 0 {
			return fmt.Errorf("cannot resolve --domain %q: point its DNS at %s %v before deploying (no IP addresses returned)", name, host, target)
		}
		for _, ip := range addresses {
			if !slices.Contains(target, ip) {
				return fmt.Errorf("--domain %q resolves to %s: point all A and AAAA records at %s %v before deploying", name, ip, host, target)
			}
		}
	}
	return nil
}
