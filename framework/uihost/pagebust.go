package uihost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"sync"

	"github.com/DonaldMurillo/gofastr/core/deploy"
	"github.com/DonaldMurillo/gofastr/core/fanout"
	"github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/framework/internal/txqueue"
)

const (
	bustTopic      = "gofastr.pages"
	bustQueueDepth = 1024
	// maxBustTags is how many records one commit names before it drops every page of their names.
	maxBustTags = 1000
	// maxBustBytes keeps a message under the 8000 bytes Postgres NOTIFY carries.
	maxBustBytes = 6000
)

// ErrBustNeedsCommitQueue refuses a bust inside a transaction that has no commit queue to run it.
var ErrBustNeedsCommitQueue = errors.New("uihost: BustPages inside a transaction with no commit queue; carry the transaction with db.WithTxQueue and run the queue after Commit")

type bustBus struct {
	owner  txqueue.Owner
	mu     sync.RWMutex
	fan    fanout.Fanout // set by SetFanoutContext, joined once a screen is shared
	nodeID string
	send   func([]byte, func(error))
	tail   <-chan struct{}
	stop   func()
	last   bool // StopSharedPagesLast ends the busts, not the stop of SetFanoutContext
}

type bustMessage struct {
	Tags []string `json:"t,omitempty"`
	All  bool     `json:"a,omitempty"`
}

type bustBatch struct {
	mu   sync.Mutex
	held bool // the queue already has the func that takes this batch
	tags map[string]struct{}
	wide bool
	all  bool
}

func (b *bustBatch) add(tags []string, all bool) (first bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	first, b.held = !b.held, true
	b.all = b.all || all
	if b.tags == nil {
		b.tags = map[string]struct{}{}
	}
	if b.wide {
		tags = widenTags(tags)
	}
	for _, t := range tags {
		b.tags[t] = struct{}{}
	}
	if !b.wide && len(b.tags) > maxBustTags {
		b.wide = true
		held := slices.Collect(maps.Keys(b.tags))
		clear(b.tags)
		for _, t := range widenTags(held) {
			b.tags[t] = struct{}{}
		}
	}
	return first
}

func (b *bustBatch) take() ([]string, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	tags, all := slices.Sorted(maps.Keys(b.tags)), b.all
	b.held, b.tags, b.wide, b.all = false, nil, false, false
	return tags, all
}

// widenTags replaces the records in tags with all records of their names.
func widenTags(tags []string) []string {
	var out []string
	for _, t := range tags {
		name, _, _ := strings.Cut(t, ":")
		if !slices.Contains(out, name) {
			out = append(out, dropTags(name)...)
		}
	}
	return out
}

// BustPages drops every kept copy of a shared page that shows one of tags, on this server, on the
// others and at the CDN. Inside a transaction it runs once that commits, before the write is
// answered. CRUD writes do this on their own; call it for data written another way. A tag is a name
// a shared screen lists, or "name:id" for one record of it.
func (ds *UIHost) BustPages(ctx context.Context, tags ...string) error {
	var drop []string
	for _, t := range tags {
		if name, _, _ := strings.Cut(t, ":"); !ds.shared.listed().names[name] {
			return fmt.Errorf("uihost: BustPages: no shared screen lists %q", name)
		}
		drop = append(drop, dropTags(t)...)
	}
	if len(drop) == 0 {
		return nil
	}
	return ds.stageBust(ctx, drop, false)
}

// BustAllPages is BustPages for every shared page.
func (ds *UIHost) BustAllPages(ctx context.Context) error { return ds.stageBust(ctx, nil, true) }

func (ds *UIHost) stageBust(ctx context.Context, tags []string, all bool) error {
	q, ok := db.CommitQueueFromContext(ctx)
	if !ok {
		if _, inTx := db.TxFromContext(ctx); inTx {
			return ErrBustNeedsCommitQueue
		}
		ds.bustNow(tags, all)
		return nil
	}
	tq, _ := txqueue.Of(q)
	ds.stageBustOn(tq, tags, all)
	return nil
}

