package a

import (
	"net"
	"net/http"
)

// A parsed address is still the full address.
func (rl *RateLimiter) parsedKey(r *http.Request) bool {
	ip := net.ParseIP(r.Header.Get("X-Real-Ip"))
	ok, _ := rl.Allow(ip.String()) // want `ratelimitkey: the Allow key ip.String\(\) is a client's full address`
	return ok
}
