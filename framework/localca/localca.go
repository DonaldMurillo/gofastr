// Package localca keeps a private certificate authority on disk and issues
// short-lived server certificates from it, for an app served over HTTPS on
// a home or office network where no public authority can vouch for its
// names.
package localca

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/big"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/atomicfile"
	"github.com/DonaldMurillo/gofastr/internal/fileperm"
)

// The files a CA directory holds.
const (
	// KeyFile holds the CA certificate and its private key, owner-only.
	KeyFile = "ca.pem"
	// CertFile is the CA certificate alone, the file a device installs.
	CertFile = "ca.crt"
)

const (
	caLifetime   = 10 * 365 * 24 * time.Hour
	leafLifetime = 90 * 24 * time.Hour
	backdate     = time.Hour
)

// PermittedDomains are the DNS names, with every name under them, that the
// CA may vouch for. The CA certificate carries them as name constraints,
// so a stolen CA key cannot impersonate a public site to a device that
// trusts it.
var PermittedDomains = []string{"localhost", "local", "lan", "home", "home.arpa", "internal"}

// PermittedRanges are the IP ranges the CA may vouch for: loopback, the
// private ranges, shared address space (carrier-grade NAT and overlay
// networks) and link-local.
var PermittedRanges = []netip.Prefix{
	netip.MustParsePrefix("127.0.0.0/8"),
	netip.MustParsePrefix("10.0.0.0/8"),
	netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("192.168.0.0/16"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("169.254.0.0/16"),
	netip.MustParsePrefix("::1/128"),
	netip.MustParsePrefix("fc00::/7"),
	netip.MustParsePrefix("fe80::/10"),
}

// CA is an opened certificate authority.
type CA struct {
	cert    *x509.Certificate
	certPEM []byte
	key     crypto.Signer
}

// Open loads the CA in dir, creating dir owner-only and minting the CA on
// first use. Two processes opening the same new dir end with one CA.
func Open(dir string) (*CA, error) {
	if dir == "" {
		return nil, errors.New("localca: no directory")
	}
	if err := fileperm.MkdirPrivate(dir); err != nil {
		return nil, fmt.Errorf("localca: %w", err)
	}
	path := filepath.Join(dir, KeyFile)
	ca, err := load(path)
	if err == nil && ca == nil {
		ca, err = mint(path)
	}
	if err != nil {
		return nil, err
	}
	if err := ca.writeCert(filepath.Join(dir, CertFile)); err != nil {
		return nil, err
	}
	return ca, nil
}

func load(path string) (*CA, error) {
	f, err := fileperm.OpenOwnerOnly(path, os.O_RDONLY)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("localca: open %s: %w", path, err)
	}
	defer f.Close()
	b, err := io.ReadAll(f)
	if err != nil {
		return nil, fmt.Errorf("localca: read %s: %w", path, err)
	}
	ca, err := parse(b)
	if err != nil {
		return nil, fmt.Errorf("localca: %s is damaged (%w); delete the directory's %s and %s to mint a new CA, then install the new %s on every device", path, err, KeyFile, CertFile, CertFile)
	}
	return ca, nil
}

func parse(b []byte) (*CA, error) {
	var certDER, keyDER []byte
	for {
		var blk *pem.Block
		blk, b = pem.Decode(b)
		if blk == nil {
			break
		}
		switch blk.Type {
		case "CERTIFICATE":
			certDER = blk.Bytes
		case "PRIVATE KEY":
			keyDER = blk.Bytes
		}
	}
	if certDER == nil || keyDER == nil {
		return nil, errors.New("no certificate and private key")
	}
	cert, err := x509.ParseCertificate(certDER)
	if err != nil {
		return nil, err
	}
	k, err := x509.ParsePKCS8PrivateKey(keyDER)
	if err != nil {
		return nil, err
	}
	key, ok := k.(*ecdsa.PrivateKey)
	if !ok || !key.PublicKey.Equal(cert.PublicKey) || !cert.IsCA {
		return nil, errors.New("the key does not match the CA certificate")
	}
	return &CA{cert: cert, certPEM: pemBlock("CERTIFICATE", certDER), key: key}, nil
}

