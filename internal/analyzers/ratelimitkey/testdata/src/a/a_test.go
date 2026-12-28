package a

import "net/http"

// A test may key a limiter on the raw address it controls.
func (rl *RateLimiter) keyInTest(r *http.Request) bool {
	ok, _ := rl.Allow(r.RemoteAddr)
	return ok
}
