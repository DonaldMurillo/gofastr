package netguard

import (
	"errors"
	"net/http"
	"testing"
)

// Property: every outbound host check (IsInternalName, CheckOutboundURL,
// ResolveGuard, dialCheck) refuses an internal name or IP in every alternate
// spelling — trailing-dot FQDN, decimal/octal/hex/short IPv4, IPv6 zone ID,
// and Unicode compatibility/IDNA spellings — and marks the refusal
// ErrInternalTarget.
func TestHostSpellingsRefusedAcrossSurfaces(t *testing.T) {
	stubResolver(t, map[string]string{
		"ok.example.test":          "8.8.8.8",
		"metadata.google.internal": "8.8.8.8",
	})

	urls := []struct {
		name string
		raw  string
	}{
		{"trailing dot internal name", "http://metadata.google.internal./latest"},
		{"decimal IPv4 loopback", "http://2130706433/secret"},
		{"octal IPv4 loopback", "http://0177.0.0.1/secret"},
		{"hex IPv4 loopback", "http://0x7f000001/secret"},
		{"short IPv4 loopback", "http://127.1/secret"},
		{"IPv6 zone ID link-local", "http://[fe80::1%25eth0]/secret"},
		{"unicode fullwidth localhost", "http://\uff4c\uff4f\uff43\uff41\uff4c\uff48\uff4f\uff53\uff54/secret"},
	}

	for _, tc := range urls {
		if err := CheckOutboundURL(tc.raw, "probe", false); !errors.Is(err, ErrInternalTarget) {
			t.Errorf("CheckOutboundURL(%s=%q) = %v, want ErrInternalTarget", tc.name, tc.raw, err)
		}
	}
	if err := CheckOutboundURL("https://ok.example.test/hook", "probe", false); err != nil {
		t.Errorf("CheckOutboundURL(public) = %v, want nil", err)
	}

	for _, host := range []string{"localhost.", "app.localhost.", "metadata.google.internal.", "\uff4c\uff4f\uff43\uff41\uff4c\uff48\uff4f\uff53\uff54", "app\u3002localhost"} {
		if !IsInternalName(host) {
			t.Errorf("IsInternalName(%q) = false, want true", host)
		}
	}

	inner := &countRT{}
	g := &ResolveGuard{Inner: inner, Prefix: "probe"}
	for _, tc := range urls {
		req, _ := http.NewRequest(http.MethodGet, tc.raw, nil)
		if _, err := g.RoundTrip(req); !errors.Is(err, ErrInternalTarget) {
			t.Errorf("ResolveGuard(%s=%q) = %v, want ErrInternalTarget", tc.name, tc.raw, err)
		}
	}
	reqInternal, _ := http.NewRequest(http.MethodGet, "http://metadata.google.internal/latest", nil)
	if _, err := g.RoundTrip(reqInternal); !errors.Is(err, ErrInternalTarget) {
		t.Errorf("ResolveGuard(split-horizon internal name) = %v, want ErrInternalTarget", err)
	}
	if inner.calls != 0 {
		t.Errorf("ResolveGuard forwarded %d internal requests to Inner", inner.calls)
	}

	if err := dialCheck("probe")("tcp6", "[fe80::1%eth0]:80", nil); !errors.Is(err, ErrInternalTarget) {
		t.Errorf("dialCheck([fe80::1%%eth0]:80) = %v, want ErrInternalTarget", err)
	}
}

// Property: only a canonical public IP literal (netip.ParseAddr) may skip
// DNS lookup; ambiguous leading-zero IPv4 spellings are refused outright
// and non-canonical public spellings still run through the guarded lookup.
func TestLegacyPublicSpellingsStillResolve(t *testing.T) {
	stubResolver(t, map[string]string{
		"0xdeadbeef": "10.1.2.3",
	})

	for _, tc := range []struct {
		name string
		raw  string
	}{
		{"hex public resolved internal", "http://0xdeadbeef/secret"},
		{"leading-zero 010.0.0.1", "http://010.0.0.1/secret"},
		{"leading-zero 0127.0.0.1", "http://0127.0.0.1/secret"},
		{"leading-zero 0169.254.169.254", "http://0169.254.169.254/secret"},
	} {
		if err := CheckOutboundURL(tc.raw, "probe", false); !errors.Is(err, ErrInternalTarget) {
			t.Errorf("CheckOutboundURL(%s=%q) = %v, want ErrInternalTarget", tc.name, tc.raw, err)
		}
	}

	inner := &countRT{}
	g := &ResolveGuard{Inner: inner, Prefix: "probe"}
	for _, tc := range []struct {
		name string
		raw  string
	}{
		{"hex public resolved internal", "http://0xdeadbeef/secret"},
		{"leading-zero 010.0.0.1", "http://010.0.0.1/secret"},
		{"leading-zero 0127.0.0.1", "http://0127.0.0.1/secret"},
		{"decimal public unresolved", "http://134744072/secret"},
	} {
		req, _ := http.NewRequest(http.MethodGet, tc.raw, nil)
		if _, err := g.RoundTrip(req); err == nil {
			t.Errorf("ResolveGuard(%s=%q) = nil, want refusal", tc.name, tc.raw)
		}
	}
	if inner.calls != 0 {
		t.Errorf("ResolveGuard forwarded %d non-canonical host requests to Inner", inner.calls)
	}

	// Control: a canonical public IP literal still skips DNS lookup.
	reqPub, _ := http.NewRequest(http.MethodGet, "http://8.8.8.8/hook", nil)
	_, _ = g.RoundTrip(reqPub)
	if inner.calls != 1 {
		t.Errorf("ResolveGuard did not forward canonical public IP literal: calls=%d", inner.calls)
	}
}

// Property: a legacy IPv4 spelling names exactly the address a browser would
// dial, or nothing. A parser that read a part too large for its slot as a
// smaller one would let loopback or a metadata address through the internal
// range check under an alias.
func TestLegacyIPv4SpellingParsesExactlyOrNothing(t *testing.T) {
	for _, tc := range []struct{ host, want string }{
		{"", "<nil>"},
		{"127.0.0.1", "127.0.0.1"},
		{"127.0.0.1.", "127.0.0.1"},
		{"FE80::1", "fe80::1"},
		{"\uff11\uff12\uff17.0.0.1", "127.0.0.1"},
		{"2130706433", "127.0.0.1"},
		{"0x7f.1", "127.0.0.1"},
		{"0x7f.0x0.0x0.0x1", "127.0.0.1"},
		{"0300.0250.0.1", "192.168.0.1"},
		{"1.16777215", "1.255.255.255"},
		{"1.16777216", "<nil>"},
		{"300.1.1.1", "<nil>"},
		{"1.2.3.4.5", "<nil>"},
		{".1.2.3", "<nil>"},
		{"1.2.3..", "<nil>"},
		{"1..2.3", "<nil>"},
		{"0x.1.2.3", "<nil>"},
		{"0xzz.1.2.3", "<nil>"},
	} {
		if got := ParseHostIP(tc.host); got.String() != tc.want {
			t.Errorf("ParseHostIP(%q) = %v, want %s", tc.host, got, tc.want)
		}
	}
	for host, want := range map[string]bool{
		"": false, ".1.2.3": false, "1.2.3.": false, "1.2.3.4.5": false, "1..2": false,
		"0xzz.1": false, "0x10.1.1.1": false, "010.1.1.1": true,
	} {
		if got := hasLeadingZeroIPv4(host); got != want {
			t.Errorf("hasLeadingZeroIPv4(%q) = %v, want %v", host, got, want)
		}
	}
}