func mint(path string) (*CA, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("localca: %w", err)
	}
	now := time.Now()
	tmpl := &x509.Certificate{
		SerialNumber:                serial(),
		Subject:                     pkix.Name{Organization: []string{"GoFastr local CA"}, CommonName: "GoFastr local CA " + machineName()},
		NotBefore:                   now.Add(-backdate),
		NotAfter:                    now.Add(caLifetime),
		KeyUsage:                    x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid:       true,
		IsCA:                        true,
		MaxPathLenZero:              true,
		PermittedDNSDomainsCritical: true,
		PermittedDNSDomains:         PermittedDomains,
	}
	for _, p := range PermittedRanges {
		tmpl.PermittedIPRanges = append(tmpl.PermittedIPRanges, ipNet(p))
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, key.Public(), key)
	if err != nil {
		return nil, fmt.Errorf("localca: %w", err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, fmt.Errorf("localca: %w", err)
	}
	data := append(pemBlock("CERTIFICATE", der), pemBlock("PRIVATE KEY", keyDER)...)
	if err := fileperm.PublishNewOwnerOnly(path, data); err != nil {
		if errors.Is(err, fs.ErrExist) {
			if ca, lerr := load(path); lerr != nil || ca != nil {
				return ca, lerr
			}
		}
		return nil, fmt.Errorf("localca: write %s: %w", path, err)
	}
	return parse(data)
}

func (c *CA) writeCert(path string) error {
	if b, err := atomicfile.ReadFile(path); err == nil && bytes.Equal(b, c.certPEM) {
		return nil
	}
	if _, err := atomicfile.WriteFileNoFollow(path, c.certPEM, atomicfile.Mode(0o644)); err != nil {
		return fmt.Errorf("localca: write %s: %w", path, err)
	}
	return nil
}

// CertPEM is the CA certificate, PEM-encoded: what a device installs.
func (c *CA) CertPEM() []byte { return bytes.Clone(c.certPEM) }

// Fingerprint is the SHA-256 of the CA certificate as colon-separated hex,
// the form devices show when asked to trust it.
func (c *CA) Fingerprint() string {
	sum := sha256.Sum256(c.cert.Raw)
	h := strings.ToUpper(hex.EncodeToString(sum[:]))
	parts := make([]string, 0, len(sum))
	for i := 0; i < len(h); i += 2 {
		parts = append(parts, h[i:i+2])
	}
	return strings.Join(parts, ":")
}

