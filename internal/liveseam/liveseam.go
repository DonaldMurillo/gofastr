// Package liveseam joins the island manager to the live data hub without
// putting either side's wiring in a public API: island registers its
// adapter here, and framework/internal/livehub looks it up.
package liveseam

import "time"

// Conn is one open SSE stream as live data addresses it.
type Conn interface {
	// ID is the connection's live id, sent to the page as {"c":id}.
	ID() string
	// UserID is the signed-in user the stream was opened for.
	UserID() string
	// Stale marks subscription numbers stale; the page re-reads them.
	Stale(subs ...int)
	// Resync tells the page to treat every subscription as stale.
	Resync()
}

// Islands is what an island manager offers live data.
type Islands interface {
	// SetConnHooks installs the callbacks run when a stream opens and
	// closes; each stream's first frame then carries its Conn ID.
	SetConnHooks(open, close func(Conn))
	// SetStaleWindow bounds the window live stale frames wait out.
	SetStaleWindow(minWindow, maxWindow time.Duration)
}

var islandsOf func(manager any) (Islands, bool)

// RegisterIslands installs the adapter from an island manager; the island
// package calls it from init.
func RegisterIslands(fn func(manager any) (Islands, bool)) { islandsOf = fn }

// IslandsOf adapts manager, false when it is not an island manager.
func IslandsOf(manager any) (Islands, bool) {
	if islandsOf == nil || manager == nil {
		return nil, false
	}
	return islandsOf(manager)
}
