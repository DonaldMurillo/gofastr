package a

import (
	"context"
	"net/url"
)

// A url.Values the code built itself is not request-sized.
func builtValues(store Store, ctx context.Context) {
	vals := url.Values{"id": {"a", "b"}}
	for _, v := range vals["id"] {
		_, _ = store.Get(ctx, v)
	}
}
