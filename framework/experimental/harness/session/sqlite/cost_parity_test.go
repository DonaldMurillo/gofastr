package sqlite

import (
	"context"
	"math"
	"path/filepath"
	"testing"
	"time"
)

// The same provider calls, recorded as attempts in the event database and as
// rows in the cost ledger, sum to the same USD per provider.
func TestAttemptsAndLedgerAgreeOnCost(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store, err := Open(filepath.Join(dir, "sessions.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.EnsureAttemptsSchema(ctx); err != nil {
		t.Fatal(err)
	}
	ledger, err := OpenCostLedger(filepath.Join(dir, "cost-ledger.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()
	start := time.Now().Add(-time.Minute)
	calls := []ProviderAttempt{
		{Session: "s1", Provider: "openrouter", Model: "m1", InputTokens: 100, OutputTokens: 20, CacheReadTokens: 5, EstimatedUSD: 0.0125},
		{Session: "s1", Provider: "openrouter", Model: "m2", InputTokens: 7, OutputTokens: 3, EstimatedUSD: 0.5},
		{Session: "s2", Provider: "zai", Model: "glm", InputTokens: 1, OutputTokens: 1, CacheWriteTokens: 2, EstimatedUSD: 1.75},
		{Session: "s2", Provider: "zai", Model: "glm", EstimatedUSD: 0},
	}
	for i, a := range calls {
		a.Turn, a.StartedAt, a.EndedAt, a.TerminatedReason = i, time.Now(), time.Now(), "stop"
		if _, err := store.RecordAttempt(ctx, a); err != nil {
			t.Fatal(err)
		}
		if err := ledger.Record(ctx, a.Session, a.Provider, a.Model, a.InputTokens, a.OutputTokens, a.CacheReadTokens+a.CacheWriteTokens, a.EstimatedUSD); err != nil {
			t.Fatal(err)
		}
	}
	byProvider, err := ledger.CostByProvider(ctx, start)
	if err != nil {
		t.Fatal(err)
	}
	for _, provider := range []string{"openrouter", "zai", "absent"} {
		local, err := store.LocalCostInPeriod(ctx, provider, start, time.Now().Add(time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		if math.Abs(local-byProvider[provider]) > 1e-9 {
			t.Errorf("%s: attempts sum to %v USD, the ledger to %v", provider, local, byProvider[provider])
		}
	}
}
