package webhook

import (
	"context"
	"maps"
	"sort"
	"sync"
	"time"

	"github.com/DonaldMurillo/gofastr/core/deploy"
)

type memoryInboundRecord struct {
	env        InboundEnvelope
	claimUntil int64 // UnixNano deadline while enqueue is in-flight; 0 means committed
}

// MemoryInboundStore is the in-process InboundStore, for single-instance apps
// and tests.
type MemoryInboundStore struct {
	mu        sync.RWMutex
	envelopes map[string]memoryInboundRecord
	nowFn     func() time.Time
	claimTTL  time.Duration
}

// NewMemoryInboundStore creates an empty store.
func NewMemoryInboundStore() *MemoryInboundStore {
	return &MemoryInboundStore{envelopes: map[string]memoryInboundRecord{}}
}

func (m *MemoryInboundStore) now() time.Time {
	if m.nowFn != nil {
		return m.nowFn().UTC()
	}
	return time.Now().UTC()
}

func (m *MemoryInboundStore) ttl() time.Duration {
	if m.claimTTL > 0 {
		return m.claimTTL
	}
	return defaultInboundClaimTTL
}

// AddEnvelope stores e, replacing a record with the same ID. A different ID
// with an already-stored non-empty (source, dedupe_key) returns
// ErrDuplicateDedupeKey.
func (m *MemoryInboundStore) AddEnvelope(_ context.Context, e InboundEnvelope) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if e.DedupeKey != "" {
		for id, cur := range m.envelopes {
			if id != e.ID && cur.env.Source == e.Source && cur.env.DedupeKey == e.DedupeKey {
				return ErrDuplicateDedupeKey
			}
		}
	}
	m.envelopes[e.ID] = memoryInboundRecord{env: cloneEnvelope(e)}
	return nil
}

// ClaimEnvelope atomically reserves (e.Source, e.DedupeKey) as an in-flight
// claim until CommitDedupeKey or ReleaseDedupeKey is called.
func (m *MemoryInboundStore) ClaimEnvelope(ctx context.Context, e InboundEnvelope) error {
	if e.DedupeKey == "" {
		return m.AddEnvelope(ctx, e)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	if err := m.resolveExistingClaimLocked(e, now); err != nil {
		return err
	}
	m.envelopes[e.ID] = memoryInboundRecord{
		env:        cloneEnvelope(e),
		claimUntil: now.Add(m.ttl()).UnixNano(),
	}
	return nil
}

func (m *MemoryInboundStore) resolveExistingClaimLocked(e InboundEnvelope, now time.Time) error {
	nowNano := now.UnixNano()
	for id, cur := range m.envelopes {
		if id == e.ID || cur.env.Source != e.Source || cur.env.DedupeKey != e.DedupeKey {
			continue
		}
		return m.classifyOrExpireClaimLocked(id, cur, now, nowNano)
	}
	return nil
}

func (m *MemoryInboundStore) classifyOrExpireClaimLocked(id string, cur memoryInboundRecord, now time.Time, nowNano int64) error {
	if cur.claimUntil == 0 {
		return ErrDuplicateDedupeKey
	}
	if cur.env.Status == InboundStatusProcessing || cur.env.Status == InboundStatusProcessed {
		cur.claimUntil = 0
		m.envelopes[id] = cur
		return ErrDuplicateDedupeKey
	}
	if cur.claimUntil > nowNano {
		return errDedupeInFlight
	}
	cur.env.DedupeKey = ""
	cur.claimUntil = inboundClaimExpired
	cur.env.Status = InboundStatusFailed
	cur.env.LastError = "ingest claim expired"
	cur.env.UpdatedAt = now
	m.envelopes[id] = cur
	return nil
}

// CommitDedupeKey marks an in-flight claim as committed after Queue.Enqueue
// succeeds. An expired, fenced claim stays fenced and returns
// errDedupeClaimLost, as does a missing envelope.
func (m *MemoryInboundStore) CommitDedupeKey(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, ok := m.envelopes[id]
	if !ok || rec.claimUntil < 0 {
		return errDedupeClaimLost
	}
	rec.claimUntil = 0
	m.envelopes[id] = rec
	return nil
}

// ReleaseDedupeKey atomically releases and fences an uncommitted in-flight
// claim after Queue.Enqueue fails or times out, leaving envelopes already
// claimed by a worker untouched so a late worker and a retry cannot both run.
func (m *MemoryInboundStore) ReleaseDedupeKey(_ context.Context, id, lastError string, now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, ok := m.envelopes[id]
	if !ok || rec.claimUntil <= 0 ||
		rec.env.Status == InboundStatusProcessing || rec.env.Status == InboundStatusProcessed {
		return nil
	}
	rec.env.DedupeKey = ""
	rec.claimUntil = inboundClaimExpired
	rec.env.Status = InboundStatusFailed
	rec.env.LastError = lastError
	rec.env.UpdatedAt = now.UTC()
	m.envelopes[id] = rec
	return nil
}

// GetEnvelope returns (nil, nil) when the ID is unknown.
func (m *MemoryInboundStore) GetEnvelope(_ context.Context, id string) (*InboundEnvelope, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	rec, ok := m.envelopes[id]
	if !ok {
		return nil, nil
	}
	cp := cloneEnvelope(rec.env)
	return &cp, nil
}

// UpdateEnvelope overwrites the stored envelope except its attempts, and never
// regresses a processed one.
func (m *MemoryInboundStore) UpdateEnvelope(_ context.Context, e InboundEnvelope) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, ok := m.envelopes[e.ID]
	if !ok {
		return nil
	}
	e.Attempts = rec.env.Attempts
	if e.DedupeKey == "" {
		e.DedupeKey = rec.env.DedupeKey
	}
	if rec.claimUntil < 0 {
		return nil
	}
	if isTerminalInboundStatus(rec.env.Status) && e.Status != InboundStatusProcessed {
		return nil
	}
	claimUntil := rec.claimUntil
	if e.Status == InboundStatusProcessed {
		claimUntil = 0
	}
	m.envelopes[e.ID] = memoryInboundRecord{env: cloneEnvelope(e), claimUntil: claimUntil}
	return nil
}

