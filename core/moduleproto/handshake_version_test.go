package moduleproto

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestNegotiatePicksMinOfMaxes(t *testing.T) {
	cases := []struct {
		name        string
		host, child ProtoRange
		want        int
	}{
		{"equal v1", ProtoRange{1, 1}, ProtoRange{1, 1}, 1},
		{"host higher max", ProtoRange{1, 3}, ProtoRange{1, 2}, 2},
		{"child higher max", ProtoRange{1, 2}, ProtoRange{1, 5}, 2},
		{"non-overlapping floors ok", ProtoRange{2, 4}, ProtoRange{1, 3}, 3},
		{"single version both", ProtoRange{5, 5}, ProtoRange{5, 5}, 5},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := Negotiate(c.host, c.child)
			if err != nil || got != c.want {
				t.Fatalf("Negotiate = %d, %v; want %d", got, err, c.want)
			}
		})
	}
}

func TestNegotiateRejectsEmptyIntersection(t *testing.T) {
	cases := []struct {
		name        string
		host, child ProtoRange
	}{
		{"disjoint ranges", ProtoRange{1, 2}, ProtoRange{3, 5}},
		{"disjoint reverse", ProtoRange{4, 5}, ProtoRange{1, 2}},
		{"touching but not overlapping floors", ProtoRange{1, 1}, ProtoRange{2, 2}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if _, err := Negotiate(c.host, c.child); !errors.Is(err, ErrNegotiation) {
				t.Fatalf("expected ErrNegotiation, got %v", err)
			}
		})
	}
}

func TestNegotiateRejectsBelowFloor(t *testing.T) {
	if _, err := Negotiate(ProtoRange{Min: 5, Max: 10}, ProtoRange{Min: 1, Max: 3}); !errors.Is(err, ErrNegotiation) {
		t.Fatalf("expected ErrNegotiation, got %v", err)
	}
}

func TestNegotiateRejectsMalformedRange(t *testing.T) {
	if _, err := Negotiate(ProtoRange{Min: 5, Max: 1}, ProtoRange{1, 1}); !errors.Is(err, ErrNegotiation) {
		t.Fatalf("expected ErrNegotiation, got %v", err)
	}
	if _, err := Negotiate(ProtoRange{Min: 0, Max: 1}, ProtoRange{1, 1}); err == nil {
		t.Fatal("expected min<1 failure")
	}
}

func TestCheckCriticalRejectsUnknown(t *testing.T) {
	if err := CheckCritical([]string{"a", "b"}, []string{"a", "c"}); !errors.Is(err, ErrCriticalFeature) {
		t.Fatalf("expected ErrCriticalFeature, got %v", err)
	}
}

