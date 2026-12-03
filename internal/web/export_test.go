package web

// Routes lists the routes a Handler registered, with what each needs
// ("public", "signed-in" or "admin"), for the ACC-1 route table test.
func Routes(s *Server) map[string]string {
	out := map[string]string{}
	for _, r := range s.routes {
		out[r.Pattern] = string(r.Kind)
	}
	return out
}
