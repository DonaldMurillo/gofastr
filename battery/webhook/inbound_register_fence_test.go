package webhook

import (
	"context"
	"testing"
	"time"
)

func TestRegisterDedupeKeyLeavesAFencedEnvelopeFenced(t *testing.T) {
	eachInboundStore(t, func(t *testing.T, s InboundStore) {
		claimForRegister(t, s, "held")
		claimForRegister(t, s, "released")
		if err := s.(inboundDedupeClaimer).ReleaseDedupeKey(context.Background(), "released", "enqueue failed", time.Now()); err != nil {
			t.Fatal(err)
		}
		assertRegisterAdmits(t, s, "held", true)
		assertRegisterAdmits(t, s, "released", false)
	})
}

func claimForRegister(t *testing.T, s InboundStore, id string) {
	t.Helper()
	now := time.Now().UTC()
	if err := s.(inboundDedupeClaimer).ClaimEnvelope(context.Background(), InboundEnvelope{
		ID: id, Source: "github", DedupeKey: "evt-" + id,
		Payload: []byte(`{}`), Status: InboundStatusReceived, ReceivedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
}

func assertRegisterAdmits(t *testing.T, s InboundStore, id string, want bool) {
	t.Helper()
	ctx := context.Background()
	if err := s.(dedupeKeyRegistrar).RegisterDedupeKey(ctx, id, "evt-"+id); err != nil {
		t.Fatal(err)
	}
	if seen, err := s.SeenDedupeKey(ctx, "github", "evt-"+id); err != nil || seen != want {
		t.Errorf("%s: SeenDedupeKey = %v, %v; want %v", id, seen, err, want)
	}
	if admitted, err := s.(envelopeProcessingClaimer).MarkEnvelopeProcessing(ctx, id); err != nil || admitted != want {
		t.Errorf("%s: MarkEnvelopeProcessing = %v, %v; want %v", id, admitted, err, want)
	}
}
