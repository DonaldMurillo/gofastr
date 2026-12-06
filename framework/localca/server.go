package localca

import (
	"crypto/tls"
	"log/slog"
	"slices"
	"sync"
	"time"
)

// rescanEvery is how long a handshake trusts the last look at the
// machine's addresses before looking again.
const rescanEvery = time.Minute

// Server hands a TLS listener its certificate, issuing a new one when the
// machine's addresses change or two thirds of the current one's life has
// passed.
type Server struct {
	ca     *CA
	extra  []string
	logger *slog.Logger

	// now and scan are seams for tests.
	now  func() time.Time
	scan func() []string

	mu      sync.Mutex
	cert    *tls.Certificate
	covered []string
	scanned time.Time
}

// NewServer checks hosts and issues the first certificate, for hosts plus
// DefaultHosts. A nil logger discards renewal failures.
func NewServer(ca *CA, hosts []string, logger *slog.Logger) (*Server, error) {
	return newServer(ca, hosts, logger, time.Now, DefaultHosts)
}

func newServer(ca *CA, hosts []string, logger *slog.Logger, now func() time.Time, scan func() []string) (*Server, error) {
	for _, h := range hosts {
		if err := CheckHost(h); err != nil {
			return nil, err
		}
	}
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	s := &Server{ca: ca, extra: Dedupe(hosts), logger: logger, now: now, scan: scan}
	t := now()
	if err := s.issue(s.want(), t); err != nil {
		return nil, err
	}
	s.scanned = t
	return s, nil
}

// Hosts are the names and addresses the current certificate covers.
func (s *Server) Hosts() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.covered)
}

// GetCertificate is the tls.Config callback.
func (s *Server) GetCertificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.now()
	hosts := s.covered
	if t.Sub(s.scanned) >= rescanEvery {
		hosts, s.scanned = s.want(), t
	}
	if !slices.Equal(hosts, s.covered) || s.aging(t) {
		if err := s.issue(hosts, t); err != nil {
			s.logger.Error("localca: could not issue a new certificate; serving the previous one", "error", err)
		}
	}
	return s.cert, nil
}

func (s *Server) want() []string {
	return Dedupe(append(slices.Clone(s.extra), s.scan()...))
}

func (s *Server) aging(t time.Time) bool {
	leaf := s.cert.Leaf
	life := leaf.NotAfter.Sub(leaf.NotBefore)
	return t.After(leaf.NotBefore.Add(life * 2 / 3))
}

func (s *Server) issue(hosts []string, t time.Time) error {
	cert, err := s.ca.Issue(hosts, t)
	if err != nil {
		return err
	}
	s.cert, s.covered = cert, hosts
	return nil
}
