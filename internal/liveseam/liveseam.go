// Package liveseam joins core-ui/island's streams to framework/internal/livehub.
package liveseam

import (
	"context"
	"net/url"
	"time"
)

// Then is the frame a stream sends once a check it was asked for ran.
type Then int

const (
	ThenNothing Then = iota
	ThenRecheck
	ThenReset
)

// Bump is one change to one channel address for one stream.
type Bump struct {
	Addr      string
	Gen       uint64
	Commit    string
	Tags      []string
	Prev, Rev string
	Patch     []byte
	Check     bool
}

// Mailbox is one stream's pending live work; core-ui/island implements it.
type Mailbox interface {
	Join(gens map[string]uint64)
	Bump(b Bump)
	Clear(addrs []string)
	Check(addrs []string, then Then)
	Reset()
}

// Conn is one admitted stream as the hub holds it.
type Conn interface {
	Recheck(ctx context.Context, addrs []string, tick bool) bool
	AdmittedAs(ctx context.Context) bool
	Close()
}

// Hooks are what the live hub installs on an island manager (live/stream-hooks-run-in-order).
type Hooks struct {
	Check func(q url.Values) error
	Limit func(client string, q url.Values) error
	Admit func(ctx context.Context, q url.Values, mb Mailbox) (Conn, string)
}

// Islands is what an island manager offers live data.
type Islands interface {
	SetLiveHooks(h *Hooks)
	SetStaleWindow(minWindow, maxWindow time.Duration)
}

var islandsOf func(manager any) (Islands, bool)

func RegisterIslands(fn func(manager any) (Islands, bool)) { islandsOf = fn }

func IslandsOf(manager any) (Islands, bool) {
	if islandsOf == nil || manager == nil {
		return nil, false
	}
	return islandsOf(manager)
}

var claimSlice func(ctx context.Context, name, owner string) bool

// RegisterSliceClaim is how core-ui/store hands live.Feed its slice claim.
func RegisterSliceClaim(fn func(ctx context.Context, name, owner string) bool) { claimSlice = fn }

// ClaimSlice records owner as the one source of slice name on this request's page.
func ClaimSlice(ctx context.Context, name, owner string) bool {
	if claimSlice == nil {
		panic("liveseam: core-ui/store registered no slice claim")
	}
	return claimSlice(ctx, name, owner)
}
