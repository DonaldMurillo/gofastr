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
	nodeID string
	send   func([]byte)
}

type bustMessage struct {
	Tags []string `json:"t,omitempty"`
	All  bool     `json:"a,omitempty"`
}

type bustBatch struct {
	mu   sync.Mutex
	tags map[string]struct{}
	wide bool
	all  bool
}

func (b *bustBatch) add(tags []string, all bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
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
}

func (b *bustBatch) take() ([]string, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	tags, all := slices.Sorted(maps.Keys(b.tags)), b.all
	b.tags, b.wide, b.all = nil, false, false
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
		if name, _, _ := strings.Cut(t, ":"); !ds.shared.names[name] {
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
	owner := &ds.shared.bus.owner
	batch := tq.TxSlot(owner, func() any { return &bustBatch{} }).(*bustBatch)
	batch.add(tags, all)
	tq.AddOnce(txqueue.Key{Owner: owner}, math.MaxInt, func() { ds.bustNow(batch.take()) })
	return nil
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
	b.mu.RLock()
	send, node := b.send, b.nodeID
	b.mu.RUnlock()
	if send == nil {
		return
	}
	body, _ := json.Marshal(bustMessage{Tags: tags, All: all})
	if len(body) > maxBustBytes {
		body, _ = json.Marshal(bustMessage{Tags: widenTags(tags), All: all})
	}
	if len(body) > maxBustBytes {
		body, _ = json.Marshal(bustMessage{All: true})
	}
	send(fanout.Wrap(node, body))
}

// joinPageBusts carries busts between the servers that share f.
func (ds *UIHost) joinPageBusts(f fanout.Fanout) (stop func(), err error) {
	b := &ds.shared.bus
	node := fanout.NewNodeID()
	cancel, err := f.Subscribe(bustTopic, func(raw []byte) {
		_, body, ok := fanout.UnwrapForeign(node, raw)
		var m bustMessage
		if !ok || json.Unmarshal(body, &m) != nil {
			return
		}
		ds.shared.store.bust(m.Tags, m.All)
	})
	if err != nil {
		return nil, fmt.Errorf("uihost: subscribe to page busts: %w", err)
	}
	send, stopSend := fanout.PublishQueue(f, bustTopic, bustQueueDepth)
	b.mu.Lock()
	b.nodeID, b.send = node, send
	b.mu.Unlock()
	return func() {
		b.mu.Lock()
		b.send = nil
		b.mu.Unlock()
		stopSend()
		cancel()
	}, nil
}

// CheckDeployShape implements framework.DeployShapeChecker: a change on one replica reaches the
// shared pages another keeps only through a fanout.
func (ds *UIHost) CheckDeployShape(s deploy.Shape) []deploy.Finding {
	b := &ds.shared.bus
	b.mu.RLock()
	joined := b.send != nil
	b.mu.RUnlock()
	if s.Replicas <= 1 || joined || len(ds.sharedDecls()) == 0 {
		return nil
	}
	return []deploy.Finding{{
		Problem: "A write drops the shared pages kept by the replica that made it; the others, and a CDN that asks one of them, show the old page until its MaxAge.",
		Fix:     "Attach WithFanout (fanout.NewPostgres or core/fanout.NewRedis).",
	}}
}
