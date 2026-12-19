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

var errValueShape = errors.New("value breaks a bound")

func forbiddenKey(k string) bool {
	return k == "__proto__" || k == "constructor" || k == "prototype"
}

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

func checkListShape(x []any, depth int) error {
	for _, e := range x {
		if err := checkShape(e, depth+1); err != nil {
			return err
		}
	}
	return nil
}

// encodeValue decodes obj back before the shape check, as the browser will read it.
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

// FeedSeed is what a Feed renders: the address and the viewer's value.
type FeedSeed struct {
	Addr string
	Rev  uint64
	Obj  json.RawMessage
}

// ReadFeed runs c's join at p as the viewer and, when admitted, reads its value.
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

// IsGone reports whether err means the viewer may not read what it asked for.
func IsGone(err error) bool { return gone(err) }
