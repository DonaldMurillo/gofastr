package searchmode

import "context"

type contentOnlyKey struct{}

func WithContentOnly(ctx context.Context) context.Context {
	return context.WithValue(ctx, contentOnlyKey{}, true)
}

func ContentOnly(ctx context.Context) bool {
	return ctx != nil && ctx.Value(contentOnlyKey{}) != nil
}
