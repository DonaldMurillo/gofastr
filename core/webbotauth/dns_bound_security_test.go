package webbotauth

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// checkHostPublic runs inside parseAgentRef, which happens before the
// cache lookup and before fetchBounded takes its slot — so the fetch
// semaphore bounded fetches while nothing bounded the resolver calls.
// Concurrent requests naming distinct hostnames could open unbounded
// concurrent lookups, each cheap to ask for and up to dnsLookupTimeout
// long to answer.
func TestCheckHostPublic_LookupsAreBounded(t *testing.T) {
	// Saturate the package-wide lookup budget, then release it whatever
	// the test does next.
	for i := 0; i < maxConcurrentLookups; i++ {
		dnsSem <- struct{}{}
	}
	t.Cleanup(func() {
		for i := 0; i < maxConcurrentLookups; i++ {
			<-dnsSem
		}
	})

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	start := time.Now()
	err := checkHostPublic(ctx, "example.test")
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("checkHostPublic resolved a hostname with no lookup slot available")
	}
	if !strings.Contains(err.Error(), "resolver busy") {
		t.Errorf("error = %v, want the refusal that names the exhausted budget", err)
	}
	// It must give up on the caller's deadline, not sit on the resolver.
	if elapsed > time.Second {
		t.Errorf("waited %s for a lookup slot; the caller's deadline should have ended it", elapsed)
	}
}

// A literal IP costs no network, so it must never queue behind the
// lookup budget: that path is the cheap refusal for internal targets and
// has to stay unconditional.
func TestCheckHostPublic_LiteralIPSkipsTheLookupBudget(t *testing.T) {
	for i := 0; i < maxConcurrentLookups; i++ {
		dnsSem <- struct{}{}
	}
	t.Cleanup(func() {
		for i := 0; i < maxConcurrentLookups; i++ {
			<-dnsSem
		}
	})

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	if err := checkHostPublic(ctx, "169.254.169.254"); err == nil {
		t.Fatal("link-local literal was allowed")
	} else if strings.Contains(err.Error(), "resolver busy") {
		t.Errorf("literal IP queued behind the lookup budget: %v", err)
	}
	if err := checkHostPublic(ctx, "93.184.216.34"); err != nil {
		t.Errorf("public literal refused: %v", err)
	}
}

// Property: parseAgentRef rejects port-only empty hosts and refuses every
// alternate spelling of an internal name or IP literal without consuming
// the DNS lookup budget.
func TestAgentRefRefusesEmptyAndAltHosts(t *testing.T) {
	for range maxConcurrentLookups {
		dnsSem <- struct{}{}
	}
	t.Cleanup(func() {
		for range maxConcurrentLookups {
			<-dnsSem
		}
	})

	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()

	for _, tc := range []struct {
		name string
		raw  string
	}{
		{"port-only empty host", "https://:443"},
		{"trailing-dot internal name", "https://metadata.google.internal."},
		{"decimal loopback", "https://2130706433"},
		{"octal loopback", "https://0177.0.0.1"},
		{"ambiguous leading-zero 010", "https://010.0.0.1"},
		{"ambiguous leading-zero 0127", "https://0127.0.0.1"},
		{"IPv6 zone link-local", "https://[fe80::1%25eth0]"},
		{"unicode fullwidth localhost", "https://\uff4c\uff4f\uff43\uff41\uff4c\uff48\uff4f\uff53\uff54"},
	} {
		_, err := parseAgentRef(ctx, tc.raw, discoveryDirectory)
		if err == nil {
			t.Errorf("parseAgentRef(%s=%q) = nil, want refusal", tc.name, tc.raw)
			continue
		}
		if strings.Contains(err.Error(), "resolver busy") {
			t.Errorf("parseAgentRef(%s=%q) fell through to DNS lookup budget: %v", tc.name, tc.raw, err)
		}
	}
}

// Property: only canonical public IP literals skip the DNS lookup in
// checkHostPublic; a non-canonical spelling like 0xdeadbeef still enters
// the guarded lookup instead of short-circuiting as a public IP.
func TestLegacyPublicHostStillResolves(t *testing.T) {
	for range maxConcurrentLookups {
		dnsSem <- struct{}{}
	}
	t.Cleanup(func() {
		for range maxConcurrentLookups {
			<-dnsSem
		}
	})

	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()

	if err := checkHostPublic(ctx, "0xdeadbeef"); !errors.Is(err, ErrResolverBusy) {
		t.Errorf("checkHostPublic(0xdeadbeef) = %v, want ErrResolverBusy (must not skip DNS)", err)
	}
	if err := checkHostPublic(ctx, "93.184.216.34"); err != nil {
		t.Errorf("checkHostPublic(canonical public IP) = %v, want nil", err)
	}
}
