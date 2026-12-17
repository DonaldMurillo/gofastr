package livehub

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// Values and patches are JSON objects within their byte bound and
// MaxValueDepth, and hold no key a browser merge could use to reach a
// prototype, at any depth.
func TestValueShape(t *testing.T) {
	deep := map[string]any{}
	cur := deep
	for range MaxValueDepth + 1 {
		next := map[string]any{}
		cur["a"] = next
		cur = next
	}
	type typed struct {
		Proto int `json:"__proto__"`
	}
	for name, obj := range map[string]map[string]any{
		"past the limit":   {"s": strings.Repeat("x", 64)},
		"too deep":         deep,
		"__proto__":        {"__proto__": 1},
		"constructor":      {"a": map[string]any{"constructor": 1}},
		"prototype in arr": {"a": []any{map[string]any{"prototype": 1}}},
		"typed struct":     {"a": typed{1}},
	} {
		if _, err := encodeValue(obj, 64); !errors.Is(err, errValueShape) {
			t.Errorf("%s: %v, want a shape error", name, err)
		}
	}
	raw, err := encodeValue(nil, 64)
	if err != nil || string(raw) != "{}" {
		t.Fatalf("a nil value encodes as %s, %v", raw, err)
	}
}

// A feed reads the value only after the join admits the viewer, as the
// audience it names.
func TestReadFeedRunsTheJoin(t *testing.T) {
	h, c := projectHub(t, func(ctx context.Context, _ map[string]string) (string, error) {
		if viewer(ctx) == "stranger" {
			return Deny, nil
		}
		return "member:" + viewer(ctx), nil
	})
	p := map[string]string{"id": "1"}
	seed, err := h.ReadFeed(asUser("u1"), c, p)
	if err != nil || seed.Addr != "project/1" || seed.Obj != nil {
		t.Fatalf("a channel with no Values feeds %+v, %v", seed, err)
	}
	h.SetValues(c, func(_ context.Context, _ map[string]string, aud string) (uint64, map[string]any, error) {
		switch aud {
		case "member:boom":
			panic("read bug")
		case "member:big":
			return 1, map[string]any{"s": strings.Repeat("x", MaxValue)}, nil
		}
		return 7, map[string]any{"aud": aud}, nil
	})
	seed, err = h.ReadFeed(asUser("u1"), c, p)
	if err != nil || seed.Rev != 7 || string(seed.Obj) != `{"aud":"member:u1"}` {
		t.Fatalf("feed %+v, %v", seed, err)
	}
	if _, err := h.ReadFeed(asUser("stranger"), c, p); !IsGone(err) {
		t.Fatalf("a denied feed answered %v, want gone", err)
	}
	for _, uid := range []string{"boom", "big"} {
		if _, err := h.ReadFeed(asUser(uid), c, p); err == nil || IsGone(err) {
			t.Errorf("%s: %v, want an error that is not gone", uid, err)
		}
	}
}

// A value with several forbidden keys names the same one every time.
func TestValueShapeErrorIsStable(t *testing.T) {
	obj := map[string]any{"prototype": 1, "constructor": 2, "__proto__": 3, "a": 4, "z": 5}
	_, first := encodeValue(obj, MaxValue)
	for range 50 {
		if _, err := encodeValue(obj, MaxValue); err == nil || first == nil || err.Error() != first.Error() {
			t.Fatalf("shape error %v, then %v", first, err)
		}
	}
}

// A feed read with nil params hands its join a map it may write into.
func TestReadFeedWithNilParams(t *testing.T) {
	h := newTestHub(newMemStore())
	c := testChannel(h, "lobby", func(_ context.Context, p map[string]string) (string, error) {
		p["seen"] = "1"
		return "member", nil
	})
	if seed, err := h.ReadFeed(asUser("u1"), c, nil); err != nil || seed.Addr != "lobby" {
		t.Fatalf("feed %+v, %v", seed, err)
	}
}
