package a

import "context"

func HandInTest(fn hookFunc, m map[string]any) error { return fn(context.Background(), m) }