// stageBustOn adds to q's own batch, which a savepoint hands to its parent when it is released.
func (ds *UIHost) stageBustOn(q txqueue.Queue, tags []string, all bool) {
	owner := &ds.shared.bus.owner
	batch := q.Slot(owner, func() any { return &bustBatch{} }).(*bustBatch)
	if !batch.add(tags, all) {
		return
	}
	if q.OnRelease(func(parent txqueue.Queue) {
		tags, all := batch.take()
		ds.stageBustOn(parent, tags, all)
	}) {
		return
	}
	q.AddOnce(txqueue.Key{Owner: owner}, math.MaxInt, func() { ds.bustNow(batch.take()) })
}

func (ds *UIHost) bustNow(tags []string, all bool) {
	if len(tags) == 0 && !all {
		return
	}
	ds.shared.store.bust(tags, all)
	ds.shared.bus.publish(tags, all)
	if ds.shared.cdn != nil {
		ds.shared.cdn.purge(tags, all)
	}
}

func (b *bustBus) publish(tags []string, all bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.send == nil {
		return
	}
	body, _ := json.Marshal(bustMessage{Tags: tags, All: all})
	if len(body) > maxBustBytes {
		body, _ = json.Marshal(bustMessage{Tags: widenTags(tags), All: all})
	}
	if len(body) > maxBustBytes {
		body, _ = json.Marshal(bustMessage{All: true})
	}
	done := make(chan struct{})
	b.tail = done
	b.send(fanout.Wrap(b.nodeID, body), func(error) { close(done) })
}

// joinPageBusts carries busts between the servers that share the host's fanout, once a screen is shared.
func (ds *UIHost) joinPageBusts() error {
	b := &ds.shared.bus
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.fan == nil || b.stop != nil || len(ds.sharedDecls()) == 0 {
		return nil
	}
	node := fanout.NewNodeID()
	cancel, err := b.fan.Subscribe(bustTopic, func(raw []byte) {
		_, body, ok := fanout.UnwrapForeign(node, raw)
		var m bustMessage
		if !ok || json.Unmarshal(body, &m) != nil {
			return
		}
		ds.shared.store.bust(m.Tags, m.All)
	})
	if err != nil {
		return fmt.Errorf("uihost: subscribe to page busts: %w", err)
	}
	send, stopSend := fanout.PublishQueueAcked(b.fan, bustTopic, bustQueueDepth)
	b.nodeID, b.send, b.stop = node, send, func() { stopSend(); cancel() }
	return nil
}

func (b *bustBus) detach() (func(), <-chan struct{}) {
	b.mu.Lock()
	defer b.mu.Unlock()
	stop, tail := b.stop, b.tail
	b.fan, b.send, b.stop, b.tail = nil, nil, nil, nil
	return stop, tail
}

func (b *bustBus) leave() {
	stop, _ := b.detach()
	if stop != nil {
		stop()
	}
}

func (b *bustBus) drain(ctx context.Context) error {
	stop, tail := b.detach()
	if stop == nil {
		return nil
	}
	defer stop()
	if tail != nil {
		select {
		case <-tail:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

// StopSharedPagesLast takes the end of page busts out of the stop of [UIHost.SetFanoutContext] and
// returns one that ends them, then runs [UIHost.StopPageCDN]. framework.App runs it last.
func (ds *UIHost) StopSharedPagesLast() (stop func(context.Context) error) {
	b := &ds.shared.bus
	b.mu.Lock()
	b.last = true
	b.mu.Unlock()
	return func(ctx context.Context) error {
		return errors.Join(b.drain(ctx), ds.StopPageCDN(ctx))
	}
}

// CheckDeployShape implements framework.DeployShapeChecker: a change on one replica reaches the
// shared pages another keeps only through a fanout.
func (ds *UIHost) CheckDeployShape(s deploy.Shape) []deploy.Finding {
	b := &ds.shared.bus
	b.mu.RLock()
	joined := b.fan != nil
	b.mu.RUnlock()
	if s.Replicas <= 1 || joined || len(ds.sharedDecls()) == 0 {
		return nil
	}
	return []deploy.Finding{{
		Problem: "A write drops the shared pages kept by the replica that made it; the others, and a CDN that asks one of them, show the old page until its MaxAge.",
		Fix:     "Attach WithFanout (fanout.NewPostgres or core/fanout.NewRedis).",
	}}
}