// RegisterDedupeKey sets the envelope's dedupe key and nothing else; a missing
// id is a no-op.
func (m *MemoryInboundStore) RegisterDedupeKey(_ context.Context, id, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if rec, ok := m.envelopes[id]; ok {
		rec.env.DedupeKey = key
		rec.claimUntil = 0
		m.envelopes[id] = rec
	}
	return nil
}

// MarkEnvelopeProcessing marks an envelope processing and consumes one
// attempt; false for a missing or processed one.
func (m *MemoryInboundStore) MarkEnvelopeProcessing(_ context.Context, id string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, ok := m.envelopes[id]
	if !ok {
		return false, nil
	}
	if rec.claimUntil < 0 || isTerminalInboundStatus(rec.env.Status) {
		return false, nil
	}
	rec.env.Status = InboundStatusProcessing
	rec.env.Attempts++
	rec.env.LastError = ""
	rec.env.UpdatedAt = time.Now().UTC()
	rec.claimUntil = 0
	m.envelopes[id] = rec
	return true, nil
}

// ListEnvelopes returns envelopes with status (empty for all), newest first,
// at most limit (0 for no cap).
func (m *MemoryInboundStore) ListEnvelopes(_ context.Context, status string, limit int) ([]InboundEnvelope, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]InboundEnvelope, 0)
	for _, rec := range m.envelopes {
		if status != "" && rec.env.Status != status {
			continue
		}
		out = append(out, cloneEnvelope(rec.env))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ReceivedAt.After(out[j].ReceivedAt) })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// SeenDedupeKey reports whether a committed key was already persisted for source.
func (m *MemoryInboundStore) SeenDedupeKey(_ context.Context, source, key string) (bool, error) {
	if key == "" {
		return false, nil
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, rec := range m.envelopes {
		if rec.env.Source == source && rec.env.DedupeKey == key && rec.claimUntil == 0 {
			return true, nil
		}
	}
	return false, nil
}

// ReapTerminalBefore deletes processed envelopes older than cutoff.
func (m *MemoryInboundStore) ReapTerminalBefore(_ context.Context, cutoff time.Time) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return reapMatching(m.envelopes, func(rec memoryInboundRecord) bool {
		return rec.env.Status == InboundStatusProcessed && rec.env.UpdatedAt.Before(cutoff)
	}), nil
}

func cloneEnvelope(e InboundEnvelope) InboundEnvelope {
	cp := e
	cp.Payload = cloneBytes(e.Payload)
	if e.Headers != nil {
		cp.Headers = make(map[string]string, len(e.Headers))
		maps.Copy(cp.Headers, e.Headers)
	}
	return cp
}

var _ InboundStore = (*MemoryInboundStore)(nil)

// CheckDeployShape refuses replicas, where a provider's retry that reaches
// another replica is not deduplicated, and a host that stops the app,
// which loses unprocessed envelopes.
func (m *MemoryInboundStore) CheckDeployShape(shape deploy.Shape) []deploy.Finding {
	var out []deploy.Finding
	if shape.Replicated() {
		out = append(out, deploy.Finding{
			Refuse:  true,
			Problem: "The in-memory inbound webhook store keeps envelopes in one process, so a provider's retry that reaches another replica is processed twice.",
			Fix:     "Use webhook.NewSQLInboundStore.",
		})
	}
	if shape.ScaleToZero {
		out = append(out, deploy.Finding{
			Refuse:  true,
			Problem: "The in-memory inbound webhook store loses unprocessed envelopes each time the host stops the idle app.",
			Fix:     "Use webhook.NewSQLInboundStore.",
		})
	}
	return out
}
