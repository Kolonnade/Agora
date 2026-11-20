package server

// Close releases what New opened beyond the caller's pool: the embedded
// identity provider's database pool and rate limiters.
func (s *Server) Close() {
	if s.IdP != nil {
		s.IdP.Close()
	}
}
