package acp

// LimitHeldBytes lowers the byte bound on held frames, so a test reaches
// it with small ones, and returns the bound NewServer set. Call it before
// the server reads its first frame.
func LimitHeldBytes(s *Server, n int) int {
	was := s.heldBytesLimit
	s.heldBytesLimit = n
	return was
}
