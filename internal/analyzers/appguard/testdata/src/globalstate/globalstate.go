package globalstate

import (
	"net/http"
	"sync"
)

var (
	sessions = map[string]string{}
	mu       sync.Mutex
	locked   = map[string]string{}
)

func badHandler(w http.ResponseWriter, r *http.Request) {
	sessions[r.RemoteAddr] = "active" // want "unlocked write on package-level map sessions"
	delete(sessions, "old")           // want "unlocked delete on package-level map sessions"
}

func goodLockedHandler(w http.ResponseWriter, r *http.Request) {
	mu.Lock()
	defer mu.Unlock()
	locked[r.RemoteAddr] = "active"
}

func goodLocalMapHandler(w http.ResponseWriter, r *http.Request) {
	local := map[string]string{}
	local["k"] = "v"
}
