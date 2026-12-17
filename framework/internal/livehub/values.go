package livehub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/DonaldMurillo/gofastr/internal/jsonexact"
)

// errValueShape refuses a patch or value past a bound or holding a key a
// merge could use to reach an object's prototype.
var errValueShape = errors.New("value breaks a bound")

// forbiddenKey names the keys no patch or value may hold at any depth:
// a browser merge must never reach an object's prototype through them.
func forbiddenKey(k string) bool {
	return k == "__proto__" || k == "constructor" || k == "prototype"
}

// checkShape refuses v nested past MaxValueDepth or holding a forbidden
// key at any depth.
func checkShape(v any, depth int) error {
	if depth > MaxValueDepth {
		return fmt.Errorf("%w: nested deeper than %d", errValueShape, MaxValueDepth)
	}
	switch x := v.(type) {
	case map[string]any:
		return checkMapShape(x, depth)
	case []any:
		return checkListShape(x, depth)
	}
	return nil
}

// checkMapShape refuses a forbidden key of x or a value of x checkShape
// refuses one level below depth.
func checkMapShape(x map[string]any, depth int) error {
	for _, k := range slices.Sorted(maps.Keys(x)) {
		if forbiddenKey(k) {
			return fmt.Errorf("%w: key %q", errValueShape, k)
		}
		if err := checkShape(x[k], depth+1); err != nil {
			return err
		}
	}
	return nil
}

// checkListShape refuses an element of x checkShape refuses one level
// below depth.
func checkListShape(x []any, depth int) error {
	for _, e := range x {
		if err := checkShape(e, depth+1); err != nil {
			return err
		}
	}
	return nil
}

// encodeValue encodes obj as JSON, refusing it past limit bytes, past
// MaxValueDepth or holding a forbidden key. obj is decoded back before
// the check, so a struct or typed map is checked as the browser sees it.
func encodeValue(obj map[string]any, limit int) (json.RawMessage, error) {
	if obj == nil {
		obj = map[string]any{}
	}
	raw, err := json.Marshal(obj)
	if err != nil {
		return nil, err
	}
	if len(raw) > limit {
		return nil, fmt.Errorf("%w: %d bytes, past %d", errValueShape, len(raw), limit)
	}
	var back any
	if err := jsonexact.Unmarshal(raw, &back); err != nil {
		return nil, err
	}
	if err := checkShape(back, 0); err != nil {
		return nil, err
	}
	return raw, nil
}

// readValue is c's value at p for audience aud: its revision and its
// object encoded, within MaxValue.
func (h *Hub) readValue(ctx context.Context, c *ChannelSpec, p map[string]string, aud string) (uint64, json.RawMessage, error) {
	type out struct {
		rev uint64
		obj map[string]any
	}
	got, err := guard("Values read of "+c.Pattern, func() (out, error) {
		rev, obj, err := c.values(ctx, p, aud)
		return out{rev, obj}, err
	})
	if err != nil {
		return 0, nil, err
	}
	raw, err := encodeValue(got.obj, MaxValue)
	if err != nil {
		return 0, nil, fmt.Errorf("live: Values read of %s: %w", c.Pattern, err)
	}
	return got.rev, raw, nil
}

// FeedSeed is what a Feed renders: the address, and the viewer's
// revision and encoded object (nil for a channel with no Values).
type FeedSeed struct {
	Addr string
	Rev  uint64
	Obj  json.RawMessage
}

// ReadFeed runs c's join at p as the viewer on ctx and, when admitted,
// reads its value. A refusal is an error wrapping errGone; a channel
// with no Values feeds only its bump counter, with no object.
func (h *Hub) ReadFeed(ctx context.Context, c *ChannelSpec, p map[string]string) (FeedSeed, error) {
	if p == nil {
		p = map[string]string{}
	}
	addr, err := address(c, p)
	if err != nil {
		return FeedSeed{}, err
	}
	aud := h.join(ctx, c, p)
	if aud == "" {
		return FeedSeed{}, fmt.Errorf("live: feed of %s refused: %w", addr, errGone)
	}
	if c.values == nil {
		return FeedSeed{Addr: addr}, nil
	}
	rev, raw, err := h.readValue(ctx, c, p, aud)
	if err != nil {
		return FeedSeed{}, err
	}
	return FeedSeed{Addr: addr, Rev: rev, Obj: raw}, nil
}

// HasValues reports whether c carries a value.
func (c *ChannelSpec) HasValues() bool { return c.values != nil }

// IsGone reports whether err means the viewer may not read what it
// asked for.
func IsGone(err error) bool { return gone(err) }
