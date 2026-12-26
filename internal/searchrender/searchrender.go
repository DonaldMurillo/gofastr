package searchrender

import "context"

type key struct{}

func WithContentOnly(ctx context.Context) context.Context {
	return context.WithValue(ctx, key{}, true)
}

func ContentOnly(ctx context.Context) bool {
	v, _ := ctx.Value(key{}).(bool)
	return v
}