func TestCheckCriticalAcceptsKnown(t *testing.T) {
	if err := CheckCritical([]string{"a", "b", "c"}, []string{"a", "c"}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if err := CheckCritical(nil, nil); err != nil {
		t.Fatalf("empty required should be ok: %v", err)
	}
}

func TestFeatureAckIntersect(t *testing.T) {
	got := FeatureAck([]string{"a", "b", "c"}, []string{"b", "c", "d"})
	if !reflect.DeepEqual(got, []string{"b", "c"}) {
		t.Fatalf("FeatureAck = %v, want [b c]", got)
	}
}

func TestSweepFeatureAckKeepsFirstOrderOnce(t *testing.T) {
	if got := FeatureAck([]string{"b", "a", "b", "z"}, []string{"a", "b", "c"}); !reflect.DeepEqual(got, []string{"b", "a"}) {
		t.Fatalf("FeatureAck = %v, want [b a]", got)
	}
	if got := FeatureAck(nil, []string{"a"}); got != nil {
		t.Fatalf("FeatureAck empty = %v, want nil", got)
	}
}

func TestProtoRangeValidate(t *testing.T) {
	if err := (ProtoRange{Min: 1, Max: 5}).Validate(); err != nil {
		t.Fatalf("valid range rejected: %v", err)
	}
	if err := (ProtoRange{Min: 5, Max: 1}).Validate(); err == nil {
		t.Fatal("min>max should fail validate")
	}
}

func echoHandshakeResult(hp HandshakeParams) HandshakeResult {
	return HandshakeResult{
		Proto: ProtoRange{Min: 1, Max: 1},
		Identity: Identity{
			Name:              hp.Expected.Name,
			Version:           hp.Expected.Version,
			InstanceID:        hp.Expected.InstanceID,
			DesiredGeneration: hp.Expected.DesiredGeneration,
		},
		SurfaceSHA256: hp.Expected.SurfaceSHA256,
	}
}

func runHandshakeWith(t *testing.T, cfg HandshakeConfig, fn func(HandshakeParams) (any, error)) (*HandshakeOutcome, error) {
	t.Helper()
	host, child, _, _, cleanup := newPeerPair(t, 0)
	defer cleanup()
	mustHandle(t, child, MethodHandshake, func(_ context.Context, p json.RawMessage) (any, error) {
		var hp HandshakeParams
		_ = json.Unmarshal(p, &hp)
		return fn(hp)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return Handshake(ctx, host, cfg)
}

func runReadyWith(t *testing.T, poll time.Duration, timeout time.Duration, fn Handler) error {
	t.Helper()
	host, child, _, _, cleanup := newPeerPair(t, 0)
	defer cleanup()
	mustHandle(t, child, MethodReady, fn)
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return WaitForReady(ctx, host, poll)
}

func TestHandshakeSuccessRoundTrip(t *testing.T) {
	cfg := HandshakeConfig{
		Expected: HandshakeExpected{
			Name: "demo", Version: "1.0.0", ArtifactSHA256: "abc",
			SurfaceSHA256: "deadbeef", DesiredGeneration: 7, InstanceID: "nonce-xyz",
		},
		Grants:       []string{"articles:read"},
		Limits:       DefaultLimits,
		HostProto:    ProtoRange{Min: 1, Max: 1},
		HostFeatures: []string{"frobber", "widget", "extra"},
		HostCritical: []string{"frobber"},
	}
	out, err := runHandshakeWith(t, cfg, func(hp HandshakeParams) (any, error) {
		res := echoHandshakeResult(hp)
		res.Features = []string{"frobber", "widget"}
		return res, nil
	})
	if err != nil {
		t.Fatalf("Handshake: %v", err)
	}
	if out.NegotiatedProto != 1 || out.Identity.InstanceID != "nonce-xyz" || out.SurfaceSHA256 != "deadbeef" || len(out.AckedFeatures) != 2 {
		t.Fatalf("unexpected outcome: %+v", out)
	}
}

func TestHandshakeDigestMismatchTerminal(t *testing.T) {
	_, err := runHandshakeWith(t, HandshakeConfig{
		Expected:  HandshakeExpected{SurfaceSHA256: "expected", InstanceID: "x"},
		HostProto: ProtoRange{Min: 1, Max: 1},
	}, func(hp HandshakeParams) (any, error) {
		res := echoHandshakeResult(hp)
		res.SurfaceSHA256 = "DIFFERENT"
		return res, nil
	})
	var hme *HandshakeMismatchError
	if !errors.As(err, &hme) || hme.Field != "surface_sha256" {
		t.Fatalf("err = %v, want surface_sha256 mismatch", err)
	}
}

func TestHandshakeInstanceIDMismatch(t *testing.T) {
	_, err := runHandshakeWith(t, HandshakeConfig{
		Expected:  HandshakeExpected{InstanceID: "FRESH", SurfaceSHA256: "x"},
		HostProto: ProtoRange{Min: 1, Max: 1},
	}, func(HandshakeParams) (any, error) {
		return HandshakeResult{Proto: ProtoRange{1, 1}, Identity: Identity{InstanceID: "STALE"}, SurfaceSHA256: "x"}, nil
	})
	var hme *HandshakeMismatchError
	if !errors.As(err, &hme) || hme.Field != "identity.instance_id" {
		t.Fatalf("wrong error: %v", err)
	}
}

func TestHandshakeGenerationMismatch(t *testing.T) {
	_, err := runHandshakeWith(t, HandshakeConfig{
		Expected:  HandshakeExpected{InstanceID: "x", SurfaceSHA256: "y", DesiredGeneration: 5},
		HostProto: ProtoRange{Min: 1, Max: 1},
	}, func(hp HandshakeParams) (any, error) {
		res := echoHandshakeResult(hp)
		res.Identity.DesiredGeneration = hp.Expected.DesiredGeneration - 1
		return res, nil
	})
	if err == nil || !strings.Contains(err.Error(), "desired_generation") {
		t.Fatalf("wrong error: %v", err)
	}
}

func TestHandshakeProtoMismatchTerminal(t *testing.T) {
	_, err := runHandshakeWith(t, HandshakeConfig{
		Expected:  HandshakeExpected{InstanceID: "x", SurfaceSHA256: "y"},
		HostProto: ProtoRange{Min: 1, Max: 1},
	}, func(hp HandshakeParams) (any, error) {
		res := echoHandshakeResult(hp)
		res.Proto = ProtoRange{Min: 10, Max: 20}
		return res, nil
	})
	if !errors.Is(err, ErrNegotiation) {
		t.Fatalf("not ErrNegotiation: %v", err)
	}
}

func TestHandshakeCriticalMissingTerminal(t *testing.T) {
	_, err := runHandshakeWith(t, HandshakeConfig{
		Expected:     HandshakeExpected{InstanceID: "x", SurfaceSHA256: "y"},
		HostProto:    ProtoRange{Min: 1, Max: 1},
		HostCritical: []string{"must-have"},
	}, func(hp HandshakeParams) (any, error) {
		res := echoHandshakeResult(hp)
		res.Features = []string{"only-this"}
		return res, nil
	})
	if !errors.Is(err, ErrCriticalFeature) {
		t.Fatalf("not ErrCriticalFeature: %v", err)
	}
}

func TestWaitForReadyPolls(t *testing.T) {
	var count int
	err := runReadyWith(t, 25*time.Millisecond, 3*time.Second, func(context.Context, json.RawMessage) (any, error) {
		count++
		return ReadyResult{Ready: count >= 3}, nil
	})
	if err != nil || count < 3 {
		t.Fatalf("WaitForReady err=%v count=%d", err, count)
	}
}

func TestWaitForReadyDeadline(t *testing.T) {
	err := runReadyWith(t, 25*time.Millisecond, 200*time.Millisecond, func(context.Context, json.RawMessage) (any, error) {
		return ReadyResult{Ready: false}, nil
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("wrong error: %v", err)
	}
}

func TestWaitForReadyNegativePollRejected(t *testing.T) {
	err := runReadyWith(t, -time.Millisecond, 2*time.Second, func(context.Context, json.RawMessage) (any, error) {
		return ReadyResult{Ready: true}, nil
	})
	if err == nil {
		t.Fatal("WaitForReady: negative pollInterval silently folded onto the 50ms default")
	}
}

func TestWaitForReadyZeroPollKeepsDefault(t *testing.T) {
	err := runReadyWith(t, 0, 2*time.Second, func(context.Context, json.RawMessage) (any, error) {
		return ReadyResult{Ready: true}, nil
	})
	if err != nil {
		t.Fatalf("zero pollInterval must keep default: %v", err)
	}
}

func TestHandshakeUnansweredWhenChildGone(t *testing.T) {
	host, _, _, connB, cleanup := newPeerPair(t, 0)
	defer cleanup()
	_ = connB.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := Handshake(ctx, host, HandshakeConfig{HostProto: ProtoRange{1, 1}}); !errors.Is(err, ErrHandshakeUnanswered) {
		t.Fatalf("err = %v, want ErrHandshakeUnanswered", err)
	}
}

func TestHandshakeErrorReplyIsAnswered(t *testing.T) {
	_, err := runHandshakeWith(t, HandshakeConfig{HostProto: ProtoRange{1, 1}}, func(HandshakeParams) (any, error) {
		return nil, &Error{Code: -32600, Message: "refused"}
	})
	if err == nil || errors.Is(err, ErrHandshakeUnanswered) {
		t.Fatalf("err = %v, want an answered handshake error", err)
	}
	if _, ok := errors.AsType[*Error](err); !ok {
		t.Fatalf("err = %v (%T), want *Error", err, err)
	}
}

func TestHandshakeWarmupHostileAnswers(t *testing.T) {
	cfg := HandshakeConfig{
		Expected:     HandshakeExpected{Name: "demo", Version: "1.0.0", SurfaceSHA256: "deadbeef", DesiredGeneration: 7, InstanceID: "nonce-xyz"},
		HostProto:    ProtoRange{Min: 1, Max: 1},
		HostCritical: []string{"frobber"},
	}
	runH := func(t *testing.T, res any, retErr error) error {
		t.Helper()
		_, err := runHandshakeWith(t, cfg, func(HandshakeParams) (any, error) { return res, retErr })
		return err
	}
	t.Run("handshake non-object result", func(t *testing.T) {
		if err := runH(t, json.RawMessage(`"nope"`), nil); err == nil {
			t.Fatal("bare string must not handshake")
		}
	})
	t.Run("handshake null result", func(t *testing.T) {
		if err := runH(t, json.RawMessage(`null`), nil); err == nil {
			t.Fatal("null must not handshake")
		}
	})
	t.Run("handshake wire error", func(t *testing.T) {
		if err := runH(t, nil, errors.New("child exploded")); AsError(err) == nil {
			t.Fatalf("wire error must survive as *Error, got %v", err)
		}
	})
	t.Run("ready type-confused result", func(t *testing.T) {
		start := time.Now()
		err := runReadyWith(t, 10*time.Millisecond, 3*time.Second, func(context.Context, json.RawMessage) (any, error) {
			return map[string]any{"ready": "yes"}, nil
		})
		if err == nil || time.Since(start) > time.Second {
			t.Fatalf("type-confused ready: err=%v elapsed=%v", err, time.Since(start))
		}
	})
	t.Run("ready wire error", func(t *testing.T) {
		err := runReadyWith(t, 10*time.Millisecond, 3*time.Second, func(context.Context, json.RawMessage) (any, error) {
			return nil, errors.New("not ready ever")
		})
		if AsError(err) == nil {
			t.Fatalf("wire error must surface as *Error, got %v", err)
		}
	})
}
