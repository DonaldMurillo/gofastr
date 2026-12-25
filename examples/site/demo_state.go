package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/handler"
)

const (
	demoCookieName     = "site-demo"
	demoSessionTTL     = 30 * time.Minute
	demoIDLen          = 32
	demoMaxSessions    = 10_000
	demoMaxCreateNotes = 50
)

type demoState struct {
	mu          sync.Mutex
	kanban      []kanbanColumn
	kanbanVer   int
	createNotes []optimisticNote
	createNext  int
	deleteNotes []optimisticNote
	counter     int64
}

func seedDemoState() *demoState {
	return &demoState{
		kanban:      initialKanbanColumns(),
		kanbanVer:   1,
		createNotes: append([]optimisticNote(nil), initialOptimisticNotes...),
		createNext:  4,
		deleteNotes: append([]optimisticNote(nil), initialOptimisticNotes...),
	}
}

var demoSessions = newDemoSessionStore(demoMaxSessions, demoSessionTTL)

func resetDemoSessions() { demoSessions.clear() }

func demoStateWrite(w http.ResponseWriter, r *http.Request) *demoState {
	w.Header().Set("Cache-Control", "no-store")
	id := readDemoCookie(r)
	if id == "" {
		id = newDemoID()
	}
	setDemoCookie(w, r, id)
	return demoSessions.getOrCreate(id)
}

func demoStateRead(ctx context.Context) *demoState {
	return demoStateForRequest(app.RequestFromContext(ctx))
}

func demoStateForRequest(r *http.Request) *demoState {
	if r != nil {
		if id := readDemoCookie(r); id != "" {
			if s, ok := demoSessions.get(id); ok {
				return s
			}
		}
	}
	return seedDemoState()
}

func newDemoID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return strings.Repeat("0", demoIDLen)
	}
	return hex.EncodeToString(b[:])
}

func readDemoCookie(r *http.Request) string {
	c, err := r.Cookie(demoCookieName)
	if err != nil || !isValidDemoID(c.Value) {
		return ""
	}
	return c.Value
}

func isValidDemoID(s string) bool {
	if len(s) != demoIDLen {
		return false
	}
	for i := range len(s) {
		if ch := s[i]; (ch < '0' || ch > '9') && (ch < 'a' || ch > 'f') {
			return false
		}
	}
	return true
}

func setDemoCookie(w http.ResponseWriter, r *http.Request, id string) {
	http.SetCookie(w, &http.Cookie{
		Name: demoCookieName, Value: id, Path: "/", MaxAge: int(demoSessionTTL / time.Second),
		HttpOnly: true, Secure: handler.IsHTTPS(r), SameSite: http.SameSiteLaxMode,
	})
}
