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

	// now and scan are seams for tests. scan's error means it could not
	// look at every interface.
	now  func() time.Time
	scan func() ([]string, error)

	mu      sync.Mutex
	cert    *tls.Certificate
	covered []string
	scanned time.Time
	// left is the scanned addresses the CA cannot vouch for, as last
	// logged.
	left []string
}

// NewServer checks hosts and issues the first certificate, for hosts plus
// DefaultHosts. A nil logger discards renewal failures.
func NewServer(ca *CA, hosts []string, logger *slog.Logger) (*Server, error) {
	return newServer(ca, hosts, logger, time.Now, defaultHosts)
}

func newServer(ca *CA, hosts []string, logger *slog.Logger, now func() time.Time, scan func() ([]string, error)) (*Server, error) {
	for _, h := range hosts {
		if _, _, err := ca.check(h); err != nil {
			return nil, err
		}
	}
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	s := &Server{ca: ca, extra: Dedupe(hosts), logger: logger, now: now, scan: scan}
	t := now()
	hosts, err := s.want()
	if err != nil {
		logger.Warn("localca: could not read every network interface; the certificate may miss some of the machine's addresses", "error", err)
	}
	if err := s.issue(hosts, t); err != nil {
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
		s.scanned = t
		if found, err := s.want(); err == nil {
			hosts = found
		} else {
			s.logger.Warn("localca: could not read every network interface; keeping the certificate's addresses", "error", err)
		}
	}
	if !slices.Equal(hosts, s.covered) || s.aging(t) {
		if err := s.issue(hosts, t); err != nil {
			s.logger.Error("localca: could not issue a new certificate; serving the previous one", "error", err)
		}
	}
	return s.cert, nil
}

// want is the configured hosts and the scanned ones the CA can vouch for:
// a CA minted by an older release may not cover every address the machine
// has now. It warns when the addresses a complete scan leaves out change.
func (s *Server) want() ([]string, error) {
	scanned, err := s.scan()
	var found, left []string
	for _, h := range scanned {
		if _, _, cerr := s.ca.check(h); cerr != nil {
			left = append(left, h)
		} else {
			found = append(found, h)
		}
	}
	if err == nil && !slices.Equal(left, s.left) {
		s.left = left
		if len(left) > 0 {
			s.logger.Warn("localca: the certificate leaves out addresses this CA was not minted for; to cover them, delete the CA's "+KeyFile+" and "+CertFile+", restart the app, and install the new "+CertFile+" on every device", "addresses", left)
		}
	}
	return Dedupe(append(slices.Clone(s.extra), found...)), err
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
