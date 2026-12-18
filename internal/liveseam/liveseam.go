// Package liveseam joins the island manager to the live data hub without
// putting either side's wiring in a public API. core-ui/island owns the
// stream, its mailbox and its pacing; framework/internal/livehub owns
// channel membership, matching and the policy calls. island registers its
// adapter here, and livehub installs its hooks through it.
package liveseam

import (
	"context"
	"net/url"
	"time"
)

// Then is the frame a stream sends once a check it was asked for ran.
type Then int

const (
	// ThenNothing sends nothing more than what the check cleared.
	ThenNothing Then = iota
	// ThenRecheck sends {"recheck":1}: the page re-reads what it shows
	// and retries the addresses it was denied.
	ThenRecheck
	// ThenReset sends {"r":1}: the page re-reads everything. Its check
	// spends the replica's join budget like the periodic one, so a
	// fanout gap that reaches every stream is staggered. One the budget
	// puts off sends the frame at once; until its check runs, only the
	// value patches of its addresses wait for it.
	ThenReset
)

// Bump is one change to one channel address for one stream.
type Bump struct {
	Addr string
	// Gen is the membership generation the hub matched; the mailbox
	// drops a bump whose generation is not the address's current one.
	Gen uint64
	// Commit is the id of the commit that made it, "" when unknown.
	Commit string
	// Tags are the opaque record tags it names; nil names none
	// (unkeyed: everything following the address re-reads).
	Tags []string
	// Patch, with Prev and Rev, moves the address's value; nil is a
	// plain bump.
	Prev, Rev string
	Patch     []byte
	// Check holds the bump until the stream has rechecked Addr.
	Check bool
}

// Mailbox is one stream's pending live work, keyed by channel address.
// core-ui/island implements it; the hub fills it.
type Mailbox interface {
	// Join makes the mailbox accept work for each address at its
	// membership generation. Admission calls it before the hub can
	// match the memberships.
	Join(gens map[string]uint64)
	// Bump queues b.
	Bump(b Bump)
	// Clear forgets addrs and drops what is queued for them; the next
	// frame lists them first.
	Clear(addrs []string)
	// Check asks the stream to recheck addrs, nil meaning every one,
	// and then send then. Work queued for those addresses waits for it.
	Check(addrs []string, then Then)
	// Reset drops every queued item and sends one reset frame.
	Reset()
}

// Conn is one admitted stream as the hub holds it.
type Conn interface {
	// Recheck reruns the join of addrs, nil meaning every membership,
	// as the viewer on ctx, and clears what is now denied. tick marks the
	// periodic or reset recheck, which spends the replica's join budget
	// and may be put off: it reports false when it was.
	Recheck(ctx context.Context, addrs []string, tick bool) bool
	// AdmittedAs reports whether ctx runs as the viewer and in the
	// tenant the stream was admitted as. The stream asks it of each
	// refreshed request context and closes on false, so a page whose
	// user or tenant moved reconnects and runs admission again.
	AdmittedAs(ctx context.Context) bool
	// Close drops every membership the stream holds.
	Close()
}

// Hooks are what the live hub installs on an island manager.
type Hooks struct {
	// Check refuses a stream request whose live query is malformed,
	// before the stream takes a seat; the stream answers 400.
	Check func(q url.Values) error
	// Limit charges the joins a stream request names to client, the
	// request's ClientKey, after Check and before the stream takes a
	// seat; an error refuses the request and the stream answers 429.
	Limit func(client string, q url.Values) error
	// Admit joins the channels a stream request names, as the viewer on
	// ctx, after the stream took its seat. It returns the stream's
	// memberships and the ready frame the stream writes first.
	Admit func(ctx context.Context, q url.Values, mb Mailbox) (Conn, string)
}

// Islands is what an island manager offers live data.
type Islands interface {
	// SetLiveHooks installs h; nil removes them.
	SetLiveHooks(h *Hooks)
	// SetStaleWindow bounds the window live frames wait out.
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