// Issue signs a server certificate for hosts, valid from now for 90 days.
// Every host must pass CheckHost.
func (c *CA) Issue(hosts []string, now time.Time) (*tls.Certificate, error) {
	if len(hosts) == 0 {
		return nil, errors.New("localca: no hosts to issue for")
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("localca: %w", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial(),
		Subject:      pkix.Name{Organization: []string{"GoFastr local"}},
		NotBefore:    now.Add(-backdate),
		NotAfter:     now.Add(leafLifetime),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	if c.cert.NotAfter.Before(tmpl.NotAfter) {
		tmpl.NotAfter = c.cert.NotAfter
	}
	for _, h := range hosts {
		name, ip, err := checkHost(h)
		if err != nil {
			return nil, err
		}
		if ip.IsValid() {
			tmpl.IPAddresses = append(tmpl.IPAddresses, net.IP(ip.AsSlice()))
		} else {
			tmpl.DNSNames = append(tmpl.DNSNames, name)
		}
	}
	if len(tmpl.DNSNames) > 0 {
		tmpl.Subject.CommonName = tmpl.DNSNames[0]
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, c.cert, key.Public(), c.key)
	if err != nil {
		return nil, fmt.Errorf("localca: %w", err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, fmt.Errorf("localca: %w", err)
	}
	return &tls.Certificate{Certificate: [][]byte{der, c.cert.Raw}, PrivateKey: key, Leaf: leaf}, nil
}

// CheckHost reports whether the CA may vouch for h: an IP address in
// PermittedRanges, or a DNS name that is or ends in a PermittedDomains
// entry.
func CheckHost(h string) error {
	_, _, err := checkHost(h)
	return err
}

func checkHost(h string) (string, netip.Addr, error) {
	if ip, err := netip.ParseAddr(h); err == nil {
		ip = ip.Unmap()
		if ip.Zone() != "" || !permittedIP(ip) {
			return "", netip.Addr{}, fmt.Errorf("localca: %s is not a private, loopback or link-local address; serve it with a certificate from a public authority", h)
		}
		return "", ip, nil
	}
	name := strings.TrimSuffix(strings.ToLower(h), ".")
	if !validName(name) {
		return "", netip.Addr{}, fmt.Errorf("localca: %q is not a host name", h)
	}
	if !permittedName(name) {
		return "", netip.Addr{}, fmt.Errorf("localca: %s does not end in one of %s; a public name needs a certificate from a public authority", h, strings.Join(PermittedDomains, ", "))
	}
	return name, netip.Addr{}, nil
}

func permittedIP(ip netip.Addr) bool {
	for _, p := range PermittedRanges {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

func permittedName(name string) bool {
	for _, d := range PermittedDomains {
		if name == d || strings.HasSuffix(name, "."+d) {
			return true
		}
	}
	return false
}

func validName(name string) bool {
	if name == "" || len(name) > 253 {
		return false
	}
	for label := range strings.SplitSeq(name, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, r := range label {
			if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' {
				return false
			}
		}
	}
	return true
}

// DefaultHosts are the names and addresses a certificate covers without
// being asked: localhost, the loopback addresses, this machine's name
// under .local, and every private address of an interface that is up.
func DefaultHosts() []string {
	hosts := []string{"localhost", "127.0.0.1", "::1"}
	if n := localName(machineName()); n != "" {
		hosts = append(hosts, n)
	}
	for _, ip := range InterfaceAddrs() {
		hosts = append(hosts, ip.String())
	}
	return Dedupe(hosts)
}

// InterfaceAddrs lists the addresses of up interfaces that the CA may
// vouch for, link-local ones left out (a certificate cannot name their
// zone).
func InterfaceAddrs() []netip.Addr {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var out []netip.Addr
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 {
			continue
		}
		addrs, err := ifc.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			pfx, err := netip.ParsePrefix(a.String())
			if err != nil {
				continue
			}
			ip := pfx.Addr().Unmap()
			if ip.IsLinkLocalUnicast() || ip.IsLoopback() || !permittedIP(ip) {
				continue
			}
			out = append(out, ip)
		}
	}
	slices.SortFunc(out, func(a, b netip.Addr) int { return a.Compare(b) })
	return slices.Compact(out)
}

// Dedupe lowercases names, drops trailing dots and repeats, and keeps the
// first occurrence's order.
func Dedupe(hosts []string) []string {
	seen := make(map[string]bool, len(hosts))
	out := make([]string, 0, len(hosts))
	for _, h := range hosts {
		key := strings.TrimSuffix(strings.ToLower(h), ".")
		if ip, err := netip.ParseAddr(key); err == nil {
			key = ip.Unmap().String()
		}
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, key)
	}
	return out
}

// localName is host as a .local name, or "" when it is not a usable name.
func localName(host string) string {
	name := strings.TrimSuffix(strings.ToLower(host), ".")
	if !strings.Contains(name, ".") {
		name += ".local"
	}
	if !validName(name) || !permittedName(name) {
		return ""
	}
	return name
}

func machineName() string {
	h, err := os.Hostname()
	if err != nil {
		return ""
	}
	return h
}

func serial() *big.Int {
	n, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		panic(err)
	}
	return n.Add(n, big.NewInt(1))
}

func ipNet(p netip.Prefix) *net.IPNet {
	return &net.IPNet{IP: net.IP(p.Addr().AsSlice()), Mask: net.CIDRMask(p.Bits(), p.Addr().BitLen())}
}

func pemBlock(typ string, der []byte) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: typ, Bytes: der})
}
